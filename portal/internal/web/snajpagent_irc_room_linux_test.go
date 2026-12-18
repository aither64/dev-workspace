//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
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

func TestIRCRoomBrowserPageSeparatesChatFromDelivery(t *testing.T) {
	const stream = "0123456789abcdef0123456789abcdef"
	const firstSend = "11111111111111111111111111111111"
	const secondSend = "22222222222222222222222222222222"
	const boundary = "retained-cut"
	chat := func(seq, sequence uint64, nick, text string) sessionview.IRCRow {
		return sessionview.IRCRow{Seq: seq, Kind: "message", Stream: stream, Sequence: sequence,
			Direction: "incoming", State: "none", Nick: nick, Text: text}
	}
	send := func(seq uint64, id, state string) sessionview.IRCRow {
		return sessionview.IRCRow{Seq: seq, Kind: "message", Direction: "outgoing", State: state,
			SendID: id, Nick: "lead", Text: "Check the task"}
	}
	// The two lead sends each have local transitions around their stream echo.
	// Their identical content still represents two distinct public messages.
	rows := []sessionview.IRCRow{
		send(11, firstSend, "pending"),
		chat(12, 1, "lead", "Check the task"),
		send(13, firstSend, "acknowledged"),
		chat(14, 2, "implementer0", "Asked the peer"),
		chat(15, 3, "implementer1", "Result is seven"),
		chat(16, 4, "implementer0", "Confirmed"),
		send(17, secondSend, "pending"),
		chat(18, 5, "lead", "Check the task"),
		send(19, secondSend, "acknowledged"),
		chat(20, 6, "implementer0", "Done"),
	}
	want := slices.Clone(rows)
	for _, i := range []int{0, 2, 6, 8} {
		want[i].Kind, want[i].Nick, want[i].Text = "delivery", "", ""
	}
	check := func(t *testing.T, page sessionview.IRCPage, automatic bool, wantRows []sessionview.IRCRow) {
		t.Helper()
		expected := map[string]any{"rows": wantRows, "before": page.NextBefore,
			"more": page.More, "streamReset": page.StreamReset, "boundary": boundary}
		if got := snajpagentLiveIRCPage(page, boundary, automatic); !reflect.DeepEqual(got, expected) {
			t.Fatalf("IRC page = %#v, want %#v", got, expected)
		}
	}
	t.Run("hosted page", func(t *testing.T) {
		check(t, sessionview.IRCPage{Rows: slices.Clone(rows)}, true, want)
	})
	t.Run("paired page", func(t *testing.T) {
		check(t, sessionview.IRCPage{Rows: slices.Clone(rows)}, false, rows)
	})
	t.Run("split before echo", func(t *testing.T) {
		check(t, sessionview.IRCPage{Rows: slices.Clone(rows[:1])}, true, want[:1])
		check(t, sessionview.IRCPage{Rows: slices.Clone(rows[1:]), More: true, NextBefore: 12, StreamReset: true},
			true, want[1:])
	})
	t.Run("explicit delivery states only", func(t *testing.T) {
		written := send(21, firstSend, "written")
		written.Kind = "notice"
		failed := send(22, firstSend, "failed")
		uncertain := send(23, secondSend, "uncertain")
		noDeliveryState := send(24, firstSend, "none")
		noSendID := send(25, "", "pending")
		incoming := send(26, firstSend, "pending")
		incoming.Direction = "incoming"
		streamed := send(27, secondSend, "acknowledged")
		streamed.Stream, streamed.Sequence = stream, 7
		gap := sessionview.IRCRow{Seq: 28, Kind: "history_ready", Gap: true}
		rows := []sessionview.IRCRow{written, failed, uncertain, noDeliveryState, noSendID, incoming, streamed, gap}
		want := slices.Clone(rows)
		for i := range want[:3] {
			want[i].Kind, want[i].Nick, want[i].Text = "delivery", "", ""
		}
		check(t, sessionview.IRCPage{Rows: rows}, true, want)
	})
}

func TestIRCRoomStaleBoundaryRechecksPublication(t *testing.T) {
	s := &Server{}
	boundary := strings.Repeat("a", 64)
	for _, supplied := range []string{"", strings.ToUpper(boundary), strings.Repeat("g", 64)} {
		rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		err := s.publishSnajpagentRoomBoundaryStale(t.Context(), rec, supplied, func(context.Context) error {
			t.Fatal("malformed boundary reached the final check")
			return nil
		})
		if err == nil || rec.Body.Len() != 0 {
			t.Fatalf("malformed boundary produced a response: %q, %v", rec.Body, err)
		}
	}
	t.Run("current authority", func(t *testing.T) {
		rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		if err := s.publishSnajpagentRoomBoundaryStale(t.Context(), rec, boundary, func(ctx context.Context) error {
			return ctx.Err()
		}); err != nil || rec.Code != http.StatusConflict || rec.flushes != 1 ||
			rec.Body.String() != "{\"code\":\"irc_boundary_stale\",\"error\":\"Team roster is unavailable.\"}\n" {
			t.Fatalf("stale response = %d %q, %v", rec.Code, rec.Body, err)
		}
	})
	t.Run("lost before publication", func(t *testing.T) {
		rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		checks := 0
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler || rec.Body.Len() != 0 || rec.flushes != 0 {
				t.Fatalf("stale response crossed authority loss: %v, %q", recovered, rec.Body)
			}
		}()
		_ = s.publishSnajpagentRoomBoundaryStale(t.Context(), rec, boundary, func(context.Context) error {
			checks++
			if checks == 1 {
				return nil
			}
			return context.Canceled
		})
	})
}

func TestIRCRoomFallbackRequiresExactNativeRefusal(t *testing.T) {
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	route := sessionview.IRCObservation{Endpoint: endpoint, Connected: true, Joined: true,
		Route: sessionview.IRCRoute{Endpoint: endpoint, Room: "#team", Identity: "operator"}}
	unavailable := sessionview.ErrIRCHistoryUnavailable
	if !useSnajpagentPublicRoom(unavailable, true, route, endpoint) {
		t.Fatal("an unavailable automatic lead room cannot use the passive reader")
	}
	for _, err := range []error{nil, errors.Join(unavailable), sessionview.ErrIdentity, sessionview.ErrProtocol, context.Canceled} {
		if useSnajpagentPublicRoom(err, true, route, endpoint) {
			t.Fatalf("unrelated read result started the passive reader: %v", err)
		}
	}
	if useSnajpagentPublicRoom(unavailable, false, route, endpoint) ||
		useSnajpagentPublicRoom(unavailable, true, route, "team/different") {
		t.Fatal("retained or foreign route started the passive reader")
	}
	route.Joined = false
	if useSnajpagentPublicRoom(unavailable, true, route, endpoint) {
		t.Fatal("a left room started the passive reader")
	}
}
