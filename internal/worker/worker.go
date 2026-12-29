// Package worker implements the GOWA protocol 1 voice IPC loop over stdin/stdout pipes.
// Stdout is reserved strictly for framed wire.Message JSON objects; never write logs to it.
package worker

import (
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

	writeMu sync.Mutex

	callID   string
	peer     string
	from     string
	incoming bool
	started  bool
	accepted bool
	ended    bool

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
	return &Worker{
		version: version,
		in:      in,
		out:     out,
		log:     zerolog.Nop(),
	}
}

func (w *Worker) write(m wire.Message) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	return wire.Write(w.out, m)
}

func (w *Worker) stats() *wire.Stats {
	s := &wire.Stats{
		RelayPort:       int(w.relayPort.Load()),
		Codec:           "mlow",
		PacketsSent:     w.packetsSent.Load(),
		PacketsReceived: w.packetsReceived.Load(),
		AuthFailures:    w.authFailures.Load(),
		UnknownPayloads: w.unknownPayloads.Load(),
		LateAudio:       w.lateAudio.Load(),
		DecodeFailures:  w.decodeFailures.Load(),
	}
	return s
}

func (w *Worker) signal(part *wire.Part) error {
	return w.write(wire.Message{
		Op:   "signal",
		ID:   w.callID,
		To:   w.from,
		Part: part,
	})
}

func (w *Worker) ok() error {
	return w.write(wire.Message{
		Op: "ok",
		ID: w.callID,
	})
}

func (w *Worker) end(reason, code string) error {
	if w.ended {
		return nil
	}
	w.ended = true
	return w.write(wire.Message{
		Op:     "ended",
		ID:     w.callID,
		Reason: reason,
		Code:   code,
		Stats:  w.stats(),
	})
}

// Run sends the protocol 1 hello frame and processes incoming messages until EOF,
// call termination, or a protocol violation.
func (w *Worker) Run() error {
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
		if w.ended {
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

	switch m.Op {
	case "outgoing", "incoming":
		return w.handleStart(m)
	case "answer", "reject", "hangup", "event", "pcm":
		if !w.started || m.ID != w.callID {
			return fmt.Errorf("%w: unexpected %s for call %q", errProtocol, m.Op, m.ID)
		}
	default:
		return fmt.Errorf("%w: unknown op %q", errProtocol, m.Op)
	}

	switch m.Op {
	case "answer":
		if !w.incoming || w.accepted {
			return fmt.Errorf("%w: invalid answer", errProtocol)
		}
		if err := w.signal(buildAcceptPart()); err != nil {
			return err
		}
		w.accepted = true
		return w.ok()

	case "reject":
		if !w.incoming {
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
	if w.started {
		return fmt.Errorf("%w: duplicate %s", errProtocol, m.Op)
	}
	if m.ID == "" || m.Self == "" || m.Peer == "" || m.From == "" || len(m.Key) != keyBytes {
		return fmt.Errorf("%w: incomplete %s", errProtocol, m.Op)
	}
	if m.Video {
		return fmt.Errorf("%w: video unsupported", errProtocol)
	}
	w.started = true
	w.callID = m.ID
	w.peer = m.Peer
	w.from = m.From
	w.incoming = m.Op == "incoming"

	var part *wire.Part
	if w.incoming {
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
		if w.incoming && !w.accepted {
			reason := p.Attrs["terminate_reason"]
			if reason != "" || p.Attrs["is_call_ended"] == "1" {
				return w.end(wire.ReasonPeerEnded, reason)
			}
		}
	case "reject":
		code := p.Attrs["reason"]
		// busy and enc apply to one callee device while sibling devices may still ring.
		if !w.incoming && code != "busy" && code != "enc" {
			return w.end(wire.ReasonDeclined, code)
		}
	case "accept":
		if !w.incoming && !w.accepted {
			w.accepted = true
			if err := w.signal(buildTransportPart()); err != nil {
				return err
			}
			return w.write(wire.Message{Op: "accepted", ID: w.callID})
		}
	case "transport":
		// Step 1 has no live relay stack wired yet; reject empty/unusable relay allocations cleanly.
		if w.accepted && !hasUsableRelay(p) {
			_ = w.signal(buildTerminatePart())
			return w.end(wire.ReasonRelayTimeout, "")
		}
	}
	return nil
}

func hasUsableRelay(p *wire.Part) bool {
	for _, c := range p.Children {
		if c.Tag == "relay" && len(c.Children) > 0 {
			return true
		}
	}
	return false
}
