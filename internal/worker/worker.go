// Package worker implements the GOWA protocol 1 voice IPC loop over stdin/stdout pipes.
// Stdout is reserved strictly for framed wire.Message JSON objects; never write logs to it.
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/relay"
	"github.com/purpshell/meowcaller/signaling"
	"github.com/rs/zerolog"
)

const keyBytes = 32

var errProtocol = errors.New("protocol violation")

// Worker serves exactly one call over a pair of anonymous pipes.
type Worker struct {
	version string
	in      io.Reader
	out     io.Writer
	log     zerolog.Logger
	dbg     *debugLogger
	dialFn  dialRelayFunc

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex

	stateMu             sync.Mutex
	callID              string
	self                string
	peer                string
	from                string
	callKey             []byte
	codec               string
	incoming            bool
	started             bool
	accepted            bool
	ended               bool
	ownRelayLatencySent bool
	relayData           *relayData
	relayStarting       bool
	relaySess           *relaySession
	mediaSess           *mediaSession

	relayPort atomic.Int32
	counters  mediaCounters
}

// New constructs a Worker with zerolog disabled so diagnostic output never touches stdout.
func New(version string, in io.Reader, out io.Writer) *Worker {
	ctx, cancel := context.WithCancel(context.Background())
	return &Worker{
		version: version,
		in:      in,
		out:     out,
		log:     zerolog.Nop(),
		dbg:     openDebugLogger(),
		dialFn:  defaultDialRelay,
		codec:   "mlow",
		ctx:     ctx,
		cancel:  cancel,
	}
}

// write serializes every outgoing frame onto stdout so concurrent goroutines
// (IPC responses, keepalive/relay events, pull/speaker frames) never interleave.
func (w *Worker) write(m wire.Message) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return wire.Write(w.out, m)
}

func (w *Worker) stats() *wire.Stats {
	w.stateMu.Lock()
	codec := w.codec
	w.stateMu.Unlock()
	return &wire.Stats{
		RelayPort:       int(w.relayPort.Load()),
		Codec:           codec,
		PacketsSent:     w.counters.packetsSent.Load(),
		PacketsReceived: w.counters.packetsReceived.Load(),
		AuthFailures:    w.counters.authFailures.Load(),
		UnknownPayloads: w.counters.unknownPayloads.Load(),
		LateAudio:       w.counters.lateAudio.Load(),
		DecodeFailures:  w.counters.decodeFailures.Load(),
	}
}

func (w *Worker) signal(part *wire.Part) error {
	w.stateMu.Lock()
	id, to := w.callID, w.from
	w.stateMu.Unlock()
	w.dbg.Logf("signal tag=%s children=%v attrs=%v", part.Tag, partTags(part), partAttrKeys(part))
	return w.write(wire.Message{
		Op:   "signal",
		ID:   id,
		To:   to,
		Part: part,
	})
}

func (w *Worker) ok() error {
	w.stateMu.Lock()
	id := w.callID
	w.stateMu.Unlock()
	return w.write(wire.Message{
		Op: "ok",
		ID: id,
	})
}

func (w *Worker) isEnded() bool {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.ended
}

func (w *Worker) end(reason, code string) error {
	return w.finish(reason, code, false)
}

func (w *Worker) endWithTerminate(reason, code string) error {
	return w.finish(reason, code, true)
}

func (w *Worker) finish(reason, code string, sendTerminate bool) error {
	w.stateMu.Lock()
	if w.ended {
		w.stateMu.Unlock()
		return nil
	}
	w.ended = true
	id, to := w.callID, w.from
	ms := w.mediaSess
	w.mediaSess = nil
	sess := w.relaySess
	w.relaySess = nil
	clear(w.callKey)
	w.callKey = nil
	w.stateMu.Unlock()

	w.cancel()
	if ms != nil {
		ms.Close()
	}
	if sess != nil {
		sess.Close()
	}
	if sendTerminate {
		_ = w.write(wire.Message{Op: "signal", ID: id, To: to, Part: buildTerminatePart()})
	}
	w.dbg.Logf("ended reason=%s code=%s relay_port=%d sent=%d recv=%d",
		reason, code, w.relayPort.Load(), w.counters.packetsSent.Load(), w.counters.packetsReceived.Load())
	return w.write(wire.Message{
		Op:     "ended",
		ID:     id,
		Reason: reason,
		Code:   code,
		Stats:  w.stats(),
	})
}

