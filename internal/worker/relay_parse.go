package worker

import (
	"encoding/binary"
	"fmt"
	"net"
	"strconv"

	"github.com/nds-stack/gowa-voip-meowcaller/wire"
	"github.com/purpshell/meowcaller/signaling"
)

const (
	maxRelayTokens           = 64
	defaultOwnRelayLatencyMs = 40
	relayPortPrimary         = 3478
	relayPortAlt             = 3480
)

type relayAddress struct {
	ipv4 string
	port uint16
}

type relayEndpoint struct {
	relayID     uint32
	relayName   string
	tokenID     uint32
	authTokenID uint32
	isFNA       bool
	c2rRTTMs    uint32
	crossRegion bool
	addresses   []relayAddress
}

type relayData struct {
	relayKeyASCII []byte
	relayTokens   [][]byte
	endpoints     []relayEndpoint
}

func (rd *relayData) usable(incoming bool) (*relayEndpoint, bool) {
	if rd == nil || len(rd.relayKeyASCII) == 0 {
		return nil, false
	}
	ep := selectMediaEndpoint(rd, incoming)
	if ep == nil || len(ep.addresses) == 0 {
		return nil, false
	}
	if int(ep.tokenID) >= len(rd.relayTokens) || len(rd.relayTokens[ep.tokenID]) == 0 {
		return nil, false
	}
	return ep, true
}

func findRelayPart(p *wire.Part) *wire.Part {
	if p == nil {
		return nil
	}
	if p.Tag == "relay" {
		return p
	}
	for i := range p.Children {
		if found := findRelayPart(&p.Children[i]); found != nil {
			return found
		}
	}
	return nil
}

func findChildPart(p *wire.Part, tag string) *wire.Part {
	if p == nil {
		return nil
	}
	for i := range p.Children {
		if p.Children[i].Tag == tag {
			return &p.Children[i]
		}
	}
	return nil
}

func parseRelayAttrUint(p *wire.Part, key string) uint32 {
	v, _ := strconv.ParseUint(p.Attrs[key], 10, 32)
	return uint32(v)
}

func parseRelayTokenID(p *wire.Part) (id uint32, crossRegion bool) {
	if s, ok := p.Attrs["token_id"]; ok {
		if v, err := strconv.ParseUint(s, 10, 32); err == nil {
			return uint32(v), false
		}
	}
	if s, ok := p.Attrs["xtoken_id"]; ok {
		if v, err := strconv.ParseUint(s, 10, 32); err == nil {
			return uint32(v), true
		}
	}
	return 0, false
}

// parseRelayData extracts <key>, indexed <token>, and IPv4 <te2> endpoints from a <relay> part.
// Mirrors meowcaller/engine.go parseRelayData.
func parseRelayData(node *wire.Part) *relayData {
	if node == nil {
		return nil
	}
	rd := &relayData{}
	if key := findChildPart(node, "key"); key != nil && len(key.Data) > 0 {
		rd.relayKeyASCII = append([]byte(nil), key.Data...)
	}
	for i := range node.Children {
		c := &node.Children[i]
		switch c.Tag {
		case "token":
			if len(c.Data) == 0 {
				continue
			}
			id := len(rd.relayTokens)
			if s, ok := c.Attrs["id"]; ok && s != "" {
				if n, err := strconv.Atoi(s); err == nil && n >= 0 {
					id = n
				}
			}
			if id >= maxRelayTokens {
				continue
			}
			for len(rd.relayTokens) <= id {
				rd.relayTokens = append(rd.relayTokens, nil)
			}
			rd.relayTokens[id] = append([]byte(nil), c.Data...)

		case "te2":
			if len(c.Data) != 6 { // IPv4:port only
				continue
			}
			tokenID, crossRegion := parseRelayTokenID(c)
			rd.endpoints = append(rd.endpoints, relayEndpoint{
				relayID:     parseRelayAttrUint(c, "relay_id"),
				relayName:   c.Attrs["relay_name"],
				tokenID:     tokenID,
				authTokenID: parseRelayAttrUint(c, "auth_token_id"),
				isFNA:       c.Attrs["is_fna"] == "1",
				c2rRTTMs:    parseRelayAttrUint(c, "c2r_rtt"),
				crossRegion: crossRegion,
				addresses: []relayAddress{{
					ipv4: fmt.Sprintf("%d.%d.%d.%d", c.Data[0], c.Data[1], c.Data[2], c.Data[3]),
					port: binary.BigEndian.Uint16(c.Data[4:6]),
				}},
			})
		}
	}
	return rd
}

// selectMediaEndpoint prefers FNA for inbound calls (where the caller's uplink lands)
// and non-FNA with auth_token_id!=0 for outbound calls.
func selectMediaEndpoint(rd *relayData, incoming bool) *relayEndpoint {
	if rd == nil || len(rd.endpoints) == 0 {
		return nil
	}
	if incoming {
		for i := range rd.endpoints {
			if e := &rd.endpoints[i]; e.isFNA {
				return e
			}
		}
	}
	for i := range rd.endpoints {
		if e := &rd.endpoints[i]; !e.isFNA && e.authTokenID != 0 {
			return e
		}
	}
	for i := range rd.endpoints {
		if e := &rd.endpoints[i]; !e.isFNA {
			return e
		}
	}
	return &rd.endpoints[0]
}

// candidateRelayPorts returns deduplicated ports to try in parallel, always
// covering both 3478 and 3480 alongside any advertised port.
func candidateRelayPorts(advertised uint16) []int {
	ports := make([]int, 0, 3)
	add := func(p int) {
		if p <= 0 || p > 65535 {
			return
		}
		for _, existing := range ports {
			if existing == p {
				return
			}
		}
		ports = append(ports, p)
	}
	add(int(advertised))
	add(relayPortPrimary)
	add(relayPortAlt)
	return ports
}

// buildOwnRelayLatencyPart constructs a <relaylatency> part for an inbound 1:1 call
// using only attributes permitted by GOWA's host wrapSignal validator.
func buildOwnRelayLatencyPart(rd *relayData) (*wire.Part, bool) {
	ep := selectMediaEndpoint(rd, true)
	if ep == nil || len(ep.addresses) == 0 {
		return nil, false
	}
	ip := net.ParseIP(ep.addresses[0].ipv4).To4()
	if ip == nil {
		return nil, false
	}
	addr := make([]byte, 6)
	copy(addr[0:4], ip)
	binary.BigEndian.PutUint16(addr[4:6], ep.addresses[0].port)

	latencyMs := ep.c2rRTTMs
	if latencyMs == 0 {
		latencyMs = defaultOwnRelayLatencyMs
	}
	latKey := "latency"
	if ep.crossRegion {
		latKey = "xlatency"
	}
	return &wire.Part{
		Tag: "relaylatency",
		Children: []wire.Part{{
			Tag: "te",
			Attrs: map[string]string{
				latKey:       signaling.EncodeLatency(latencyMs),
				"relay_name": ep.relayName,
			},
			Data: addr,
		}},
	}, true
}
