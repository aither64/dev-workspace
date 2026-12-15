//go:build linux

package sessionview

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestManagedIRCConnectionStatusUsesRouteIdentity(t *testing.T) {
	const endpoint = "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, test := range []struct {
		name, identity, connected string
		want, invalid             bool
	}{
		{name: "connected operator", identity: "operator", connected: `{"agent":false,"operator":true}`, want: true},
		{name: "disconnected agent", identity: "agent", connected: `{"agent":false,"operator":true}`},
		{name: "unannounced operator", identity: "operator", connected: `{"agent":true,"operator":null}`},
		{name: "connected agent", identity: "agent", connected: `{"agent":true,"operator":null}`, want: true},
		{name: "scalar", identity: "operator", connected: `true`, invalid: true},
		{name: "missing role", identity: "operator", connected: `{"operator":true}`, invalid: true},
		{name: "invalid sibling role", identity: "operator", connected: `{"agent":"true","operator":true}`, invalid: true},
		{name: "duplicate role", identity: "operator", connected: `{"agent":false,"operator":true,"operator":false}`, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := message{"channels": json.RawMessage(fmt.Sprintf(`[{
				"endpoint":"%[1]s","connected":%[2]s,"joined":true,
				"route":{"connection":"11111111111111111111111111111111",
					"conversation":"22222222222222222222222222222222","generation":1,
					"identity":"%[3]s","room":"#team","membership":"33333333333333333333333333333333",
					"endpoint":"%[1]s","casemapping":0}}]`, endpoint, test.connected, test.identity))}
			routes, err := decodeIRCObservations(state)
			if test.invalid {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("malformed connection status: %v", err)
				}
				return
			}
			if err != nil || len(routes) != 1 || routes[0].Route.Identity != test.identity ||
				routes[0].Connected != test.want || !routes[0].Joined {
				t.Fatalf("decode exact route role: %v, %d routes", err, len(routes))
			}
		})
	}
}

func TestManagedIRCStateIgnoresOrdinaryTCPEndpoint(t *testing.T) {
	state := message{"connections": json.RawMessage(`[{"endpoint":"localhost:6667",
		"connected":{"agent":true,"operator":null}}]`)}
	routes, err := decodeIRCObservations(state)
	if len(routes) != 0 || err != nil {
		t.Fatalf("ordinary endpoint escaped managed IRC scope: %v, %d routes", err, len(routes))
	}
}
