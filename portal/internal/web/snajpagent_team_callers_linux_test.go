package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func TestSnajpagentTeamDirectRetainsOriginalAttemptAcrossAddAndReady(t *testing.T) {
	testSnajpagentTeamDirectAcrossRoomState(t, false)
}

func TestSnajpagentClosingRoomKeepsDirectReceipt(t *testing.T) {
	testSnajpagentTeamDirectAcrossRoomState(t, true)
}

func testSnajpagentTeamDirectAcrossRoomState(t *testing.T, closingRoom bool) {
	t.Helper()
	ctx := t.Context()
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	s := f.server
	s.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	s.config.SnajpagentNew.ManagedSessionV1 = true
	s.config.SnajpagentNew.CheckTeam = func(ctx context.Context) error { return ctx.Err() }
	scope := f.audience.receipt
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	original, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	checkLead := func(revision uint64, hasRoster bool) {
		t.Helper()
		lead, err := s.openProtectedHistoryLead(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		defer lead.release()
		if lead.binding.Revision != revision || lead.writerCustody().Binding.Revision != 3 ||
			lead.custody.Owner != f.host.owner || !lead.teamHeld || (lead.team != nil) != hasRoster {
			t.Fatalf("held lead: current=%d writer=%d Team lease=%t roster=%t", lead.binding.Revision,
				lead.writerCustody().Binding.Revision, lead.teamHeld, lead.team != nil)
		}
		if hasRoster {
			admit := lead.admit
			checks := 0
			lead.admit = func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
				checks++
				if checks == 4 {
					return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
				}
				return admit(ctx, requested)
			}
			if got, err := lead.reopenHistoryPage(ctx, scope); err != nil || got.Owner != lead.custody.Owner || checks != 2 {
				t.Fatalf("page admission checks = %d, err = %v", checks, err)
			}
			if _, err := lead.reopenHistoryPage(ctx, scope); err == nil || checks != 4 {
				t.Fatalf("accepted a withdrawn admission, checks = %d", checks)
			}
			lead.admit = admit
		}
		ref := lead.audience.handle.Conversation
		release, err := lead.lockDeliveryDestination(ctx, s, ref)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		wait, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		other, err := teams.LockOperation(wait, scope.Slug)
		cancel()
		if err == nil {
			other()
			t.Fatal("competing Team publication acquired the held lease")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		wait, cancel = context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		other, err = teams.LockConversation(wait, scope.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
		if err == nil {
			other()
			t.Fatal("competing conversation writer acquired the held lease")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	checkLead(3, false)
	grant := f.directLanding(t)
	before := f.newestFrontier(t, grant)
	wire := f.directFixture(directHTTPText)
	f.peer = func(peer *initialInputWirePeer) error {
		proved, err := wire.acceptWebSubmit(peer)
		wire = proved
		return err
	}
	lost := f.post(t, grant, before, directHTTPBody(false), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if lost.Code != http.StatusConflict || wire.claim.RequestID == "" {
		t.Fatalf("original issue: %d %s", lost.Code, lost.Body)
	}
	ref := f.audience.handle.Conversation
	stopStore := stop.Store{Root: scope.UserStateRoot}
	dir, err := stopStore.RetainedDirectory(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := writeDeliveryClaimStop(t, deliveryClaimFixture{server: s, stopDir: dir, claim: wire.claim}, true)
	saved, err := stopStore.Load(ref)
	if err != nil {
		t.Fatal(err)
	}
	bound := stop.Bound(wire.intent.Frontier)
	saved.Initial, saved.FinalIdle, saved.Pause.Receipt.Watermark = bound, bound, bound
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	afterStop := f.newestFrontier(t, grant)
	if afterStop == before {
		t.Fatal("the settled Stop retained the prior Send selection")
	}

	member := teamruntime.SnajpagentRosterMember{
		Selection: teamruntime.MemberSpec{Role: "implementer", Address: "implementer0", Model: "fixture-model",
			Effort: "low", Behavior: "implementer", Access: "workspace_write"},
		AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("d", 64), AddedAt: time.Now().UTC(),
		PriorBindingRevision: 3, GrantDigest: strings.Repeat("e", 64), CatalogDigest: strings.Repeat("f", 64),
		PackageRoot: s.config.PackageRoot, ExecutionAccess: "full_access", ToolPolicyDigest: strings.Repeat("f", 64), ConfigDigest: strings.Repeat("a", 64),
	}
	added := teamruntime.NewSnajpagentRoster(original)
	added.Revision, added.Members = 1, []teamruntime.SnajpagentRosterMember{member}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != added.Scope() || receipt != original.CreationReceiptID {
			return sessionlaunch.ErrConflict
		}
		return ctx.Err()
	}
	prove := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
	withLocks := func(run func() error) {
		t.Helper()
		_, transitionDone, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
		if err != nil {
			t.Fatal(err)
		}
		defer transitionDone()
		runtime, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		teamDone, err := teams.LockOperation(ctx, scope.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer teamDone()
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	withLocks(func() error { return teams.CompleteSnajpagentRoster(ctx, bindings, original, nil, added, admit, prove) })
	checkLead(4, true)
	afterAdd := f.newestFrontier(t, grant)
	if afterAdd == afterStop {
		t.Fatal("Add did not change the fresh selection at the same owner watermark")
	}
	ready := added
	ready.Revision = 2
	member.Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: 2, BindingRevision: 5, MessageID: member.AddID,
		InputID: strings.Repeat("2", 32), SessionID: strings.Repeat("7", 32), InstanceID: strings.Repeat("8", 32)}
	ready.Members = []teamruntime.SnajpagentRosterMember{member}
	withLocks(func() error {
		return teams.CompleteSnajpagentRoster(ctx, bindings, original, &added, ready, admit, prove)
	})
	checkLead(5, true)
	// A managed page checks the pair at transition and receipt
	// admission, twice around the initial read and twice per
	// publication read, plus the two publication checks.
	services := s.snajpagentHistory.services.protected
	originalCheck := services.checkPair
	qualifications := 0
	services.checkPair = func(ctx context.Context) error {
		qualifications++
		return originalCheck(ctx)
	}
	afterReady := f.newestFrontier(t, grant)
	services.checkPair = originalCheck
	if qualifications != 10 {
		t.Fatalf("managed page made %d pair checks, want 10", qualifications)
	}
	if afterReady == afterAdd {
		t.Fatal("Ready did not change the fresh selection")
	}
	if closingRoom {
		room := teamruntime.SnajpagentIRCRoom{
			Generation: planDigest("room")[:32], State: "enabled", Endpoint: snajpagentTeamIRCEndpoint(ready),
			RosterRevision: ready.Revision, SupervisorSHA256: planDigest("room supervisor"),
			Owners: []teamruntime.SnajpagentIRCRoomOwner{
				{Address: "lead", WorkerSHA256: planDigest("lead worker"), Session: f.host.owner.SessionID, Instance: f.host.owner.InstanceID},
				{Address: member.Selection.Address, WorkerSHA256: planDigest("peer worker"), Session: member.Ready.SessionID, Instance: member.Ready.InstanceID},
			},
		}
		withLocks(func() error {
			ready, err = teams.WriteSnajpagentIRCRoom(ctx, ready, room, func(ctx context.Context) error { return ctx.Err() })
			if err != nil {
				return err
			}
			room.State = "closing"
			ready, err = teams.WriteSnajpagentIRCRoom(ctx, ready, room, func(ctx context.Context) error { return ctx.Err() })
			return err
		})
		if got := f.newestFrontier(t, grant); got != afterReady {
			t.Fatal("closing the IRC room changed the ordinary Direct frontier")
		}
	}
	if current, err := stopStore.ReadCurrent(saved.Target); err != nil || current != saved {
		t.Fatalf("Add or Ready changed the settled Stop: %+v %v", current, err)
	}
	stale := f.post(t, grant, afterStop,
		directHTTPMessage("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", directHTTPText, false), nil, nil)
	if stale.Code != http.StatusServiceUnavailable || !strings.Contains(stale.Body.String(), `"code":"message_not_sent"`) || f.connects.Load() != 1 {
		t.Fatalf("pre-Add selection reached the current controller: %d %s", stale.Code, stale.Body)
	}
	f.send.Store(false)
	f.peer = func(peer *initialInputWirePeer) error {
		if err := peer.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
			wire.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return peer.closed()
	}
	recovered := f.post(t, grant, before, directHTTPBody(true), nil, nil)
	awaitInitialInputPeer(t, f.done)
	if recovered.Code != http.StatusAccepted || f.pins.Load() != 2 || f.connects.Load() != 2 {
		t.Fatalf("retained Direct: %d %s, pins=%d connects=%d", recovered.Code, recovered.Body, f.pins.Load(), f.connects.Load())
	}
	if closingRoom {
		return
	}

	// Withdraw at the end of the initial custody bracket. No native
	// inspection, history bytes or action may escape that failure.
	qualifications = 0
	inspections := f.host.inspections.Load()
	services.checkPair = func(ctx context.Context) error {
		qualifications++
		if qualifications == 4 {
			return sessionlaunch.ErrHeld
		}
		return originalCheck(ctx)
	}
	denied := f.mountedRequest(t, f.path, grant, nil)
	services.checkPair = originalCheck
	if qualifications != 4 || f.host.inspections.Load() != inspections || denied.Code == http.StatusOK ||
		denied.Header().Get(snajpagentSendFrontierHeader) != "" || denied.flushes != 0 {
		t.Fatalf("withdrawn managed admission: checks=%d status=%d flushes=%d", qualifications, denied.Code, denied.flushes)
	}
	grant = f.directLanding(t)

	partial := ready
	partial.Revision = 3
	next := member
	next.Index, next.Selection.Address, next.Ready = 1, "implementer1", nil
	next.AddID, next.Incarnation = "87654321-4321-4321-8321-cba987654321", strings.Repeat("f", 64)
	next.PriorRosterRevision, next.PriorBindingRevision = 2, 5
	partial.Members = []teamruntime.SnajpagentRosterMember{member, next}
	withLocks(func() error { return teams.PublishSnajpagentRoster(ctx, &ready, partial, prove) })
	f.send.Store(true)
	if w := f.mountedRequest(t, f.path, grant, nil); w.Code == http.StatusOK || w.Header().Get(snajpagentSendFrontierHeader) != "" {
		t.Fatalf("half-published Add exposed a page or action: %d %s", w.Code, w.Body)
	}
	if f.connects.Load() != 2 {
		t.Fatal("partial Team proof reached a native action")
	}
}
