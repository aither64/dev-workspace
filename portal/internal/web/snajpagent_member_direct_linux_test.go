package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type memberOfferRoomFixture struct {
	*protectedHistoryHostFixture
	roomStatus func(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.IRCWireRequest) (supervisor.IRCWireReply, error)
}

func (f memberOfferRoomFixture) ExchangeIRC(ctx context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation,
	uid uint32, request supervisor.IRCWireRequest,
) (supervisor.IRCWireReply, error) {
	return f.roomStatus(ctx, fresh, ready, uid, request)
}

func TestSnajpagentMemberActivityOfferUsesOneHostInspect(t *testing.T) {
	testSnajpagentMemberActivityOffer(t, sessionview.Committed)
}

func TestSnajpagentMemberDirectRetryMissBeforeOriginalRefusal(t *testing.T) {
	testSnajpagentMemberActivityOffer(t, sessionview.Rejected)
}

func testSnajpagentMemberActivityOffer(t *testing.T, terminal sessionview.ReceiptStatus) {
	t.Helper()
	f := retainedFullComposerFixture(t)
	ctx := t.Context()
	installed := f.server.config.SnajpagentNew
	installed.CheckNativeTeam = context.Context.Err
	f.server.config.EnableInternalSnajpagentCreation = true
	f.server.config.snajpagentWebNew = nil
	f.server.composeInstalledSnajpagentWebNew()
	lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	defer lead.release()
	f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		return fresh, delayProtectedHostInspect(ctx)
	}
	inspectBefore, workerBefore := f.host.hostInspects.Load(), f.host.inspections.Load()
	fresh, _, _, err := observeSnajpagentHistoryOwner(ctx, f.host, lead.custody)
	if err != nil {
		t.Fatal(err)
	}
	selected := lead.receipt.Request.Team.Preset.Members[0]
	menu := installed.SelectionMenu
	config := selectableProviderConfig(*menu)
	config.Primary.Model = providerconfig.Model{ID: selected.Model, Effort: selected.Effort}
	ini, err := prepareSnajpagentFullRoleConfig(config, selected.Address, lead.receipt.Snajpagent, menu)
	if err != nil {
		t.Fatal(err)
	}
	member := teamruntime.SnajpagentRosterMember{
		Selection: selected, AddID: lead.receipt.Request.Team.AddIDs[0],
		PackageRoot: installed.PairedWriter.PackageRoot, ConfigDigest: planDigest(string(ini)),
	}
	var authStat unix.Stat_t
	if err := unix.Stat(installed.AuthDirectory, &authStat); err != nil {
		t.Fatal(err)
	}
	auth := sessionview.ManagedAuthDirectory{Device: uint64(authStat.Dev), Inode: authStat.Ino}
	enrollmentOpens := 0
	enrollmentSamples := 0
	enrollmentState := EnrollmentValid
	installed.OpenSubscriptionEnrollment = func(ctx context.Context) (*SnajpagentEnrollmentPin, error) {
		enrollmentOpens++
		return &SnajpagentEnrollmentPin{Directory: auth, Recheck: context.Context.Err, Close: func() error { return nil },
			Sample: func(ctx context.Context) (EnrollmentState, error) {
				enrollmentSamples++
				if enrollmentSamples == 1 {
					timer := time.NewTimer(time.Second)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-ctx.Done():
						return EnrollmentUnknown, ctx.Err()
					}
				}
				return enrollmentState, ctx.Err()
			}}, ctx.Err()
	}
	owner := lead.custody.Owner
	owner.SessionID, owner.InstanceID = strings.Repeat("a", 32), strings.Repeat("b", 32)
	startup := sessionview.StartupAnchor{
		Sequence: 1, End: 560, SHA256: strings.Repeat("c", 64), ContextSHA256: strings.Repeat("d", 64),
	}
	proof := teamruntime.SnajpagentReadyMember{
		Caller: teamruntime.SnajpagentTeamCaller{Member: selected.Address,
			Session: lead.audience.handle.Conversation.Session, Incarnation: strings.Repeat("9", 64),
			Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}},
		Worker: supervisor.WorkerReceipt{Owner: owner}, Startup: &startup,
		WorkerRef: lead.custody.Worker,
	}
	room := &teamruntime.SnajpagentIRCRoom{
		State: "enabled", RosterRevision: 7, Generation: strings.Repeat("e", 32),
		SupervisorSHA256: inputdelivery.Digest(lead.custody.Supervisor.WorkerHost()),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: selected.Address, WorkerSHA256: inputdelivery.Digest(proof.WorkerRef),
			Session: owner.SessionID, Instance: owner.InstanceID}},
	}
	destination := snajpagentMemberDirectRef(proof)
	teamState := f.audience.receipt.UserStateRoot
	teams, err := teamruntime.NewStore(teamState, destination.Session.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	unlockTeam, err := teams.LockOperationShared(ctx, destination.Session.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockTeam()
	key := destination.Session.Incarnation + "/" + destination.Incarnation
	otherKey := destination.Session.Incarnation + "/" + strings.Repeat("8", 64)
	lockPath := filepath.Join(userstate.WorkspaceDirectory(teamState, "codex-teams", destination.Session.Workspace),
		fmt.Sprintf("%s.conversation-%x.lock", destination.Session.Slug, sha256.Sum256([]byte(key))))
	writeChecks := 0
	denyWrite := false
	team := &SnajpagentTeamScope{
		teams: teams, transition: lead.transition, runtime: lead.runtimeLock,
		config: SnajpagentTeamConfig{Scope: f.audience.receipt, AuthorityDir: f.config.AuthorityDir,
			PackageRoot: lead.custody.Spec.Descriptor.AppStorePath, Check: func(ctx context.Context, _ *os.File, write bool) error {
				if write {
					writeChecks++
					if denyWrite {
						return sessionlaunch.ErrHeld
					}
				}
				return ctx.Err()
			}},
		Custody: lead.custody,
		Roster:  &teamruntime.SnajpagentRoster{Revision: 7, RoomIRC: room, Members: []teamruntime.SnajpagentRosterMember{member}},
		admit: func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if scope != f.audience.receipt {
				t.Fatal("optional offer opened another receipt")
			}
			return SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
				DeletionHistorySHA256: lead.audience.deletionEpoch}, ctx.Err()
		},
	}
	roomCalls := 0
	roomRunning := true
	host := memberOfferRoomFixture{f.host, func(ctx context.Context, got hostcontroller.HostObservation, ready supervisor.Observation,
		uid uint32, request supervisor.IRCWireRequest,
	) (supervisor.IRCWireReply, error) {
		roomCalls++
		if got != fresh || ready != lead.custody.Supervisor || uid != lead.custody.Spec.WorkspaceUID ||
			request.Operation != supervisor.IRCRoomStatus || request.Host != ready.WorkerHost() || request.Generation != room.Generation {
			t.Fatalf("Room status lost exact request custody: %+v", request)
		}
		// A Whole Fork which starts taking its exclusive locks after the
		// optional Room Status cannot pass this selected member's lock.
		file, err := os.OpenFile(lockPath, os.O_RDWR, 0)
		if err != nil {
			t.Fatal("optional Status did not create its ordinary lock:", err)
		}
		defer file.Close()
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("Whole could take the selected conversation during optional Status: %v", err)
		}
		if info, err := file.Stat(); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("optional Status did not use the private conversation lock", err)
		}
		if !roomRunning {
			return supervisor.IRCWireReply{Outcome: "held"}, ctx.Err()
		}
		return supervisor.IRCWireReply{Outcome: "running"}, ctx.Err()
	}}
	state := sessionview.State{
		Sequence: startup.Sequence, End: startup.End, SHA256: startup.SHA256, Startup: startup,
		Provider: string(providerconfig.Gateway), Model: selected.Model, Effort: selected.Effort, AuthDirectory: auth,
	}
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
			initialInputFrame{"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", sessionview.DirectSubmitCapability, "receipts"}}); err != nil {
			return err
		}
		return w.closed()
	})
	client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close()
		awaitInitialInputPeer(t, done)
	}()
	sample, cancel := context.WithTimeout(ctx, snajpagentTeamReadTimeout)
	defer cancel()
	sampleOffer := func() string {
		// After host and STATE, the mounted request can have less than a
		// second available for this proof. The sample on POST takes a second.
		offerCtx, cancel := context.WithTimeout(sample, 1500*time.Millisecond)
		defer cancel()
		return snajpagentSampleMemberOffer(offerCtx, func(ctx context.Context) string {
			offer, checkDirectory := f.server.snajpagentMemberDirectOffer(ctx, host, team, proof, fresh, client, state, "selected")
			if offer != "" && !checkDirectory {
				t.Fatal("fixed offer must recheck the selected auth directory")
			}
			return offer
		})
	}
	// Let the first optional Status create the cold lock. Exclusivity at
	// the other session's identical incarnation key must not hide Send.
	unlockOtherSession, err := teams.LockConversation(ctx, "2026-12-19-independent", key)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockOtherSession()
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("selected lock unexpectedly present before the first offer", err)
	}
	menuChecks, fallbackChecks := 0, 0
	checkMenu, checkFallback := installed.CheckProviderMenu, installed.CheckNativeTeamFallback
	installed.CheckProviderMenu = func(ctx context.Context) error { menuChecks++; return checkMenu(ctx) }
	installed.CheckNativeTeamFallback = func(ctx context.Context) error { fallbackChecks++; return checkFallback(ctx) }
	got := sampleOffer()
	if enrollmentOpens != 0 || enrollmentSamples != 0 {
		t.Fatalf("idle fixed gateway offer contacted native enrollment: opens=%d samples=%d", enrollmentOpens, enrollmentSamples)
	}
	want := f.server.snajpagentMemberDirectSelection(team, proof, "selected", state)
	if got != want || roomCalls != 1 || writeChecks != 1 || menuChecks != 1 || fallbackChecks != 1 ||
		f.host.hostInspects.Load() != inspectBefore+1 || f.host.inspections.Load() != workerBefore+2 {
		t.Fatalf("offer = %t, room calls = %d, host inspections = %d, lead inspections = %d",
			got == want, roomCalls, f.host.hostInspects.Load()-inspectBefore, f.host.inspections.Load()-workerBefore)
	}
	response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	snapshot, ok := snajpagentActivitySnapshot(state, client.Identity(), "selected")
	if !ok {
		t.Fatal("idle fixture does not admit Activity")
	}
	f.server.publishSnajpagentMemberActivity(sample, response, teamActivity{Address: selected.Address, Snapshot: &snapshot},
		"0", got, "", context.Context.Err, nil)
	if response.Code != http.StatusOK || response.Result().Header.Get(snajpagentSendFrontierHeader) != want {
		t.Fatalf("Idle snapshot and exact offer did not publish: %d", response.Code)
	}
	response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.publishSnajpagentMemberActivity(sample, response, teamActivity{Address: selected.Address, Snapshot: &snapshot},
		"0", got, "", context.Context.Err, func(context.Context) bool { return false })
	if response.Code != http.StatusOK || response.Result().Header.Get(snajpagentSendFrontierHeader) != "" {
		t.Fatal("late offer withdrawal changed Activity or published a frontier")
	}

	// Whole keeps all its exact conversation locks while inspecting any
	// other member. The selected member still publishes matched Idle, but
	// cannot issue the optional status exchange that contends with it.
	unlockSelected, err := teams.LockConversation(ctx, destination.Session.Slug, key)
	if err != nil {
		t.Fatal(err)
	}
	unlockPeer, err := teams.LockConversation(ctx, destination.Session.Slug, otherKey)
	if err != nil {
		unlockSelected()
		t.Fatal(err)
	}
	blocked := sampleOffer()
	response = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	f.server.publishSnajpagentMemberActivity(sample, response, teamActivity{Address: selected.Address, Snapshot: &snapshot},
		"0", blocked, snajpagentTurnCountsExact, context.Context.Err, nil)
	unlockPeer()
	unlockSelected()
	if blocked != "" || roomCalls != 1 || response.Code != http.StatusOK ||
		response.Result().Header.Get(snajpagentSendFrontierHeader) != "" ||
		response.Result().Header.Get(snajpagentControllerAttachedHeader) != "0" ||
		response.Result().Header.Get(snajpagentTurnCountsHeader) != "1" || !strings.Contains(response.Body.String(), `"currentState":"idle"`) {
		t.Fatalf("contended Idle changed publication or reached the Room: status=%d, offer=%t, calls=%d, body=%s",
			response.Code, blocked != "", roomCalls, response.Body.String())
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if err := verifySnajpagentMemberOfferRoom(canceled, host, team, proof, fresh); !errors.Is(err, context.Canceled) || roomCalls != 1 {
		t.Fatalf("canceled offer reached Room Status: calls=%d, err=%v", roomCalls, err)
	}
	if got := sampleOffer(); got != want || roomCalls != 2 || f.host.hostInspects.Load() != inspectBefore+1 {
		t.Fatalf("released cohort withheld ordinary Send: offer=%t, calls=%d", got == want, roomCalls)
	}

	working := state
	working.Active, working.ActiveTurnID = true, strings.Repeat("f", 32)
	if offer, _ := f.server.snajpagentMemberDirectOffer(sample, host, team, proof, fresh, client, working, "selected"); offer != "" {
		t.Fatal("working peer received a Send offer")
	}
	changed := fresh
	changed.MainPID++
	if err := verifySnajpagentMemberOfferRoom(sample, host, team, proof, changed); err == nil {
		t.Fatal("Room status accepted a different supervisor")
	}
	room.State = "revoked"
	if err := verifySnajpagentMemberOfferRoom(sample, host, team, proof, fresh); err == nil || roomCalls != 2 {
		t.Fatal("Room withdrawal reached the native status exchange")
	}

	room.State = "enabled"
	crossed := state
	crossed.AuthDirectory.Inode++
	if offer, _ := f.server.snajpagentMemberDirectOffer(sample, host, team, proof, fresh, client, crossed, "selected"); offer != "" {
		t.Fatal("crossed auth directory received a Send offer")
	}
	roomRunning = false
	if offer := sampleOffer(); offer != "" || enrollmentOpens != 0 {
		t.Fatal("denied Room reached enrollment or advertised Send")
	}
	roomRunning = true

	t.Run("fresh member delivery and exact lookup", func(t *testing.T) {
		room.State = "enabled"
		unlock, err := teams.LockConversation(ctx, destination.Session.Slug, key)
		if err != nil {
			t.Fatal(err)
		}
		unlock = sync.OnceFunc(unlock)
		defer unlock()
		running, ready, _, err := observeSnajpagentHistoryOwner(ctx, f.host, team.Custody)
		if err != nil {
			t.Fatal(err)
		}
		services := f.server.snajpagentHistory.services.protected
		services.host = host
		transition, err := os.OpenFile(filepath.Join(teamState, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer transition.Close()
		if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		team.transition = transition
		store, err := team.Delivery(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.WithoutCancel(ctx))

		op := &snajpagentMemberDirect{server: f.server, team: team, proof: proof, running: running, ready: ready, member: member,
			request: snajpagentMemberDirectRequest{scope: "selected", selection: want}}
		pins, connections := 0, 0
		sequence, event, proofEvent := state.Sequence+1, "input_received", "input_received"
		outcome, proofState := backend.Accepted, inputdelivery.ManagedProofAccepted
		if terminal == sessionview.Rejected {
			sequence, event, proofEvent = 0, "stale direct input frontier", ""
			outcome, proofState = backend.NotSubmitted, inputdelivery.ManagedProofRefused
		}
		frontier := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		wire := snajpagentDirectFixture{deliveryClaimFixture: deliveryClaimFixture{claim: snajpagentDeliveryClaim{Owner: owner}},
			intent: snajpagentDirectIntent{Text: directHTTPText, Frontier: frontier}}
		var nativeDone <-chan error
		services.direct = &snajpagentDirectNative{}
		services.direct.pin = func(ctx context.Context, _, _ string, got ownerlaunch.Owner, _ string) (snajpagentDirectPin, error) {
			pins++
			if got != owner {
				return snajpagentDirectPin{}, sessionview.ErrIdentity
			}
			return snajpagentDirectPin{snapshot: ownerlaunch.JournalSnapshot{Owner: owner, Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
				initial: state, observe: func(ctx context.Context) (sessionview.State, error) { return state, ctx.Err() }, close: func() {}}, nil
		}
		services.direct.connect = func(ctx context.Context, _, _ string, got ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
			if got != owner {
				return nil, nil, sessionview.ErrIdentity
			}
			connections++
			fresh := connections == 1
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
					initialInputFrame{"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
						"features": []string{"observe", "control", sessionview.DirectSubmitCapability, "receipts"}}); err != nil {
					return err
				}
				if fresh {
					var err error
					wire, err = wire.acceptWebSubmit(w)
					if err != nil {
						return err
					}
					if err := w.reply(wire.reply(terminal, sequence, event)); err != nil {
						return err
					}
				} else if err := w.exchange(initialInputFrame{"type": "receipt", "id": wire.claim.RequestID},
					wire.reply(terminal, sequence, event)); err != nil {
					return err
				}
				return w.closed()
			})
			nativeDone = done
			client, err := sessionview.Dial(ctx, socket, proof.Caller.Owner)
			return client, context.Context.Err, err
		}
		request := backend.SendRequest{ClientUserMessageID: directHTTPBrowserID, Message: directHTTPText}
		op.request.selection = strings.Repeat("3", 64)
		reply, err := op.deliver(ctx, request)
		if err != nil || reply.Outcome != backend.NotSubmitted || enrollmentOpens != 0 || connections != 0 {
			t.Fatalf("stale offer reached native enrollment or delivery: outcome=%v err=%v", reply.Outcome, err)
		}
		attemptKey := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: destination.Session,
			Member: destination.Member, Conversation: destination.Incarnation, ExternalID: request.ClientUserMessageID}
		if _, err := store.Load(ctx, attemptKey); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("stale offer reserved a delivery: %v", err)
		}

		// The receipt check won the destination lock. The original can still
		// acquire it and issue with the same browser ID after the check returns.
		originalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		originalWaiting := make(chan struct{})
		originalLock := make(chan func(), 1)
		go func() {
			defer close(originalLock)
			close(originalWaiting)
			release, _ := teams.LockConversation(originalCtx, destination.Session.Slug, key)
			originalLock <- release
		}()
		defer func() {
			cancel()
			if release := <-originalLock; release != nil {
				release()
			}
		}()
		<-originalWaiting
		op.request.selection = want
		send := func(request backend.SendRequest) (backend.SendResult, string, error) {
			// The resolver creates a separate target for each HTTP request.
			attempt := *op
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			attempt.transport = newSnajpagentHistoryTransport(w)
			defer attempt.transport.abortUnfinished()
			attempt.request.http = httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
			attempt.request.lookup = request.Retry
			result, err := attempt.Send(ctx, attempt.identity, request)
			return result, w.Header().Get("X-Workspace-Member-Refusal"), err
		}
		retry := request
		retry.Retry = true
		checksBeforeRetry, roomBeforeRetry, pinsBeforeRetry := writeChecks, roomCalls, pins
		if got, marker, err := send(retry); err != nil || got.Outcome != backend.Unknown || marker != "" {
			t.Fatalf("receipt miss ahead of the original: outcome=%v marker=%q err=%v", got.Outcome, marker, err)
		}
		if _, err := store.Load(ctx, attemptKey); !errors.Is(err, inputdelivery.ErrNotFound) ||
			writeChecks != checksBeforeRetry || roomCalls != roomBeforeRetry || pins != pinsBeforeRetry ||
			connections != 0 || enrollmentOpens != 0 {
			t.Fatalf("receipt miss reached issue admission or created an attempt: %v", err)
		}
		unlock()
		if release := <-originalLock; release != nil {
			defer release()
		} else {
			t.Fatal("original did not acquire the destination lock")
		}

		leadBeforePOST, roomBeforePOST := f.host.inspections.Load(), roomCalls
		hostBeforePOST := f.host.hostInspects.Load()
		pinsBeforePOST := pins
		op.running, op.ready, _, err = observeSnajpagentHistoryOwner(ctx, f.host, team.Custody)
		if err != nil {
			t.Fatal(err)
		}
		op.request.selection = want
		reply, marker, err := send(request)
		if marker != "" {
			t.Fatalf("fresh request returned a lookup-only refusal marker: %q", marker)
		}
		if nativeDone != nil {
			awaitInitialInputPeer(t, nativeDone)
		}
		if err != nil || reply.Outcome != outcome ||
			(outcome == backend.Accepted && reply.Receipt.ClientUserMessageID != request.ClientUserMessageID) ||
			pins != pinsBeforePOST+1 || connections != 1 || roomCalls != roomBeforePOST+1 || enrollmentOpens != 1 || enrollmentSamples != 1 ||
			f.host.hostInspects.Load() != hostBeforePOST+1 || f.host.inspections.Load() != leadBeforePOST+1 {
			t.Fatalf("fresh member delivery: outcome=%v err=%v pins=%d connects=%d room=%d enrollment=%d", reply.Outcome, err, pins, connections, roomCalls, enrollmentSamples)
		}
		checks := writeChecks
		// Treat the original response as lost at the browser. The saved
		// attempt can be confirmed even after new delivery is barred.
		enrollmentState = EnrollmentAbsent
		denyWrite, room.State, request.Retry = true, "revoked", true
		reply, marker, err = send(request)
		awaitInitialInputPeer(t, nativeDone)
		wantMarker := ""
		if terminal == sessionview.Rejected {
			wantMarker = "1"
		}
		if marker != wantMarker {
			t.Fatalf("scoped terminal lookup marker = %q, want %q", marker, wantMarker)
		}
		if err != nil || reply.Outcome != outcome ||
			(outcome == backend.Accepted && reply.Receipt.ClientUserMessageID != request.ClientUserMessageID) ||
			pins != pinsBeforePOST+1 || connections != 2 || roomCalls != roomBeforePOST+1 || writeChecks != checks || enrollmentOpens != 1 || enrollmentSamples != 1 {
			t.Fatalf("exact passive lookup: outcome=%v err=%v pins=%d connects=%d room=%d", reply.Outcome, err, pins, connections, roomCalls)
		}
		row, err := store.Load(ctx, attemptKey)
		if err != nil || row.Claim == nil || row.Claim.RequestID != wire.claim.RequestID || !row.InputIssued ||
			row.InputProof.State != proofState || row.InputProof.Sequence != sequence || row.InputProof.Event != proofEvent {
			t.Fatalf("exact native terminal receipt did not remain on the attempt: %v", err)
		}
		request.Message += " with different text"
		if result, marker, err := send(request); err == nil || result.Outcome != backend.Unknown || marker != "" || connections != 2 {
			t.Fatalf("mismatched lookup: outcome=%v marker=%q err=%v connections=%d", result.Outcome, marker, err, connections)
		}
	})
}

