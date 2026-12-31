//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestIRCRoomFailureLogUsesOnlyFixedCategories(t *testing.T) {
	for _, tc := range []struct {
		stage, category string
		err             error
	}{
		{"host_owner", "permission", os.ErrPermission},
		{"native_view", "missing", os.ErrNotExist},
		{"native_read", "deadline", context.DeadlineExceeded},
		{"native_read", "native_unavailable", sessionview.ErrIRCHistoryUnavailable},
		{"paired_page", "unsupported_coverage", history.ErrProtectedUnsupported},
		{"paired_page", "contradicted_coverage", history.ErrProtectedCoverage},
		{"paired_page", "reader_limit", history.ErrHelperLimit},
		{"paired_page", "", context.Canceled},
	} {
		t.Run(tc.stage+"/"+tc.category, func(t *testing.T) {
			var output bytes.Buffer
			s := &Server{}
			s.config.Logger = log.New(&output, "", 0)
			for i := 0; i < 2; i++ {
				s.logSnajpagentRoomRead(t.Context(), tc.stage, 1370*time.Millisecond,
					errors.Join(errors.New("synthetic private data"), tc.err))
			}
			want := "snajpagent_room_read stage=" + tc.stage + " category=" + tc.category + " elapsed_ms=1370\n"
			if tc.category == "" {
				want = ""
			}
			if output.String() != want {
				t.Fatal("Room diagnostics did not preserve the fixed, rate-limited category")
			}
		})
	}
}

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

func TestIRCRoomBrowserSelectsResumedOperatorByCut(t *testing.T) {
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	oldConnection, current := strings.Repeat("1", 32), strings.Repeat("2", 32)
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	route := func(connection, identity, conversation string, seq uint64) initialInputFrame {
		return initialInputFrame{
			"seq": seq, "endpoint": endpoint, "joined": true,
			"connected": initialInputFrame{"operator": true, "agent": true},
			"route": sessionview.IRCRoute{Connection: connection, Conversation: strings.Repeat(conversation, 32),
				Identity: identity, Generation: 1, Endpoint: endpoint,
				Room: "#team", Membership: strings.Repeat("c", 31) + conversation}.WireFields(),
		}
	}
	socket, done := startSnajpagentInitialInputPeer(t, func(peer *initialInputWirePeer) error {
		if err := peer.hello(owner.SessionID, owner.InstanceID); err != nil {
			return err
		}
		for _, sequence := range []uint64{18, 19, 20} {
			channels := []initialInputFrame{
				route(oldConnection, "operator", "3", 15),
				route(current, "agent", "4", 17),
				route(current, "operator", "5", sequence),
			}
			if sequence == 20 {
				channels = append(channels, route(current, "operator", "6", sequence))
			}
			if err := peer.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"seq": sequence, "end": 4096 + sequence, "sha256": strings.Repeat("e", 64),
				"schema": 4, "active": false, "provider": "fixture", "model": "model",
				"effort": "high", "service_tier": "", "channels": channels,
			}}); err != nil {
				return err
			}
		}
		return peer.closed()
	})
	client, err := sessionview.Dial(t.Context(), socket, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close()
		awaitInitialInputPeer(t, done)
	}()
	resume := supervisor.WorkerRequest{Action: supervisor.WorkerResume, HostContextSHA256: strings.Repeat("d", 64),
		ManagedResume: supervisor.ManagedResumeProjection{
			Cut: "1:2:1:3:1:4:16:4096:" + strings.Repeat("e", 64) + ":2:" + strings.Repeat("f", 32),
		}}
	operators := func(worker supervisor.WorkerRequest) []sessionview.IRCObservation {
		t.Helper()
		routes, err := snajpagentLiveIRCRoutes(t.Context(), client, endpoint, worker)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(routes, func(r sessionview.IRCObservation) bool {
			return !isSnajpagentRoomOperatorRoute(r, endpoint)
		})
	}
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	original := resume
	original.Action, original.ManagedResume = supervisor.WorkerStart, supervisor.ManagedResumeProjection{}
	if got := operators(original); len(got) != 2 {
		t.Fatalf("original action did not retain its route catalog: %d operators", len(got))
	}
	first := operators(resume)
	if len(first) != 1 || first[0].Route.Connection != current {
		t.Fatalf("resumed automatic channel: %d operators", len(first))
	}
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := operators(resume); !slices.Equal(first, got) {
		t.Fatal("channel append changed route identity")
	}
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := operators(resume); len(got) != 2 {
		t.Fatalf("duplicate current operators hidden from the publication check: %d", len(got))
	}
	resume.ManagedResume = supervisor.ManagedResumeProjection{}
	if _, err := snajpagentLiveIRCRoutes(t.Context(), client, endpoint, resume); err == nil {
		t.Fatal("missing resumed cut allowed")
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
	for name, advanced := range map[string]error{
		"live route":     ownerlaunch.ErrRoomBoundaryAdvanced,
		"passive helper": errors.Join(history.ErrSourceLost, ownerlaunch.ErrRoomBoundaryAdvanced),
	} {
		t.Run(name, func(t *testing.T) {
			rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			if err := s.snajpagentRoomReadResult(t.Context(), rec, boundary, func(ctx context.Context) error {
				return ctx.Err()
			}, advanced); err != nil || rec.Code != http.StatusConflict || rec.flushes != 1 ||
				rec.Body.String() != "{\"code\":\"irc_boundary_stale\",\"error\":\"Team roster is unavailable.\"}\n" {
				t.Fatalf("stale response = %d %q, %v", rec.Code, rec.Body, err)
			}
		})
	}
	t.Run("lost before publication", func(t *testing.T) {
		rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		checks := 0
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler || rec.Body.Len() != 0 || rec.flushes != 0 {
				t.Fatalf("stale response crossed authority loss: %v, %q", recovered, rec.Body)
			}
		}()
		_ = s.snajpagentRoomReadResult(t.Context(), rec, boundary, func(context.Context) error {
			checks++
			if checks == 1 {
				return nil
			}
			return context.Canceled
		}, ownerlaunch.ErrRoomBoundaryAdvanced)
	})
	for _, failure := range []error{os.ErrPermission, os.ErrNotExist, context.DeadlineExceeded, sessionview.ErrIRCHistoryUnavailable, history.ErrSourceLost} {
		t.Run(failure.Error(), func(t *testing.T) {
			rec := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			got := s.snajpagentRoomReadResult(t.Context(), rec, boundary, func(context.Context) error {
				t.Fatal("failure without an attested advance reached publication")
				return nil
			}, failure)
			if got != failure || rec.Body.Len() != 0 || rec.flushes != 0 {
				t.Fatalf("read failure became a stale response: %q, %v", rec.Body, got)
			}
		})
	}
}

