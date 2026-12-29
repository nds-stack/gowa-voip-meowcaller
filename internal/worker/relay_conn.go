package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/relay"
	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/stun"
	"github.com/rs/zerolog"
)

const (
	relayDialTimeout      = 12 * time.Second
	relayKeepalivePeriod  = 1 * time.Second
	relayRecvBufferBytes  = 2048
	relayCloseWaitTimeout = 800 * time.Millisecond
)

var (
	errRelayRefused = errors.New("relay refused allocation")
	errRelayTimeout = errors.New("relay dial timed out")
)

// relayChannel abstracts *relay.RelayMediaChannel for unit testing.
type relayChannel interface {
	Send(data []byte) (int, error)
	Recv(buf []byte) (int, error)
	Close() error
}

type dialRelayFunc func(ctx context.Context, addr *net.UDPAddr, log zerolog.Logger) (relayChannel, error)

func defaultDialRelay(_ context.Context, addr *net.UDPAddr, log zerolog.Logger) (relayChannel, error) {
	return relay.ConnectRelayMedia(addr, relay.WithLogger(log))
}

// dialRelayParallel dials all candidate ports concurrently and returns the first
// successful connection along with its winning port. Losing connections are closed
// so sockets and DTLS goroutines never leak.
func dialRelayParallel(ctx context.Context, ip net.IP, ports []int, log zerolog.Logger, dialFn dialRelayFunc) (relayChannel, int, error) {
	if ip == nil {
		return nil, 0, fmt.Errorf("%w: invalid relay ip", errRelayTimeout)
	}
	if len(ports) == 0 {
		return nil, 0, fmt.Errorf("%w: no candidate ports", errRelayTimeout)
	}
	if dialFn == nil {
		dialFn = defaultDialRelay
	}

	dialCtx, cancel := context.WithTimeout(ctx, relayDialTimeout)
	defer cancel()

	type dialResult struct {
		ch   relayChannel
		port int
		err  error
	}
	results := make(chan dialResult, len(ports))
	for _, port := range ports {
		addr := &net.UDPAddr{IP: ip, Port: port}
		go func(p int, a *net.UDPAddr) {
			ch, err := dialFn(dialCtx, a, log)
			results <- dialResult{ch: ch, port: p, err: err}
		}(port, addr)
	}

	drainRemaining := func(left int) {
		if left <= 0 {
			return
		}
		go func() {
			for range left {
				if r := <-results; r.ch != nil {
					_ = r.ch.Close()
				}
			}
		}()
	}

	remaining := len(ports)
	var lastErr error
	for remaining > 0 {
		select {
		case r := <-results:
			remaining--
			if r.err == nil && r.ch != nil {
				cancel()
				drainRemaining(remaining)
				return r.ch, r.port, nil
			}
			lastErr = r.err
		case <-dialCtx.Done():
			drainRemaining(remaining)
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			if lastErr != nil {
				return nil, 0, fmt.Errorf("%w: %v", errRelayTimeout, lastErr)
			}
			return nil, 0, errRelayTimeout
		}
	}
	if lastErr != nil {
		return nil, 0, fmt.Errorf("%w: %v", errRelayTimeout, lastErr)
	}
	return nil, 0, errRelayTimeout
}

type relaySession struct {
	ch        relayChannel
	port      int
	cancel    context.CancelFunc
	closeOnce sync.Once
	done      chan struct{}
}

type relayCallbacks struct {
	onPacket func(kind relay.RelayPacketKind, pkt []byte)
	onLost   func(reason, code string)
}

