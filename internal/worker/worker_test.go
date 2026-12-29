package worker

import (
	"io"
	"testing"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
)

type pipeHarness struct {
	t      *testing.T
	hostW  *io.PipeWriter
	hostR  *io.PipeReader
	done   chan error
	worker *Worker
}

func newPipeHarness(t *testing.T, version string) *pipeHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	w := New(version, inR, outW)
	done := make(chan error, 1)
	go func() {
		err := w.Run()
		_ = outW.Close()
		done <- err
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
	})
	return &pipeHarness{t: t, hostW: inW, hostR: outR, done: done, worker: w}
}

func (h *pipeHarness) send(m wire.Message) {
	h.t.Helper()
	if err := wire.Write(h.hostW, m); err != nil {
		h.t.Fatalf("write %s: %v", m.Op, err)
	}
}

func (h *pipeHarness) recv() wire.Message {
	h.t.Helper()
	m, err := wire.Read(h.hostR)
	if err != nil {
		h.t.Fatalf("read message: %v", err)
	}
	return m
}

func (h *pipeHarness) waitErr() error {
	h.t.Helper()
	select {
	case err := <-h.done:
		return err
	case <-time.After(2 * time.Second):
		h.t.Fatal("worker did not exit in time")
		return nil
	}
}

func startMsg(op, id string) wire.Message {
	return wire.Message{
		Op:   op,
		ID:   id,
		Self: "1@lid",
		Peer: "2@lid",
		From: "2@lid",
		Key:  make([]byte, 32),
	}
}

func TestHandshakePingAndEOF(t *testing.T) {
	h := newPipeHarness(t, "0.3.0")

	hello := h.recv()
	if hello.Op != "hello" || hello.Protocol != wire.Protocol || hello.Version != "0.3.0" || hello.Video {
		t.Fatalf("unexpected hello: %+v", hello)
	}

	h.send(wire.Message{Op: "ping"})
	pong := h.recv()
	if pong.Op != "pong" || pong.Stats == nil || pong.Stats.Codec != "mlow" {
		t.Fatalf("unexpected pong: %+v", pong)
	}

	if err := h.hostW.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	if err := h.waitErr(); err != nil {
		t.Fatalf("expected clean EOF exit, got %v", err)
	}
}

func TestOutgoingRefusedByServerACK(t *testing.T) {
	h := newPipeHarness(t, "0.3.0")
	_ = h.recv() // hello

	h.send(startMsg("outgoing", "call-1"))
	sig := h.recv()
	if sig.Op != "signal" || sig.ID != "call-1" || sig.To != "2@lid" || sig.Part == nil || sig.Part.Tag != "offer" {
		t.Fatalf("unexpected offer signal: %+v", sig)
	}
	wantTags := []string{"audio", "audio", "net", "capability", "encopt"}
	if len(sig.Part.Children) != len(wantTags) {
		t.Fatalf("offer children count = %d, want %d", len(sig.Part.Children), len(wantTags))
	}
	for i, tag := range wantTags {
		if sig.Part.Children[i].Tag != tag {
			t.Fatalf("offer child[%d] = %q, want %q", i, sig.Part.Children[i].Tag, tag)
		}
	}
	if ok := h.recv(); ok.Op != "ok" || ok.ID != "call-1" {
		t.Fatalf("unexpected ok: %+v", ok)
	}

	h.send(wire.Message{
		Op: "event",
		ID: "call-1",
		Part: &wire.Part{
			Tag:   "ack",
			Attrs: map[string]string{"type": "offer", "error": "463"},
		},
	})
	ended := h.recv()
	if ended.Op != "ended" || ended.Reason != wire.ReasonServerError || ended.Code != "463" {
		t.Fatalf("unexpected ended: %+v", ended)
	}
	if err := h.waitErr(); err != nil {
		t.Fatalf("expected nil exit, got %v", err)
	}
}

