package worker

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/signaling"
	"github.com/purpshell/meowcaller/stun"
	"github.com/rs/zerolog"
)

type mockRelayChannel struct {
	mu     sync.Mutex
	sent   [][]byte
	sendCh chan []byte
	recvCh chan []byte
	closed atomic.Bool
}

func newMockRelayChannel() *mockRelayChannel {
	return &mockRelayChannel{
		sendCh: make(chan []byte, 32),
		recvCh: make(chan []byte, 32),
	}
}

func (m *mockRelayChannel) Send(data []byte) (int, error) {
	if m.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	cp := append([]byte(nil), data...)
	m.mu.Lock()
	m.sent = append(m.sent, cp)
	m.mu.Unlock()
	select {
	case m.sendCh <- cp:
	default:
	}
	return len(data), nil
}

func (m *mockRelayChannel) Recv(buf []byte) (int, error) {
	pkt, ok := <-m.recvCh
	if !ok {
		return 0, io.EOF
	}
	return copy(buf, pkt), nil
}

func (m *mockRelayChannel) Close() error {
	if m.closed.CompareAndSwap(false, true) {
		close(m.recvCh)
	}
	return nil
}

func makeTE2(ip string, port uint16) []byte {
	b := make([]byte, 6)
	copy(b[0:4], net.ParseIP(ip).To4())
	binary.BigEndian.PutUint16(b[4:6], port)
	return b
}

func sampleRelayPart(port uint16) *wire.Part {
	return &wire.Part{
		Tag: "relay",
		Children: []wire.Part{
			{Tag: "key", Data: []byte("0123456789abcdef0123456789abcdef")},
			{Tag: "token", Attrs: map[string]string{"id": "0"}, Data: []byte("tok0")},
			{Tag: "token", Attrs: map[string]string{"id": "1"}, Data: []byte("tok1")},
			{
				Tag: "te2",
				Attrs: map[string]string{
					"relay_id":      "10",
					"relay_name":    "sin1",
					"token_id":      "0",
					"auth_token_id": "1",
					"c2r_rtt":       "25",
				},
				Data: makeTE2("192.0.2.10", port),
			},
			{
				Tag: "te2",
				Attrs: map[string]string{
					"relay_id":   "20",
					"relay_name": "cgk1",
					"xtoken_id":  "1",
					"is_fna":     "1",
				},
				Data: makeTE2("192.0.2.20", port),
			},
			{Tag: "te2", Data: make([]byte, 18)}, // IPv6 skipped
		},
	}
}

func TestParseRelayDataAndSelectEndpoint(t *testing.T) {
	rd := parseRelayData(sampleRelayPart(3478))
	if string(rd.relayKeyASCII) != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("unexpected key: %q", rd.relayKeyASCII)
	}
	if len(rd.endpoints) != 2 {
		t.Fatalf("expected 2 IPv4 endpoints, got %d", len(rd.endpoints))
	}

	outEP := selectMediaEndpoint(rd, false)
	if outEP == nil || outEP.relayName != "sin1" || outEP.tokenID != 0 || outEP.crossRegion {
		t.Fatalf("unexpected outbound endpoint: %+v", outEP)
	}
	inEP := selectMediaEndpoint(rd, true)
	if inEP == nil || inEP.relayName != "cgk1" || inEP.tokenID != 1 || !inEP.crossRegion {
		t.Fatalf("unexpected inbound endpoint: %+v", inEP)
	}
}

func TestCandidateRelayPorts(t *testing.T) {
	cases := []struct {
		in   uint16
		want []int
	}{
		{3478, []int{3478, 3480}},
		{3480, []int{3480, 3478}},
		{0, []int{3478, 3480}},
		{5000, []int{5000, 3478, 3480}},
	}
	for _, tc := range cases {
		got := candidateRelayPorts(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("candidateRelayPorts(%d) = %v, want %v", tc.in, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("candidateRelayPorts(%d) = %v, want %v", tc.in, got, tc.want)
			}
		}
	}
}

func TestBuildOwnRelayLatencyPart(t *testing.T) {
	rd := parseRelayData(sampleRelayPart(3480))
	part, ok := buildOwnRelayLatencyPart(rd)
	if !ok || part == nil || part.Tag != "relaylatency" || len(part.Children) != 1 {
		t.Fatalf("unexpected relaylatency part: ok=%v part=%+v", ok, part)
	}
	te := part.Children[0]
	if te.Tag != "te" || te.Attrs["relay_name"] != "cgk1" {
		t.Fatalf("unexpected te: %+v", te)
	}
	if te.Attrs["xlatency"] != signaling.EncodeLatency(defaultOwnRelayLatencyMs) {
		t.Fatalf("expected xlatency=%s, got %q", signaling.EncodeLatency(defaultOwnRelayLatencyMs), te.Attrs["xlatency"])
	}
	if !bytes.Equal(te.Data, makeTE2("192.0.2.20", 3480)) {
		t.Fatalf("unexpected te address bytes: %x", te.Data)
	}
}

