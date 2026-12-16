//go:build linux

package web

import (
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestIRCRoomBrowserRouteUsesOnlyCurrentOperatorChannel(t *testing.T) {
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	channel := sessionview.IRCObservation{Endpoint: endpoint, Connected: true, Joined: true,
		Route: sessionview.IRCRoute{Endpoint: endpoint, Room: "#team", Identity: "operator"}}
	if !isSnajpagentRoomOperatorRoute(channel, endpoint) {
		t.Fatal("valid operator route refused")
	}
	for _, c := range []struct {
		name   string
		change func(*sessionview.IRCObservation)
	}{
		{"agent route", func(r *sessionview.IRCObservation) { r.Route.Identity = "agent" }},
		{"left room", func(r *sessionview.IRCObservation) { r.Joined = false }},
		{"disconnected", func(r *sessionview.IRCObservation) { r.Connected = false }},
		{"private query", func(r *sessionview.IRCObservation) { r.Route.Room, r.Route.Peer = "", "operator_implementer0" }},
		{"different endpoint", func(r *sessionview.IRCObservation) {
			r.Endpoint, r.Route.Endpoint = "contact/example", "contact/example"
		}},
		{"different room", func(r *sessionview.IRCObservation) { r.Route.Room = "#contact" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			route := channel
			c.change(&route)
			if isSnajpagentRoomOperatorRoute(route, endpoint) {
				t.Fatal("foreign or stale route accepted")
			}
		})
	}
}
