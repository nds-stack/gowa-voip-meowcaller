package worker

import (
	"context"
	"encoding/binary"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/mlow"
	"github.com/purpshell/meowcaller/relay"
	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/srtp"
	"github.com/rs/zerolog"
)

const (
	audioSampleRate   = 16000
	audioFrameSamples = 960 // 60 ms @ 16 kHz
	audioFramePeriod  = 60 * time.Millisecond
	pullReplyTimeout  = 40 * time.Millisecond
	lateAudioWindow   = 256
	// MLow 1-byte inactive frame: SID=0, VAD=0, Active=0, 16 kHz, 60 ms.
	// Decodes directly to 960 zeros in mlow.MlowDecoder without LPC/pitch/CELP work.
	mlowInactiveTOC byte = 0x10
)

var (
	mlowInactiveFrame = []byte{mlowInactiveTOC}
	silencePCMBytes   = make([]byte, wire.FrameBytes)
)

// isSilencePCM16LE checks whether all 1920 bytes (960 mono PCM16LE samples) are zero.
func isSilencePCM16LE(pcm []byte) bool {
	if len(pcm) == 0 {
		return true
	}
	i := 0
	for ; i+8 <= len(pcm); i += 8 {
		if binary.LittleEndian.Uint64(pcm[i:i+8]) != 0 {
			return false
		}
	}
	for ; i < len(pcm); i++ {
		if pcm[i] != 0 {
			return false
		}
	}
	return true
}

func pcm16ToFloat32(pcm []byte, dst []float32) {
	n := min(len(pcm)/2, len(dst))
	for i := range n {
		s := int16(binary.LittleEndian.Uint16(pcm[2*i : 2*i+2]))
		dst[i] = float32(s) / 32768.0
	}
	for i := n; i < len(dst); i++ {
		dst[i] = 0
	}
}

func float32ToPCM16LE(src []float32, dst []byte) {
	n := min(len(src), len(dst)/2)
	for i := range n {
		x := float64(src[i])
		if math.IsNaN(x) {
			x = 0
		}
		if x > 1 {
			x = 1
		} else if x < -1 {
			x = -1
		}
		v := int16(math.Round(x * 32767.0))
		binary.LittleEndian.PutUint16(dst[2*i:2*i+2], uint16(v))
	}
	for i := 2 * n; i < len(dst); i++ {
		dst[i] = 0
	}
}

// lateAudioFilter drops late or duplicate audio packets within lateAudioWindow.
type lateAudioFilter struct {
	highest map[uint32]uint16
}

func newLateAudioFilter() *lateAudioFilter {
	return &lateAudioFilter{highest: make(map[uint32]uint16, 2)}
}

func seqBehind(seq, highest uint16) bool {
	d := int16(seq - highest)
	return d <= 0 && d > -lateAudioWindow
}

func (f *lateAudioFilter) late(ssrc uint32, seq uint16) bool {
	highest, ok := f.highest[ssrc]
	return ok && seqBehind(seq, highest)
}

func (f *lateAudioFilter) accept(ssrc uint32, seq uint16) {
	if highest, ok := f.highest[ssrc]; !ok || !seqBehind(seq, highest) {
		f.highest[ssrc] = seq
	}
}

type mediaCallbacks struct {
	emitPull    func() error
	emitSpeaker func(pcm []byte) error
}

type mediaCounters struct {
	packetsSent     atomic.Uint64
	packetsReceived atomic.Uint64
	authFailures    atomic.Uint64
	unknownPayloads atomic.Uint64
	lateAudio       atomic.Uint64
	decodeFailures  atomic.Uint64
}

// mediaSession owns the 1:1 E2E-SRTP/RTP and MLow audio path for a single call.
type mediaSession struct {
	log   zerolog.Logger
	codec string
	cb    mediaCallbacks
	cnt   *mediaCounters

	sendMu   sync.Mutex
	sendKeys srtp.E2eSrtpKeys
	stream   *rtp.RtpStream
	sendRoc  srtp.RocTracker
	enc      *mlow.MlowEncoder
	txFloat  []float32

	recvMu     sync.Mutex
	recvKeys   srtp.E2eSrtpKeys
	recvRoc    srtp.RecvRocTracker
	late       *lateAudioFilter
	dec        *mlow.MlowDecoder
	rxPCM      []byte
	miTagLen   int

	// Backpressure: allow at most 1 pull frame in flight so GOWA's 16-slot pipe never fills.
	pullInFlight atomic.Bool
	pullCh       chan []byte

	cancel    context.CancelFunc
	closeOnce sync.Once
	done      chan struct{}
}