func TestDialRelayParallelWins3480AndClosesLoser(t *testing.T) {
	loser := newMockRelayChannel()
	winner := newMockRelayChannel()

	ch, winPort, err := dialRelayParallel(
		t.Context(),
		net.ParseIP("192.0.2.10").To4(),
		[]int{3478, 3480},
		zerolog.Nop(),
		func(ctx context.Context, addr *net.UDPAddr, _ zerolog.Logger) (relayChannel, error) {
			if addr.Port == 3478 {
				time.Sleep(40 * time.Millisecond)
				return loser, nil
			}
			return winner, nil
		},
	)
	if err != nil {
		t.Fatalf("dialRelayParallel failed: %v", err)
	}
	if winPort != 3480 || ch != winner {
		t.Fatalf("expected port 3480 winner, got port=%d", winPort)
	}
	deadline := time.Now().Add(time.Second)
	for !loser.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !loser.closed.Load() {
		t.Fatal("losing relay channel was not closed")
	}
}

func TestRelaySessionAllocatePingBindingAndFastClose(t *testing.T) {
	mc := newMockRelayChannel()
	rd := parseRelayData(sampleRelayPart(3478))
	ep := selectMediaEndpoint(rd, false)

	sess, err := startRelaySession(
		t.Context(),
		rd, ep, "CALL1", "12345@lid",
		zerolog.Nop(),
		func(_ context.Context, addr *net.UDPAddr, _ zerolog.Logger) (relayChannel, error) {
			if addr.Port == 3480 {
				return mc, nil
			}
			return nil, errors.New("3478 blocked")
		},
		relayCallbacks{},
	)
	if err != nil {
		t.Fatalf("startRelaySession: %v", err)
	}
	if sess.port != 3480 {
		t.Fatalf("expected winning port 3480, got %d", sess.port)
	}

	pkt1 := <-mc.sendCh
	pkt2 := <-mc.sendCh
	if mt, ok := stun.StunMessageType(pkt1); !ok || mt != stun.MsgAllocateRequest {
		t.Fatalf("expected allocate first, got ok=%v type=0x%04x", ok, mt)
	}
	if mt, ok := stun.StunMessageType(pkt2); !ok || mt != stun.MsgWhatsappPing {
		t.Fatalf("expected consent ping second, got ok=%v type=0x%04x", ok, mt)
	}

	var tx [12]byte
	copy(tx[:], []byte("123456789012"))
	req := stun.EncodeStunRequest(stun.MsgBindingRequest, tx, nil, rd.relayKeyASCII, true)
	mc.recvCh <- req

	select {
	case resp := <-mc.sendCh:
		if mt, ok := stun.StunMessageType(resp); !ok || mt != stun.MsgBindingSuccess {
			t.Fatalf("expected binding-success, got ok=%v type=0x%04x", ok, mt)
		}
		gotTx, ok := stun.StunTransactionID(resp)
		if !ok || !bytes.Equal(gotTx, tx[:]) {
			t.Fatalf("binding-success tx mismatch: %x", gotTx)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for binding-success")
	}

	start := time.Now()
	sess.Close()
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("Close took too long: %v", elapsed)
	}
}

func TestWorkerRelayPortStatsConcurrentPingAndFastEOF(t *testing.T) {
	mc := newMockRelayChannel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	w := New("0.3.0", inR, outW)
	w.dialFn = func(_ context.Context, addr *net.UDPAddr, _ zerolog.Logger) (relayChannel, error) {
		if addr.Port == 3480 {
			return mc, nil
		}
		return nil, errors.New("port 3478 unreachable")
	}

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

	recv := func() wire.Message {
		m, err := wire.Read(outR)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return m
	}
	send := func(m wire.Message) {
		if err := wire.Write(inW, m); err != nil {
			t.Fatalf("write %s: %v", m.Op, err)
		}
	}

	_ = recv() // hello
	in := startMsg("incoming", "call-rl")
	in.Part = &wire.Part{Tag: "offer", Children: []wire.Part{*sampleRelayPart(3478)}}
	send(in)
	_ = recv() // preaccept
	_ = recv() // ok

	send(wire.Message{Op: "event", ID: "call-rl", Part: &wire.Part{Tag: "relaylatency"}})
	rl := recv()
	if rl.Op != "signal" || rl.Part == nil || rl.Part.Tag != "relaylatency" {
		t.Fatalf("expected relaylatency signal, got %+v", rl)
	}

	send(wire.Message{Op: "answer", ID: "call-rl"})
	_ = recv() // accept
	_ = recv() // ok

	// Wait until pong reports winning RelayPort 3480 while concurrent pings exercise writeMu.
	deadline := time.Now().Add(2 * time.Second)
	gotPort := 0
	for time.Now().Before(deadline) {
		send(wire.Message{Op: "ping"})
		pong := recv()
		if pong.Op == "pong" && pong.Stats != nil && pong.Stats.RelayPort != 0 {
			gotPort = pong.Stats.RelayPort
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotPort != 3480 {
		t.Fatalf("expected Stats.RelayPort=3480, got %d", gotPort)
	}

	start := time.Now()
	_ = inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected clean EOF exit, got %v", err)
		}
	case <-time.After(900 * time.Millisecond):
		t.Fatal("worker did not clean up within <1s on stdin EOF")
	}
	if elapsed := time.Since(start); elapsed > 900*time.Millisecond {
		t.Fatalf("EOF cleanup too slow: %v", elapsed)
	}
	if !mc.closed.Load() {
		t.Fatal("relay channel was not closed on EOF")
	}
}
