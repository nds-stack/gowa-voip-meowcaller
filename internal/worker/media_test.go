package worker

import (
	"bytes"
	"encoding/binary"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/pion/datachannel"
	"github.com/pion/dtls/v3"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/logging"
	"github.com/pion/sctp"
	"github.com/purpshell/meowcaller/mlow"
	"github.com/purpshell/meowcaller/relay"
	"github.com/purpshell/meowcaller/rtp"
	"github.com/purpshell/meowcaller/srtp"
	"github.com/rs/zerolog"
)

func tonePCM16LE(freqHz float64, amp float64, frame int) []byte {
	out := make([]byte, wire.FrameBytes)
	for i := range audioFrameSamples {
		t := float64(frame*audioFrameSamples+i) / float64(audioSampleRate)
		s := int16(math.Round(amp * 32767.0 * math.Sin(2*math.Pi*freqHz*t)))
		binary.LittleEndian.PutUint16(out[2*i:2*i+2], uint16(s))
	}
	return out
}

func TestSilenceDTXRoundTrip(t *testing.T) {
	if !isSilencePCM16LE(silencePCMBytes) {
		t.Fatal("expected zero PCM to be detected as silence")
	}
	if isSilencePCM16LE(tonePCM16LE(440, 0.3, 0)) {
		t.Fatal("expected tone PCM not to be detected as silence")
	}
	toc := mlow.ParseSmplTOC(mlowInactiveTOC)
	if toc.SID || toc.Active || toc.SampleRate != 16000 || toc.FrameMs != 60 {
		t.Fatalf("unexpected TOC for 0x10: %+v", toc)
	}
	dec := mlow.NewMlowDecoder()
	out := dec.Decode(mlowInactiveFrame)
	if len(out) != audioFrameSamples {
		t.Fatalf("decoded len = %d, want %d", len(out), audioFrameSamples)
	}
	for i, v := range out {
		if v != 0 {
			t.Fatalf("expected silence at sample %d, got %v", i, v)
		}
	}
}