func newMediaSession(callID string, callKey []byte, selfLID, peerLID, codec string, log zerolog.Logger, cnt *mediaCounters, cb mediaCallbacks) (*mediaSession, error) {
	if codec == "" {
		codec = "mlow"
	}
	if cnt == nil {
		cnt = &mediaCounters{}
	}
	selfPID := rtp.FormatE2ESrtpParticipantID(selfLID)
	peerPID := rtp.FormatE2ESrtpParticipantID(peerLID)
	selfSSRC, err := rtp.DeriveWasmParticipantSsrc(callID, selfPID, 0, log)
	if err != nil {
		return nil, err
	}
	sendKeys, err := srtp.DeriveE2eKeys(callKey, selfPID)
	if err != nil {
		return nil, err
	}
	recvKeys, err := srtp.DeriveE2eKeys(callKey, peerPID)
	if err != nil {
		return nil, err
	}
	return &mediaSession{
		log:      log,
		codec:    codec,
		cb:       cb,
		cnt:      cnt,
		sendKeys: sendKeys,
		recvKeys: recvKeys,
		stream:   rtp.NewRtpStream(selfSSRC, audioFrameSamples, false),
		enc:      mlow.NewMlowEncoder(mlow.WithLogger(log)),
		dec:      mlow.NewMlowDecoder(mlow.WithLogger(log)),
		late:     newLateAudioFilter(),
		txFloat:  make([]float32, audioFrameSamples),
		rxPCM:    make([]byte, wire.FrameBytes),
		miTagLen: srtp.WarpMITagLen,
		pullCh:   make(chan []byte, 1),
		done:     make(chan struct{}),
	}, nil
}

// Start begins the 60 ms outbound frame-paced loop.
func (m *mediaSession) Start(parentCtx context.Context, sendPkt func([]byte) (int, error)) {
	ctx, cancel := context.WithCancel(parentCtx)
	m.cancel = cancel
	go func() {
		defer close(m.done)
		ticker := time.NewTicker(audioFramePeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			pcm := m.requestPCM(ctx)
			pkt, err := m.encodeAndProtect(pcm)
			if err != nil {
				continue
			}
			if sendPkt != nil {
				if _, err := sendPkt(pkt); err != nil {
					if ctx.Err() != nil {
						return
					}
					continue
				}
			}
			m.cnt.packetsSent.Add(1)
		}
	}()
}

// DeliverPCM fulfills the single in-flight pull request.
func (m *mediaSession) DeliverPCM(pcm []byte) {
	cp := make([]byte, len(pcm))
	copy(cp, pcm)
	m.pullInFlight.Store(false)
	select {
	case m.pullCh <- cp:
	default:
		// Replace stale buffered frame with the newest one.
		select {
		case <-m.pullCh:
		default:
		}
		select {
		case m.pullCh <- cp:
		default:
		}
	}
}

// requestPCM enforces at most 1 pull frame in flight at any time.
// If the previous pull has not yet returned a pcm frame, it emits silence
// without issuing another pull so GOWA's 16-slot IPC queue never overflows.
func (m *mediaSession) requestPCM(ctx context.Context) []byte {
	// Drain any already-delivered frame first.
	select {
	case pcm := <-m.pullCh:
		return pcm
	default:
	}
	if m.cb.emitPull == nil {
		return silencePCMBytes
	}
	if !m.pullInFlight.CompareAndSwap(false, true) {
		// Still waiting on the previous pull reply; avoid piling up pulls in the pipe.
		return silencePCMBytes
	}
	if err := m.cb.emitPull(); err != nil {
		m.pullInFlight.Store(false)
		return silencePCMBytes
	}
	timer := time.NewTimer(pullReplyTimeout)
	defer timer.Stop()
	select {
	case pcm := <-m.pullCh:
		return pcm
	case <-timer.C:
		// Keep pullInFlight true until DeliverPCM clears it, guaranteeing <= 1 in-flight pull.
		return silencePCMBytes
	case <-ctx.Done():
		m.pullInFlight.Store(false)
		return silencePCMBytes
	}
}

