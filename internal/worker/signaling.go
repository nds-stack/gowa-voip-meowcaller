package worker

import (
	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/signaling"
)

func audioPart(rate string) wire.Part {
	return wire.Part{
		Tag: "audio",
		Attrs: map[string]string{
			"enc":  "opus",
			"rate": rate,
		},
	}
}

func netPart(medium string) wire.Part {
	return wire.Part{
		Tag:   "net",
		Attrs: map[string]string{"medium": medium},
	}
}

func encoptPart() wire.Part {
	return wire.Part{
		Tag:   "encopt",
		Attrs: map[string]string{"keygen": "2"},
	}
}

func capabilityPart(data []byte) wire.Part {
	return wire.Part{
		Tag:   "capability",
		Attrs: map[string]string{"ver": "1"},
		Data:  data,
	}
}

// buildOfferPart returns the inner <offer> action for GOWA to wrap.
// GOWA inserts <privacy>, <enc>, and <device-identity> itself, yielding:
// privacy -> audio(8000) -> audio(16000) -> net -> capability -> enc -> encopt -> device-identity.
func buildOfferPart() *wire.Part {
	return &wire.Part{
		Tag: "offer",
		Children: []wire.Part{
			audioPart("8000"),
			audioPart("16000"),
			netPart("3"),
			capabilityPart(signaling.CapabilityOffer),
			encoptPart(),
		},
	}
}

// buildPreacceptPart matches meowcaller engine.go sendPreaccept + signaling.BuildPreaccept:
// audio(16000) -> encopt(keygen=2) -> capability(ver=1, CapabilityPreaccept).
func buildPreacceptPart() *wire.Part {
	return &wire.Part{
		Tag: "preaccept",
		Children: []wire.Part{
			audioPart("16000"),
			encoptPart(),
			capabilityPart(signaling.CapabilityPreaccept),
		},
	}
}

// buildAcceptPart matches meowcaller engine.go sendAccept + signaling.BuildAccept:
// audio(16000) -> net(medium=2) -> encopt(keygen=2) -> metadata(peer_abtest_bucket_id_list=125208,94276).
// Single rate + metadata is required; capability + both rates fails on WhatsApp peers.
func buildAcceptPart() *wire.Part {
	return &wire.Part{
		Tag: "accept",
		Children: []wire.Part{
			audioPart("16000"),
			netPart("2"),
			encoptPart(),
			{
				Tag: "metadata",
				Attrs: map[string]string{
					"peer_abtest_bucket_id_list": "125208,94276",
				},
			},
		},
	}
}

// buildTransportPart matches meowcaller signaling.BuildTransport:
// net(medium=2, protocol=0).
func buildTransportPart() *wire.Part {
	return &wire.Part{
		Tag:   "transport",
		Attrs: map[string]string{"p2p-cand-round": "1"},
		Children: []wire.Part{{
			Tag: "net",
			Attrs: map[string]string{
				"medium":   "2",
				"protocol": "0",
			},
		}},
	}
}

func buildRejectPart() *wire.Part {
	return &wire.Part{Tag: "reject"}
}

func buildTerminatePart() *wire.Part {
	return &wire.Part{Tag: "terminate"}
}