func TestMediaLoopbackActiveAndSilence(t *testing.T) {
	callKey := bytes.Repeat([]byte{0x42}, 32)
	var bobSpeakers atomic.Int64
	var bobCnt mediaCounters
	var aliceCnt mediaCounters

	alice, err := newMediaSession("CALL-LB", callKey, "1@lid", "2@lid", "mlow", zerolog.Nop(), &aliceCnt, mediaCallbacks{})
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	bob, err := newMediaSession("CALL-LB", callKey, "2@lid", "1@lid", "mlow", zerolog.Nop(), &bobCnt, mediaCallbacks{
		emitSpeaker: func(pcm []byte) error {
			if len(pcm) != wire.FrameBytes {
				t.Errorf("unexpected speaker frame bytes: %d", len(pcm))
			}
			bobSpeakers.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("bob: %v", err)
	}

	// Active tone frame.
	pkt1, err := alice.encodeAndProtect(tonePCM16LE(440, 0.4, 0))
	if err != nil {
		t.Fatalf("encode active: %v", err)
	}
	bob.HandlePacket(relay.RelayPacketRtp, pkt1)

	// Silence DTX frame.
	pkt2, err := alice.encodeAndProtect(silencePCMBytes)
	if err != nil {
		t.Fatalf("encode silence: %v", err)
	}
	bob.HandlePacket(relay.RelayPacketRtp, pkt2)

	// Duplicate packet must be dropped as late audio.
	bob.HandlePacket(relay.RelayPacketRtp, pkt2)

	if bobSpeakers.Load() != 2 {
		t.Fatalf("expected 2 speaker frames, got %d", bobSpeakers.Load())
	}
	if bobCnt.packetsReceived.Load() != 3 || bobCnt.lateAudio.Load() != 1 || bobCnt.decodeFailures.Load() != 0 || bobCnt.authFailures.Load() != 0 {
		t.Fatalf("unexpected counters: recv=%d late=%d decodeFail=%d authFail=%d",
			bobCnt.packetsReceived.Load(), bobCnt.lateAudio.Load(), bobCnt.decodeFailures.Load(), bobCnt.authFailures.Load())
	}
}

func TestMediaPullBackpressureMaxOneInFlight(t *testing.T) {
	callKey := bytes.Repeat([]byte{0x11}, 32)
	var pulls atomic.Int64
	ms, err := newMediaSession("CALL-BP", callKey, "1@lid", "2@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{
		emitPull: func() error {
			pulls.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("newMediaSession: %v", err)
	}
	// Never reply with pcm across 5 consecutive frame pulls.
	for range 5 {
		pcm := ms.requestPCM(t.Context())
		if !isSilencePCM16LE(pcm) {
			t.Fatal("expected silence fallback on pull timeout")
		}
	}
	if got := pulls.Load(); got != 1 {
		t.Fatalf("expected at most 1 pull in flight, got %d", got)
	}

	// Once the delayed pcm arrives, a subsequent pull is permitted.
	ms.DeliverPCM(silencePCMBytes)
	_ = ms.requestPCM(t.Context()) // consumes delivered frame
	_ = ms.requestPCM(t.Context()) // issues second pull
	if got := pulls.Load(); got != 2 {
		t.Fatalf("expected 2 pulls after delivery, got %d", got)
	}
}

func TestMediaSafeNonVoiceAndBadAuth(t *testing.T) {
	callKey := bytes.Repeat([]byte{0x22}, 32)
	var cnt mediaCounters
	var speakers atomic.Int64
	ms, err := newMediaSession("CALL-NV", callKey, "2@lid", "1@lid", "mlow", zerolog.Nop(), &cnt, mediaCallbacks{
		emitSpeaker: func(pcm []byte) error {
			speakers.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("newMediaSession: %v", err)
	}
	sender, err := newMediaSession("CALL-NV", callKey, "1@lid", "2@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{})
	if err != nil {
		t.Fatalf("sender: %v", err)
	}

	// Bad auth / short packet.
	ms.HandlePacket(relay.RelayPacketRtp, []byte{0x80, 120, 0, 1})
	valid, err := sender.encodeAndProtect(silencePCMBytes)
	if err != nil {
		t.Fatalf("protect: %v", err)
	}
	corrupt := append([]byte(nil), valid...)
	corrupt[len(corrupt)-1] ^= 0xff
	ms.HandlePacket(relay.RelayPacketRtp, corrupt)

	// Unknown payload type (authenticated) must be counted without stopping media.
	hdr := rtp.RtpHeader{PayloadType: 96, SequenceNumber: 5, Timestamp: 960, Ssrc: 1234}
	rawUnknown := rtp.EncodeRtpHeader(&hdr)
	rawUnknown = append(rawUnknown, 1, 2, 3, 4)
	unknown := srtp.AppendWarpMITag(sender.sendKeys.AuthKey[:], rawUnknown, 0, sender.miTagLen)
	ms.HandlePacket(relay.RelayPacketRtp, unknown)

	// Valid DTX silence frame still passes through cleanly.
	ms.HandlePacket(relay.RelayPacketRtp, valid)
	if speakers.Load() != 1 {
		t.Fatalf("expected 1 silent speaker frame from DTX, got %d", speakers.Load())
	}
	if cnt.authFailures.Load() != 2 || cnt.unknownPayloads.Load() != 1 || cnt.decodeFailures.Load() != 0 {
		t.Fatalf("unexpected counters: authFail=%d unknown=%d decodeFail=%d",
			cnt.authFailures.Load(), cnt.unknownPayloads.Load(), cnt.decodeFailures.Load())
	}
}

func BenchmarkMediaLoopbackMLowActive(b *testing.B) {
	callKey := bytes.Repeat([]byte{0x55}, 32)
	alice, err := newMediaSession("BENCH-A", callKey, "1@lid", "2@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{})
	if err != nil {
		b.Fatal(err)
	}
	bob, err := newMediaSession("BENCH-A", callKey, "2@lid", "1@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{})
	if err != nil {
		b.Fatal(err)
	}
	frames := make([][]byte, 16)
	for i := range frames {
		frames[i] = tonePCM16LE(330, 0.35, i)
	}
	b.ResetTimer()
	for i := range b.N {
		pkt, err := alice.encodeAndProtect(frames[i%len(frames)])
		if err != nil {
			b.Fatal(err)
		}
		bob.HandlePacket(relay.RelayPacketRtp, pkt)
	}
}

func BenchmarkMediaLoopbackMLowSilenceDTX(b *testing.B) {
	callKey := bytes.Repeat([]byte{0x55}, 32)
	alice, err := newMediaSession("BENCH-S", callKey, "1@lid", "2@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{})
	if err != nil {
		b.Fatal(err)
	}
	bob, err := newMediaSession("BENCH-S", callKey, "2@lid", "1@lid", "mlow", zerolog.Nop(), nil, mediaCallbacks{})
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		pkt, err := alice.encodeAndProtect(silencePCMBytes)
		if err != nil {
			b.Fatal(err)
		}
		bob.HandlePacket(relay.RelayPacketRtp, pkt)
	}
}

func BenchmarkMediaMLowSilenceFullEncode(b *testing.B) {
	enc := mlow.NewMlowEncoder()
	zeros := make([]float32, audioFrameSamples)
	b.ResetTimer()
	for range b.N {
		if _, err := enc.Encode(zeros); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRelayDTLS_SCTP_Loopback(b *testing.B) {
	srvUDP, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		b.Fatal(err)
	}
	defer srvUDP.Close()
	srvAddr := srvUDP.LocalAddr().(*net.UDPAddr)

	srvCert, err := selfsign.GenerateSelfSignedWithDNS("relay-loopback")
	if err != nil {
		b.Fatal(err)
	}
	cliCert, err := selfsign.GenerateSelfSignedWithDNS("wa-voip")
	if err != nil {
		b.Fatal(err)
	}

	var srvDC *datachannel.DataChannel
	var cliDC *datachannel.DataChannel
	var wg sync.WaitGroup
	var srvErr error

	wg.Add(1)
	go func() {
		defer wg.Done()
		ln, err := dtls.ListenWithOptions("udp", srvAddr, dtls.WithCertificates(srvCert))
		if err != nil {
			srvErr = err
			return
		}
		defer ln.Close()
		conn, err := ln.Accept()
		if err != nil {
			srvErr = err
			return
		}
		assoc, err := sctp.Server(sctp.Config{NetConn: conn, LoggerFactory: logging.NewDefaultLoggerFactory()})
		if err != nil {
			srvErr = err
			_ = conn.Close()
			return
		}
		stream, err := assoc.OpenStream(0, sctp.PayloadTypeWebRTCBinary)
		if err != nil {
			srvErr = err
			_ = assoc.Close()
			return
		}
		stream.SetReliabilityParams(true, sctp.ReliabilityTypeRexmit, 0)
		srvDC, err = datachannel.Client(stream, &datachannel.Config{
			ChannelType:          datachannel.ChannelTypePartialReliableRexmitUnordered,
			ReliabilityParameter: 0,
			Negotiated:           true,
			Label:                relay.DataChannelLabel,
			LoggerFactory:        logging.NewDefaultLoggerFactory(),
		})
		if err != nil {
			srvErr = err
			_ = assoc.Close()
		}
	}()
	_ = srvUDP.Close() // free ephemeral port for dtls.ListenWithOptions

	time.Sleep(15 * time.Millisecond)
	cliUDP, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		b.Fatal(err)
	}
	defer cliUDP.Close()
	dtlsConn, err := dtls.ClientWithOptions(cliUDP, srvAddr,
		dtls.WithCertificates(cliCert),
		dtls.WithInsecureSkipVerify(true),
	)
	if err != nil {
		b.Fatal(err)
	}
	defer dtlsConn.Close()
	cliAssoc, err := sctp.ClientWithOptions(sctp.WithNetConn(dtlsConn), sctp.WithName("wa-voip"))
	if err != nil {
		b.Fatal(err)
	}
	defer cliAssoc.Close()
	cliStream, err := cliAssoc.OpenStream(0, sctp.PayloadTypeWebRTCBinary)
	if err != nil {
		b.Fatal(err)
	}
	cliStream.SetReliabilityParams(true, sctp.ReliabilityTypeRexmit, 0)
	cliDC, err = datachannel.Client(cliStream, &datachannel.Config{
		ChannelType:          datachannel.ChannelTypePartialReliableRexmitUnordered,
		ReliabilityParameter: 0,
		Negotiated:           true,
		Label:                relay.DataChannelLabel,
		LoggerFactory:        logging.NewDefaultLoggerFactory(),
	})
	if err != nil {
		b.Fatal(err)
	}
	defer cliDC.Close()

	wg.Wait()
	if srvErr != nil {
		b.Fatal(srvErr)
	}
	defer srvDC.Close()

	payload := make([]byte, 80) // typical protected MLow RTP packet size
	rxBuf := make([]byte, 2048)
	b.ResetTimer()
	for range b.N {
		if _, err := cliDC.Write(payload); err != nil {
			b.Fatal(err)
		}
		if _, err := srvDC.Read(rxBuf); err != nil {
			b.Fatal(err)
		}
	}
}
