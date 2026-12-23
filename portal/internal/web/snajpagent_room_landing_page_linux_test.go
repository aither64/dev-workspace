//go:build linux

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentRoomLandingContinuity(t *testing.T) {
	audience := snajpagentHistoryAudience{receiptSHA256: "receipt", policyRevision: "policy"}
	audience.handle.Generation = "owner"
	data := pageData{ConversationScope: "scope", TeamOperatorScope: "team", ProtectedNavigation: true, ProtectedSend: true,
		ProtectedDeliverySelection: "delivery", TeamView: &teamManagementView{RosterRevision: 2, Rows: []teamMemberView{
			{Address: "lead"}, {Address: "architect0", Scope: "picker", DirectKey: "direct"},
		}}}
	binding := session.BackendBinding{Revision: 5}
	roster := teamruntime.SnajpagentRoster{Revision: 2, RoomIRC: &teamruntime.SnajpagentIRCRoom{
		State: "enabled", Generation: "first", Endpoint: "endpoint", SupervisorSHA256: "host", RosterRevision: 2,
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: "lead", Instance: "lead-owner"}, {Address: "architect0", Instance: "peer-owner"}},
	}}
	data.TeamIRCGeneration = "first"
	data.protectedTeamContinuity = inputdelivery.Digest(roster)
	originalGeneral := snajpagentLandingContinuity(audience, &data)
	originalRoom := snajpagentRoomLandingContinuity(audience, &data, binding, roster)
	roster.RoomIRC.State, roster.RoomIRC.Generation = "closing", "successor"
	data.TeamIRCGeneration, data.TeamIRCClosing = "", true
	data.protectedTeamContinuity = inputdelivery.Digest(roster)
	if snajpagentLandingContinuity(audience, &data) == originalGeneral ||
		snajpagentRoomLandingContinuity(audience, &data, binding, roster) != originalRoom {
		t.Fatal("Room transition did not preserve only the Room continuation")
	}
	for name, change := range map[string]func(*snajpagentHistoryAudience, *pageData, *session.BackendBinding, *teamruntime.SnajpagentRoster){
		"owner": func(a *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			a.handle.Generation = "replacement"
		},
		"policy": func(a *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			a.policyRevision = "changed"
		},
		"general scope": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.ConversationScope = "other"
		},
		"team scope": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.TeamOperatorScope = "other"
		},
		"picker scope": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.TeamView.Rows[1].Scope = "other"
		},
		"direct key": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.TeamView.Rows[1].DirectKey = "other"
		},
		"rights": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.ProtectedSend = false
		},
		"navigation": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.ProtectedNavigation = false
		},
		"receipt selection": func(_ *snajpagentHistoryAudience, d *pageData, _ *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			d.ProtectedDeliverySelection = "other"
		},
		"binding": func(_ *snajpagentHistoryAudience, _ *pageData, b *session.BackendBinding, _ *teamruntime.SnajpagentRoster) {
			b.Revision++
		},
		"roster": func(_ *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, r *teamruntime.SnajpagentRoster) {
			r.Revision++
		},
		"host": func(_ *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, r *teamruntime.SnajpagentRoster) {
			r.RoomIRC.SupervisorSHA256 = "other"
		},
		"endpoint": func(_ *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, r *teamruntime.SnajpagentRoster) {
			r.RoomIRC.Endpoint = "other"
		},
		"owner order": func(_ *snajpagentHistoryAudience, _ *pageData, _ *session.BackendBinding, r *teamruntime.SnajpagentRoster) {
			r.RoomIRC.Owners[0], r.RoomIRC.Owners[1] = r.RoomIRC.Owners[1], r.RoomIRC.Owners[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, d, b, r := audience, data, binding, roster
			team, room := *data.TeamView, *roster.RoomIRC
			team.Rows = append([]teamMemberView(nil), team.Rows...)
			room.Owners = append([]teamruntime.SnajpagentIRCRoomOwner(nil), room.Owners...)
			d.TeamView, r.RoomIRC = &team, &room
			change(&a, &d, &b, &r)
			if snajpagentRoomLandingContinuity(a, &d, b, r) == originalRoom {
				t.Fatal("changed non-Room identity retained continuity")
			}
		})
	}
}