func (w *Worker) shutdown() {
	w.cancel()
	w.stateMu.Lock()
	ms := w.mediaSess
	w.mediaSess = nil
	sess := w.relaySess
	w.relaySess = nil
	clear(w.callKey)
	w.callKey = nil
	w.stateMu.Unlock()
	if ms != nil {
		ms.Close()
	}
	if sess != nil {
		sess.Close()
	}
	w.dbg.Close()
}

// Run sends the protocol 1 hello frame and processes incoming messages until EOF,
// call termination, or a protocol violation.
func (w *Worker) Run() error {
	defer w.shutdown()

	if err := w.write(wire.Message{
		Op:       "hello",
		Protocol: wire.Protocol,
		Version:  w.version,
		Video:    false,
	}); err != nil {
		return err
	}

	for {
		m, err := wire.Read(w.in)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		if err := w.handle(m); err != nil {
			return err
		}
		if w.isEnded() {
			return nil
		}
	}
}

func (w *Worker) handle(m wire.Message) error {
	if m.Op == "ping" {
		return w.write(wire.Message{
			Op:    "pong",
			Stats: w.stats(),
		})
	}

	w.stateMu.Lock()
	started, callID := w.started, w.callID
	w.stateMu.Unlock()

	switch m.Op {
	case "outgoing", "incoming":
		return w.handleStart(m)
	case "answer", "reject", "hangup", "event", "pcm":
		if !started || m.ID != callID {
			return fmt.Errorf("%w: unexpected %s for call %q", errProtocol, m.Op, m.ID)
		}
	default:
		return fmt.Errorf("%w: unknown op %q", errProtocol, m.Op)
	}

	switch m.Op {
	case "answer":
		w.stateMu.Lock()
		if !w.incoming || w.accepted {
			w.stateMu.Unlock()
			return fmt.Errorf("%w: invalid answer", errProtocol)
		}
		w.accepted = true
		w.stateMu.Unlock()

		if err := w.signal(buildAcceptPart()); err != nil {
			return err
		}
		if err := w.ok(); err != nil {
			return err
		}
		w.maybeStartRelay()
		return nil

	case "reject":
		w.stateMu.Lock()
		incoming := w.incoming
		w.stateMu.Unlock()
		if !incoming {
			return fmt.Errorf("%w: invalid reject", errProtocol)
		}
		if err := w.signal(buildRejectPart()); err != nil {
			return err
		}
		if err := w.ok(); err != nil {
			return err
		}
		return w.end(wire.ReasonDeclined, "")

	case "hangup":
		if err := w.signal(buildTerminatePart()); err != nil {
			return err
		}
		if err := w.ok(); err != nil {
			return err
		}
		return w.end(wire.ReasonPeerEnded, "")

	case "event":
		return w.handleEvent(m)

	case "pcm":
		if len(m.PCM) != wire.FrameBytes {
			return fmt.Errorf("%w: invalid pcm length %d", errProtocol, len(m.PCM))
		}
		w.stateMu.Lock()
		ms := w.mediaSess
		w.stateMu.Unlock()
		if ms != nil {
			ms.DeliverPCM(m.PCM)
		}
		return nil
	}

	return nil
}

func (w *Worker) updateCodecFromPart(p *wire.Part) {
	vsPart := findChildPart(p, "voip_settings")
	if vsPart == nil || len(vsPart.Data) == 0 {
		return
	}
	vs, err := signaling.ParseVoipSettings(vsPart.Data, w.log)
	if err != nil || !vs.Present {
		return
	}
	codec := "mlow"
	if !vs.UseMlowCodecV1 {
		codec = "opus"
	}
	w.stateMu.Lock()
	w.codec = codec
	w.stateMu.Unlock()
}