func TestIncomingPreacceptRejectAndAnswerTerminate(t *testing.T) {
	t.Run("reject", func(t *testing.T) {
		h := newPipeHarness(t, "0.3.0")
		_ = h.recv()

		h.send(startMsg("incoming", "call-r"))
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "preaccept" {
			t.Fatalf("expected preaccept, got %+v", sig)
		}
		if ok := h.recv(); ok.Op != "ok" {
			t.Fatalf("expected ok, got %+v", ok)
		}

		h.send(wire.Message{Op: "reject", ID: "call-r"})
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "reject" {
			t.Fatalf("expected reject signal, got %+v", sig)
		}
		if ok := h.recv(); ok.Op != "ok" {
			t.Fatalf("expected ok, got %+v", ok)
		}
		if ended := h.recv(); ended.Op != "ended" || ended.Reason != wire.ReasonDeclined {
			t.Fatalf("expected declined ended, got %+v", ended)
		}
		if err := h.waitErr(); err != nil {
			t.Fatalf("expected nil exit, got %v", err)
		}
	})

	t.Run("answer then remote terminate", func(t *testing.T) {
		h := newPipeHarness(t, "0.3.0")
		_ = h.recv()

		h.send(startMsg("incoming", "call-a"))
		_ = h.recv() // preaccept
		_ = h.recv() // ok

		h.send(wire.Message{Op: "answer", ID: "call-a"})
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "accept" {
			t.Fatalf("expected accept signal, got %+v", sig)
		}
		if ok := h.recv(); ok.Op != "ok" {
			t.Fatalf("expected ok, got %+v", ok)
		}

		h.send(wire.Message{
			Op:   "event",
			ID:   "call-a",
			Part: &wire.Part{Tag: "terminate", Attrs: map[string]string{"reason": "remote"}},
		})
		if ended := h.recv(); ended.Op != "ended" || ended.Reason != wire.ReasonPeerEnded || ended.Code != "remote" {
			t.Fatalf("unexpected ended: %+v", ended)
		}
		if err := h.waitErr(); err != nil {
			t.Fatalf("expected nil exit, got %v", err)
		}
	})

	t.Run("accepted elsewhere", func(t *testing.T) {
		h := newPipeHarness(t, "0.3.0")
		_ = h.recv()

		h.send(startMsg("incoming", "call-e"))
		_ = h.recv() // preaccept
		_ = h.recv() // ok

		h.send(wire.Message{
			Op:   "event",
			ID:   "call-e",
			Part: &wire.Part{Tag: "offer", Attrs: map[string]string{"terminate_reason": "accepted_elsewhere"}},
		})
		if ended := h.recv(); ended.Op != "ended" || ended.Reason != wire.ReasonPeerEnded || ended.Code != "accepted_elsewhere" {
			t.Fatalf("unexpected ended: %+v", ended)
		}
		if err := h.waitErr(); err != nil {
			t.Fatalf("expected nil exit, got %v", err)
		}
	})
}

func TestOutgoingAcceptHangupAndEmptyRelay(t *testing.T) {
	t.Run("accept then ping and hangup", func(t *testing.T) {
		h := newPipeHarness(t, "0.3.0")
		_ = h.recv()

		h.send(startMsg("outgoing", "call-o"))
		_ = h.recv() // offer
		_ = h.recv() // ok

		h.send(wire.Message{Op: "event", ID: "call-o", Part: &wire.Part{Tag: "accept"}})
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "transport" {
			t.Fatalf("expected transport signal, got %+v", sig)
		}
		if acc := h.recv(); acc.Op != "accepted" || acc.ID != "call-o" {
			t.Fatalf("expected accepted, got %+v", acc)
		}

		h.send(wire.Message{Op: "ping"})
		if pong := h.recv(); pong.Op != "pong" {
			t.Fatalf("expected pong, got %+v", pong)
		}

		h.send(wire.Message{Op: "hangup", ID: "call-o"})
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "terminate" {
			t.Fatalf("expected terminate signal, got %+v", sig)
		}
		if ok := h.recv(); ok.Op != "ok" {
			t.Fatalf("expected ok, got %+v", ok)
		}
		if ended := h.recv(); ended.Op != "ended" || ended.Reason != wire.ReasonPeerEnded {
			t.Fatalf("expected ended, got %+v", ended)
		}
		if err := h.waitErr(); err != nil {
			t.Fatalf("expected nil exit, got %v", err)
		}
	})

	t.Run("empty relay terminates with relay_timeout", func(t *testing.T) {
		h := newPipeHarness(t, "0.3.0")
		_ = h.recv()

		h.send(startMsg("outgoing", "call-l"))
		_ = h.recv() // offer
		_ = h.recv() // ok

		h.send(wire.Message{Op: "event", ID: "call-l", Part: &wire.Part{Tag: "accept"}})
		_ = h.recv() // transport
		_ = h.recv() // accepted

		h.send(wire.Message{
			Op:   "event",
			ID:   "call-l",
			Part: &wire.Part{Tag: "transport", Children: []wire.Part{{Tag: "relay"}}},
		})
		if sig := h.recv(); sig.Op != "signal" || sig.Part == nil || sig.Part.Tag != "terminate" {
			t.Fatalf("expected terminate signal, got %+v", sig)
		}
		if ended := h.recv(); ended.Op != "ended" || ended.Reason != wire.ReasonRelayTimeout {
			t.Fatalf("expected relay_timeout, got %+v", ended)
		}
		if err := h.waitErr(); err != nil {
			t.Fatalf("expected nil exit, got %v", err)
		}
	})
}

func TestWrongCallIDExitsWithProtocolError(t *testing.T) {
	h := newPipeHarness(t, "0.3.0")
	_ = h.recv()

	h.send(startMsg("outgoing", "call-1"))
	_ = h.recv() // offer
	_ = h.recv() // ok

	h.send(wire.Message{Op: "answer", ID: "other"})
	if err := h.waitErr(); err == nil {
		t.Fatal("expected protocol violation error")
	}
}