func TestSnajpagentRoomLandingMounted(t *testing.T) {
	f, _ := retainedFullComposerFixtureWithGoals(t, false)
	s, ctx, scope := f.server, t.Context(), f.audience.receipt
	s.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	roster := fullRoomRetryRoster(lead.receipt, lead.custody.Spec.Descriptor.AppStorePath)
	roster.RoomIRC.SupervisorSHA256 = inputdelivery.Digest(lead.custody.Supervisor.WorkerHost())
	roster.RoomIRC.Owners[0] = teamruntime.SnajpagentIRCRoomOwner{
		Address: "lead", WorkerSHA256: inputdelivery.Digest(lead.custody.Worker),
		Session: lead.custody.Owner.SessionID, Instance: lead.custody.Owner.InstanceID,
	}
	lead.release()

	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	saved, err := bindings.LoadSnajpagentBindingSnapshot(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != roster.Scope() || receipt != roster.RootCreationID {
			t.Fatal("fixture departed from the original Full binding")
		}
		return ctx.Err()
	}
	for i, member := range roster.Members {
		saved, err = bindings.AppendSnajpagentMember(ctx, saved, session.BackendConversation{
			Address: member.Selection.Address, State: "creating", Incarnation: member.Incarnation,
		}, admit)
		if err != nil {
			t.Fatal(err)
		}
		ready := saved.Binding()
		ready.Revision++
		ready.Conversations[i+1].State, ready.Conversations[i+1].NativeID = "ready", member.Ready.SessionID
		saved, err = bindings.CompareAndSwapSnajpagent(ctx, saved, ready, admit)
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, scope.Slug+".json")
	writeWorkerReaderJSON(t, path, roster)
	if _, err := teams.LoadSnajpagent(scope.Slug); err != nil {
		t.Fatal(err)
	}

	teamTag := regexp.MustCompile(`<section id="team"[^>]+>`)
	roomContinuity := regexp.MustCompile(`data-room-continuity="([0-9a-f]{64})"`)
	landing := func(wantStatus int) string {
		t.Helper()
		w := f.mountedRequest(t, "/"+scope.Slug+"/", "", nil)
		if w.Code != wantStatus {
			t.Fatalf("landing status %d, want %d", w.Code, wantStatus)
		}
		if w.Code == http.StatusOK && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("protected landing was cacheable")
		}
		body := w.Body.String()
		tag := teamTag.FindString(body)
		if strings.Contains(strings.Replace(body, tag, "", 1), "data-room-continuity=") {
			t.Fatal("Room continuity appeared outside the protected Team section")
		}
		return tag
	}
	legacy := landing(http.StatusOK)
	if !strings.Contains(legacy, `data-team-irc="`+roster.RoomIRC.Generation+`"`) || strings.Contains(legacy, "data-room-") {
		t.Fatalf("legacy Room markup changed: %s", legacy)
	}
	pairChecks, reads, publicationChecks, releases := 0, 0, 0, 0
	qualify, denyPair, denyRead, crossedReply, cutBeforeFlush := false, false, false, false, false
	phase := "joining"
	services := newSnajpagentRoomLandingServices(
		func(ctx context.Context, binding session.BackendBinding) (bool, error) {
			pairChecks++
			if binding.CreationReceiptID != roster.RootCreationID || binding.Slug != scope.Slug {
				t.Fatal("Room loader received a different binding")
			}
			if denyPair {
				return false, sessionlaunch.ErrHeld
			}
			return qualify, ctx.Err()
		},
		func(ctx context.Context, lead *snajpagentHistoryLead, room teamruntime.SnajpagentIRCRoom,
			request supervisor.IRCWireRequest,
		) (supervisor.IRCWireReply, func(context.Context) error, func(), error) {
			reads++
			if !lead.teamHeld || lead.transition == nil || lead.runtimeLock == nil ||
				room.State != "enabled" || room.Recovery.Desired != teamruntime.SnajpagentRoomDesired ||
				request != (supervisor.IRCWireRequest{Version: 2, Host: lead.custody.Supervisor.WorkerHost(),
					Operation: supervisor.IRCRoomStatus, Generation: roster.RoomIRC.Generation}) {
				t.Fatalf("Room proof ran outside its exact landing custody: %+v", request)
			}
			if crossedReply {
				request.Generation = room.Recovery.PreviousGeneration
			}
			if denyRead {
				return supervisor.IRCWireReply{Request: request, Outcome: "running"}, nil, nil, sessionlaunch.ErrHeld
			}
			return supervisor.IRCWireReply{Request: request, Outcome: "running"}, func(ctx context.Context) error {
				publicationChecks++
				if cutBeforeFlush {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}, func() { releases++ }, ctx.Err()
		})
	s.snajpagentHistory.services.roomLanding = services
	if tag := landing(http.StatusOK); tag != legacy || reads != 0 || publicationChecks != 0 {
		t.Fatal("unsupported Room proof changed the legacy landing")
	}
	qualify = true
	lead, err = s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	lead.release()
	if pairChecks != 1 {
		t.Fatal("ordinary history invoked the capable Room loader")
	}
	if tag := landing(http.StatusConflict); tag != "" || reads != 0 {
		t.Fatal("selected capable landing used a roster without epoch proof")
	}

	// The production CAS writes epoch evidence separately from the roster.
	legacyRoom := *roster.RoomIRC
	roster.RoomIRC = nil
	writeWorkerReaderJSON(t, path, roster)
	withTeamLock := func(write func() error) error {
		t.Helper()
		unlock, err := teams.LockOperation(ctx, scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		return write()
	}
	writeRoom := func(next teamruntime.SnajpagentIRCRoom) {
		t.Helper()
		if err := withTeamLock(func() error {
			var err error
			roster, err = teams.WriteSnajpagentIRCRoomRecovery(ctx, roster, next, context.Context.Err)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := withTeamLock(func() error {
		var err error
		roster, err = teams.WriteInitialSnajpagentIRCRoomRecovery(ctx, roster, legacyRoom, context.Context.Err)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	canonical, err := teams.LoadSnajpagent(scope.Slug)
	if err != nil || canonical.RoomIRC == nil || canonical.RoomIRC.Recovery != nil ||
		inputdelivery.Digest(canonical) != inputdelivery.Digest(roster) {
		t.Fatalf("ordinary roster diverged from the canonical projection: %v", err)
	}

	var identity string
	checkLanding := func() {
		t.Helper()
		tag := landing(http.StatusOK)
		marker := roomContinuity.FindStringSubmatch(tag)
		room := roster.RoomIRC
		previous := room.Recovery.PreviousGeneration
		if len(marker) != 2 || !strings.Contains(tag, fmt.Sprintf(`data-room-epoch="%d"`, room.Recovery.Epoch)) ||
			!strings.Contains(tag, `data-room-phase="`+phase+`"`) ||
			!strings.Contains(tag, `data-room-generation="`+room.Generation+`"`) {
			t.Fatalf("incomplete Room landing: %s", tag)
		}
		if identity != "" && identity != marker[1] {
			t.Fatal("Room transition changed the normalized identity")
		}
		identity = marker[1]
		if (previous == "") == strings.Contains(tag, "data-room-previous-generation") ||
			previous != "" && !strings.Contains(tag, `data-room-previous-generation="`+previous+`"`) {
			t.Fatalf("wrong predecessor field: %s", tag)
		}
		if strings.Contains(tag, "data-team-irc-automatic") != (phase == "ready") {
			t.Fatalf("Room route marker disagrees with phase: %s", tag)
		}
	}
	denyRead = true
	checkLanding()
	denyRead, crossedReply = false, true
	checkLanding()
	crossedReply, phase = false, "ready"
	checkLanding()
	next := *roster.RoomIRC
	phase, next.State = "closing", "closing"
	writeRoom(next)
	checkLanding()
	phase, next.State = "revoked", "revoked"
	writeRoom(next)
	checkLanding()
	second, err := teamruntime.NextSnajpagentIRCRoomEpoch(roster, legacyRoom)
	if err != nil {
		t.Fatal(err)
	}
	writeRoom(second)
	phase = "ready"
	checkLanding()
	if reads != 4 || publicationChecks != 4 || releases != 3 {
		t.Fatalf("Room proof cost = %d observations, %d publication checks, %d releases", reads, publicationChecks, releases)
	}

	// The HTML publication fence sees loss after an initially ready sample.
	cutBeforeFlush = true
	func() {
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, s.config.BaseURL+"/"+scope.Slug+"/", nil)
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		defer func() {
			if recover() != http.ErrAbortHandler || w.Body.Len() != 0 {
				t.Fatal("cut Room proof published ready bytes")
			}
		}()
		s.Handler().ServeHTTP(w, request)
	}()
	cutBeforeFlush = false
	next, recovery := *roster.RoomIRC, *roster.RoomIRC.Recovery
	recovery.Desired = teamruntime.SnajpagentRoomWithdrawn
	next.Recovery = &recovery
	if err := withTeamLock(func() error {
		_, err := teams.WriteSnajpagentIRCRoomRecovery(ctx, roster, next, context.Context.Err)
		return err
	}); err == nil {
		t.Fatal("enabled and withdrawn roster was persisted")
	}
	closing := *roster.RoomIRC
	closing.State = "closing"
	phase = "closing"
	writeRoom(closing)
	checkLanding()

	next.State = closing.State
	phase = "withdrawn"
	writeRoom(next)
	checkLanding()
	if reads != 5 || releases != 4 {
		t.Fatal("closed or withdrawn Room invoked the native proof")
	}

	denyPair = true
	if tag := landing(http.StatusConflict); tag != "" || reads != 5 {
		t.Fatal("capable loader refusal fell back to the legacy roster")
	}
	denyPair = false
	crossed := *roster.RoomIRC
	crossed.Owners = append([]teamruntime.SnajpagentIRCRoomOwner(nil), crossed.Owners...)
	crossed.Owners[0].WorkerSHA256 = strings.Repeat("0", 64)
	bad := roster
	bad.RoomIRC = &crossed
	writeWorkerReaderJSON(t, path, bad)
	if tag := landing(http.StatusConflict); tag != "" || reads != 5 {
		t.Fatal("crossed Room owner reached observation or published a Team panel")
	}
}

func TestSnajpagentRoomLandingExactTuple(t *testing.T) {
	room := &teamruntime.SnajpagentIRCRoom{
		State: "revoked", Generation: strings.Repeat("b", 32),
		Recovery: &teamruntime.SnajpagentIRCRoomRecovery{
			Epoch: 2, Desired: teamruntime.SnajpagentRoomWithdrawn, PreviousGeneration: strings.Repeat("a", 32),
		},
	}
	exact := snajpagentRoomLanding{
		epoch: 2, generation: room.Generation, previousGeneration: room.Recovery.PreviousGeneration,
		phase: "withdrawn", check: context.Context.Err,
	}
	if !exact.valid(room) {
		t.Fatal("exact persisted withdrawal refused")
	}
	for name, change := range map[string]func(*snajpagentRoomLanding){
		"epoch":       func(l *snajpagentRoomLanding) { l.epoch++ },
		"generation":  func(l *snajpagentRoomLanding) { l.generation = strings.Repeat("c", 32) },
		"predecessor": func(l *snajpagentRoomLanding) { l.previousGeneration = strings.Repeat("d", 32) },
		"phase":       func(l *snajpagentRoomLanding) { l.phase = "revoked" },
	} {
		t.Run(name, func(t *testing.T) {
			got := exact
			change(&got)
			if got.valid(room) {
				t.Fatal("crossed Room landing accepted")
			}
		})
	}
	room.State = "enabled"
	if exact.valid(room) {
		t.Fatal("enabled withdrawal accepted")
	}
}