func TestSnajpagentMemberDirectGatewayEnrollment(t *testing.T) {
	f := retainedFullComposerFixture(t)
	server := f.server
	installed := server.config.SnajpagentNew
	installed.CheckNativeTeam = context.Context.Err
	server.config.EnableInternalSnajpagentCreation = true
	server.config.snajpagentWebNew = nil
	server.composeInstalledSnajpagentWebNew()
	receipt, _, err := readSnajpagentLifecycleReceipt(f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	lead := newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{installedWeb: true}).Worker
	selected := receipt.Request.Team.Preset.Members[0]
	member := teamruntime.SnajpagentRosterMember{
		Selection:   selected,
		AddID:       receipt.Request.Team.AddIDs[0],
		PackageRoot: installed.PairedWriter.PackageRoot,
	}
	menu := installed.SelectionMenu
	config := selectableProviderConfig(*menu)
	config.Primary.Model = providerconfig.Model{ID: selected.Model, Effort: selected.Effort}
	ini, err := prepareSnajpagentFullRoleConfig(config, selected.Address, receipt.Snajpagent, menu)
	if err != nil {
		t.Fatal(err)
	}
	member.ConfigDigest = planDigest(string(ini))
	if member.ConfigDigest == lead.ConfigDigest {
		t.Fatal("fixture must bind the role independently of the lead")
	}
	auth := sessionview.ManagedAuthDirectory{Device: 1, Inode: 2}
	state := sessionview.State{
		Provider: string(providerconfig.Gateway), Model: selected.Model, Effort: selected.Effort, AuthDirectory: auth,
	}
	for _, tc := range []struct {
		name       string
		enrollment EnrollmentState
		allowed    bool
	}{
		{name: "valid", enrollment: EnrollmentValid, allowed: true},
		{name: "refresh due", enrollment: EnrollmentRefreshDue, allowed: true},
		{name: "expired", enrollment: EnrollmentExpired, allowed: true},
		{name: "absent", enrollment: EnrollmentAbsent},
		{name: "unknown", enrollment: EnrollmentUnknown},
		{name: "retained writer", enrollment: EnrollmentExpired},
		{name: "crossed role digest", enrollment: EnrollmentExpired},
		{name: "crossed role selection", enrollment: EnrollmentExpired},
		{name: "changed observed effort", enrollment: EnrollmentExpired},
		{name: "crossed directory", enrollment: EnrollmentExpired},
		{name: "unusable gateway key", enrollment: EnrollmentExpired},
		{name: "withdrawn menu", enrollment: EnrollmentExpired},
		{name: "subscription primary", enrollment: EnrollmentExpired},
		{name: "unsafe pin", enrollment: EnrollmentExpired},
		{name: "offer deadline", enrollment: EnrollmentExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalServices := *installed
			t.Cleanup(func() { *installed = originalServices })
			lead, receipt, member, state := lead, receipt, member, state
			asError := func(context.Context) error { return sessionlaunch.ErrHeld }
			recheck := context.Context.Err
			switch tc.name {
			case "retained writer":
				member.PackageRoot = installed.RetainedPairedWriter.PackageRoot
			case "crossed role digest":
				member.ConfigDigest = lead.ConfigDigest
			case "crossed role selection":
				member.Selection.Model = "other-fixture-model"
				state.Model = member.Selection.Model
			case "changed observed effort":
				state.Effort = "other-fixture-effort"
			case "crossed directory":
				state.AuthDirectory.Inode++
			case "unusable gateway key":
				key, err := os.ReadFile(config.GatewayKeyFile)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(config.GatewayKeyFile, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.WriteFile(config.GatewayKeyFile, key, 0600); err != nil {
						t.Error(err)
					}
				})
			case "withdrawn menu":
				installed.CheckProviderMenu = asError
			case "subscription primary":
				receipt.Request.Profile = providerconfig.Subscription
				state.Provider = string(providerconfig.Subscription)
			case "unsafe pin":
				recheck = asError
			}
			opens, samples, closes := 0, 0, 0
			installed.OpenSubscriptionEnrollment = func(ctx context.Context) (*SnajpagentEnrollmentPin, error) {
				opens++
				return &SnajpagentEnrollmentPin{Directory: auth, Recheck: recheck,
					Sample: func(ctx context.Context) (EnrollmentState, error) {
						samples++
						if tc.name == "offer deadline" {
							return EnrollmentUnknown, context.DeadlineExceeded
						}
						return tc.enrollment, ctx.Err()
					},
					Close: func() error { closes++; return nil },
				}, ctx.Err()
			}
			var pin *SnajpagentEnrollmentPin
			allowExpiry, err := server.proveSnajpagentMemberDirectGateway(lead, receipt, member, state)
			if !server.snajpagentNewTeamRouteAvailable(t.Context(), receipt.Snajpagent) {
				err = sessionlaunch.ErrHeld
			}
			if err == nil {
				pin, err = server.admitSnajpagentMemberDirectEnrollment(t.Context(), receipt, state, allowExpiry)
			}
			if (err == nil) != tc.allowed || (pin != nil) != tc.allowed {
				t.Fatalf("member enrollment = %v, pin = %t", err, pin != nil)
			}
			if pin != nil {
				if err := errors.Join(pin.check(t.Context()), pin.Close()); err != nil {
					t.Fatal(err)
				}
			}
			if opens != closes || samples > 1 || tc.allowed && samples != 1 {
				t.Fatalf("opened %d, sampled %d, closed %d", opens, samples, closes)
			}
		})
	}
}

