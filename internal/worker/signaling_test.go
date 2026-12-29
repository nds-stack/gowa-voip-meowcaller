package worker

import (
	"bytes"
	"testing"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/signaling"
)

func childTags(p *wire.Part) []string {
	tags := make([]string, len(p.Children))
	for i, c := range p.Children {
		tags[i] = c.Tag
	}
	return tags
}

func assertTags(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s child tags = %v, want %v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s child tags = %v, want %v", name, got, want)
		}
	}
}

func TestSignalingStanzaOrderAndAttrs(t *testing.T) {
	t.Run("offer", func(t *testing.T) {
		p := buildOfferPart()
		assertTags(t, "offer", childTags(p), []string{"audio", "audio", "net", "capability", "encopt"})
		if got := p.Children[2].Attrs["medium"]; got != "3" {
			t.Fatalf("offer net medium = %q, want 3", got)
		}
		if !bytes.Equal(p.Children[3].Data, signaling.CapabilityOffer) {
			t.Fatalf("offer capability mismatch")
		}
		if got := p.Children[4].Attrs["keygen"]; got != "2" {
			t.Fatalf("offer encopt keygen = %q, want 2", got)
		}
	})

	t.Run("preaccept", func(t *testing.T) {
		p := buildPreacceptPart()
		assertTags(t, "preaccept", childTags(p), []string{"audio", "audio", "encopt", "capability"})
		if got := p.Children[2].Attrs["keygen"]; got != "2" {
			t.Fatalf("preaccept encopt keygen = %q, want 2", got)
		}
		if got := p.Children[3].Attrs["ver"]; got != "1" {
			t.Fatalf("preaccept capability ver = %q, want 1", got)
		}
		if !bytes.Equal(p.Children[3].Data, signaling.CapabilityPreaccept) {
			t.Fatalf("preaccept capability mismatch")
		}
	})

	t.Run("accept", func(t *testing.T) {
		p := buildAcceptPart()
		assertTags(t, "accept", childTags(p), []string{"audio", "audio", "net", "encopt", "capability"})
		if got := p.Children[2].Attrs["medium"]; got != "2" {
			t.Fatalf("accept net medium = %q, want 2", got)
		}
		if got := p.Children[3].Attrs["keygen"]; got != "2" {
			t.Fatalf("accept encopt keygen = %q, want 2", got)
		}
		if got := p.Children[4].Attrs["ver"]; got != "1" {
			t.Fatalf("accept capability ver = %q, want 1", got)
		}
		if !bytes.Equal(p.Children[4].Data, signaling.CapabilityOffer) {
			t.Fatalf("accept capability mismatch")
		}
	})

	t.Run("transport", func(t *testing.T) {
		p := buildTransportPart()
		assertTags(t, "transport", childTags(p), []string{"net"})
		if got := p.Attrs["p2p-cand-round"]; got != "1" {
			t.Fatalf("transport p2p-cand-round = %q, want 1", got)
		}
		if got := p.Children[0].Attrs["medium"]; got != "2" {
			t.Fatalf("transport net medium = %q, want 2", got)
		}
		if got := p.Children[0].Attrs["protocol"]; got != "0" {
			t.Fatalf("transport net protocol = %q, want 0", got)
		}
	})
}