func (m *mediaSession) encodeAndProtect(pcm []byte) ([]byte, error) {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()

	var payload []byte
	if isSilencePCM16LE(pcm) {
		payload = mlowInactiveFrame
	} else {
		pcm16ToFloat32(pcm, m.txFloat)
		var err error
		payload, err = m.enc.Encode(m.txFloat)
		if err != nil {
			return nil, err
		}
	}

	header := m.stream.NextPacket(payload, false)
	roc := m.sendRoc.Advance(header.SequenceNumber)
	packet := rtp.EncodeRtpHeader(&header, m.log)
	encrypted, err := srtp.CryptPayload(&m.sendKeys, header.Ssrc, header.SequenceNumber, roc, payload)
	if err != nil {
		return nil, err
	}
	packet = append(packet, encrypted...)
	return srtp.AppendWarpMITag(m.sendKeys.AuthKey[:], packet, roc, m.miTagLen), nil
}

// HandlePacket authenticates, deduplicates, decrypts, and decodes one inbound RTP packet.
// Non-voice, DTX, SID, and empty payloads are treated safely and never stop the media loop.
func (m *mediaSession) HandlePacket(kind relay.RelayPacketKind, packet []byte) {
	if kind != relay.RelayPacketRtp {
		return
	}
	if len(packet) < 12+m.miTagLen {
		m.cnt.authFailures.Add(1)
		return
	}
	withoutTag := packet[:len(packet)-m.miTagLen]
	header, ok := rtp.ParseRtpHeader(withoutTag, m.log)
	if !ok {
		m.cnt.authFailures.Add(1)
		return
	}
	headerLen, ok := rtp.RtpHeaderByteLength(withoutTag, m.log)
	if !ok || len(withoutTag) < headerLen {
		m.cnt.authFailures.Add(1)
		return
	}

	m.recvMu.Lock()
	roc := m.recvRoc.EstimateRoc(header.SequenceNumber)
	tag := packet[len(withoutTag):]
	if !srtp.VerifyWarpMITag(m.recvKeys.AuthKey[:], withoutTag, roc, m.miTagLen, tag, m.log) {
		m.recvMu.Unlock()
		m.cnt.authFailures.Add(1)
		return
	}
	m.recvRoc.CommitRoc(roc, header.SequenceNumber)
	m.cnt.packetsReceived.Add(1)

	if !isAudioPayloadType(header.PayloadType) {
		m.recvMu.Unlock()
		m.cnt.unknownPayloads.Add(1)
		return
	}
	if m.late.late(header.Ssrc, header.SequenceNumber) {
		m.recvMu.Unlock()
		m.cnt.lateAudio.Add(1)
		return
	}
	m.late.accept(header.Ssrc, header.SequenceNumber)

	var plain []byte
	if len(withoutTag) > headerLen {
		var err error
		plain, err = srtp.CryptPayload(&m.recvKeys, header.Ssrc, header.SequenceNumber, roc, withoutTag[headerLen:])
		if err != nil {
			m.recvMu.Unlock()
			m.cnt.decodeFailures.Add(1)
			return
		}
	}

	// Empty, DTX, SID, and inactive frames emit silence safely without incrementing DecodeFailures.
	var outPCM []byte
	if len(plain) == 0 {
		outPCM = silencePCMBytes
	} else {
		toc := mlow.ParseSmplTOC(plain[0], m.log)
		if toc.StdOpus || toc.SID || !toc.Active {
			outPCM = silencePCMBytes
		} else {
			samples := m.dec.Decode(plain)
			if len(samples) == 0 {
				m.recvMu.Unlock()
				m.cnt.decodeFailures.Add(1)
				return
			}
			float32ToPCM16LE(samples, m.rxPCM)
			outPCM = m.rxPCM
		}
	}
	m.recvMu.Unlock()

	if m.cb.emitSpeaker != nil {
		_ = m.cb.emitSpeaker(outPCM)
	}
}

func isAudioPayloadType(pt uint8) bool {
	return pt == rtp.RtpPayloadTypeOpus || pt == 121
}

func (m *mediaSession) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if m.cancel != nil {
			m.cancel()
			<-m.done
		}
	})
}
