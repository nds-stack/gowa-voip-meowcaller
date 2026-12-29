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
	dialFn  dialRelayFunc

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex

	stateMu             sync.Mutex
	callID              string
	self                string
	peer                string
	from                string
	incoming            bool
	started             bool
	accepted            bool
	ended               bool
	ownRelayLatencySent bool
	relayData           *relayData
	relayStarting       bool
	relaySess           *relaySession

	relayPort       atomic.Int32
	packetsSent     atomic.Uint64
	packetsReceived atomic.Uint64
	authFailures    atomic.Uint64
	unknownPayloads atomic.Uint64
	lateAudio       atomic.Uint64
	decodeFailures  atomic.Uint64
}

// New constructs a Worker with zerolog disabled so diagnostic output never touches stdout.
func New(version string, in io.Reader, out io.Writer) *Worker {
	ctx, cancel := context.WithCancel(context.Background())
	return &Worker{
		version:   version,
		in:        in,
		out:       out,
		log:       zerolog.Nop(),
		dialFn:    defaultDialRelay,
		ctx:     ctx,
		cancel:  cancel,
	}
}

// write serializes every outgoing frame onto stdout so concurrent goroutines
// (IPC responses, keepalive/relay events, future audio pull/speaker frames) never interleave.
func (w *Worker) write(m wire.Message) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return wire.Write(w.out, m)
}

func (w *Worker) stats() *wire.Stats {
	return &wire.Stats{
		RelayPort:       int(w.relayPort.Load()),
		Codec:           "mlow",
		PacketsSent:     w.packetsSent.Load(),
		PacketsReceived: w.packetsReceived.Load(),
		AuthFailures:    w.authFailures.Load(),
		UnknownPayloads: w.unknownPayloads.Load(),
		LateAudio:       w.lateAudio.Load(),
		DecodeFailures:  w.decodeFailures.Load(),
	}
}

func (w *Worker) signal(part *wire.Part) error {
	w.stateMu.Lock()
	id, to := w.callID, w.from
	w.stateMu.Unlock()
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
	sess := w.relaySess
	w.relaySess = nil
	w.stateMu.Unlock()

	w.cancel()
	if sess != nil {
		sess.Close()
	}
	if sendTerminate {
		_ = w.write(wire.Message{Op: "signal", ID: id, To: to, Part: buildTerminatePart()})
	}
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
	sess := w.relaySess
	w.relaySess = nil
	w.stateMu.Unlock()
	if sess != nil {
		sess.Close()
	}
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
		return nil
	}

	return nil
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
	w.incoming = m.Op == "incoming"
	if r := findRelayPart(m.Part); r != nil {
		w.relayData = parseRelayData(r)
	}
	incoming := w.incoming
	w.stateMu.Unlock()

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

	w.stateMu.Lock()
	incoming, accepted := w.incoming, w.accepted
	w.stateMu.Unlock()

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
	callID, selfLID := w.callID, w.self
	dialFn := w.dialFn
	ctx := w.ctx
	w.stateMu.Unlock()

	go func() {
		sess, err := startRelaySession(ctx, rd, ep, callID, selfLID, w.log, dialFn, relayCallbacks{
			onLost: func(reason, code string) {
				// Run outside the relay receive goroutine so finish() can call sess.Close() without waiting on itself.
				go func() { _ = w.endWithTerminate(reason, code) }()
			},
		})
		if err != nil {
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

		w.stateMu.Lock()
		if w.ended || ctx.Err() != nil {
			w.relayStarting = false
			w.stateMu.Unlock()
			sess.Close()
			return
		}
		w.relaySess = sess
		w.relayStarting = false
		w.relayPort.Store(int32(sess.port))
		w.stateMu.Unlock()
	}()
}