func startRelaySession(
	parentCtx context.Context,
	rd *relayData,
	ep *relayEndpoint,
	callID, selfLID string,
	log zerolog.Logger,
	dialFn dialRelayFunc,
	cb relayCallbacks,
) (*relaySession, error) {
	ip := net.ParseIP(ep.addresses[0].ipv4).To4()
	if ip == nil {
		return nil, fmt.Errorf("%w: non-ipv4 relay endpoint", errRelayTimeout)
	}
	selfPID := rtp.FormatE2ESrtpParticipantID(selfLID)
	streamSSRCs, err := rtp.DeriveWasmRelayStreamSsrcs(callID, selfPID, log)
	if err != nil {
		return nil, err
	}

	ports := candidateRelayPorts(ep.addresses[0].port)
	ch, winPort, err := dialRelayParallel(parentCtx, ip, ports, log, dialFn)
	if err != nil {
		return nil, err
	}

	endpointXor, ok := stun.EncodeXorRelayEndpoint(ep.addresses[0].ipv4, uint16(winPort), log)
	if !ok {
		_ = ch.Close()
		return nil, fmt.Errorf("%w: bad xor relay endpoint", errRelayTimeout)
	}

	var allocTx [12]byte
	_, _ = rand.Read(allocTx[:])
	allocate := stun.BuildWasmStunAllocateRequestWithStreamSsrcs(
		allocTx,
		rd.relayTokens[ep.tokenID],
		endpointXor,
		streamSSRCs,
		rd.relayKeyASCII,
		log,
	)

	var pingTx [12]byte
	_, _ = rand.Read(pingTx[:])
	initPing := stun.BuildWhatsappPing(pingTx, log)

	// Send allocate and consent ping (0x0801) immediately before any RTP.
	if _, err := ch.Send(allocate); err != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("relay allocate send: %w", err)
	}
	if _, err := ch.Send(initPing[:]); err != nil {
		_ = ch.Close()
		return nil, fmt.Errorf("relay consent ping send: %w", err)
	}

	ctx, cancel := context.WithCancel(parentCtx)
	s := &relaySession{
		ch:     ch,
		port:   winPort,
		cancel: cancel,
		done:   make(chan struct{}),
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Keepalive loop: re-send allocate and consent ping once per second.
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(relayKeepalivePeriod)
		defer ticker.Stop()
		var tx [12]byte
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			_, _ = rand.Read(tx[:])
			ping := stun.BuildWhatsappPing(tx, log)
			if _, err := ch.Send(allocate); err != nil {
				return
			}
			if _, err := ch.Send(ping[:]); err != nil {
				return
			}
		}
	}()

	// Receive loop: single reused buffer (zero per-packet heap allocation).
	relayKey := append([]byte(nil), rd.relayKeyASCII...)
	go func() {
		defer wg.Done()
		buf := make([]byte, relayRecvBufferBytes)
		for {
			n, err := ch.Recv(buf)
			if err != nil {
				if ctx.Err() == nil && cb.onLost != nil {
					cb.onLost(wire.ReasonMediaLost, "")
				}
				return
			}
			pkt := buf[:n]
			kind := relay.ClassifyRelayPacket(pkt, log)
			switch kind {
			case relay.RelayPacketStun:
				mt, isStun := stun.StunMessageType(pkt)
				if !isStun {
					continue
				}
				switch mt {
				case stun.MsgBindingRequest:
					if resp, ok := buildBindingSuccess(pkt, relayKey, log); ok {
						if _, sendErr := ch.Send(resp); sendErr != nil && ctx.Err() == nil && cb.onLost != nil {
							cb.onLost(wire.ReasonMediaLost, "")
							return
						}
					}
				case stun.MsgAllocateError:
					code := ""
					if c, ok := stun.ParseStunErrorCode(pkt, log); ok {
						code = fmt.Sprintf("%d", c)
					}
					if ctx.Err() == nil && cb.onLost != nil {
						cb.onLost(wire.ReasonRelayRefused, code)
					}
					return
				}
			case relay.RelayPacketRtp, relay.RelayPacketRtcp:
				if cb.onPacket != nil {
					cb.onPacket(kind, pkt)
				}
			}
		}
	}()

	go func() {
		wg.Wait()
		close(s.done)
	}()

	return s, nil
}

func buildBindingSuccess(request, integrityKey []byte, log zerolog.Logger) ([]byte, bool) {
	if len(integrityKey) == 0 {
		return nil, false
	}
	txID, ok := stun.StunTransactionID(request)
	if !ok || len(txID) != 12 {
		return nil, false
	}
	var tx [12]byte
	copy(tx[:], txID)
	return stun.EncodeStunRequest(stun.MsgBindingSuccess, tx, nil, integrityKey, true, log), true
}

// Close cancels background loops, closes the relay channel immediately, and waits
// briefly (<= relayCloseWaitTimeout) so stdin EOF cleanup always stays under 1s.
func (s *relaySession) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.ch.Close()
		select {
		case <-s.done:
		case <-time.After(relayCloseWaitTimeout):
		}
	})
}
