package communication

import (
	"bytes"
	"io"
	"maps"
	"slices"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func readCommunicationBytes(reader io.Reader, sizeHint int64) ([]byte, error) {
	if sizeHint < 0 || sizeHint > maxStateBytes {
		sizeHint = 0
	}
	// The hint only avoids growth copies. Leave room for ReadFrom's EOF read;
	// actual bytes, overflow and errors still come from the bounded reader.
	buffer := bytes.NewBuffer(make([]byte, 0, int(sizeHint)+bytes.MinRead+1))
	_, err := buffer.ReadFrom(io.LimitReader(reader, maxStateBytes+1))
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

type communicationWirePair struct {
	certificate *userstate.WireValidation
	value       PiCommunicationState
}

// One immutable parsed wire pair. The at-most-16-MiB input and its decoded
// graph are private retained memory, not cached consent, delivery or authority.
// An in-flight clone can transiently retain a replaced pair.
var communicationWireSlot struct {
	sync.Mutex
	pair *communicationWirePair
}

func loadCommunicationWire(data []byte) (PiCommunicationState, bool) {
	communicationWireSlot.Lock()
	pair := communicationWireSlot.pair
	communicationWireSlot.Unlock()
	if pair == nil || !pair.certificate.Matches(data) {
		return PiCommunicationState{}, false
	}
	return cloneCommunicationWire(pair.value), true
}

func publishCommunicationWire(data []byte, value PiCommunicationState) {
	pair := &communicationWirePair{userstate.NewWireValidation(maxStateBytes), cloneCommunicationWire(value)}
	pair.certificate.Publish(data)
	communicationWireSlot.Lock()
	communicationWireSlot.pair = pair
	communicationWireSlot.Unlock()
}

func cloneCommunicationEndpoint(value EndpointRecord) EndpointRecord {
	if value.Codex != nil {
		identity := *value.Codex
		value.Codex = &identity
	}
	if value.Pi != nil {
		endpoint := *value.Pi
		value.Pi = &endpoint
	}
	if value.Snajpagent != nil {
		endpoint := *value.Snajpagent
		value.Snajpagent = &endpoint
	}
	return value
}

func cloneCommunicationWire(value PiCommunicationState) PiCommunicationState {
	copy := value
	copy.Grants = slices.Clone(value.Grants)
	for i := range copy.Grants {
		g := &copy.Grants[i]
		g.A, g.B = cloneCommunicationEndpoint(g.A), cloneCommunicationEndpoint(g.B)
		if g.RevokedAt != nil {
			at := *g.RevokedAt
			g.RevokedAt = &at
		}
	}
	copy.Messages = slices.Clone(value.Messages)
	for i := range copy.Messages {
		m := &copy.Messages[i]
		m.From, m.To = cloneCommunicationEndpoint(m.From), cloneCommunicationEndpoint(m.To)
		if m.Options != nil {
			options := *m.Options
			options.AdditionalContext = maps.Clone(options.AdditionalContext)
			if options.ThreadPolicy.MCPServer != nil {
				server := *options.ThreadPolicy.MCPServer
				server.Args = slices.Clone(server.Args)
				options.ThreadPolicy.MCPServer = &server
			}
			m.Options = &options
		}
		if m.Receipt != nil {
			receipt := *m.Receipt
			m.Receipt = &receipt
		}
		if m.PiDelivery != nil {
			delivery := *m.PiDelivery
			m.PiDelivery = &delivery
		}
		if m.SnajpagentDelivery != nil {
			delivery := *m.SnajpagentDelivery
			m.SnajpagentDelivery = &delivery
		}
	}
	return copy
}