func TestIRCRoomSkipsEmptyNativePages(t *testing.T) {
	empty := sessionview.IRCPage{More: true, NextBefore: 453}
	older := sessionview.IRCPage{More: true, NextBefore: 353}
	message := sessionview.IRCPage{More: true, NextBefore: 253, Rows: []sessionview.IRCRow{{Seq: 330, Kind: "message"}}}
	for _, tc := range []struct {
		name  string
		room  bool
		pages []sessionview.IRCPage
		want  []uint64
	}{
		{"newest", true, []sessionview.IRCPage{empty, older, message}, []uint64{0, 453, 353}},
		{"older", true, []sessionview.IRCPage{older, message}, []uint64{453, 353}},
		{"end", true, []sessionview.IRCPage{empty, {}}, []uint64{0, 453}},
		{"private", false, []sessionview.IRCPage{empty}, []uint64{0}},
		{"reset", true, []sessionview.IRCPage{{More: true, NextBefore: 453, StreamReset: true}}, []uint64{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cursors []uint64
			got, err := readSnajpagentIRCPage(t.Context(), tc.want[0], tc.room, func(cursor uint64) (sessionview.IRCPage, error) {
				cursors = append(cursors, cursor)
				return tc.pages[len(cursors)-1], nil
			})
			if err != nil || !slices.Equal(cursors, tc.want) || !reflect.DeepEqual(got, tc.pages[len(tc.pages)-1]) {
				t.Fatalf("read %v, page %+v, error %v", cursors, got, err)
			}
		})
	}
	page, err := readSnajpagentIRCPage(t.Context(), 0, true, func(cursor uint64) (sessionview.IRCPage, error) {
		if cursor == 0 {
			return empty, nil
		}
		return sessionview.IRCPage{}, sessionview.ErrIRCHistoryUnavailable
	})
	if err != nil || !reflect.DeepEqual(page, empty) {
		t.Fatalf("later refusal lost native cursor: %+v, %v", page, err)
	}
	calls := 0
	page, err = readSnajpagentIRCPage(t.Context(), 10000, true, func(cursor uint64) (sessionview.IRCPage, error) {
		calls++
		if calls > 8 {
			t.Fatal("unbounded native reads")
		}
		return sessionview.IRCPage{More: true, NextBefore: cursor - 100}, nil
	})
	if err != nil || calls != 8 || !page.More || page.NextBefore != 9200 {
		t.Fatalf("empty span lost progress after %d calls: %+v, %v", calls, page, err)
	}
	_, err = readSnajpagentIRCPage(t.Context(), 0, true, func(cursor uint64) (sessionview.IRCPage, error) {
		if cursor == 0 {
			return empty, nil
		}
		return sessionview.IRCPage{}, sessionview.ErrIdentity
	})
	if err != sessionview.ErrIdentity {
		t.Fatalf("lost authority error: %v", err)
	}
}