func (w *Worker) handleStart(m wire.Message) error {
	w.stateMu.Lock()
	if w.started {
		w.stateMu.Unlock()
		return fmt.Errorf("%w: duplicate %s", errProtocol, m.Op)
	}
	if m.ID == "" || m.Self == "" || m.Peer == "" || m.From == "" || len(m.Key) != keyBytes {
		w.stateMu.Unlock()
		return fmt.Errorf("%w: incomplete %s", errProtocol, m.Op)
	}
	if m.Video {
		w.stateMu.Unlock()
		return fmt.Errorf("%w: video unsupported", errProtocol)
	}
	w.started = true
	w.callID = m.ID
	w.self = m.Self
	w.peer = m.Peer
	w.from = m.From
	w.callKey = append([]byte(nil), m.Key...)
	w.incoming = m.Op == "incoming"
	if r := findRelayPart(m.Part); r != nil {
		w.relayData = parseRelayData(r)
	}
	incoming := w.incoming
	hasRelay := w.relayData != nil
	epCount := 0
	if w.relayData != nil {
		epCount = len(w.relayData.endpoints)
	}
	w.stateMu.Unlock()

	w.dbg.Logf("start op=%s from_eq_peer=%v devices=%d part_tag=%s children=%v has_relay=%v endpoints=%d",
		m.Op, m.From == m.Peer, len(m.Devices), partTag(m.Part), partTags(m.Part), hasRelay, epCount)

	if m.Part != nil {
		w.updateCodecFromPart(m.Part)
	}

	var part *wire.Part
	if incoming {
		part = buildPreacceptPart()
	} else {
		part = buildOfferPart()
	}
	if err := w.signal(part); err != nil {
		return err
	}
	return w.ok()
}

func (w *Worker) handleEvent(m wire.Message) error {
	if m.Part == nil {
		return fmt.Errorf("%w: event missing part", errProtocol)
	}
	p := m.Part

	if r := findRelayPart(p); r != nil {
		parsed := parseRelayData(r)
		w.stateMu.Lock()
		w.relayData = parsed
		w.stateMu.Unlock()
	}
	w.updateCodecFromPart(p)

	w.stateMu.Lock()
	incoming, accepted := w.incoming, w.accepted
	w.stateMu.Unlock()

	w.dbg.Logf("event tag=%s incoming=%v accepted=%v children=%v attrs=%v reason=%s term_reason=%s err=%s",
		p.Tag, incoming, accepted, partTags(p), partAttrKeys(p),
		p.Attrs["reason"], p.Attrs["terminate_reason"], p.Attrs["error"])

	switch p.Tag {
	case "ack":
		code := p.Attrs["error"]
		typ := p.Attrs["type"]
		if code != "" && code != "0" && (typ == "offer" || typ == "") {
			return w.end(wire.ReasonServerError, code)
		}
	case "terminate":
		return w.end(wire.ReasonPeerEnded, p.Attrs["reason"])
	case "offer":
		if incoming && !accepted {
			reason := p.Attrs["terminate_reason"]
			if reason != "" || p.Attrs["is_call_ended"] == "1" {
				return w.end(wire.ReasonPeerEnded, reason)
			}
		}
	case "reject":
		code := p.Attrs["reason"]
		// busy and enc apply to one callee device while sibling devices may still ring.
		if !incoming && code != "busy" && code != "enc" {
			return w.end(wire.ReasonDeclined, code)
		}
	case "accept":
		if !incoming && !accepted {
			w.stateMu.Lock()
			w.accepted = true
			w.stateMu.Unlock()
			if err := w.signal(buildTransportPart()); err != nil {
				return err
			}
			if err := w.write(wire.Message{Op: "accepted", ID: w.callID}); err != nil {
				return err
			}
			w.maybeStartRelay()
		}
	case "relaylatency":
		if incoming {
			w.answerOwnRelayLatency()
			w.maybeStartRelay()
		}
	case "transport":
		if accepted {
			w.stateMu.Lock()
			rd := w.relayData
			w.stateMu.Unlock()
			if _, ok := rd.usable(incoming); !ok {
				return w.endWithTerminate(wire.ReasonRelayTimeout, "")
			}
			w.maybeStartRelay()
		}
	}
	return nil
}

