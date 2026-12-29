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

func netPart() wire.Part {
	return wire.Part{
		Tag:   "net",
		Attrs: map[string]string{"medium": "3"},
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
			netPart(),
			capabilityPart(signaling.CapabilityOffer),
			{Tag: "encopt", Attrs: map[string]string{"keygen": "2"}},
		},
	}
}

func buildPreacceptPart() *wire.Part {
	return &wire.Part{
		Tag: "preaccept",
		Children: []wire.Part{
			audioPart("8000"),
			audioPart("16000"),
			capabilityPart(signaling.CapabilityPreaccept),
		},
	}
}

func buildAcceptPart() *wire.Part {
	return &wire.Part{
		Tag: "accept",
		Children: []wire.Part{
			audioPart("8000"),
			audioPart("16000"),
			netPart(),
			capabilityPart(signaling.CapabilityOffer),
		},
	}
}

func buildTransportPart() *wire.Part {
	return &wire.Part{
		Tag:      "transport",
		Attrs:    map[string]string{"p2p-cand-round": "1"},
		Children: []wire.Part{netPart()},
	}
}

func buildRejectPart() *wire.Part {
	return &wire.Part{Tag: "reject"}
}

func buildTerminatePart() *wire.Part {
	return &wire.Part{Tag: "terminate"}
}