func TestIRCRoomUpdateDisplayRequiresPublicGatewayOrigin(t *testing.T) {
	f, _, _, _, _ := fullNewLeadRetirementFixtureWithTeam(t, 5)
	a, err := openSnajpagentColdAdmission(t.Context(), f.audience.receipt, context.Context.Err)
	if err != nil {
		t.Fatal(err)
	}
	worker, receipt := a.original.Spec.Worker, a.receipt
	if !snajpagentUpdateRoomDisplay(worker, receipt) {
		t.Fatal("updated gateway Room would read only the new connection")
	}
	receipt.Request.InitialInput.PrivateInputSHA256 = strings.Repeat("a", 64)
	if snajpagentUpdateRoomDisplay(worker, receipt) {
		t.Fatal("private initial input selected public display")
	}
	worker.NativeTeamFallback = false
	if snajpagentUpdateRoomDisplay(worker, a.receipt) {
		t.Fatal("unqualified worker selected public display")
	}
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

func TestIRCRoomStepKeepsOriginalSignedBoundaryAndJoinedRoute(t *testing.T) {
	const endpoint = "team/3f46cfabf6f74080a17c829e4f6e0015"
	s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{key: [32]byte{1}}}
	caller := teamruntime.SnajpagentTeamCaller{Incarnation: "lead-incarnation", Owner: sessionview.Identity{
		SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
	}}
	generation := strings.Repeat("c", 32)
	route := sessionview.IRCObservation{Endpoint: endpoint, Connected: true, Joined: true,
		Route: sessionview.IRCRoute{
			Connection: strings.Repeat("1", 32), Conversation: strings.Repeat("2", 32), Membership: strings.Repeat("3", 32),
			Generation: 2, CaseMapping: 1, Endpoint: endpoint, Room: "#team", Identity: "operator",
		}}
	frozen := history.Watermark{Sequence: 4, End: 128, SHA256: strings.Repeat("a", 64)}
	later := history.Watermark{Sequence: 6, End: 192, SHA256: strings.Repeat("b", 64)}
	boundary := func(cut history.Watermark) string {
		return s.signedSnajpagentIRC([]any{caller.Owner, generation, sessionview.DirectWatermark(cut)})
	}
	request := teamIRCRequest{Generation: generation, Route: s.snajpagentIRCLiveRouteToken(caller, generation, route.Route),
		Boundary: boundary(frozen), Before: 3}
	if !s.validSnajpagentRoomContinuation(caller, generation, endpoint, route, request, frozen) {
		t.Fatal("original boundary and exact operator route did not continue")
	}
	for _, test := range []struct {
		name   string
		change func(*sessionview.IRCObservation, *teamIRCRequest, *teamruntime.SnajpagentTeamCaller)
	}{
		{"connection changed", func(r *sessionview.IRCObservation, _ *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			r.Route.Connection = strings.Repeat("4", 32)
		}},
		{"membership changed", func(r *sessionview.IRCObservation, _ *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			r.Route.Membership = strings.Repeat("4", 32)
		}},
		{"native generation changed", func(r *sessionview.IRCObservation, _ *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			r.Route.Generation++
		}},
		{"left", func(r *sessionview.IRCObservation, _ *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			r.Joined = false
		}},
		{"different owner", func(_ *sessionview.IRCObservation, _ *teamIRCRequest, c *teamruntime.SnajpagentTeamCaller) {
			c.Owner.InstanceID = strings.Repeat("4", 32)
		}},
		{"different Room generation", func(_ *sessionview.IRCObservation, q *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			q.Generation = strings.Repeat("4", 32)
		}},
		{"different cursor", func(_ *sessionview.IRCObservation, q *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			q.Before = later.Sequence
		}},
		{"today's boundary", func(_ *sessionview.IRCObservation, q *teamIRCRequest, _ *teamruntime.SnajpagentTeamCaller) {
			q.Boundary = boundary(later)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			current, supplied, owner := route, request, caller
			test.change(&current, &supplied, &owner)
			if s.validSnajpagentRoomContinuation(owner, generation, endpoint, current, supplied, frozen) {
				t.Fatal("crossed Room continuation was admitted")
			}
		})
	}
}