func TestSnajpagentMemberDirectEvidence(t *testing.T) {
	root := agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-18-member",
		Incarnation: strings.Repeat("a", 64)}
	issuer := ownerlaunch.Owner{SessionID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32),
		BootID: "6c3244e2-d0ce-4a5b-9819-d84bdd0dab87", PID: 146, StartTicks: 10}
	target := agentbackend.ConversationRef{Session: root, Backend: snajpagentNewBackend,
		Member: "implementer0", Incarnation: strings.Repeat("d", 64), NativeID: issuer.SessionID}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: root, Member: target.Member,
		Conversation: target.Incarnation, ExternalID: "c18020bb-e140-4cc7-a236-2f8bd3d54e02"}
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: strings.Repeat("e", 64), ExpectedReceiptSHA256: strings.Repeat("f", 64)}
	delivery := snajpagentDirectDelivery{key: key, access: snajpagentDirectAccess{Owner: issuer}, admission: admission,
		bindingRevision: 7, intent: snajpagentDirectIntent{Recipient: target, Selection: strings.Repeat("1", 64),
			BrowserID: key.ExternalID, Text: "Synthetic selected member message",
			Frontier: sessionview.DirectWatermark{Sequence: 4, End: 560, SHA256: strings.Repeat("2", 64)}}}
	row := delivery.reservation(strings.Repeat("3", 32), 1)
	row.InputIssued = true
	native, err := delivery.directRequest(row, sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	row.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{Request: native, Scoped: true,
		Status: sessionview.Committed, Sequence: 5, Event: "input_received"}, native)
	if err != nil || row.Validate(root.Workspace) != nil {
		t.Fatalf("member attempt failed validation: %v", err)
	}
	t.Run("issued input distinct from a crossed or failed inventory", func(t *testing.T) {
		ctx, state := t.Context(), t.TempDir()
		if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(state, root.Workspace)), 0700); err != nil {
			t.Fatal(err)
		}
		store, err := inputdelivery.ProvisionManaged(ctx, state, inputdelivery.ManagedProvisionScope{
			WorkspaceName: "fixture", Workspace: root.Workspace, StoreVersion: 2,
		}, func(_ context.Context, run func() error) error { return run() },
			func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.WithoutCancel(ctx))
		reserved := delivery.reservation(row.Claim.RequestID, 1)
		save := func(before *inputdelivery.ManagedAttempt, value inputdelivery.ManagedAttempt) {
			t.Helper()
			if won, err := store.CAS(ctx, before, value, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !won {
				t.Fatalf("synthetic member attempt update: %v", err)
			}
		}
		save(nil, reserved)
		request := snajpagentProtectedSourceRequest{ref: target, owner: issuer}
		if err := requireSnajpagentMemberPublicInputs(ctx, store, request); err != nil {
			t.Fatalf("unissued reservation retired public display: %v", err)
		}
		issued := reserved
		issued.InputIssued = true
		save(&reserved, issued)
		if err := requireSnajpagentMemberPublicInputs(ctx, store, request); !errors.Is(err, errSnajpagentMemberDirectIssued) {
			t.Fatalf("exact member issue was not distinguished: %v", err)
		}
		request.owner.StartTicks++
		if err := requireSnajpagentMemberPublicInputs(ctx, store, request); !errors.Is(err, inputdelivery.ErrInvalid) ||
			errors.Is(err, errSnajpagentMemberDirectIssued) {
			t.Fatalf("crossed owner retired the display: %v", err)
		}
		request.owner = issuer
		request.ref.Incarnation = planDigest("different incarnation")
		if err := requireSnajpagentMemberPublicInputs(ctx, store, request); !errors.Is(err, inputdelivery.ErrInvalid) ||
			errors.Is(err, errSnajpagentMemberDirectIssued) {
			t.Fatalf("crossed conversation retired the display: %v", err)
		}
		local := delivery
		local.key.ExternalID = "c18020bb-e140-4cc7-a236-2f8bd3d54e05"
		local.intent.BrowserID = local.key.ExternalID
		reservedLocal := local.reservation(strings.Repeat("9", 32), 2)
		issuedLocal := reservedLocal
		issuedLocal.InputIssued = true
		save(nil, reservedLocal)
		save(&reservedLocal, issuedLocal)
		local.store, local.checkRead = store, context.Context.Err
		if err := saveSnajpagentIssuedNonissue(ctx, issuedLocal, local.save); err != nil {
			t.Fatal(err)
		}
		localRow, err := store.Load(ctx, local.key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snajpagentMemberDirectReceipt(localRow, target, issuer, admission); err == nil {
			t.Fatal("local nonissue decoded as a native receipt")
		}
	})
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: issuer, Sequence: 7, End: 880, SHA256: strings.Repeat("4", 64)}}
	writers := sessionlaunch.WriterContinuity{Owner: issuer, FirstOwner: issuer,
		Startup: &sessionview.StartupAnchor{Sequence: 1, End: 192, SHA256: strings.Repeat("5", 64), ContextSHA256: strings.Repeat("6", 64)},
		Intervals: []sessionlaunch.WriterInterval{{Owner: issuer, FromRevision: 5,
			Binding: session.BackendBinding{Revision: 7}, Outgoing: &seal}}}
	if got, ok := snajpagentMemberDirectInterval(row, writers, 7); !ok || got.Owner != issuer {
		t.Fatal("committed member input did not join its sealed journal")
	}
	if got, err := snajpagentMemberDirectReceipt(row, target, issuer, admission); err != nil || got.Request != native || got.Sequence != 5 {
		t.Fatalf("member receipt did not reproduce its original native request: %v", err)
	}
	sibling := target
	sibling.Member = "implementer1"
	if _, err := snajpagentMemberDirectReceipt(row, sibling, issuer, admission); err == nil {
		t.Fatal("member receipt admitted for a sibling")
	}
	changed := issuer
	changed.StartTicks++
	if _, err := snajpagentMemberDirectReceipt(row, target, changed, admission); err == nil {
		t.Fatal("member receipt admitted under a changed birth")
	}
	if _, ok := snajpagentMemberDirectInterval(row, writers, 4); ok {
		t.Fatal("member event admitted beyond the frozen cut")
	}
	row.Intent.BindingRevision = 8
	if _, ok := snajpagentMemberDirectInterval(row, writers, 7); ok {
		t.Fatal("member receipt admitted across a changed binding")
	}

	interval := &writers.Intervals[0]
	interval.Worker = supervisor.WorkerRequestRef{Member: target.Member, MemberIncarnation: target.Incarnation}
	interval.Binding = session.BackendBinding{Workspace: root.Workspace, Slug: root.Slug,
		SessionIncarnation: root.Incarnation, Backend: target.Backend, Revision: 7, CreationReceiptID: admission.ExpectedReceiptID,
		Conversations: []session.BackendConversation{{Address: target.Member, Incarnation: target.Incarnation, NativeID: issuer.SessionID, State: "ready"}}}
	dest := inputdelivery.ManagedIntakeDestination{Handle: agentbackend.ExecutionHandle{Conversation: target, Generation: issuer.InstanceID},
		ReceiptID: admission.ExpectedReceiptID, BindingRevision: 7, OwnerInstance: issuer.InstanceID}
	if !snajpagentIntakeMemberOutgoing(dest, writers) {
		t.Fatal("sealed archive did not match the original seat")
	}
	writers.Owner.InstanceID = strings.Repeat("9", 32)
	if !snajpagentIntakeMemberOutgoing(dest, writers) {
		t.Fatal("the original sealed seat did not match after replacement")
	}
	changedDest := dest
	changedDest.Handle.Conversation.Member = sibling.Member
	if snajpagentIntakeMemberOutgoing(changedDest, writers) {
		t.Fatal("the seal matched a different seat")
	}
	interval.Outgoing = nil
	if snajpagentIntakeMemberOutgoing(dest, writers) {
		t.Fatal("an unsealed member writer counted as retired")
	}
}

