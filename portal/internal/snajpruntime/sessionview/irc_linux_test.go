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

func TestRetainedIRCReadNegotiatesExactModeAndCut(t *testing.T) {
	const endpoint = "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cut := DirectWatermark{Sequence: 11, End: 4096, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	local := IRCRoute{Connection: "11111111111111111111111111111111", Conversation: "22222222222222222222222222222222",
		Generation: 3, Identity: "operator", Peer: "agent_test"}
	second := local
	second.Conversation = "33333333333333333333333333333333"
	agent := local
	agent.Identity, agent.Conversation = "agent", "44444444444444444444444444444444"
	for _, tc := range []struct {
		name    string
		live    bool
		feature bool
		route   IRCRoute
		mutate  func(wireObject)
		want    error
	}{
		{name: "retained", feature: true, route: local},
		{name: "second query same peer", feature: true, route: second},
		{name: "live", live: true, route: local},
		{name: "old native", route: local, want: ErrUnsupported},
		{name: "agent seat", feature: true, route: agent, want: ErrInvalidInput},
		{name: "no read echo", feature: true, route: local, mutate: func(reply wireObject) { delete(reply, "retained") }, want: ErrProtocol},
		{name: "noninteger echo", feature: true, route: local, mutate: func(reply wireObject) { reply["retained"] = true }, want: ErrProtocol},
		{name: "live response changed mode", live: true, route: local, mutate: func(reply wireObject) { reply["retained"] = 1 }, want: ErrProtocol},
		{name: "reply changed route", feature: true, route: local, mutate: func(reply wireObject) { reply["route"] = second.WireFields() }, want: ErrProtocol},
		{name: "reply changed boundary", feature: true, route: local, mutate: func(reply wireObject) {
			reply["watermark"] = DirectWatermark{Sequence: cut.Sequence + 1, End: cut.End, SHA256: cut.SHA256}
		}, want: ErrProtocol},
		{name: "exclusive cursor", feature: true, route: local, mutate: func(reply wireObject) { reply["next_before"] = 8 }, want: ErrProtocol},
		{name: "owner lost read permission", feature: true, route: local, mutate: func(reply wireObject) {
			clear(reply)
			reply["type"], reply["status"] = "irc_read", "unavailable"
		}, want: ErrIRCHistoryUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				features := []string{IRCReadCapability}
				if tc.feature {
					features = append(features, IRCPrivateCapability)
				}
				o.hello(features...)
				state := nativeState(int(cut.Sequence), int(cut.End), cut.SHA256, false)
				queries := make([]wireObject, 0, 3)
				for _, route := range []IRCRoute{local, second, agent} {
					queries = append(queries, wireObject{"endpoint": endpoint, "route": route.WireFields(),
						"connected": wireObject{"agent": nil, "operator": false}})
				}
				state["state"].(wireObject)["queries"] = queries
				o.reply(state)
				if tc.want == ErrInvalidInput || tc.want == ErrUnsupported {
					o.wantClose()
					return
				}
				request := wireObject{"type": "irc_read", "session": testSession, "instance": testInstance, "watermark": cut,
					"route": tc.route.WireFields(), "before": 8}
				reply := wireObject{"type": "irc_read", "status": "ok", "session": testSession, "instance": testInstance,
					"watermark": cut, "route": tc.route.WireFields(), "rows": []IRCRow{}, "next_before": 4, "more": true}
				if !tc.live {
					request["retained"], reply["retained"] = 1, 1
				}
				o.want(request)
				if tc.mutate != nil {
					tc.mutate(reply)
				}
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if _, err := client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tc.feature {
				routes, err := client.RetainedIRCRoutes(t.Context(), endpoint)
				if err != nil || len(routes) != 2 || routes[0].Route != local || routes[1].Route != second || routes[0].Connected {
					t.Fatalf("local saved queries: count %d, error %v", len(routes), err)
				}
			}
			target := IRCObservation{Route: tc.route, Endpoint: endpoint}
			read := client.ReadRetainedIRC
			if tc.live {
				read = client.ReadIRC
			}
			page, err := read(t.Context(), target, cut, 8)
			if !errors.Is(err, tc.want) {
				t.Fatalf("read error = %v, want %v", err, tc.want)
			}
			if err == nil && (len(page.Rows) != 0 || !page.More || page.NextBefore != 4) {
				t.Fatalf("sparse page = %+v", page)
			}
		})
	}
}