func (w *Worker) answerOwnRelayLatency() {
	w.stateMu.Lock()
	if w.ownRelayLatencySent || w.relayData == nil {
		w.stateMu.Unlock()
		return
	}
	part, ok := buildOwnRelayLatencyPart(w.relayData)
	if !ok {
		w.stateMu.Unlock()
		return
	}
	w.ownRelayLatencySent = true
	w.stateMu.Unlock()

	if err := w.signal(part); err != nil {
		w.stateMu.Lock()
		w.ownRelayLatencySent = false
		w.stateMu.Unlock()
	}
}

func (w *Worker) maybeStartRelay() {
	w.stateMu.Lock()
	if w.ended || !w.accepted || w.relayStarting || w.relaySess != nil {
		w.stateMu.Unlock()
		return
	}
	ep, ok := w.relayData.usable(w.incoming)
	if !ok {
		w.stateMu.Unlock()
		return
	}
	w.relayStarting = true
	rd := w.relayData
	callID, selfLID, peerLID := w.callID, w.self, w.peer
	callKey := append([]byte(nil), w.callKey...)
	codec := w.codec
	dialFn := w.dialFn
	ctx := w.ctx
	w.stateMu.Unlock()

	w.dbg.Logf("relay start codec=%s relay_name=%s fna=%v adv_port=%d",
		codec, ep.relayName, ep.isFNA, ep.addresses[0].port)

	go func() {
		defer clear(callKey)

		ms, err := newMediaSession(callID, callKey, selfLID, peerLID, codec, w.log, &w.counters, mediaCallbacks{
			emitPull: func() error {
				return w.write(wire.Message{Op: "pull", ID: callID})
			},
			emitSpeaker: func(pcm []byte) error {
				return w.write(wire.Message{Op: "speaker", ID: callID, PCM: pcm})
			},
		})
		if err != nil {
			w.dbg.Logf("media init err=%v", err)
			w.stateMu.Lock()
			w.relayStarting = false
			ended := w.ended
			w.stateMu.Unlock()
			if !ended && ctx.Err() == nil {
				_ = w.endWithTerminate(wire.ReasonMediaLost, "")
			}
			return
		}

		sess, err := startRelaySession(ctx, rd, ep, callID, selfLID, w.log, dialFn, relayCallbacks{
			onPacket: func(kind relay.RelayPacketKind, pkt []byte) {
				ms.HandlePacket(kind, pkt)
			},
			onLost: func(reason, code string) {
				// Run outside the relay receive goroutine so finish() can call sess.Close() without waiting on itself.
				go func() { _ = w.endWithTerminate(reason, code) }()
			},
		})
		if err != nil {
			w.dbg.Logf("relay dial err=%v", err)
			w.stateMu.Lock()
			w.relayStarting = false
			ended := w.ended
			w.stateMu.Unlock()
			if ended || ctx.Err() != nil {
				return
			}
			reason := wire.ReasonRelayTimeout
			if errors.Is(err, errRelayRefused) {
				reason = wire.ReasonRelayRefused
			}
			_ = w.endWithTerminate(reason, "")
			return
		}

		w.dbg.Logf("relay connected port=%d", sess.port)

		w.stateMu.Lock()
		if w.ended || ctx.Err() != nil {
			w.relayStarting = false
			w.stateMu.Unlock()
			ms.Close()
			sess.Close()
			return
		}
		w.mediaSess = ms
		w.relaySess = sess
		w.relayStarting = false
		w.relayPort.Store(int32(sess.port))
		w.stateMu.Unlock()

		ms.Start(ctx, sess.ch.Send)
	}()
}