func TestSnajpagentMemberDirectHoldsRetainedWriter(t *testing.T) {
	ctx := t.Context()
	f := retainedFullComposerFixture(t)
	installed := f.server.config.SnajpagentNew
	installed.HoldPairedQueue = true
	scope := f.audience.receipt
	transition, err := os.OpenFile(filepath.Join(scope.UserStateRoot, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	runtime, err := session.LockRuntimeSharedContext(ctx, f.config.AuthorityDir, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	lock, err := runtime.DuplicateForChild()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	writeChecks := 0
	deletionEpoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: deletionEpoch}
	admit := func(ctx context.Context, _ SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		return admission, ctx.Err()
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		t.Fatal(err)
	}
	retained.directory.Close()
	admission.ExpectedReceiptID = retained.receipt.ReceiptID
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	member := teamruntime.SnajpagentRosterMember{Selection: teamruntime.MemberSpec{Address: "implementer0"}}
	team := &SnajpagentTeamScope{transition: transition, runtime: lock, admit: admit,
		Roster: &teamruntime.SnajpagentRoster{Members: []teamruntime.SnajpagentRosterMember{member}, RoomIRC: &teamruntime.SnajpagentIRCRoom{}},
		config: SnajpagentTeamConfig{Scope: scope, AuthorityDir: f.config.AuthorityDir,
			PackageRoot: installed.PairedWriter.PackageRoot, Check: func(ctx context.Context, _ *os.File, write bool) error {
				if write {
					writeChecks++
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}},
	}
	team.Custody.Spec.Descriptor.AppStorePath = installed.PairedWriter.PackageRoot
	team.Custody.Binding.Revision = 7
	store, err := team.Delivery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	proof := teamruntime.SnajpagentReadyMember{Caller: teamruntime.SnajpagentTeamCaller{
		Session: f.audience.handle.Conversation.Session, Member: member.Selection.Address, Incarnation: strings.Repeat("d", 64),
	}}
	proof.Worker.Owner = f.host.owner
	op := &snajpagentMemberDirect{server: f.server, team: team, proof: proof}
	if offer, _ := f.server.snajpagentMemberDirectOffer(ctx, nil, team, proof, hostcontroller.HostObservation{}, nil, sessionview.State{}, "scope"); offer != "" {
		t.Fatal("retained member published a Send offer")
	}
	id := "c18020bb-e140-4cc7-a236-2f8bd3d54e02"
	request := backend.SendRequest{ClientUserMessageID: id, Message: "Synthetic selected member message"}
	ref := snajpagentMemberDirectRef(proof)
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: id}
	staleOffer := f.server.snajpagentMemberDirectSelection(team, proof, "scope", sessionview.State{})
	for _, selector := range []string{strings.Repeat("1", 64), staleOffer} {
		op.request.selection = selector
		if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
			t.Fatalf("fresh request reached write admission: %v, %v", got.Outcome, err)
		}
		if _, err := store.Load(ctx, key); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("held member request reserved an attempt: %v", err)
		}
	}
	retry := request
	retry.Retry = true
	if got, err := op.deliver(ctx, retry); err != nil || got.Outcome != backend.Unknown {
		t.Fatalf("retained member receipt miss: outcome=%v err=%v", got.Outcome, err)
	}
	installed.HoldPairedQueue = false
	installed.RetainedPairedWriter = &SnajpagentPairedWriter{PackageRoot: team.config.PackageRoot}
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: "/qualified-writer"}
	if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
		t.Fatalf("own-writer serving released the retained member: %v, %v", got.Outcome, err)
	}
	team.Custody.Spec.Descriptor.AppStorePath, team.config.PackageRoot = installed.PairedWriter.PackageRoot, installed.PairedWriter.PackageRoot
	if writeChecks != 0 {
		t.Fatal("retained member reached fresh write admission")
	}
	if _, err := op.deliver(ctx, request); err == nil || writeChecks != 1 {
		t.Fatalf("qualified writer did not reach its existing write admission: %d, %v", writeChecks, err)
	}
	team.Custody.Spec.Descriptor.AppStorePath, team.config.PackageRoot = installed.RetainedPairedWriter.PackageRoot, installed.RetainedPairedWriter.PackageRoot
	original := snajpagentDirectDelivery{key: key, access: snajpagentDirectAccess{Owner: proof.Worker.Owner},
		admission: admission, bindingRevision: team.Custody.Binding.Revision,
		intent: snajpagentDirectIntent{Recipient: ref, BrowserID: id, Text: request.Message, Selection: op.request.selection,
			Frontier: sessionview.DirectWatermark{Sequence: 4, End: 560, SHA256: strings.Repeat("2", 64)}}}
	row := original.reservation(strings.Repeat("3", 32), 1)
	if won, err := store.CAS(ctx, nil, row, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !won {
		t.Fatalf("save existing unissued attempt: %v, %v", won, err)
	}
	request.Retry = true
	if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
		t.Fatalf("lookup of existing member attempt was held: %v, %v", got.Outcome, err)
	}
	op.request.selection = strings.Repeat("4", 64)
	if _, err := op.deliver(ctx, request); err == nil {
		t.Fatal("lookup reused an existing attempt under a different offer")
	}
	if got, err := store.Load(ctx, key); err != nil || got.Claim == nil || *got.Claim != *row.Claim || got.InputIssued {
		t.Fatalf("lookup changed the saved claim: %v", err)
	}
}