func TestIRCRoomStepHeaderIsOnlyForTypedRoomRead(t *testing.T) {
	for _, test := range []struct {
		name, method, action, address, message, query string
		irc                                           *teamIRCRequest
		headers                                       []string
		valid                                         bool
	}{
		{"initial", "POST", "irc-read", "lead", "", "", &teamIRCRequest{}, []string{"1"}, true},
		{"duplicate", "POST", "irc-read", "lead", "", "", &teamIRCRequest{}, []string{"1", "1"}, false},
		{"status", "POST", "irc-status", "lead", "", "", &teamIRCRequest{}, []string{"1"}, false},
		{"send", "POST", "irc-send", "lead", "", "", &teamIRCRequest{}, []string{"1"}, false},
		{"assign", "POST", "assign", "lead", "", "", nil, []string{"1"}, false},
		{"retained", "POST", "irc-read", "lead", "", "", &teamIRCRequest{Retained: true}, []string{"1"}, false},
		{"seat", "POST", "irc-read", "implementer0", "", "", &teamIRCRequest{}, []string{"1"}, false},
		{"message", "POST", "irc-read", "lead", "attempt", "", &teamIRCRequest{}, []string{"1"}, false},
		{"query", "POST", "irc-read", "lead", "", "?other=1", &teamIRCRequest{}, []string{"1"}, false},
		{"GET", "GET", "irc-read", "lead", "", "", &teamIRCRequest{}, []string{"1"}, false},
		{"ordinary write", "POST", "irc-send", "lead", "attempt", "", &teamIRCRequest{}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(test.method, "/api/sessions/fixture/team"+test.query, nil)
			for _, value := range test.headers {
				r.Header.Add(conversation.ReadStepHeader, value)
			}
			handle, valid := snajpagentTeamReadStep(r, teamRequestBody{
				Action: test.action, Address: test.address, MessageID: test.message, IRC: test.irc,
			})
			if valid != test.valid || valid && (handle != "") != (len(test.headers) != 0) {
				t.Fatal("wrong capability for this Team operation")
			}
		})
	}
}

func TestIRCRoomStepPublishesProgressAndFrozenTerminalThroughGuard(t *testing.T) {
	token, boundary := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, mode := range []string{
		"advance", "terminal", "journal", "changed grant", "changed route before write",
		"lost route before flush", "lost terminal route before flush", "canceled",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			scope := SnajpagentReceiptScope{Slug: "2026-12-21-room"}
			grant := &snajpagentHistoryGrant{ctx: ctx, audience: snajpagentHistoryAudience{receipt: scope}}
			s := &Server{snajpagentHistory: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}}}
			page := sessionview.IRCPage{Rows: []sessionview.IRCRow{
				{Seq: 3, Sequence: 3, Stream: strings.Repeat("c", 32), Kind: "message", Direction: "incoming", Text: "Scoped Room row"},
				{Seq: 4, Sequence: 1, Stream: strings.Repeat("d", 32), Kind: "notice", Direction: "incoming", Text: "Historical stream changed"},
			}, StreamReset: true}
			var progress *history.ReadProgress
			if mode != "terminal" && mode != "journal" && mode != "lost terminal route before flush" {
				progress = &history.ReadProgress{Continuation: token}
			}
			joined := mode != "changed route before write"
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			w.Header().Set("X-Workspace-Send-Frontier", "terminal only")
			w.before = func() {
				if mode == "lost route before flush" || mode == "lost terminal route before flush" {
					joined = false
				}
				if mode == "canceled" {
					cancel()
				}
			}
			if mode == "changed grant" {
				delete(s.snajpagentHistory.grants, scope)
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				err := s.publishSnajpagentRoomReadResult(r.Context(), w, grant, page, boundary, mode == "journal", progress,
					func(ctx context.Context) error {
						if !joined {
							return ownerlaunch.ErrRoomBoundaryAdvanced
						}
						return ctx.Err()
					})
				if err != nil {
					w.WriteHeader(http.StatusConflict)
				}
			})
			aborted := recordProtectedHistoryAbort(handler, w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/team", nil))
			switch mode {
			case "advance":
				if aborted || w.Code != http.StatusAccepted || w.flushes != 1 ||
					w.Result().Header.Get("Content-Type") != "application/json" ||
					w.Body.String() != `{"continuation":"`+token+`"}`+"\n" || w.Header().Get("Cache-Control") != "no-store" ||
					w.Header().Get("X-Workspace-Send-Frontier") != "" {
					t.Fatal("Room progress carried terminal data or missed its guarded flush")
				}
			case "terminal", "journal":
				var result struct {
					Boundary     string
					Rows         []sessionview.IRCRow
					StreamReset  bool
					JournalOrder bool
				}
				if aborted || w.Code != http.StatusOK || w.flushes != 1 || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
					result.JournalOrder != (mode == "journal") ||
					result.Boundary != boundary || !result.StreamReset || !reflect.DeepEqual(result.Rows, page.Rows) {
					t.Fatal("terminal Room page changed the frozen boundary or historical stream rows")
				}
			case "changed grant", "changed route before write":
				if aborted || w.Code != http.StatusConflict || w.Body.Len() != 0 || w.flushes != 0 {
					t.Fatal("crossed Room publication wrote a result")
				}
			case "lost route before flush", "lost terminal route before flush", "canceled":
				if !aborted || w.flushes != 0 {
					t.Fatal("withdrawn Room result reached flush")
				}
			}
		})
	}
}
