package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type archiveFixture struct {
	*protectedHistoryFixture
	request  sessionlifecycle.ArchiveRequest
	access   snajpagentArchiveAccess
	services snajpagentArchiveServices
	admitted SnajpagentReceiptAdmission
	lead     sessionlaunch.LeadCustody
	state    sessionview.State
	bound    history.Watermark
	snapshot ownerlaunch.JournalSnapshot
	stopped  ownerlaunch.StoppedJournalSnapshot
	worker   supervisor.ManagedResumePredecessor
	journal  string

	withdrawArchive, withdrawRead                                                        context.CancelFunc
	beforeInspect, beforePage, finalState                                                func()
	readFailure                                                                          error
	lastTurnFailed, rowlessPage                                                          bool
	attached                                                                             bool
	confirmations, admissions, validated, current, ready, detached, observations, closed int
}

func TestSnajpagentArchiveSelectsNativePreflightAndRequiresOperator(t *testing.T) {
	fixture := newArchiveFixture(t)
	server, scope := fixture.server, fixture.audience.receipt
	summary, err := server.findLifecycleTracking(scope.Slug, "archive")
	if err != nil || summary.Schema != 8 {
		t.Fatal("managed tracking did not reach lifecycle admission", err)
	}
	target, err := lifecycleTargetIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.beginArchivePreparation(lifecycleOperation{
		Slug: scope.Slug, Kind: "archive", Options: lifecycleOperationOptions{Mode: "archived", TargetID: target},
	}); err != nil {
		t.Fatal(err)
	}
	if _, exists := server.archivePreparationFor(scope.Slug); exists {
		t.Fatal("managed Archive started the ordinary conversation repair")
	}
	response := httptest.NewRecorder()
	server.sessionAPI(response, httptest.NewRequest(http.MethodPost, "/api/sessions/"+scope.Slug+"/archive",
		strings.NewReader(`{"mode":"archived","targetId":"`+target+`"}`)))
	if response.Code != http.StatusForbidden {
		t.Fatalf("managed Archive without operator proof returned %d", response.Code)
	}
	if _, exists := server.operations[scope.Slug]; exists {
		t.Fatal("unproved operator published a lifecycle operation")
	}
}

func TestSnajpagentBrowserArchiveWorkerAdmission(t *testing.T) {
	fixture := newArchiveFixture(t, "/nix/store/"+strings.Repeat("b", 32)+"-paired-fixture")
	server, scope := fixture.server, fixture.audience.receipt
	allow := func(ctx context.Context) error { return ctx.Err() }
	server.config.SnajpagentNew = &SnajpagentNewServices{
		CheckOperator: allow, CheckHistoryPair: allow, CheckTeam: allow,
		PairedWriter: &SnajpagentPairedWriter{PackageRoot: fixture.lead.Spec.Descriptor.AppStorePath, Check: allow},
	}
	summary, err := server.findLifecycleTracking(scope.Slug, "archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Find(scope.Workspace, scope.Slug); err == nil {
		t.Fatal("ordinary tracking unexpectedly accepted the managed manifest")
	}
	var page pageData
	if !server.setSnajpagentLifecyclePage(t.Context(), &page, summary) {
		t.Fatal("eligible managed target did not offer Archive")
	}
	dir := t.TempDir()
	launch, done := filepath.Join(dir, "launch"), filepath.Join(dir, "done")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ARCHIVE_TEST_LAUNCH", launch)
	t.Setenv("ARCHIVE_TEST_DONE", done)
	t.Setenv("ARCHIVE_TEST_FIRST", "fail")
	for name, script := range map[string]string{
		"systemd-run": "#!/bin/sh\nset -eu\ntest \"$ARCHIVE_TEST_FIRST\" != fail\ntest ! -e \"$ARCHIVE_TEST_LAUNCH\"\nprintf '%s\\n' \"$@\" > \"$ARCHIVE_TEST_LAUNCH.tmp\"\nmv \"$ARCHIVE_TEST_LAUNCH.tmp\" \"$ARCHIVE_TEST_LAUNCH\"\n",
		"systemctl": "#!/bin/sh\nif test -f \"$ARCHIVE_TEST_DONE\"; then\n" +
			"  printf '%s\\n' LoadState=loaded ActiveState=active SubState=exited ExecMainCode=1 ExecMainStatus=0\n" +
			"elif test -f \"$ARCHIVE_TEST_LAUNCH\"; then\n  printf '%s\\n' LoadState=loaded ActiveState=active SubState=running\n" +
			"else\n  printf '%s\\n' LoadState=not-found\nfi\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	post := func(mode, target string) *httptest.ResponseRecorder {
		return postCreation(t, server, "/api/sessions/"+scope.Slug+"/archive",
			fmt.Sprintf(`{"mode":%q,"targetId":%q}`, mode, target), "application/json")
	}
	held := func(t *testing.T, response *httptest.ResponseRecorder, status int, reason string) {
		t.Helper()
		if response.Code != status || !strings.Contains(response.Body.String(), reason) {
			t.Fatalf("Archive hold = %d %s", response.Code, response.Body)
		}
		if _, exists, _ := server.captureLifecycleOperation(scope.Slug); exists {
			t.Fatal("refusal published an operation")
		}
		if _, err := os.Lstat(launch); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("refusal launched the Archive worker")
		}
	}
	t.Run("operator and target", func(t *testing.T) {
		services := server.config.SnajpagentNew
		services.CheckOperator = nil
		held(t, post("archived", page.LifecycleTargetID), http.StatusForbidden, "Request refused")
		services.CheckOperator = allow
		held(t, post("complete", page.LifecycleTargetID), http.StatusConflict, "schema 8")
		held(t, post("archived", strings.Repeat("f", 64)), http.StatusConflict, "changed")
	})
	t.Run("conflicting journal", func(t *testing.T) {
		dir := filepath.Join(scope.Workspace, "worktrees", ".locks")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		journal := filepath.Join(dir, scope.Slug+".revive.json")
		if err := os.WriteFile(journal, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(journal); err != nil {
				t.Error(err)
			}
		})
		held(t, post("archived", page.LifecycleTargetID), http.StatusConflict, "revive is already in progress")
	})
	t.Run("reservations and bindings", func(t *testing.T) {
		providerTestCatalog(t, new(Server), "http://127.0.0.1:1")
		catalog, _, err := server.providerState()
		if err != nil {
			t.Fatal(err)
		}
		path, err := codexproviders.StatePath(scope.UserStateRoot, scope.WorkspaceName)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		})
		state := codexproviders.State{Schema: 4, Workspace: scope.WorkspaceName, Root: scope.Workspace,
			Socket: server.config.CodexSocket, Active: "pool", BindingRevision: 1,
			Bindings: map[string]codexproviders.SessionBinding{}, Workers: map[string]codexproviders.WorkerSelection{}}
		for _, strategy := range []string{"", "scoped-v1"} {
			state.Operation = &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
				Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "preparing",
				Strategy: strategy, Blockers: []string{}}
			if strategy != "" {
				state.Operation.Session = scope.Slug
				state.Operation.Sessions = []string{scope.Slug}
				state.Operation.Roots = map[string]string{scope.Slug: "fixture-codex-root"}
			}
			writeWorkerReaderJSON(t, path, state)
			held(t, post("archived", page.LifecycleTargetID), http.StatusConflict, "provider transition is reserved")
		}
		state.Operation = nil
		state.Bindings[scope.Slug] = codexproviders.SessionBinding{RootThreadID: "original-root",
			Incarnation: strings.Repeat("b", 64), Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{
				"original-root": {Member: "lead", ThreadID: "child", Provider: "openai",
					OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)},
			}}
		writeWorkerReaderJSON(t, path, state)
		held(t, post("archived", page.LifecycleTargetID), http.StatusConflict, "retained binding has no marked manifest")
	})
	t.Run("worker rechecks profile and target", func(t *testing.T) {
		options := lifecycleOperationOptions{Mode: "archived", TargetID: page.LifecycleTargetID}
		identity := server.hostProfile
		server.hostProfile = hostProfileIdentity{}
		err := server.executeLifecycleOperation(t.Context(), time.Second, scope.Slug, "archive", nil, options)
		server.hostProfile = identity
		if err == nil || !strings.Contains(err.Error(), "superseded workspace package") {
			t.Fatalf("worker profile drift: %v", err)
		}
		options.TargetID = strings.Repeat("f", 64)
		var changed *lifecycleTargetChangedError
		if err := server.executeLifecycleOperation(t.Context(), time.Second, scope.Slug, "archive", nil, options); !errors.As(err, &changed) {
			t.Fatalf("worker target drift: %v", err)
		}
		if _, err := os.Lstat(launch); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("worker dispatched after admission drift")
		}
	})

	response := post("archived", page.LifecycleTargetID)
	var accepted lifecycleOperation
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &accepted) != nil ||
		accepted.ReceiptID == "" || accepted.Options.JournalID == "" || !accepted.Managed || accepted.State != "running" {
		t.Fatalf("mounted managed Archive = %d %s", response.Code, response.Body)
	}
	server.operationWG.Wait()
	failed, exists, _ := server.captureLifecycleOperation(scope.Slug)
	if !exists || failed.State != "failed" || failed.ReceiptID != accepted.ReceiptID {
		t.Fatal("expected a retryable launch failure")
	}
	t.Setenv("ARCHIVE_TEST_FIRST", "retry")
	retry := func(receipt string) *httptest.ResponseRecorder {
		return postCreation(t, server, "/api/sessions/"+scope.Slug+"/operation/retry",
			fmt.Sprintf(`{"receiptId":%q,"journalId":%q}`, receipt, failed.Options.JournalID), "application/json")
	}
	if stale := retry(strings.Repeat("a", 64)); stale.Code != http.StatusConflict {
		t.Fatalf("stale archive retry = %d %s", stale.Code, stale.Body)
	}
	server.config.SnajpagentNew.CheckOperator = nil
	if denied := retry(failed.ReceiptID); denied.Code != http.StatusForbidden {
		t.Fatalf("unauthorized archive retry = %d %s", denied.Code, denied.Body)
	}
	server.config.SnajpagentNew.CheckOperator = allow
	response = retry(failed.ReceiptID)
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &accepted) != nil ||
		accepted.ReceiptID != failed.ReceiptID || accepted.Options.JournalID != failed.Options.JournalID ||
		accepted.Attempt != failed.Attempt+1 || !accepted.Managed {
		t.Fatalf("managed archive retry = %d %s", response.Code, response.Body)
	}
	deadline := time.Now().Add(3 * time.Second)
	var command []byte
	for {
		command, err = os.ReadFile(launch)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			current, _, _ := server.captureLifecycleOperation(scope.Slug)
			t.Fatalf("accepted Archive did not dispatch: %v, %s", err, current.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := []string{"--", filepath.Join(fixture.lead.Spec.Descriptor.AppStorePath, "bin", "dev-session"),
		"archive", scope.Slug, "--as-is", "--portal-authorized", "--portal-operation-id", accepted.Options.JournalID}
	if !strings.HasSuffix(string(command), strings.Join(want, "\n")+"\n") ||
		!strings.Contains(string(command), "--unit="+archiveUnit(accepted)+"\n") {
		t.Fatalf("incorrect supervised Archive dispatch: %s", command)
	}
	fixture.request.OperationID = accepted.Options.JournalID
	writeTerminalSnajpagentArchiveFixture(t, fixture, true)
	if err := os.WriteFile(done, nil, 0600); err != nil {
		t.Fatal(err)
	}
	server.operationWG.Wait()
	finished, ok, _ := server.captureLifecycleOperation(scope.Slug)
	if !ok || finished.ReceiptID != accepted.ReceiptID || finished.State != "complete" {
		t.Fatalf("managed Archive terminal receipt = %+v", finished)
	}
	stored, err := server.operationStore.loadReadOnly()
	if err != nil || stored[scope.Slug].ReceiptID != accepted.ReceiptID || stored[scope.Slug].State != "complete" {
		t.Fatalf("managed Archive terminal receipt was not persisted: %v", err)
	}
	archived, err := server.findLifecycleTracking(scope.Slug, "archive")
	if err != nil || !archived.Archived || archived.ArchiveOperationID != accepted.Options.JournalID {
		t.Fatalf("managed Archive terminal tracking = %+v, %v", archived, err)
	}
	if _, exists := server.archivePreparationFor(scope.Slug); exists {
		t.Fatal("managed Archive used ordinary Codex preparation")
	}
	heldAgain := post("archived", accepted.Options.TargetID)
	if heldAgain.Code != http.StatusConflict {
		t.Fatalf("archived target accepted another Archive = %d", heldAgain.Code)
	}
}

func TestSnajpagentProtectedLifecyclePageRequiresOperatorAndSoleLead(t *testing.T) {
	fixture := newArchiveFixture(t)
	config, scope := fixture.server.config, fixture.audience.receipt
	allow := func(ctx context.Context) error { return ctx.Err() }
	services := SnajpagentNewServices{CheckHistoryPair: allow, CheckTeam: allow}
	config.SnajpagentNew = &services
	server := &Server{config: config, templates: fixture.server.templates}
	tracking, err := server.findLifecycleTracking(scope.Slug, "archive")
	if err != nil {
		t.Fatal(err)
	}
	page := pageData{ProtectedLead: true, ProtectedNavigation: true, ProtectedSend: true,
		Session: &session.Summary{Manifest: session.Manifest{Slug: scope.Slug}}}
	if server.setSnajpagentLifecyclePage(t.Context(), &page, tracking) {
		t.Fatal("offered protected lifecycle controls without operator proof")
	}
	response := httptest.NewRecorder()
	server.render(response, "session", page)
	if body := response.Body.String(); strings.Contains(body, `id="session-actions"`) ||
		strings.Contains(body, `id="fork-disabled-reason"`) {
		t.Fatal("offered a protected session action without operator proof")
	}
	services.CheckOperator = allow
	if !server.setSnajpagentLifecyclePage(t.Context(), &page, tracking) || page.LifecycleTargetID == "" {
		t.Fatal("did not offer lifecycle controls for the proved native lead")
	}
	for _, view := range []struct {
		name                                          string
		lifecycleOnly, archived, noNavigation, noSend bool
		wantForkHint                                  bool
	}{
		{name: "live", wantForkHint: true},
		{name: "lifecycle-only", lifecycleOnly: true},
		{name: "archived", archived: true},
		{name: "no navigation", noNavigation: true},
		{name: "read-only", noSend: true},
	} {
		page.LifecycleOnly = view.lifecycleOnly
		page.Session.Archived = view.archived
		page.ProtectedNavigation = !view.noNavigation
		page.ProtectedSend = !view.noSend
		page.PendingLifecycle = ""
		if view.lifecycleOnly {
			page.PendingLifecycle = "archive"
		}
		response := httptest.NewRecorder()
		server.render(response, "session", page)
		body := response.Body.String()
		_, archiveButton, found := strings.Cut(body, `<button id="archive-session-open"`)
		attributes, _, _ := strings.Cut(archiveButton, ">")
		if !found || !strings.Contains(attributes, " disabled") || strings.Contains(attributes, " hidden") != view.archived {
			t.Errorf("protected Archive has incorrect initial visibility or state on %s view", view.name)
		}
		for _, control := range []string{`data-protected-lifecycle`, `id="archive-session-form"`, `id="revive-session-form"`,
			`id="delete-session-form"`, `id="lifecycle-operation-status"`, `Force deletion of dirty worktrees`} {
			if !strings.Contains(body, control) {
				t.Errorf("protected page is missing %q", control)
			}
		}
		_, actions, _ := strings.Cut(body, `<nav id="session-actions"`)
		menu, _, _ := strings.Cut(actions, "</nav>")
		const forkLabel = `<span class="rail-label">Fork session</span>`
		if view.wantForkHint {
			if strings.Count(menu, forkLabel) != 1 ||
				!strings.Contains(menu, `<button type="button" class="quiet" disabled aria-describedby="fork-disabled-reason">`) ||
				!strings.Contains(menu, `<small id="fork-disabled-reason" class="muted">This conversation can’t be forked in its current state.</small>`) {
				t.Error("live protected menu must explain why Fork is disabled")
			}
		} else if strings.Contains(body, forkLabel) || strings.Contains(body, `id="fork-disabled-reason"`) {
			t.Errorf("protected %s view rendered a disabled Fork row", view.name)
		}
		for _, action := range []string{`id="fork-open"`, `id="fork-dialog"`, `id="fork-form"`} {
			if strings.Contains(body, action) {
				t.Errorf("protected %s view rendered an active Fork control %s", view.name, action)
			}
		}
		if strings.Contains(body, fixture.lead.Owner.SessionID) || strings.Contains(body, "or an active Codex turn") ||
			strings.Contains(body, `id="transcript"`) == view.lifecycleOnly {
			t.Fatalf("protected %s view rendered private, incompatible or unfenced content", view.name)
		}
	}
	roster := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
	if err := os.MkdirAll(filepath.Dir(roster), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roster, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if server.setSnajpagentLifecyclePage(t.Context(), &pageData{}, tracking) {
		t.Fatal("offered lifecycle controls with unproved Team custody")
	}
}

func newArchiveFixture(t *testing.T, launchApp ...string) *archiveFixture {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	if len(launchApp) == 1 {
		peer.launchAppStorePath = launchApp[0]
	}
	return newArchiveFixtureWithPeer(t, peer, 1)
}

func newArchiveFixtureWithPeer(t *testing.T, peer *snajpagentCompositionPeer, storeVersion int) *archiveFixture {
	t.Helper()
	return newArchiveFixtureForHistory(t, newProtectedHistoryFixtureWithPeer(t, false, false, true, peer, "fixture-gateway"), storeVersion)
}

func newArchiveFixtureForHistory(t *testing.T, historyFixture *protectedHistoryFixture, storeVersion int) *archiveFixture {
	t.Helper()
	f := &archiveFixture{protectedHistoryFixture: historyFixture}
	s, scope := f.server, f.audience.receipt
	receipt, raw, err := s.readSnajpagentCreationReceipt(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	f.admitted = SnajpagentReceiptAdmission{DeletionHistorySHA256: receipt.DeletionHistorySHA256,
		ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw))}
	f.access.read = func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		f.admissions++
		if selected != scope {
			t.Fatal("used another retained receipt scope")
		}
		return f.admitted, ctx.Err()
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	f.lead, err = OpenSnajpagentReadyLead(t.Context(), scope, binding, f.access.read)
	if err != nil {
		t.Fatal("open retained lead:", err)
	}
	facts, err := ReadSnajpagentReceipt(t.Context(), scope, f.access.read)
	if err != nil {
		t.Fatal(err)
	}
	f.request = sessionlifecycle.ArchiveRequest{OperationID: planDigest("confirmed archive"), Mode: "archived", Creation: facts.Creation}
	f.access.target, err = (sessionlifecycle.Retained{Binding: binding, Descriptor: f.lead.Spec.Descriptor,
		Invocation: f.lead.Running.InvocationRef}).Target()
	if err != nil {
		t.Fatal(err)
	}
	f.access.archiveLifetime, f.withdrawArchive = context.WithCancel(t.Context())
	f.access.readLifetime, f.withdrawRead = context.WithCancel(t.Context())
	t.Cleanup(f.withdrawArchive)
	t.Cleanup(f.withdrawRead)
	original, confirmed := f.access.target, f.request
	f.access.confirm = func(ctx context.Context, request sessionlifecycle.ArchiveRequest, target sessionlifecycle.StopTarget, locks snajpagentArchiveLocks) error {
		f.confirmations++
		if request != confirmed || target != original || locks != f.access.locks {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	f.bound = history.Watermark{Sequence: f.initialSeq + 128, End: 4096, SHA256: planDigest("archive idle cut")}
	f.state = sessionview.State{Sequence: f.bound.Sequence, End: f.bound.End, SHA256: f.bound.SHA256,
		ManagedNewOffV1: true, Provider: "codex-lb", ActiveGoals: sessionview.ActiveGoals{
			Owner:           sessionview.Identity{SessionID: f.lead.Owner.SessionID, InstanceID: f.lead.Owner.InstanceID},
			GoalSetRevision: f.initialSeq,
		}}
	dotdir := filepath.Join(f.lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	directory := filepath.Join(dotdir, "sessions", f.lead.Owner.SessionID)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	f.journal = filepath.Join(directory, "journal.bin")
	if err := os.WriteFile(f.journal, make([]byte, f.bound.End), 0600); err != nil {
		t.Fatal(err)
	}
	identity := func(path string) ownerlaunch.JournalFileID {
		t.Helper()
		var value unix.Stat_t
		if err := unix.Lstat(path, &value); err != nil {
			t.Fatal(err)
		}
		return ownerlaunch.JournalFileID{Device: value.Dev, Inode: value.Ino}
	}
	f.snapshot = ownerlaunch.JournalSnapshot{Dotdir: dotdir, Executable: filepath.Join(s.config.PackageRoot, "bin", "snajpagent"),
		Owner: f.lead.Owner, Directory: identity(directory), Journal: identity(f.journal),
		Sequence: f.bound.Sequence, End: f.bound.End, SHA256: f.bound.SHA256}
	lock := filepath.Join(directory, "lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.stopped = ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: f.snapshot, Lock: identity(lock)}
	var finalChecks int
	authDirectory := filepath.Join(f.lead.Spec.InstanceDirectory, "members", "lead", "dotdir", "auth")
	if err := os.MkdirAll(authDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	predecessorHost := f.lead.Supervisor
	// The composition fixture uses a temporary package directory. The
	// production projection has already qualified a Nix store application.
	predecessorHost.Descriptor.AppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	f.services = snajpagentArchiveServices{
		host: archiveFixtureHost{f: f, t: t}, hostRoot: f.config.SnajpagentHistory.HostStateRoot,
		gateway: "fixture-gateway", authDirectory: authDirectory, storeVersion: storeVersion,
		launch: func(instance string, host supervisor.Observation, ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner,
			executable, auth string,
		) (supervisor.WorkerLaunchProjection, error) {
			if instance != f.lead.Spec.InstanceDirectory || host != f.lead.Supervisor || ref != f.lead.Worker ||
				owner != f.lead.Owner || executable != filepath.Join(f.lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent") ||
				auth != authDirectory {
				t.Fatal("archive projected another worker launch")
			}
			predecessor := supervisor.ManagedResumePredecessor{Host: predecessorHost, Worker: ref,
				EnvironmentDigest: strings.Repeat("d", 64)}
			return supervisor.WorkerLaunchProjection{Request: f.lead.Spec.Worker,
				Native: ownerlaunch.Request{AuthDirectory: authDirectory}, Predecessor: predecessor}, nil
		},
		detached: func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner) error {
			f.detached++
			if f.detached == 2 {
				finalChecks = f.confirmations
			}
			if dotdir != f.snapshot.Dotdir || executable != f.snapshot.Executable || owner != f.snapshot.Owner {
				t.Fatal("detached checked another native owner")
			}
			if f.attached {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
		open: func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
			f.opens.Add(1)
			want := snajpagentProtectedSourceRequest{dotdir: f.snapshot.Dotdir, executable: f.snapshot.Executable,
				cgroup: f.lead.Running.ControlGroup, owner: f.snapshot.Owner, ref: f.audience.handle.Conversation,
				policyRevision: "protected-pairs-v1", initialID: f.initialID, initialSequence: f.initialSeq, paging: true,
				turns: f.services.turns, startup: f.state.Startup}
			if want.startup.Valid() {
				want.initialID, want.initialSequence = "", 0
			}
			if fork := receipt.Request.Fork; fork != nil {
				origin, err := snajpagentForkPageOrigin(*fork)
				if err != nil {
					t.Fatal(err)
				}
				want.initialID, want.initialSequence, want.fork = "", 0, &origin
			}
			if pool == nil || !reflect.DeepEqual(req, want) {
				t.Fatal("did not pin the original protected paging scope")
			}
			return snajpagentPinnedHistory{
				bound: f.bound, snapshot: f.snapshot, recheck: context.Context.Err, close: func() { f.closed++ },
				observe: func(ctx context.Context) (sessionview.State, error) {
					f.observations++
					if f.observations == 2 {
						if f.detached != 2 || f.confirmations != finalChecks {
							t.Fatal("final state was sampled before detach or after a waiting admission check")
						}
						if f.finalState != nil {
							f.finalState()
						}
					}
					return f.state, ctx.Err()
				},
				source: protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
					f.reads.Add(1)
					if req.Target != want.ref || req.Watermark != f.bound || req.Before != f.bound.Sequence+1 {
						t.Fatal("did not read one exact Newest")
					}
					if f.beforePage != nil {
						f.beforePage()
					}
					if f.readFailure != nil {
						return history.NativePage{}, f.readFailure
					}
					page := history.NativePage{Target: req.Target, Watermark: req.Watermark, LastTurnFailed: f.lastTurnFailed}
					if !f.rowlessPage && want.startup.Sequence != f.bound.Sequence {
						page.Rows = []history.Row{
							{ID: "original-input", Role: "user", Text: "[masked]"},
							{ID: "reply", Role: "assistant", Text: "[masked]"},
						}
					}
					return page, ctx.Err()
				}),
			}, ctx.Err()
		},
		snapshot: func(ctx context.Context, snapshot ownerlaunch.JournalSnapshot, group string) (ownerlaunch.StoppedJournalSnapshot, error) {
			if snapshot != f.snapshot || group != f.lead.Running.ControlGroup {
				t.Fatal("captured another stopped journal source")
			}
			return f.stopped, ctx.Err()
		},
	}
	if err := provisionSnajpagentArchiveFixture(t.Context(), s, f.services.storeVersion); err != nil {
		t.Fatal(err)
	}
	f.worker = supervisor.ManagedResumePredecessor{Host: predecessorHost, Worker: f.lead.Worker,
		EnvironmentDigest: strings.Repeat("d", 64)}
	return f
}

func provisionSnajpagentArchiveFixture(ctx context.Context, s *Server, storeVersion int) (err error) {
	config := s.config
	transition, release, err := s.acquireTransitionContext(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(config.UserStateRoot, config.Workspace)), 0700); err != nil {
		return err
	}
	scope := inputdelivery.ManagedProvisionScope{
		WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: storeVersion,
	}
	store, err := inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, scope,
		func(ctx context.Context, run func() error) error {
			if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
				return err
			}
			return run()
		}, func(ctx context.Context, current inputdelivery.ManagedProvisionScope) error {
			if current != scope {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
	if err != nil {
		return err
	}
	return store.Close(context.WithoutCancel(ctx))
}

type archiveFixtureHost struct {
	f *archiveFixture
	t *testing.T
}

func (p archiveFixtureHost) ValidateRequest(d supervisor.Descriptor, ref hostcontroller.RequestRef) error {
	f := p.f
	f.validated++
	f.checkStoreClosed(p.t)
	if d != f.lead.Spec.Descriptor || ref != f.lead.Host {
		return sessionlaunch.ErrHeld
	}
	return f.host.ValidateRequest(d, ref)
}

func (p archiveFixtureHost) InspectCurrent(ctx context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	f := p.f
	f.current++
	if ref != f.lead.Running.InvocationRef {
		return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
	}
	if f.beforeInspect != nil {
		f.beforeInspect()
	}
	return f.host.Inspect(ctx, ref.RequestRef)
}

func (p archiveFixtureHost) ObserveReady(ctx context.Context, d supervisor.Descriptor, fresh hostcontroller.HostObservation,
	socket string, uid uint32,
) (supervisor.Observation, error) {
	f := p.f
	f.ready++
	if socket != filepath.Join(f.lead.Spec.InstanceDirectory, "control.sock") || uid != f.lead.Spec.WorkspaceUID {
		return supervisor.Observation{}, sessionlaunch.ErrHeld
	}
	return f.host.ObserveReady(ctx, d, fresh, socket, uid)
}

func (p archiveFixtureHost) ExchangeWorker(ctx context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation,
	uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	return p.f.host.ExchangeWorker(ctx, fresh, ready, uid, op, ref)
}

func (f *archiveFixture) checkStoreClosed(t *testing.T) {
	t.Helper()
	scope := f.audience.receipt
	path := inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace)
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		target, _ := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if target == path || strings.HasPrefix(target, path+"-") {
			t.Fatal("native sample began with a borrowed store handle open")
		}
	}
}

func (f *archiveFixture) lock(t *testing.T) {
	t.Helper()
	ctx, s := t.Context(), f.server
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	borrow := func(lock *session.RuntimeLock, err error) *os.File {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lock.Close() })
		file, err := lock.DuplicateForChild()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	scope := f.audience.receipt
	f.access.locks = snajpagentArchiveLocks{transition: transition,
		creation: borrow(session.LockCreation(s.config.AuthorityDir, scope.Slug)),
		runtime:  borrow(session.LockRuntimeExclusive(s.config.AuthorityDir, scope.Slug))}
}

func (f *archiveFixture) runtimeLockName(suffix string) string {
	return filepath.Join(f.server.config.AuthorityDir, f.audience.receipt.Slug+suffix)
}

func tryArchiveLock(t *testing.T, path string, mode int, blocked bool) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
	if blocked && !errors.Is(err, unix.EWOULDBLOCK) || !blocked && err != nil {
		t.Fatalf("unexpected lock contention at %s: %v", filepath.Base(path), err)
	}
}

func (f *archiveFixture) preflight(t *testing.T) error {
	t.Helper()
	_, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services)
	return err
}

func (f *archiveFixture) direct(t *testing.T, count int, change func(int, *inputdelivery.ManagedAttempt, *sessionview.DirectReceipt)) {
	t.Helper()
	ctx, scope := t.Context(), f.audience.receipt
	store, err := inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot,
		inputdelivery.ManagedProvisionScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace},
		func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(context.WithoutCancel(ctx)); err != nil {
			t.Fatal(err)
		}
	}()
	for i := range count {
		ref := f.audience.handle.Conversation
		browser := fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1)
		id := fmt.Sprintf("%032x", i+10)
		frontier := sessionview.DirectWatermark{Sequence: f.initialSeq + uint64(i+1), End: 512, SHA256: planDigest(browser)}
		intent := snajpagentDirectIntent{Recipient: ref, BrowserID: browser, Text: "fixture direct text",
			Selection: planDigest("fixture selection"), Frontier: frontier}
		key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: browser}
		delivery := snajpagentDirectDelivery{intent: intent, key: key, admission: f.admitted,
			access: snajpagentDirectAccess{Owner: f.lead.Owner}}
		row := delivery.reservation(id, directFixtureGeneration)
		owner := sessionview.Identity{SessionID: f.lead.Owner.SessionID, InstanceID: f.lead.Owner.InstanceID}
		request, err := sessionview.NewDirectRequest(owner, id, directFixtureGeneration, frontier, intent.Text)
		if err != nil {
			t.Fatal(err)
		}
		receipt := sessionview.DirectReceipt{Request: request, Scoped: true, Status: sessionview.Committed,
			Sequence: frontier.Sequence + 1, Event: "input_received"}
		if change != nil {
			change(i, &row, &receipt)
		}
		save := func(previous *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
			t.Helper()
			if ok, err := store.CAS(ctx, previous, next, func(context.Context, inputdelivery.ManagedAttempt) error { return nil }); !ok || err != nil {
				t.Fatalf("seed direct row %d: %v, %v", i, ok, err)
			}
		}
		retired := row.Retired
		row.Retired = false
		save(nil, row)
		if receipt.Status == "" {
			continue
		}
		issued := row
		issued.InputIssued = true
		save(&row, issued)
		proof, err := snajpagentDirectProof(receipt, receipt.Request)
		if err != nil {
			t.Fatal(err)
		}
		terminal := issued
		terminal.InputProof = proof
		save(&issued, terminal)
		if retired {
			next := terminal
			next.Retired = true
			save(&terminal, next)
		}
	}
}

func (f *archiveFixture) writeStop(t *testing.T, outcome stop.TerminalKind, mutate func(*stop.Intent)) {
	t.Helper()
	final := stop.Bound(f.bound)
	before := stop.Bound{Sequence: final.Sequence - 3, End: final.End - 48, SHA256: planDigest("before stop")}
	owner := f.state.ActiveGoals.Owner
	target := stop.Target{Execution: f.audience.handle, OriginalRoot: owner.SessionID, BindingRevision: 3, Owner: f.lead.Owner}
	turn := strings.Repeat("a", 32)
	intent := stop.Intent{
		Schema: 1, Target: target, OperationID: strings.Repeat("b", 32), PauseID: strings.Repeat("c", 32), CancelID: strings.Repeat("d", 32),
		Initial: before, FinalIdle: final,
		Goals:    sessionview.ActiveGoals{Owner: owner, TurnID: turn, GoalSetRevision: f.state.ActiveGoals.GoalSetRevision},
		Terminal: stop.Terminal{TurnID: turn, Kind: outcome, Sequence: before.Sequence + 2, Through: final},
	}
	intent.Pause = stop.PauseStage{Stage: stop.Resolved, Receipt: sessionview.GoalPauseReceipt{
		Request: sessionview.GoalPauseRequest{Owner: owner, RequestID: intent.PauseID, TurnID: turn, GoalSetRevision: intent.Goals.GoalSetRevision},
		Status:  sessionview.Noop, Watermark: before, GoalSetRevision: intent.Goals.GoalSetRevision}}
	intent.Cancel = stop.CancelStage{From: before, Stage: stop.Resolved, Receipt: sessionview.TurnReceipt{
		Request:   sessionview.TurnRequest{Owner: owner, RequestID: intent.CancelID, TurnID: turn},
		Operation: sessionview.TurnCancel,
		Receipt: sessionview.Receipt{RequestID: intent.CancelID, Status: sessionview.Committed,
			Sequence: before.Sequence + 1, Event: "turn_cancel_requested"}}}
	if outcome == stop.TurnInterrupted {
		intent.Terminal.Origin, intent.Terminal.Reason = "user", "cancelled"
	}
	if mutate != nil {
		mutate(&intent)
	}
	store := stop.Store{Root: f.audience.receipt.UserStateRoot}
	ref := f.audience.handle.Conversation
	dir, err := store.RetainedDirectory(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load(ref); err != nil || got != intent {
		t.Fatalf("invalid Stop fixture: %v", err)
	}
}

func TestSnajpagentArchiveComposerBindsOriginalWriterActionAndCut(t *testing.T) {
	f := newArchiveFixture(t)
	ref := f.audience.handle.Conversation
	owner := f.lead.Owner
	settled := stop.Settled{PauseID: strings.Repeat("a", 32), CancelID: strings.Repeat("b", 32), FinalIdle: stop.Bound{Sequence: 4}}
	proofScope := archiveComposerScope{ref: ref, owner: owner, binding: f.lead.Binding.Revision,
		receipt: f.admitted, initialID: f.initialID, configDigest: f.lead.Spec.Worker.ConfigDigest,
		provider: f.services.gateway, stop: settled, stopID: strings.Repeat("1", 32)}
	row := inputdelivery.ManagedAttempt{InputIssued: true,
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedKind("composer"), Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: strings.Repeat("c", 32)},
		Intent: inputdelivery.ManagedIntent{BindingRevision: f.lead.Binding.Revision,
			Frontier: inputdelivery.ManagedFrontier{Sequence: 5, End: 1024, SHA256: planDigest("archive composer source")}},
		InputProof: inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, Sequence: 6,
			Detail: json.RawMessage(`{"diagnostic":"","schema":1}`)}}
	row.InputProof.RequestID = row.Claim.RequestID
	detail := map[string]any{"boot": owner.BootID, "pid": owner.PID, "start": owner.StartTicks, "schema": 1,
		"receipt_id": f.admitted.ExpectedReceiptID, "receipt_sha256": f.admitted.ExpectedReceiptSHA256, "stop_operation": proofScope.stopID,
		"settings": map[string]any{"authority_revision": "", "catalog_revision": "", "config_digest": proofScope.configDigest,
			"effort": "medium", "host_provider": f.services.gateway, "model": "fixture", "provider": string(providerconfig.Gateway), "selectable": false}}
	for _, event := range []string{"future_turn_queued", "future_turn_edited", "future_turn_cancelled", "steering_added"} {
		t.Run(event, func(t *testing.T) {
			candidate := row
			candidate.InputProof.Event = event
			if event == "steering_added" {
				candidate.Intent.TurnID = strings.Repeat("d", 32)
				candidate.InputProof.TurnID = candidate.Intent.TurnID
			}
			if event == "future_turn_edited" || event == "future_turn_cancelled" {
				detail["queue"] = map[string]any{"queue_id": strings.Repeat("e", 32), "queue_seq": 2, "text_seq": 3}
				defer delete(detail, "queue")
			}
			encoded, err := json.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			candidate.Intent.Detail = encoded
			if !proofScope.matches(candidate) {
				t.Fatal("an exact terminal Composer claim was held")
			}
			var altered map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &altered); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"boot", "receipt_id", "stop_operation"} {
				copy := altered[field]
				altered[field] = json.RawMessage(`null`)
				candidate.Intent.Detail, _ = json.Marshal(altered)
				if proofScope.matches(candidate) {
					t.Fatal("null Composer evidence passed", field)
				}
				altered[field] = copy
			}
			candidate.Intent.Detail = encoded
			candidate.InputProof.State = inputdelivery.ManagedProofPending
			if proofScope.matches(candidate) {
				t.Fatal("an unsettled original claim passed")
			}
			candidate.InputProof, candidate.InputIssued, candidate.Retired = inputdelivery.ManagedInputProof{}, false, true
			if !proofScope.matches(candidate) {
				t.Fatal("an exactly retired unissued claim was discarded")
			}
		})
	}
	frontier := sessionview.DirectWatermark(row.Intent.Frontier)
	cut := archiveComposerCut{Last: row.InputProof.Sequence, Frontier: frontier}
	bound := history.Watermark{Sequence: 5, End: frontier.End, SHA256: frontier.SHA256}
	if cut.coveredBy(bound) {
		t.Fatal("an event at W+1 passed")
	}
	bound.Sequence++
	if !cut.coveredBy(bound) {
		t.Fatal("the terminal event at W was held")
	}
	previous := strings.Repeat("d", 32)
	proofScope.retiredStops = map[string]stop.Intent{previous: {FinalIdle: stop.Bound{Sequence: 4}}}
	proofScope.stop.FinalIdle.Sequence = 8
	if !proofScope.matchesStop(previous, row.Intent.Frontier, row.InputProof.Sequence) {
		t.Fatal("the proved prior Stop did not join the older Composer receipt")
	}
	if proofScope.matchesStop(previous, row.Intent.Frontier, 8) ||
		proofScope.matchesStop(strings.Repeat("f", 32), row.Intent.Frontier, row.InputProof.Sequence) {
		t.Fatal("a receipt on the later Stop boundary or an unproved Stop passed")
	}
}

func TestSnajpagentArchiveComposerBindsDirectConsent(t *testing.T) {
	for _, daybreak := range []bool{false, true} {
		proof := archiveComposerScope{configDigest: strings.Repeat("a", 64),
			nativeDirect: true, primaryDaybreak: daybreak, directModel: providerconfig.Model{ID: "gpt-6-luna", Effort: "low"}}
		settings := snajpagentSavedSelection{ConfigDigest: proof.configDigest,
			HostProvider: "openai", Provider: string(providerconfig.Subscription), Model: proof.directModel.ID,
			Effort: proof.directModel.Effort, NativeDirect: true, PrimaryDaybreak: daybreak}
		check := func(want bool) {
			t.Helper()
			data, err := json.Marshal(settings)
			if err != nil || proof.matchesSettings(data) != want {
				t.Fatalf("direct composer proof (Daybreak %t) = %s, %v", daybreak, data, err)
			}
		}
		check(true)
		settings.PrimaryDaybreak = !daybreak
		check(false)
		settings.PrimaryDaybreak = daybreak
		settings.Effort = "high"
		check(false)
	}
}

func TestSnajpagentArchiveIdleRequiresTheOriginalProviderPolicy(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	member := supervisor.WorkerRequest{Member: "implementer0"}
	state := sessionview.State{Sequence: 5, End: 1024, SHA256: planDigest("member archive idle"),
		Provider: string(providerconfig.Gateway), ManagedNewOffV1: true,
		ActiveGoals: sessionview.ActiveGoals{Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}}}
	bound := history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if !archiveIdleAt(state, owner, bound, stop.Settled{}, member, nil, providerconfig.Model{}) {
		t.Fatal("the legacy fixed member was refused")
	}
	for _, change := range []func(*sessionview.State){
		func(s *sessionview.State) { s.ManagedNewOffV1, s.ManagedNewSelectV1 = false, true },
		func(s *sessionview.State) {
			s.ManagedNewOffV1 = false
			s.GoalPolicy = sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive}
		},
		func(s *sessionview.State) { s.Provider = string(providerconfig.Subscription) },
	} {
		crossed := state
		change(&crossed)
		if archiveIdleAt(crossed, owner, bound, stop.Settled{}, member, nil, providerconfig.Model{}) {
			t.Fatal("the fixed member admitted a crossed marker or provider")
		}
	}
	member.NativeDirect = true
	model := providerconfig.Model{ID: "gpt-6.2-sol", Effort: "xhigh"}
	state.Model, state.Effort = model.ID, model.Effort
	if archiveIdleAt(state, owner, bound, stop.Settled{}, member, nil, model) {
		t.Fatal("a direct member admitted the gateway")
	}
	state.Provider = string(providerconfig.Subscription)
	if !archiveIdleAt(state, owner, bound, stop.Settled{}, member, nil, model) {
		t.Fatal("the direct member's original role was refused")
	}
	state.Effort = "high"
	if archiveIdleAt(state, owner, bound, stop.Settled{}, member, nil, model) {
		t.Fatal("the direct member admitted a changed effort")
	}
}

func newQualifiedArchiveFixture(t *testing.T, selectable bool) *archiveFixture {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	peer.selectable = selectable
	var menu providerconfig.LaunchMenu
	var config []byte
	peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
		receipt.Snajpagent.GoalPolicyV1 = true
		spec.Worker.GoalPolicyV1 = true
		if !selectable {
			return
		}
		menu = testSnajpagentSelectionMenu()
		request := receipt.Request
		gateway := &menu.Profiles[0]
		gateway.HostProvider = request.HostProvider
		gateway.Models = []providerconfig.LaunchModel{{ID: request.Model, Efforts: []string{request.Effort}}}
		menu.Initial = providerconfig.Selection{Profile: request.Profile, Model: providerconfig.Model{ID: request.Model, Effort: request.Effort}}
		prepared, err := providerconfig.PrepareSelectable(selectableProviderConfig(menu), menu)
		if err != nil {
			t.Fatal(err)
		}
		config = prepared.INI
		receipt.Snajpagent.ConfigDigest = planDigest(string(config))
		spec.Worker.ConfigDigest = receipt.Snajpagent.ConfigDigest
	}
	f := newArchiveFixtureWithPeer(t, peer, 2)
	f.services.turns = true
	f.state.ManagedNewOffV1 = false
	f.state.GoalPolicy = sessionview.ManagedGoalPolicy{Selectable: selectable, Phase: sessionview.GoalPolicyActive}
	check := func(ctx context.Context) error { return ctx.Err() }
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		ManagedSessionV1: true, GatewayTurns: GatewayTurnsWrite, GatewayProvider: f.services.gateway,
		CheckAuthority: check, CheckHistoryPair: check, CheckTeam: check,
	}
	if selectable {
		f.server.config.SnajpagentNew.SelectionMenu = &menu
		f.server.config.SnajpagentNew.CheckProviderMenu = check
		launch := f.services.launch
		f.services.launch = func(instance string, host supervisor.Observation, ref supervisor.WorkerRequestRef,
			owner ownerlaunch.Owner, exe, auth string,
		) (supervisor.WorkerLaunchProjection, error) {
			result, err := launch(instance, host, ref, owner, exe, auth)
			result.Config = config
			return result, err
		}
		f.state.SettingsRevision = planDigest("selected at archive watermark")
		f.state.Provider, f.state.Model, f.state.Effort = string(providerconfig.Subscription), "subscription-model", "high"
	}
	return f
}

func retainReadySnajpagentTestTeam(t *testing.T, scope SnajpagentReceiptScope, original session.BackendBinding, packageRoot string) session.BackendBinding {
	t.Helper()
	ctx := t.Context()
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	admit := func(ctx context.Context, _ agentbackend.SessionRef, _ string) error { return ctx.Err() }
	prove := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
	add := teamruntime.NewSnajpagentRoster(original)
	add.Revision = 1
	add.Members = []teamruntime.SnajpagentRosterMember{{
		Selection: teamruntime.MemberSpec{Role: "implementer", Address: "implementer0", Model: "fixed-model", Effort: "low",
			Behavior: "implementer", Access: "workspace_write"},
		AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: planDigest("archive member"),
		AddedAt: time.Now().UTC(), PriorBindingRevision: original.Revision,
		GrantDigest: planDigest("archive add"), CatalogDigest: planDigest("archive catalog"), ToolPolicyDigest: planDigest("archive member tool"),
		ConfigDigest: planDigest("archive member config"), PackageRoot: packageRoot, ExecutionAccess: "full_access",
	}}
	unlock, err := teams.LockOperation(ctx, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, nil, add, admit, prove); err != nil {
		unlock()
		t.Fatal(err)
	}
	ready := add
	ready.Revision = 2
	member := add.Members[0]
	member.Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: 2, BindingRevision: 5, MessageID: member.AddID,
		InputID: strings.Repeat("7", 32), SessionID: strings.Repeat("8", 32), InstanceID: strings.Repeat("9", 32)}
	ready.Members = []teamruntime.SnajpagentRosterMember{member}
	err = teams.CompleteSnajpagentRoster(ctx, bindings, original, &add, ready, admit, prove)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	current, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	return current
}

func (f *archiveFixture) retainTeam(t *testing.T) {
	t.Helper()
	ctx, scope := t.Context(), f.audience.receipt
	original := f.lead.Binding
	current := retainReadySnajpagentTestTeam(t, scope, original, f.server.config.PackageRoot)
	read, release, err := openSnajpagentArchiveTeamRead(ctx, scope, current, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	read.original = original
	f.access.team, f.lead.Binding = read, current
	f.access.target, err = (sessionlifecycle.Retained{Binding: current, Descriptor: f.lead.Spec.Descriptor,
		Invocation: f.lead.Running.InvocationRef}).Target()
	if err != nil {
		t.Fatal(err)
	}
	f.access.confirm = func(ctx context.Context, request sessionlifecycle.ArchiveRequest, target sessionlifecycle.StopTarget, locks snajpagentArchiveLocks) error {
		f.confirmations++
		if request != f.request || target != f.access.target || locks != f.access.locks {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
}

func TestSnajpagentArchivePreflightQualifiedPolicyAndSelection(t *testing.T) {
	for _, tc := range []struct {
		name             string
		selectable, team bool
	}{{"fixed solo", false, false}, {"fixed Team", false, true}, {"selected Codex", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualifiedArchiveFixture(t, tc.selectable)
			f.lock(t)
			queues := 0
			if tc.team {
				f.retainTeam(t)
				f.services.queueEmpty = func(ctx context.Context, pin ownerlaunch.JournalSnapshot, group string, check func(context.Context) error) error {
					queues++
					if pin != f.snapshot || group != f.lead.Running.ControlGroup {
						t.Fatal("Team queued input was checked on a different writer")
					}
					return check(ctx)
				}
			}
			sample, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services)
			if err != nil || sample.Journal != f.stopped || sample.Target != f.access.target || tc.team && queues != 1 {
				t.Fatalf("refused exact qualified preflight: %v", err)
			}
			if f.observations != 2 || f.reads.Load() != 1 || f.detached != 2 {
				t.Fatalf("qualified preflight took %d observations, %d history reads, %d detach checks", f.observations, f.reads.Load(), f.detached)
			}
		})
	}
	for _, tc := range []struct {
		name       string
		selectable bool
		change     func(*archiveFixture)
	}{
		{"legacy marker on qualified lead", false, func(f *archiveFixture) {
			f.state.GoalPolicy, f.state.ManagedNewOffV1 = sessionview.ManagedGoalPolicy{}, true
		}},
		{"crossed selection marker", true, func(f *archiveFixture) { f.state.GoalPolicy.Selectable = false }},
		{"crossed model", true, func(f *archiveFixture) { f.state.Model = f.server.config.SnajpagentNew.SelectionMenu.Initial.Model.ID }},
		{"unauthorized effort", true, func(f *archiveFixture) { f.state.Effort = "medium" }},
		{"fixed Codex", false, func(f *archiveFixture) { f.state.Provider = string(providerconfig.Subscription) }},
		{"changed frozen menu", true, func(f *archiveFixture) {
			f.server.config.SnajpagentNew.SelectionMenu.AuthorityRevision = planDigest("another archive authority")
		}},
		{"changed retained config", true, func(f *archiveFixture) {
			launch := f.services.launch
			f.services.launch = func(instance string, host supervisor.Observation, ref supervisor.WorkerRequestRef,
				owner ownerlaunch.Owner, exe, auth string,
			) (supervisor.WorkerLaunchProjection, error) {
				result, err := launch(instance, host, ref, owner, exe, auth)
				result.Config = nil
				return result, err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualifiedArchiveFixture(t, tc.selectable)
			f.lock(t)
			tc.change(f)
			if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) || f.reads.Load() != 0 {
				t.Fatalf("unproved preflight reached history sampling: %v", err)
			}
		})
	}
	t.Run("authorized tuple changed at the same cut", func(t *testing.T) {
		f := newQualifiedArchiveFixture(t, true)
		f.lock(t)
		f.finalState = func() {
			selection := f.server.config.SnajpagentNew.SelectionMenu.Initial
			f.state.Provider, f.state.Model, f.state.Effort = string(selection.Profile), selection.Model.ID, selection.Model.Effort
			f.state.SettingsRevision = planDigest("changed settings at retained cut")
		}
		if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) || f.observations != 2 || f.reads.Load() != 1 {
			t.Fatalf("changed selected primary was admitted or final observation was skipped: %v", err)
		}
	})
}

func TestSnajpagentArchivePreflightKeepsHistoricalComposerSelection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*snajpagentComposerDetail)
	}{
		{"Codex claim after gateway switchback", nil},
		{"crossed host", func(d *snajpagentComposerDetail) { d.Settings.HostProvider = "fixture-gateway" }},
		{"crossed model", func(d *snajpagentComposerDetail) { d.Settings.Model = "gpt-6" }},
		{"changed authority", func(d *snajpagentComposerDetail) { d.Settings.AuthorityRevision = planDigest("unproved authority") }},
		{"changed catalog", func(d *snajpagentComposerDetail) { d.Settings.CatalogRevision = planDigest("unproved catalog") }},
		{"changed issuer", func(d *snajpagentComposerDetail) { d.Start++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualifiedArchiveFixture(t, true)
			menu := f.server.config.SnajpagentNew.SelectionMenu
			digest := f.lead.Spec.Worker.ConfigDigest
			owner := f.lead.Owner
			detail := snajpagentComposerDetail{Schema: 1, Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
				ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
				Settings: snajpagentSavedSelection{AuthorityRevision: menu.AuthorityRevision, CatalogRevision: digest,
					ConfigDigest: digest, HostProvider: "openai", Provider: f.state.Provider, Model: f.state.Model,
					Effort: f.state.Effort, Selectable: true}}
			f.state.Provider, f.state.Model, f.state.Effort = string(menu.Initial.Profile), menu.Initial.Model.ID, menu.Initial.Model.Effort
			if tc.change != nil {
				tc.change(&detail)
			}
			encoded, err := json.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			ref := f.audience.handle.Conversation
			const browser = "12345678-1234-4234-8234-123456789abc"
			const text = "fixture steering"
			turn := strings.Repeat("c", 32)
			request := strings.Repeat("d", 32)
			row := inputdelivery.ManagedAttempt{Schema: 1,
				Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session,
					Member: ref.Member, Conversation: ref.Incarnation, ExternalID: browser},
				Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: request},
				Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: inputdelivery.ComposerSteer,
					Caller: ref.Member, Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: f.lead.Binding.Revision,
					Selection: planDigest("Codex offer"), Operation: browser, Wire: text, TurnID: turn, ControllerGeneration: 1,
					Frontier:   inputdelivery.ManagedFrontier{Sequence: f.initialSeq + 1, End: 1024, SHA256: planDigest("steering frontier")},
					TextSHA256: inputdelivery.ManagedTextSHA256(text), Detail: encoded}}
			ctx := t.Context()
			check := func(ctx context.Context) error { return ctx.Err() }
			store, err := openSnajpagentArchiveDelivery(ctx, f.audience.receipt, f.services.storeVersion, check)
			if err != nil {
				t.Fatal(err)
			}
			save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
				t.Helper()
				if ok, err := store.CAS(ctx, prior, next, func(context.Context, inputdelivery.ManagedAttempt) error { return nil }); !ok || err != nil {
					t.Fatalf("seed Composer claim: %v, %v", ok, err)
				}
			}
			issued := row
			issued.InputIssued = true
			terminal := issued
			terminal.InputProof = inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted,
				RequestID: request, TurnID: turn, Event: "steering_added", Sequence: f.initialSeq + 2,
				Detail: json.RawMessage(`{"diagnostic":"","schema":1}`)}
			save(nil, row)
			save(&row, issued)
			save(&issued, terminal)
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			f.lock(t)
			sample, err := f.server.preflightSnajpagentArchive(ctx, f.request, f.access, f.services)
			if tc.change == nil {
				if err != nil || !messageDigestPattern.MatchString(sample.ComposerSHA256) {
					t.Fatalf("historical Codex claim was held after switchback: %v", err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || f.reads.Load() != 0 {
				t.Fatalf("unproved historical claim reached history sampling: %v", err)
			}
		})
	}
}

func TestSnajpagentArchiveDirectProofKeepsApprovedPlanContext(t *testing.T) {
	f := newArchiveFixture(t)
	ref := f.audience.handle.Conversation
	frontier := sessionview.DirectWatermark{Sequence: f.initialSeq + 1, End: 512, SHA256: planDigest("archive plan cut")}
	intent := snajpagentDirectIntent{Recipient: ref, BrowserID: "00000000-0000-4000-8000-000000000001", Text: "Implement the plan.",
		Selection: planDigest("archive selection"), Frontier: frontier, ProtectedDirectRevision: planDigest("protected revision")}
	delivery := snajpagentDirectDelivery{intent: intent, admission: f.admitted, access: snajpagentDirectAccess{Owner: f.lead.Owner},
		key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: intent.BrowserID}}
	id := strings.Repeat("d", 32)
	row := delivery.reservation(id, directFixtureGeneration)
	owner := sessionview.Identity{SessionID: f.lead.Owner.SessionID, InstanceID: f.lead.Owner.InstanceID}
	request, err := sessionview.NewDirectRequest(owner, id, directFixtureGeneration, frontier, intent.Text, intent.ProtectedDirectRevision)
	if err != nil {
		t.Fatal(err)
	}
	receipt := sessionview.DirectReceipt{Request: request, Scoped: true, Status: sessionview.Committed,
		Sequence: frontier.Sequence + 1, Event: "input_received"}
	row.InputIssued = true
	row.InputProof, err = snajpagentDirectProof(receipt, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []struct {
		name   string
		change func(map[string]any)
		want   bool
	}{
		{"guarded Direct", func(map[string]any) {}, true},
		{"approved Plan", func(detail map[string]any) {
			detail["plan_context"] = "plan:" + strings.Repeat("e", 32) + ":" + planDigest("plan")
		}, true},
		{"malformed Plan", func(detail map[string]any) { detail["plan_context"] = "plan:wrong:" + planDigest("plan") }, false},
		{"wrong owner", func(detail map[string]any) { detail["boot"] = "foreign" }, false},
		{"files", func(detail map[string]any) { detail["files"] = map[string]any{} }, false},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			// Use raw values so the large native start tick stays exact.
			var detail map[string]any
			decoder := json.NewDecoder(bytes.NewReader(row.Intent.Detail))
			decoder.UseNumber()
			if err := decoder.Decode(&detail); err != nil {
				t.Fatal(err)
			}
			candidate.change(detail)
			updated := row
			updated.Intent.Detail, err = json.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			seq, _, ok := snajpagentArchiveDirectSequence(ref, f.lead, f.admitted, stop.Settled{}, updated)
			if ok != candidate.want || ok && seq != receipt.Sequence {
				t.Fatal("Direct archive proof disposition did not match")
			}
		})
	}
}

func TestSnajpagentArchivePreflightOneBoundedSample(t *testing.T) {
	var single [8]int
	for _, count := range []int{0, 1, 48} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newArchiveFixture(t)
			f.direct(t, count, func(i int, _ *inputdelivery.ManagedAttempt, receipt *sessionview.DirectReceipt) {
				if i%2 == 1 {
					receipt.Status, receipt.Sequence, receipt.Event = sessionview.Rejected, 0, ""
				}
			})
			f.lock(t)
			scope := f.audience.receipt
			roster := userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace)
			operation := filepath.Join(roster, scope.Slug+".operation.lock")
			ref := f.audience.handle.Conversation
			lead := filepath.Join(roster, scope.Slug+".conversation-"+planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".lock")
			f.beforePage = func() {
				tryArchiveLock(t, operation, unix.LOCK_SH, false)
				tryArchiveLock(t, operation, unix.LOCK_EX, true)
				tryArchiveLock(t, lead, unix.LOCK_SH, true)
			}
			sample, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services)
			if err != nil {
				t.Fatal(err)
			}
			if sample.Target != f.access.target || sample.Owner != f.lead.Owner || sample.Journal != f.stopped ||
				sample.LeadIncarnation != f.lead.Spec.LeadIncarnation ||
				sample.InitialRequestID != f.initialID || sample.InitialSequence != f.initialSeq ||
				sample.ReceiptID != f.admitted.ExpectedReceiptID || sample.ReceiptSHA256 != f.admitted.ExpectedReceiptSHA256 ||
				!messageDigestPattern.MatchString(sample.ReadySHA256) || sample.ControlGroup != f.lead.Running.ControlGroup {
				t.Fatalf("archive sample differs from proved cut: %+v", sample)
			}
			native := [8]int{f.validated, f.current, f.ready, int(f.host.inspections.Load()), f.detached,
				int(f.opens.Load()), int(f.reads.Load()), f.observations}
			if native != [8]int{2, 2, 2, 2, 2, 1, 1, 2} || f.closed != 1 {
				t.Fatalf("unexpected native cost: %v, pin closes %d", native, f.closed)
			}
			cost := [8]int{f.confirmations, f.admissions, f.validated, f.current, f.ready, f.detached,
				int(f.reads.Load()), f.observations}
			if count == 0 {
				single = cost
			} else if cost != single {
				t.Fatalf("cost changed with %d attempts: %v versus %v", count, cost, single)
			}
			t.Logf("%d rows: %d parent confirmations, %d retained read checks, native calls %v", count,
				f.confirmations, f.admissions, native)
			if !archiveJournalAtEOF(f.snapshot) {
				t.Fatal("sampling changed the fixture journal")
			}
			tryArchiveLock(t, operation, unix.LOCK_EX, false)
			tryArchiveLock(t, lead, unix.LOCK_EX, false)
			tryArchiveLock(t, f.server.config.TransitionLock, unix.LOCK_SH, false)
			tryArchiveLock(t, f.server.config.TransitionLock, unix.LOCK_EX, true)
			tryArchiveLock(t, f.runtimeLockName(".creation.lock"), unix.LOCK_SH, true)
			tryArchiveLock(t, f.runtimeLockName(".lock"), unix.LOCK_SH, true)
		})
	}
}

func TestArchiveRoomNativeCutDoesNotRequireDisplayRows(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		f := newArchiveFixture(t)
		f.lock(t)
		f.services.turns = true
		f.readFailure = errors.New("no public page")
		called := 0
		f.services.verifyArchive = func(ctx context.Context, got ownerlaunch.StoppedJournalSnapshot) error {
			called++
			if got != f.stopped || f.observations != 2 {
				t.Fatal("unsealed native archive cut")
			}
			if refuse {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		err := f.preflight(t)
		if (err != nil) != refuse || called != 1 || f.reads.Load() != 0 {
			t.Fatalf("refuse=%v, calls=%d, pages=%d, err=%v", refuse, called, f.reads.Load(), err)
		}
	}
}

func TestArchiveRoomLiveSampleHostBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name         string
		writers      int
		holdWriter   bool
		holdClose    bool
		cancel       bool
		failedWriter int  // One-based, zero means all writers are clear.
		allowFailed  bool // Exercise the same idle proof outside initial Room Archive.
	}{
		{name: "one writer", writers: 1},
		{name: "six writers including an unused peer", writers: 6},
		{name: "last peer startup drift", writers: 6, holdWriter: true},
		{name: "closing invocation drift", writers: 6, holdClose: true},
		{name: "canceled during closing inspection", writers: 6, holdClose: true, cancel: true},
		{name: "terminal lead before archive", writers: 1, failedWriter: 1},
		{name: "terminal rowless Startup peer before archive", writers: 6, failedWriter: 6},
		{name: "terminal group outside initial Room Archive", writers: 1, failedWriter: 1, allowFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writers := make([]*archiveFixture, 0, tc.writers)
			for i := range tc.writers {
				peer := newSnajpagentCompositionPeer()
				peer.owner.SessionID = fmt.Sprintf("%032x", i+1)
				writer := newArchiveFixtureWithPeer(t, peer, 1)
				writer.services.turns = true
				writer.services.holdLastTurnFailed = !tc.allowFailed
				writer.lastTurnFailed = tc.failedWriter == i+1
				if i != 0 {
					writer.state.Startup = sessionview.StartupAnchor{
						Sequence: 1, End: 200, SHA256: planDigest("startup"), ContextSHA256: planDigest("context"),
					}
					writer.rowlessPage = writer.lastTurnFailed
					if i == tc.writers-1 && !writer.lastTurnFailed {
						writer.state.Startup.End, writer.state.Startup.SHA256 = writer.bound.End, writer.bound.SHA256
						writer.bound.Sequence, writer.state.Sequence, writer.snapshot.Sequence, writer.stopped.Sequence = 1, 1, 1, 1
						writer.state.ActiveGoals.GoalSetRevision = 1
					}
				}
				writers = append(writers, writer)
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				start := time.Now()
				lead := writers[0]
				host := lead.services.host
				lead.host.inspect = func(ctx context.Context, n int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
					time.Sleep(1800 * time.Millisecond)
					if n == 2 && tc.holdClose {
						if tc.cancel {
							// A reply racing cancellation must still be held.
							cancel()
							return fresh, nil
						} else {
							fresh.InvocationID = strings.Repeat("a", 32)
						}
					}
					return fresh, ctx.Err()
				}
				checks := 0
				check := func(ctx context.Context) error { checks++; return ctx.Err() }
				fresh, err := inspectSnajpagentArchiveBoundary(ctx, host, lead.lead, check)
				if err != nil {
					t.Fatal("opening host proof:", err)
				}
				sampled := snajpagentArchiveCurrentHost{snajpagentArchiveHost: host, invocation: fresh.InvocationRef, running: &fresh, check: check}
				for i, f := range writers {
					f.lead.Running.ControlGroup = fresh.ControlGroup
					var queues, seals, reopens int
					f.services.queueEmpty = func(ctx context.Context, pin ownerlaunch.JournalSnapshot, group string, check func(context.Context) error) error {
						queues++
						if pin != f.snapshot || group != fresh.ControlGroup {
							t.Fatal("queue used another writer's cut")
						}
						return check(ctx)
					}
					seal := f.services.snapshot
					f.services.snapshot = func(ctx context.Context, pin ownerlaunch.JournalSnapshot, group string) (ownerlaunch.StoppedJournalSnapshot, error) {
						seals++
						return seal(ctx, pin, group)
					}
					f.beforePage = func() { time.Sleep(2 * time.Second) }
					writer := snajpagentArchiveWriterIdle{dotdir: f.snapshot.Dotdir, executable: f.snapshot.Executable,
						owner: f.lead.Owner, ref: f.audience.handle.Conversation, initial: f.lead.Input,
						startup: f.state.Startup, last: f.lead.Input.Sequence, worker: f.lead.Spec.Worker, emptyQueue: true}
					if writer.startup.Valid() {
						writer.initial, writer.last = sessionview.Receipt{}, writer.startup.Sequence
					}
					hold := tc.holdWriter && i == len(writers)-1
					if hold {
						f.finalState = func() { f.state.Startup.ContextSHA256 = planDigest("changed context") }
					}
					cut, err := verifySnajpagentArchiveWriterIdle(ctx, f.services, writer,
						func(ctx context.Context) (string, error) { return sampled.verifyOwner(ctx, lead.lead) },
						check, func(ctx context.Context) error { reopens++; return check(ctx) },
						func(ctx context.Context) bool { return check(ctx) == nil })
					if f.lastTurnFailed && !tc.allowFailed {
						if !errors.Is(err, sessionlaunch.ErrHeld) || cut != (ownerlaunch.StoppedJournalSnapshot{}) ||
							f.observations != 1 || queues != 1 || reopens != 0 || seals != 0 || lead.current != 1 ||
							f.opens.Load() != 1 || f.reads.Load() != 1 || f.closed != 1 {
							t.Fatalf("terminal writer %d reached archive sampling: %v, states=%d queues=%d reopens=%d seals=%d",
								i, err, f.observations, queues, reopens, seals)
						}
						return
					}
					if hold {
						if !errors.Is(err, sessionlaunch.ErrHeld) || cut != (ownerlaunch.StoppedJournalSnapshot{}) ||
							f.observations != 2 || queues != 1 || reopens != 1 || seals != 0 || lead.current != 1 {
							t.Fatalf("drifting peer proof: %v, states=%d queues=%d reopens=%d seals=%d inspections=%d",
								err, f.observations, queues, reopens, seals, lead.current)
						}
						return
					}
					if err != nil || cut != f.stopped || queues != 1 || reopens != 1 || seals != 1 || f.detached != 2 ||
						f.observations != 2 || f.opens.Load() != 1 || f.reads.Load() != 1 || f.closed != 1 {
						t.Fatalf("writer %d did not finish its exact idle proof: %v, queues=%d reopens=%d seals=%d", i, err, queues, reopens, seals)
					}
				}
				closed, err := inspectSnajpagentArchiveBoundary(ctx, host, lead.lead, check)
				if tc.holdClose {
					if !errors.Is(err, sessionlaunch.ErrHeld) || closed != (hostcontroller.HostObservation{}) || lead.current != 2 {
						t.Fatalf("closing proof accepted drift or cancellation: %v, inspections=%d", err, lead.current)
					}
					return
				}
				wantOwnerProofs := 2*len(writers) + 2
				if err != nil || closed != fresh || lead.current != 2 || lead.validated != wantOwnerProofs || lead.ready != wantOwnerProofs ||
					int(lead.host.inspections.Load()) != wantOwnerProofs {
					t.Fatalf("unexpected host proof: %v, current=%d request=%d ready=%d worker=%d", err,
						lead.current, lead.validated, lead.ready, lead.host.inspections.Load())
				}
				t.Logf("%d writer cuts in %s modeled time: %d inspections, %d Ready and worker checks, %d authority callbacks",
					len(writers), time.Since(start), lead.current, wantOwnerProofs, checks)
			})
		})
	}
}

func writeTerminalSnajpagentArchiveFixture(t *testing.T, f *archiveFixture, directCovered bool) (SnajpagentArchiveRecord, string, []byte) {
	t.Helper()
	scope := f.audience.receipt
	operation := f.request.OperationID
	finalizedAt := "2026-12-13T12:00:00Z"
	work := filepath.Join(scope.Workspace, "work", scope.Slug)
	archive := filepath.Join(scope.Workspace, "archive", scope.Slug)
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(work, archive); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(archive, session.ManifestName)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("archive_operation_id: "+operation+"\nfinalized_at: '"+finalizedAt+"'\n")...)
	if err := os.WriteFile(manifest, data, 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(archive, "state.md")
	data, err = os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte(strings.Replace(string(data), "lifecycle: active", "lifecycle: archived", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	request := sessionview.PrepareShutdownRequest{
		Owner:     sessionview.Identity{SessionID: f.lead.Owner.SessionID, InstanceID: f.lead.Owner.InstanceID},
		RequestID: strings.Repeat("8", 32), Generation: 7,
		Watermark: sessionview.DirectWatermark{Sequence: f.stopped.Sequence, End: f.stopped.End, SHA256: f.stopped.SHA256},
	}
	receipt := sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared, Scoped: true,
		Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, DirectCovered: directCovered,
			InitialSequence: f.initialSeq, InitialRequestID: f.initialID}}
	record := SnajpagentArchiveRecord{Schema: 1, Phase: "drained", OperationID: operation,
		Sample: SnajpagentArchiveSample{Target: f.access.target, Owner: f.lead.Owner,
			LeadIncarnation: f.lead.Spec.LeadIncarnation, ReadySHA256: inputdelivery.Digest(f.lead),
			InitialRequestID: f.initialID, InitialSequence: f.initialSeq,
			ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
			Socket:       filepath.Join(f.lead.Spec.InstanceDirectory, "control.sock"),
			ControlGroup: f.lead.Running.ControlGroup, Journal: f.stopped, Worker: f.worker},
		Request: request, Receipt: &receipt, Drained: &f.access.target}
	if !record.Valid(operation, scope.Workspace, scope.Slug) {
		t.Fatalf("terminal fixture record is invalid: worker=%+v target=%+v", record.Sample.Worker, record.Sample.Target)
	}
	recovery := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "archived-worktrees", scope.Workspace), scope.Slug, operation)
	if err := os.MkdirAll(recovery, 0o700); err != nil {
		t.Fatal(err)
	}
	document := map[string]any{"schema": 6, "workspace": scope.Workspace, "slug": scope.Slug,
		"operation_id": operation, "phase": "archived", "mode": "archived", "proven_heads": map[string]string{},
		"finalized_at": finalizedAt, "retained_thread_id": nil, "target_tracking_sha256": planDigest("tracking"),
		"snajpagent": record}
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recovery, "lifecycle.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	return record, filepath.Join(recovery, "lifecycle.json"), data
}

func TestSnajpagentArchiveSharedPreflight(t *testing.T) {
	f := newArchiveFixture(t)
	scope := f.audience.receipt
	_, path, original := writeTerminalSnajpagentArchiveFixture(t, f, true)
	for _, tc := range []struct {
		name, from, to string
		pass           bool
	}{
		{name: "threadless", pass: true},
		{name: "retained Codex selector", from: `"retained_thread_id":null`, to: `"retained_thread_id":"thread-1"`, pass: true},
		{name: "wrong selector type", from: `"retained_thread_id":null`, to: `"retained_thread_id":true`},
		{name: "duplicate selector", from: `"retained_thread_id":null`, to: `"retained_thread_id":null,"retained_thread_id":"thread-1"`},
		{name: "mixed archive", from: `"schema":6`, to: `"schema":6,"pi":{}`},
		{name: "non-managed null", from: `"snajpagent":`, to: `"other":`},
		{name: "null elsewhere", from: `"proven_heads":{}`, to: `"proven_heads":null`},
		{name: "invalid heads", from: `"proven_heads":{}`, to: `"proven_heads":{"repo":"wrong"}`},
		{name: "nonterminal archive", from: `"phase":"archived"`, to: `"phase":"prepared"`},
		{name: "nonterminal managed cut", from: `"phase":"drained"`, to: `"phase":"prepared"`},
		{name: "wrong archive operation", from: `"operation_id":"` + f.request.OperationID + `"`, to: `"operation_id":"` + strings.Repeat("a", 64) + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := original
			if tc.from != "" {
				data = bytes.Replace(original, []byte(tc.from), []byte(tc.to), 1)
				if bytes.Equal(data, original) {
					t.Fatal("test did not change archive bytes")
				}
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			captures, err := session.InspectRetainedPiLifecycles(t.Context(), scope.UserStateRoot, scope.Workspace, ValidateSnajpagentArchivedRecord)
			if (err == nil) != tc.pass || len(captures) != 0 {
				t.Fatalf("shared archive preflight: %d Pi captures, %v", len(captures), err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, after) {
				t.Fatal("preflight changed archive bytes", err)
			}
		})
	}
}

func TestSnajpagentArchivedHistoryJoinsTerminalStoppedProof(t *testing.T) {
	f := newArchiveFixture(t, "/nix/store/"+strings.Repeat("a", 32)+"-fixture")
	record, recoveryPath, data := writeTerminalSnajpagentArchiveFixture(t, f, true)
	scope := f.audience.receipt
	operation := f.request.OperationID
	work := filepath.Join(scope.Workspace, "work", scope.Slug)

	archived, err := f.server.openSnajpagentArchivedHistory(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if !archived.audience.archived || archived.audience.lookupSend || !reflect.DeepEqual(archived.record, record) ||
		archived.audience.handle != f.audience.handle || archived.tracking.ArchiveOperationID != operation {
		t.Fatalf("archived audience = %+v", archived)
	}
	grant := f.server.snajpagentHistory.replaceHistoryGrant(&archived.audience)
	if grant == nil {
		t.Fatal("archived grant unavailable")
	}
	id := backend.Identity{BackendID: string(snajpagentNewBackend), ScopeKey: grant.scope,
		ConversationID: f.lead.Owner.SessionID, Directory: work, Generation: f.lead.Owner.InstanceID}
	admission := history.StoppedProtectedAdmission{Conversation: archived.audience.handle.Conversation, Identity: id,
		Journal: f.stopped, PolicyRevision: grant.policyRevision,
		InitialSequence: f.initialSeq, InitialID: f.initialID}
	reader, err := grant.helpers.OpenStoppedProtectedReader(t.Context(), admission, f.server.snajpagentHistory.key,
		func(ctx context.Context, supplied history.StoppedProtectedAdmission) error {
			if supplied != admission {
				return history.ErrSourceLost
			}
			return archived.recheck(ctx)
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	reader.Close()
	archived.release()

	f.config.SnajpagentHistory.protected.paging = true
	f.openMounted(t, func(ctx context.Context) error { return ctx.Err() }, func(ctx context.Context) error { return ctx.Err() })
	if token := f.mountedLanding(t); token == "" || f.grant == nil || !f.grant.audience.archived || f.grant.audience.lookupSend {
		t.Fatal("archived landing did not install a read-only stopped grant")
	}

	archiveLinks := f.mountedRequest(t, "/api/index-status?archive=1", "", nil)
	var links struct {
		Slugs []string `json:"protectedArchiveLinks"`
	}
	if archiveLinks.Code != http.StatusOK || json.Unmarshal(archiveLinks.Body.Bytes(), &links) != nil ||
		len(links.Slugs) != 1 || links.Slugs[0] != scope.Slug {
		t.Fatalf("admitted Archive link = %d %s", archiveLinks.Code, archiveLinks.Body)
	}
	for _, path := range []string{"/", "/api/index-status", "/api/index-status?progress=1"} {
		response := f.mountedRequest(t, path, "", nil)
		if strings.Contains(response.Body.String(), scope.Slug) {
			t.Fatalf("ordinary refresh %s exposed archived tracking", path)
		}
	}
	data = bytes.Replace(data, []byte(`"phase":"archived"`), []byte(`"phase":"prepared"`), 1)
	if err := os.WriteFile(recoveryPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	archiveLinks = f.mountedRequest(t, "/api/index-status?archive=1", "", nil)
	if archiveLinks.Code != http.StatusOK || strings.Contains(archiveLinks.Body.String(), scope.Slug) {
		t.Fatalf("unproved Archive link remained visible: %d %s", archiveLinks.Code, archiveLinks.Body)
	}
	denied := f.mountedRequest(t, "/"+scope.Slug+"/", "", nil)
	if denied.Code != http.StatusConflict {
		t.Fatalf("changed terminal copy retained cold read authority: %d %s", denied.Code, denied.Body)
	}
}

func TestSnajpagentIntakeRetirementRequiresTerminalArchive(t *testing.T) {
	for _, mode := range []inputdelivery.ManagedIntakeMode{inputdelivery.ManagedIntakeSend, inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeQueue} {
		t.Run(string(mode), func(t *testing.T) { checkSnajpagentIntakeRetirementRequiresTerminalArchive(t, mode, false) })
	}
}

func TestSnajpagentIntakeRetirementFileSteer(t *testing.T) {
	checkSnajpagentIntakeRetirementRequiresTerminalArchive(t, inputdelivery.ManagedIntakeSteer, true)
}
func checkSnajpagentIntakeRetirementRequiresTerminalArchive(t *testing.T, mode inputdelivery.ManagedIntakeMode, files bool) {
	t.Helper()
	ctx := t.Context()
	peer := newSnajpagentCompositionPeer()
	peer.launchAppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	f := newArchiveFixtureWithPeer(t, peer, 2)
	scope := f.audience.receipt
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	ref := f.audience.handle.Conversation
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: "lead", Conversation: ref.Incarnation,
		ID: "00000000-0000-4000-8000-000000000001"}
	dest := inputdelivery.ManagedIntakeDestination{
		Handle: f.audience.handle, ReceiptID: f.admitted.ExpectedReceiptID, ReceiptSHA256: f.admitted.ExpectedReceiptSHA256,
		BindingRevision: f.lead.Binding.Revision, DeletionEpoch: f.admitted.DeletionHistorySHA256, OwnerInstance: f.lead.Owner.InstanceID,
		SettingsSHA256: planDigest("fixture settings"), PolicySHA256: planDigest("fixture policy"),
	}
	request := inputdelivery.ManagedIntakeRequest{Mode: mode, Message: "fixture Send", SelectionSHA256: planDigest("fixture selection")}
	if mode == inputdelivery.ManagedIntakeSteer {
		request.TurnID = strings.Repeat("a", 32)
		if files {
			request.AttachmentIDs = []string{"00000000-0000-4000-8000-000000000057"}
			request.WireSHA256 = planDigest("wire")
			request.UploadClaimSHA256 = planDigest("claim")
		}
	}
	row, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
	if err != nil {
		t.Fatal(err)
	}
	checkInventory := func(want error) {
		t.Helper()
		_, unlock, err := f.server.acquireTransitionContext(ctx, unix.LOCK_EX)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		inv := retainedInventory{ctx: ctx, SnajpagentInventoryScope: inventoryFixtureScope(f.server),
			seal: map[string]inventoryStamp{}, delivery: store}
		inv.ManagedSessionV1 = true
		if err := inv.inspectManagedDelivery(); !errors.Is(err, want) {
			t.Fatalf("inventory disposition = %v, want %v", err, want)
		}
	}
	checkInventory(retainedInventoryUnsafe)
	held := func(candidate inputdelivery.ManagedIntake) {
		t.Helper()
		if settled, err := f.server.settleRetiredSnajpagentIntake(ctx, candidate); settled {
			t.Fatalf("premature retirement: %v", err)
		}
		got, err := store.LoadIntake(ctx, key)
		if err != nil || !reflect.DeepEqual(got, row) {
			t.Fatalf("held retirement changed the intake: %v", err)
		}
	}
	held(row)
	_, path, terminal := writeTerminalSnajpagentArchiveFixture(t, f, true)
	partial := bytes.Replace(terminal, []byte(`"phase":"archived"`), []byte(`"phase":"prepared"`), 1)
	if err := os.WriteFile(path, partial, 0600); err != nil {
		t.Fatal(err)
	}
	held(row)
	if err := os.WriteFile(path, terminal, 0600); err != nil {
		t.Fatal(err)
	}
	runtimePath := f.runtimeLockName(".lock")
	if err := os.Rename(runtimePath, runtimePath+".fixture"); err != nil {
		t.Fatal(err)
	}
	held(row)
	if _, err := os.Lstat(runtimePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retirement recreated missing runtime lock: %v", err)
	}
	if err := os.Rename(runtimePath+".fixture", runtimePath); err != nil {
		t.Fatal(err)
	}
	if settled, err := f.server.settleRetiredSnajpagentIntake(ctx, row); err != nil || !settled {
		t.Fatalf("exact finalized Archive did not settle: %t, %v", settled, err)
	}
	got, err := store.LoadIntake(ctx, key)
	if err != nil || got.State != inputdelivery.ManagedIntakeNotSent || got.Sequence != row.Sequence ||
		got.Attempt != 0 || !reflect.DeepEqual(got.Request, row.Request) {
		t.Fatalf("retirement changed the original request or allocated an attempt: %v", err)
	}
	checkInventory(nil)

	crossedKey, crossedDest := key, dest
	crossedKey.ID = "00000000-0000-4000-8000-000000000002"
	crossedDest.OwnerInstance = strings.Repeat("9", 32)
	crossedDest.Handle.Generation = crossedDest.OwnerInstance
	if files {
		request = inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeSend, Message: "follow", SelectionSHA256: planDigest("new selection")}
	}
	crossed, err := store.AdmitIntake(ctx, crossedKey, crossedDest, request,
		func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := f.server.settleRetiredSnajpagentIntake(ctx, crossed); settled {
		t.Fatalf("crossed owner retired the persisted head: %v", err)
	}
	if current, err := store.LoadIntake(ctx, crossedKey); err != nil || !reflect.DeepEqual(current, crossed) {
		t.Fatalf("crossed owner changed intake: %v", err)
	}
}

func TestSnajpagentArchivedForkMountedHistory(t *testing.T) {
	f, receipt := newRetainedForkArchiveFixture(t, "/nix/store/"+strings.Repeat("a", 32)+"-fixture")
	_, recovery, terminal := writeTerminalSnajpagentArchiveFixture(t, f, false)
	f.config.SnajpagentHistory.protected.paging = true
	f.config.SnajpagentHistory.protected.turns = true
	f.openMounted(t, func(ctx context.Context) error { return ctx.Err() }, func(ctx context.Context) error { return ctx.Err() })
	f.server.config.SnajpagentNew = &SnajpagentNewServices{ManagedSessionV1: true}

	// Supply the native reply while exercising the mounted route, persisted
	// Fork receipt, stopped journal pin, proof decoder and publication checks.
	userID := strings.Repeat("3", 32)
	itemID := strings.Repeat("6", 32)
	answerID := strings.Repeat("8", 32) + "/0"
	seed := receipt.Request.Fork.Seed
	reply, err := json.Marshal(map[string]any{
		"page_watermark": map[string]any{"seq": f.stopped.Sequence, "end": f.stopped.End, "sha256": f.stopped.SHA256},
		"proofs": []map[string]any{
			{"fork": 1, "seq": 2, "request_id": userID, "turn_id": strings.Repeat("7", 32),
				"response_id": strings.Repeat("5", 32), "item_id": itemID},
			{"v": 4, "policy": 1, "instance": f.lead.Owner.InstanceID, "turn": strings.Repeat("9", 32),
				"kind": "direct", "start": 10, "outcome": "turn_completed", "input": map[string]any{"seq": 10, "source": "terminal"},
				"close":   map[string]any{"seq": 14, "end": 1024, "sha256": planDigest("closed turn")},
				"receipt": map[string]any{"seq": 15, "end": 2048, "sha256": planDigest("sealed turn")},
				"items": []map[string]any{
					{"seq": 10, "id": "event/10/input_received", "role": "user"},
					{"seq": 11, "id": "event/11/tool_started", "role": "tool"},
					{"seq": 13, "id": answerID, "role": "assistant"},
				}},
		},
		"rows": []map[string]string{
			{"id": "fork/" + userID + "/user", "role": "user", "text": seed.User},
			{"id": "fork/" + itemID + "/assistant", "role": "assistant", "text": seed.Assistant},
			{"id": "event/10/input_received", "role": "user", "text": "later question"},
			{"id": "event/11/tool_started", "role": "tool", "text": "Tool started"},
			{"id": answerID, "role": "assistant", "text": "later answer"},
		},
		"next_before": 0, "more": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
set -eu
test "$1" = --internal-history-v1
test "$4" = protected
printf '{"type":"protected_ready","session":"%%s"}\n' "$3"
while IFS= read -r request; do
  printf '{"type":"protected_turns_page","session":"%%s","request":%%s,%%s\n' "$3" "$request" '%s'
done
`, reply[1:])
	executable := f.stopped.Executable
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	token := f.mountedLanding(t)
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	if landing.Code != http.StatusOK || !strings.Contains(landing.Body.String(), `data-protected-turns="true"`) {
		t.Fatal("archived landing did not select the turns renderer")
	}
	root := "/codex/conversations/" + f.audience.receipt.Slug
	for range 2 {
		res := f.mountedRequest(t, root+"/thread/page", token, nil)
		var page backend.TranscriptPage
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK ||
			res.Header().Get("Cache-Control") != "no-store" || res.Header().Get(snajpagentSendFrontierHeader) != "" ||
			page.ThreadID != seed.Child || page.Status != "idle" || page.HasOlder || page.OlderCursor != nil ||
			len(page.Entries) != 5 || page.Entries[0].ItemID != "fork/"+userID+"/user" || page.Entries[0].Text != seed.User ||
			page.Entries[1].ItemID != "fork/"+itemID+"/assistant" || page.Entries[1].Text != seed.Assistant ||
			page.Entries[2].ItemID != "event/10/input_received" || page.Entries[2].Text != "later question" ||
			page.Entries[3].ItemID != "event/11/tool_started" || page.Entries[3].Kind != "tool" || page.Entries[3].Text != "Tool started" ||
			page.Entries[4].ItemID != answerID || page.Entries[4].Text != "later answer" {
			t.Fatalf("archived Fork page = %d %s, %v", res.Code, res.Body, err)
		}
	}
	deny := func(path, scope, method string) {
		t.Helper()
		res := f.mountedRequest(t, path, scope, func(r *http.Request) { r.Method = method })
		if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), seed.User) ||
			strings.Contains(res.Body.String(), seed.Assistant) {
			t.Fatalf("archived %s %s = %d %s", method, path, res.Code, res.Body)
		}
	}
	deny(root+"/thread/page", strings.Repeat("1", 64), http.MethodGet)
	deny(root+"/thread/page", token, http.MethodPost)
	deny(root+"/goal", token, http.MethodGet)
	deny(root+"/message", token, http.MethodPost)
	if err := os.WriteFile(recovery, bytes.Replace(terminal, []byte(`"phase":"archived"`), []byte(`"phase":"prepared"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	deny(root+"/thread/page", token, http.MethodGet)
	deny(root+"/thread/page", token, http.MethodGet)
	if grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt); grant != nil || f.opens.Load() != 0 {
		t.Fatal("terminal drift retained the grant or archived paging opened live history")
	}
}

func TestSnajpagentArchivePreflightStopAndLateRow(t *testing.T) {
	for _, outcome := range []stop.TerminalKind{stop.TurnCompletedSilent, stop.TurnInterrupted} {
		t.Run(string(outcome), func(t *testing.T) {
			f := newArchiveFixture(t)
			f.writeStop(t, outcome, nil)
			f.lock(t)
			if err := f.preflight(t); err != nil {
				t.Fatal(err)
			}
		})
	}
	tests := []struct {
		name  string
		setup func(*testing.T, *archiveFixture)
	}{
		{name: "unknown last row", setup: func(t *testing.T, f *archiveFixture) {
			f.direct(t, 12, func(i int, _ *inputdelivery.ManagedAttempt, r *sessionview.DirectReceipt) {
				if i == 11 {
					r.Status, r.Sequence, r.Event = sessionview.Unknown, 0, ""
				}
			})
		}},
		{name: "unissued direct row", setup: func(t *testing.T, f *archiveFixture) {
			f.direct(t, 1, func(_ int, _ *inputdelivery.ManagedAttempt, r *sessionview.DirectReceipt) {
				r.Status = ""
			})
		}},
		{name: "retired direct row", setup: func(t *testing.T, f *archiveFixture) {
			f.direct(t, 1, func(_ int, row *inputdelivery.ManagedAttempt, _ *sessionview.DirectReceipt) {
				row.Retired = true
			})
		}},
		{name: "retained unsettled Stop with final idle", setup: func(t *testing.T, f *archiveFixture) {
			f.writeStop(t, stop.TurnCompleted, func(i *stop.Intent) {
				i.Cancel.Stage, i.Cancel.Problem, i.Cancel.Receipt = stop.Issued, stop.ReceiptUnknown, sessionview.TurnReceipt{}
			})
		}},
		{name: "Stop claim collision", setup: func(t *testing.T, f *archiveFixture) {
			f.writeStop(t, stop.TurnCompleted, nil)
			f.direct(t, 1, func(_ int, row *inputdelivery.ManagedAttempt, r *sessionview.DirectReceipt) {
				row.Claim.RequestID = strings.Repeat("c", 32)
				r.Request.RequestID = row.Claim.RequestID
			})
		}},
		{name: "Stop cancel claim collision", setup: func(t *testing.T, f *archiveFixture) {
			f.writeStop(t, stop.TurnCompleted, nil)
			f.direct(t, 1, func(_ int, row *inputdelivery.ManagedAttempt, r *sessionview.DirectReceipt) {
				row.Claim.RequestID = strings.Repeat("d", 32)
				r.Request.RequestID = row.Claim.RequestID
			})
		}},
		{name: "New claim collision", setup: func(t *testing.T, f *archiveFixture) {
			f.direct(t, 1, func(_ int, row *inputdelivery.ManagedAttempt, r *sessionview.DirectReceipt) {
				row.Claim.RequestID = f.initialID
				r.Request.RequestID = row.Claim.RequestID
			})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			test.setup(t, f)
			f.lock(t)
			if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) ||
				f.validated != 0 || f.current != 0 || f.detached != 0 || f.opens.Load() != 0 {
				t.Fatalf("failed retained scan reached native work: %v", err)
			}
			f.checkStoreClosed(t)
		})
	}
}

func TestSnajpagentArchivePreflightRefusesChangedObservation(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, *archiveFixture)
		pages int32
	}{
		{name: "CLI attached", setup: func(_ *testing.T, f *archiveFixture) { f.attached = true }},
		{name: "CLI attached after page", pages: 1, setup: func(_ *testing.T, f *archiveFixture) {
			f.beforePage = func() { f.attached = true }
		}},
		{name: "gateway off marker missing", setup: func(_ *testing.T, f *archiveFixture) { f.state.ManagedNewOffV1 = false }},
		{name: "unpaused goal", setup: func(_ *testing.T, f *archiveFixture) { f.state.ActiveGoals.ActiveGoalCount = 1 }},
		{name: "Stop goal revision changed", setup: func(t *testing.T, f *archiveFixture) {
			f.writeStop(t, stop.TurnInterrupted, nil)
			f.state.ActiveGoals.GoalSetRevision++
		}},
		{name: "Stop idle advanced", setup: func(t *testing.T, f *archiveFixture) {
			f.writeStop(t, stop.TurnCompleted, nil)
			f.bound.Sequence++
			f.state.Sequence++
			f.snapshot.Sequence++
		}},
		{name: "committed input outside watermark", setup: func(t *testing.T, f *archiveFixture) {
			f.direct(t, 3, nil)
			f.bound.Sequence = f.initialSeq + 3
			f.state.Sequence, f.snapshot.Sequence = f.bound.Sequence, f.bound.Sequence
		}},
		{name: "protected progress", pages: 1, setup: func(_ *testing.T, f *archiveFixture) { f.readFailure = history.ErrHelperUnavailable }},
		{name: "missing protection", pages: 1, setup: func(_ *testing.T, f *archiveFixture) { f.readFailure = history.ErrProtectedCoverage }},
		{name: "worker successor", setup: func(_ *testing.T, f *archiveFixture) { f.host.replaced.Store(true) }},
		{name: "owner state advances after page", pages: 1, setup: func(_ *testing.T, f *archiveFixture) {
			f.finalState = func() { f.state.Sequence++ }
		}},
		{name: "extra bytes at unchanged watermark", pages: 1, setup: func(t *testing.T, f *archiveFixture) {
			f.finalState = func() {
				if err := os.Truncate(f.journal, int64(f.bound.End+1)); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "named journal changed", pages: 1, setup: func(t *testing.T, f *archiveFixture) {
			f.finalState = func() {
				displaceArchiveFile(t, f.journal, make([]byte, f.bound.End))
			}
		}},
		{name: "withdraw after exact state", pages: 1, setup: func(_ *testing.T, f *archiveFixture) { f.finalState = f.withdrawArchive }},
		{name: "withdraw after host inspection", setup: func(_ *testing.T, f *archiveFixture) { f.beforeInspect = f.withdrawRead }},
		{name: "runtime lock displaced after page", pages: 1, setup: func(t *testing.T, f *archiveFixture) {
			f.beforePage = func() { displaceArchiveFile(t, f.runtimeLockName(".lock"), nil) }
		}},
		{name: "creation lock displaced after page", pages: 1, setup: func(t *testing.T, f *archiveFixture) {
			f.beforePage = func() { displaceArchiveFile(t, f.runtimeLockName(".creation.lock"), nil) }
		}},
		{name: "transition lock displaced after page", pages: 1, setup: func(t *testing.T, f *archiveFixture) {
			f.beforePage = func() { displaceArchiveFile(t, f.access.locks.transition.Name(), nil) }
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			test.setup(t, f)
			f.lock(t)
			if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) || f.reads.Load() != test.pages || int(f.opens.Load()) != f.closed {
				t.Fatalf("unproved result: %v, pages %d, opens %d, closes %d", err, f.reads.Load(), f.opens.Load(), f.closed)
			}
			if strings.Contains(test.name, "lock displaced") && f.current != 1 {
				t.Fatal("late lock displacement reached a second owner check")
			}
			if test.name == "withdraw after host inspection" && (f.ready != 0 || f.host.inspections.Load() != 0) {
				t.Fatal("owner work continued after read withdrawal")
			}
			f.checkStoreClosed(t)
		})
	}
}

func displaceArchiveFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.Rename(path, path+".displaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentArchivePreflightHoldsCompetingEvidence(t *testing.T) {
	for _, name := range []string{"archive journal", "orphan sidecar", "Team", "provider", "receipt changed"} {
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t)
			scope := f.audience.receipt
			lifecycle := filepath.Join(scope.Workspace, "worktrees", ".locks", scope.Slug)
			var path string
			switch name {
			case "archive journal":
				path = lifecycle + ".archive.json"
			case "orphan sidecar":
				path = lifecycle + ".services-cleanup.json"
			case "Team":
				path = filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace), scope.Slug+".json")
			case "provider":
				path = filepath.Join((primaryselection.Store{Root: scope.UserStateRoot}).RetainedDirectory(scope.Workspace), "selection.json")
			case "receipt changed":
				f.admitted.ExpectedReceiptSHA256 = planDigest("another receipt")
			}
			if path != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			f.lock(t)
			if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) ||
				f.current != 0 || f.detached != 0 || f.opens.Load() != 0 {
				t.Fatalf("competing evidence reached native I/O: %v", err)
			}
			if path != "" {
				bytes, err := os.ReadFile(path)
				if err != nil || string(bytes) != "{}" {
					t.Fatal("preflight changed competing evidence")
				}
			}
		})
	}
}

func TestSnajpagentArchivePreflightHoldsLossDuringRelease(t *testing.T) {
	tests := []struct {
		name      string
		afterTeam bool
		lose      func(*testing.T, *archiveFixture)
	}{
		{name: "archive withdrawn", lose: func(_ *testing.T, f *archiveFixture) { f.withdrawArchive() }},
		{name: "retained read withdrawn", afterTeam: true, lose: func(_ *testing.T, f *archiveFixture) { f.withdrawRead() }},
		{name: "transition displaced", lose: func(t *testing.T, f *archiveFixture) {
			displaceArchiveFile(t, f.server.config.TransitionLock, nil)
		}},
		{name: "creation displaced", afterTeam: true, lose: func(t *testing.T, f *archiveFixture) {
			displaceArchiveFile(t, f.runtimeLockName(".creation.lock"), nil)
		}},
		{name: "runtime displaced", lose: func(t *testing.T, f *archiveFixture) {
			displaceArchiveFile(t, f.runtimeLockName(".lock"), nil)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			f.lock(t)
			ctx := t.Context()
			ref := f.audience.handle.Conversation
			teams, err := teamruntime.NewStore(f.audience.receipt.UserStateRoot, ref.Session.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			team, err := teams.LockOperationShared(ctx, ref.Session.Slug)
			if err != nil {
				t.Fatal(err)
			}
			lead, err := teams.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
			if err != nil {
				team()
				t.Fatal(err)
			}
			count := 0
			release := func() {
				count++
				lead()
				if !test.afterTeam {
					test.lose(t, f)
				}
				team()
				if test.afterTeam {
					test.lose(t, f)
				}
			}
			current := func() bool {
				return f.server.archiveLocksCurrent(ref.Session.Slug, f.access.locks) && f.access.current(ctx)
			}
			if !current() {
				t.Fatal("fixture did not start with live authority")
			}
			result := finishSnajpagentArchive(release, current, nil)
			if !errors.Is(result, sessionlaunch.ErrHeld) || count != 1 {
				t.Fatalf("release-time loss returned %v with %d releases", result, count)
			}
			scope := f.audience.receipt
			roster := userstate.WorkspaceDirectory(scope.UserStateRoot, "codex-teams", scope.Workspace)
			tryArchiveLock(t, filepath.Join(roster, scope.Slug+".operation.lock"), unix.LOCK_EX, false)
			tryArchiveLock(t, filepath.Join(roster, scope.Slug+".conversation-"+planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".lock"), unix.LOCK_EX, false)
		})
	}
}

func TestSnajpagentArchivePreflightReleasesHeldSampleOnce(t *testing.T) {
	releases, checks := 0, 0
	result := finishSnajpagentArchive(func() { releases++ }, func() bool { checks++; return true }, sessionlaunch.ErrHeld)
	if !errors.Is(result, sessionlaunch.ErrHeld) || releases != 1 || checks != 0 {
		t.Fatalf("held sample returned %v with %d releases and %d checks", result, releases, checks)
	}
}

func TestSnajpagentArchivePreflightHoldsTeamAttemptsWithoutRoster(t *testing.T) {
	tests := []struct {
		name    string
		kind    inputdelivery.ManagedKind
		crossed bool
	}{
		{name: "assignment", kind: inputdelivery.ManagedAssignment},
		{name: "report", kind: inputdelivery.ManagedReport},
		{name: "other incarnation report", kind: inputdelivery.ManagedReport, crossed: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			ctx, scope := t.Context(), f.audience.receipt
			session := f.audience.handle.Conversation.Session
			if test.crossed {
				session.Incarnation = planDigest("another creation in the same slug")
			}
			row := inputdelivery.ManagedAttempt{Schema: 1, Key: inputdelivery.ManagedKey{
				Kind: test.kind, Session: session, Member: "implementer0",
			}, Intent: inputdelivery.ManagedIntent{
				Caller: "lead", Target: "implementer0", Incarnation: f.lead.Spec.LeadIncarnation,
				BindingRevision: f.lead.Binding.Revision, Selection: planDigest("fixture Team selection"),
				Operation: strings.Repeat("b", 32), Mode: test.kind,
				Wire: "lead -> implementer0\nFixture assignment", Detail: json.RawMessage(`{"schema":1}`),
			}}
			if test.kind == inputdelivery.ManagedReport {
				row.Key.ExternalID = row.Intent.Operation
				row.Intent.Caller, row.Intent.Target = row.Key.Member, "lead"
				row.Intent.TurnID, row.Intent.Wire = strings.Repeat("c", 32), "implementer0 -> lead\nFixture report"
				row.Claim = &inputdelivery.ManagedClaim{SessionID: f.lead.Owner.SessionID, InstanceID: f.lead.Owner.InstanceID,
					RequestID: strings.Repeat("d", 32)}
			}
			store, err := inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot,
				inputdelivery.ManagedProvisionScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace},
				func(_ context.Context, run func() error) error { return run() })
			if err != nil {
				t.Fatal(err)
			}
			won, err := store.CAS(ctx, nil, row, func(context.Context, inputdelivery.ManagedAttempt) error { return nil })
			closeErr := store.Close(context.WithoutCancel(ctx))
			if !won || err != nil || closeErr != nil {
				t.Fatalf("seed Team evidence: %t, %v, %v", won, err, closeErr)
			}
			f.lock(t)
			err = f.preflight(t)
			if test.crossed {
				if err != nil || f.reads.Load() != 1 {
					t.Fatalf("crossed Team record affected the original sample: %v", err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || f.validated != 0 || f.opens.Load() != 0 {
				t.Fatalf("same-session Team evidence admitted the sample: %v", err)
			}
			f.checkStoreClosed(t)
		})
	}
}

func TestSnajpagentArchiveQueueRequiresExactEmptyCut(t *testing.T) {
	want := sessionview.DirectWatermark{Sequence: 11, End: 64, SHA256: strings.Repeat("a", 64)}
	if !archiveQueueEmpty(sessionview.QueuePage{Watermark: want}, want) {
		t.Fatal("exact empty queue was held")
	}
	stale := want
	stale.SHA256 = strings.Repeat("b", 64)
	for _, page := range []sessionview.QueuePage{
		{Watermark: stale}, {Watermark: want, Entries: []sessionview.QueueEntry{{}}},
		{Watermark: want, Next: &sessionview.QueueCursor{After: 1, Watermark: want}},
	} {
		if archiveQueueEmpty(page, want) {
			t.Fatal("an inexact or nonempty queue was accepted")
		}
	}
}

func newRetainedForkArchiveFixture(t *testing.T, launchApp ...string) (*archiveFixture, snajpagentCreationReceipt) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, _, receipt, spec := snajpagentCompositionFixture(t)
	seed := snajpagentForkFixture().Request.Fork
	receipt.Schema = snajpagentForkReceiptSchema
	receipt.Request.Kind, receipt.Request.Fork = "fork", seed
	receipt.Request.InitialInput = snajpagentInitialInput{}
	receipt.Request.PreparationID, receipt.Request.PreparationDigest = "", ""
	receipt.Request.HostProvider, receipt.Request.Sensitive = "fixture-gateway", false
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	if len(launchApp) == 1 {
		spec.Descriptor.AppStorePath = launchApp[0]
	}
	spec.WorkspaceUID = uint32(os.Geteuid())
	spec.InitialOperationID, spec.Worker.Fork = seed.Seed.Operation, seed.Seed
	commitment, err := receipt.managedCommitment()
	if err != nil {
		t.Fatal(err)
	}
	spec.Worker.ManagedNewV1 = commitment
	if err := s.publishSnajpagentCreationReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	peer.owner.SessionID = seed.Seed.Child
	ctx := t.Context()
	progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil {
		t.Fatal(err)
	}
	progress, err = s.withSnajpagentCreationController(ctx, receipt, spec, peer, peer,
		func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
			return controller.PublishForkReady(ctx, spec, func(ctx context.Context, ref sessionlaunch.ForkRef) error {
				if ref.Seed != seed.Seed || ref.Owner != peer.owner {
					t.Fatal("proved a different inherited origin")
				}
				return ctx.Err()
			})
		})
	if err != nil || progress.Phase != sessionlaunch.Ready || progress.Input != (sessionview.Receipt{}) {
		t.Fatalf("Fork Ready proof: %+v, %v", progress, err)
	}
	dir := spec.Worker.WorkingDirectory
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 8\nslug: %s\nbackend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: %s\ncreation:\n  state: ready\nforked_from: %s\nrepositories: []\n",
		receipt.Request.Slug, spec.Descriptor.Incarnation, seed.SourceSlug)
	if err := os.WriteFile(filepath.Join(dir, session.ManifestName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.md"), []byte("---\nlifecycle: active\n---\n# Fork\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return newArchiveFixtureForRetainedOrigin(t, s, receipt, spec, peer, 2), receipt
}

func newArchiveFixtureForRetainedOrigin(t *testing.T, s *Server, receipt snajpagentCreationReceipt,
	spec sessionlaunch.Spec, peer *snajpagentCompositionPeer, sequence uint64) *archiveFixture {
	t.Helper()
	scope := s.snajpagentHistoryScope(receipt.Request.Slug)
	if err := os.WriteFile(filepath.Join(spec.Worker.WorkingDirectory, "plan.md"), []byte("# Fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug); err != nil || !matchesSnajpagentTracking(tracking, receipt, "ready") {
		t.Fatalf("retained origin tracking did not match: %+v, %v", tracking, err)
	}
	config := s.config
	s.Close()
	host := &protectedHistoryHostFixture{snajpagentCompositionPeer: peer}
	config.SnajpagentHistory = &SnajpagentHistoryServices{
		HostStateRoot: filepath.Dir(filepath.Dir(spec.InstanceDirectory)),
		protected:     &snajpagentProtectedHistoryServices{host: host},
	}
	fixture := &protectedHistoryFixture{config: config, host: host, initialID: receipt.operationID(), initialSeq: sequence,
		audience: snajpagentHistoryAudience{receipt: scope, policyRevision: "protected-pairs-v1", handle: agentbackend.ExecutionHandle{
			Conversation: agentbackend.ConversationRef{Session: retainedSnajpagentCreationRef(receipt).Session,
				Backend: snajpagentNewBackend, Member: "lead", Incarnation: spec.LeadIncarnation, NativeID: peer.owner.SessionID},
			Generation: peer.owner.InstanceID}}}
	fixture.reopen(t)
	return newArchiveFixtureForHistory(t, fixture, 2)
}

func TestSnajpagentArchivePreflightUsesForkOrigin(t *testing.T) {
	f, receipt := newRetainedForkArchiveFixture(t)
	s, seed, ctx := f.server, receipt.Request.Fork, t.Context()
	f.services.turns = true
	f.services.queueEmpty = func(ctx context.Context, got ownerlaunch.JournalSnapshot, _ string, check func(context.Context) error) error {
		if got != f.snapshot {
			t.Fatal("verified another queue")
		}
		return check(ctx)
	}
	f.lock(t)
	sample, err := s.preflightSnajpagentArchive(ctx, f.request, f.access, f.services)
	if err != nil || sample.InitialSequence != 2 || sample.InitialRequestID != seed.Seed.Operation || f.reads.Load() != 1 {
		t.Fatalf("Fork Archive sample = %+v, %v", sample, err)
	}
	f.services.turns = false
	if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) || f.reads.Load() != 1 {
		t.Fatalf("incompatible Archive reader sampled Fork: %v", err)
	}
	f.services.turns = true
	if err := os.WriteFile(s.snajpagentInitialInputPath(receipt), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.preflight(t); !errors.Is(err, sessionlaunch.ErrHeld) || f.reads.Load() != 1 {
		t.Fatalf("Fork with a stray issuance reached paging: %v", err)
	}
}

func TestSnajpagentArchiveForkQueueEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		alter    func(*archiveFixture, *SnajpagentArchiveRecord, *SnajpagentArchivePreflightOptions)
		admitted bool
		passes   bool
		reopen   bool
		counts   [3]int
	}{
		{name: "prepared", admitted: true, passes: true, counts: [3]int{0, 2, 1}},
		{name: "reopen prepared before Stop", admitted: true, passes: true, reopen: true, counts: [3]int{0, 2, 1}},
		{name: "prepared live Delete", admitted: true, passes: true, counts: [3]int{0, 2, 1}, alter: func(_ *archiveFixture, _ *SnajpagentArchiveRecord, o *SnajpagentArchivePreflightOptions) {
			o.Operation = "delete"
		}},
		{name: "bound without receipt", admitted: true, passes: true, counts: [3]int{0, 2, 1}, alter: func(_ *archiveFixture, r *SnajpagentArchiveRecord, o *SnajpagentArchivePreflightOptions) {
			r.Phase, r.Receipt, o.DrainSample = "bound", nil, nil
		}},
		{name: "unbound requires a Queue reply", admitted: true, counts: [3]int{1, 1, 0}, alter: func(_ *archiveFixture, r *SnajpagentArchiveRecord, o *SnajpagentArchivePreflightOptions) {
			r.Phase, r.Request.Generation, r.Receipt, o.DrainSample = "sampled", 0, nil, nil
		}},
		{name: "crossed receipt generation", alter: func(_ *archiveFixture, r *SnajpagentArchiveRecord, _ *SnajpagentArchivePreflightOptions) {
			r.Receipt.Request.Generation++
		}},
		{name: "prepared receipt on another owner", admitted: true, alter: func(_ *archiveFixture, r *SnajpagentArchiveRecord, _ *SnajpagentArchivePreflightOptions) {
			r.Sample.Owner.StartTicks++
			r.Sample.Journal.Owner = r.Sample.Owner
		}},
		{name: "prepared cut moved", admitted: true, counts: [3]int{0, 1, 0}, alter: func(_ *archiveFixture, r *SnajpagentArchiveRecord, _ *SnajpagentArchivePreflightOptions) {
			r.Sample.Journal.Sequence++
			r.Request.Watermark.Sequence++
			r.Receipt.Request = r.Request
			r.Receipt.Proof.Watermark = r.Request.Watermark
		}},
		{name: "changed lock", admitted: true, counts: [3]int{0, 2, 1}, alter: func(f *archiveFixture, _ *SnajpagentArchiveRecord, _ *SnajpagentArchivePreflightOptions) {
			f.stopped.Lock.Inode++
		}},
		{name: "authority withdrawn after page", admitted: true, counts: [3]int{0, 1, 1}, alter: func(f *archiveFixture, _ *SnajpagentArchiveRecord, _ *SnajpagentArchivePreflightOptions) {
			f.beforePage = f.withdrawArchive
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newRetainedForkArchiveFixture(t)
			f.services.turns = true
			f.lock(t)
			queueCalls := 0
			f.services.queueEmpty = func(ctx context.Context, got ownerlaunch.JournalSnapshot, _ string, check func(context.Context) error) error {
				queueCalls++
				if got != f.snapshot {
					t.Fatal("Queue observation selected another writer")
				}
				if queueCalls > 1 {
					// The qualified native returns this refusal after sealing.
					return fmt.Errorf("%w: queue page", sessionview.ErrProtocol)
				}
				return check(ctx)
			}
			ctx := t.Context()
			sample, err := f.server.preflightSnajpagentArchive(ctx, f.request, f.access, f.services)
			if err != nil || queueCalls != 1 || f.current != 2 || f.reads.Load() != 1 {
				t.Fatalf("unbound sample: %v (Queue %d, InspectCurrent %d, page %d)", err, queueCalls, f.current, f.reads.Load())
			}
			request := sessionview.PrepareShutdownRequest{
				Owner:     sessionview.Identity{SessionID: sample.Owner.SessionID, InstanceID: sample.Owner.InstanceID},
				RequestID: strings.Repeat("8", 32), Generation: 7, Watermark: archiveShutdownWatermark(sample.Journal),
			}
			record := SnajpagentArchiveRecord{Schema: 1, Phase: "prepared", OperationID: f.request.OperationID, Sample: sample,
				Request: request, Receipt: &sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared, Scoped: true,
					Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, InitialSequence: sample.InitialSequence, InitialRequestID: sample.InitialRequestID}}}
			o := SnajpagentArchivePreflightOptions{Config: f.config, Slug: sample.Target.Session.Slug, Operation: "archive",
				OperationID: f.request.OperationID, ExpectedRecord: &record, DrainSample: &record.Sample}
			if tc.alter != nil {
				tc.alter(f, &record, &o)
			}
			suffix := ".archive.json"
			journal := map[string]any{"schema": 6, "workspace": f.config.Workspace, "slug": o.Slug,
				"operation_id": o.OperationID, "mode": "archived", "phase": "prepared", "snajpagent": record}
			if o.Operation == "delete" {
				suffix = ".removal.json"
				journal["schema"], journal["phase"], journal["force"] = 3, "thread_retiring", false
			}
			path := filepath.Join(f.config.Workspace, "worktrees", ".locks", o.Slug+suffix)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(journal)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			f.access.ownsLifecycle = true
			f.access.previous, err = previousSnajpagentArchiveQueueRecord(o)
			if (err == nil) != tc.admitted {
				t.Fatalf("prior record admission: %v", err)
			}
			if !tc.admitted {
				return
			}
			var got SnajpagentArchiveSample
			live := func() error {
				got, err = f.server.preflightSnajpagentArchive(ctx, f.request, f.access, f.services)
				return err
			}
			if tc.reopen {
				// The journal is Prepared and the original owner is still
				// running because the first command exited before Stop.
				retained := sessionlifecycle.Retained{Binding: f.lead.Binding, Descriptor: f.lead.Spec.Descriptor,
					Invocation: f.lead.Running.InvocationRef}
				stopped := hostcontroller.HostObservation{InvocationRef: retained.Invocation, Outcome: hostcontroller.Stopped}
				host := &archiveDrainHostFixture{archiveFixtureHost: archiveFixtureHost{f: f, t: t},
					currentReplies: []hostcontroller.HostObservation{stopped}, stopReplies: []hostcontroller.HostObservation{stopped}}
				err = drainSnajpagentSolo(ctx, false, func(tryStopped *bool) error {
					if err := live(); err != nil {
						return err
					}
					*tryStopped = false
					if got != record.Sample {
						return sessionlaunch.ErrHeld
					}
					if err := stopSnajpagentArchiveHost(ctx, host, retained, record.Sample.Target); err != nil {
						*tryStopped = true
						return err
					}
					_, err := observeSnajpagentArchiveStopped(ctx, host, record.Sample.Target, func(ctx context.Context) error { return ctx.Err() })
					return err
				}, func() error {
					// Before Stop there is no terminal invocation for a
					// stopped-only recovery to acknowledge.
					return sessionlaunch.ErrHeld
				})
				if strings.Join(host.calls, " ") != "stop current" {
					t.Fatalf("reopened prepared owner: helper sequence %v, error %v", host.calls, err)
				}
			} else {
				err = live()
			}
			if tc.passes && (err != nil || got != sample) || !tc.passes && !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("recheck: %v", err)
			}
			counts := [3]int{queueCalls - 1, f.current - 2, int(f.reads.Load()) - 1}
			if counts != tc.counts {
				t.Fatalf("Queue, InspectCurrent, page = %v, want %v", counts, tc.counts)
			}
			t.Logf("Queue, InspectCurrent, page = %v", counts)
		})
	}
}

func TestSnajpagentArchiveCohortQueueEvidence(t *testing.T) {
	f := newArchiveFixture(t)
	member := SnajpagentArchiveMemberSeal{Worker: f.worker, ReadySHA256: planDigest("ready member"), FirstInput: f.lead.Input, Sampled: f.stopped,
		Request: sessionview.PrepareShutdownRequest{RequestID: strings.Repeat("8", 32)}}
	final := f.stopped
	final.Sequence++
	next := member
	next.Worker.Worker.Member = "next"
	next.Request.RequestID = strings.Repeat("9", 32)
	cohort := SnajpagentArchiveCohort{Members: []SnajpagentArchiveMemberSeal{member, next},
		Final: &SnajpagentArchiveCohortCut{Members: []ownerlaunch.StoppedJournalSnapshot{final, f.stopped}}}
	for _, tc := range []struct {
		name       string
		generation uint64
		prepared   bool
	}{
		{name: "unbound final IRC cut"},
		{name: "unresolved bound member", generation: 7},
		{name: "prepared member prefix", generation: 7, prepared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cohort.Members[0].Request.Generation = tc.generation
			if tc.prepared {
				cohort.Members[0].Receipt = &sessionview.PrepareShutdownReceipt{Status: sessionview.Prepared}
			}
			id, cut, err := cohort.memberQueueEvidence(0, member.Worker, member.ReadySHA256, member.FirstInput)
			if err != nil || id != member.Request.RequestID || (cut == nil) != (tc.generation == 0) || cut != nil && *cut != final {
				t.Fatalf("prior member queue cut: %v, %v", cut, err)
			}
			id, cut, err = cohort.memberQueueEvidence(1, next.Worker, next.ReadySHA256, next.FirstInput)
			if err != nil || cut != nil || id != next.Request.RequestID {
				t.Fatalf("unbound sibling inherited another member's Queue proof: %v, %v", cut, err)
			}
			if _, _, err := cohort.memberQueueEvidence(0, next.Worker, next.ReadySHA256, next.FirstInput); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatalf("crossed member was not held: %v", err)
			}
		})
	}
}

func TestSnajpagentArchiveResumedQueueEvidence(t *testing.T) {
	f := newArchiveFixture(t)
	f.services.turns = true
	incoming := f.stopped
	incoming.Owner.InstanceID = strings.Repeat("2", 32)
	incoming.Sequence--
	incoming.End--
	continuity := sessionlaunch.WriterContinuity{Owner: f.lead.Owner, FirstOwner: incoming.Owner, FirstInput: f.lead.Input,
		Incoming: &incoming, Intervals: []sessionlaunch.WriterInterval{{Owner: incoming.Owner, Outgoing: &incoming},
			{Owner: f.lead.Owner, Incoming: &incoming}}}
	open := f.services.open
	f.services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		if req.continuity == nil {
			t.Fatal("resumed writer lost its protected history continuity")
		}
		req.continuity = nil
		return open(ctx, pool, req)
	}
	queues := 0
	f.services.queueEmpty = func(ctx context.Context, _ ownerlaunch.JournalSnapshot, _ string, check func(context.Context) error) error {
		queues++
		return check(ctx)
	}
	ctx := t.Context()
	check := func(ctx context.Context) error { return ctx.Err() }
	ref := f.audience.handle.Conversation
	for _, cut := range []*ownerlaunch.StoppedJournalSnapshot{nil, &f.stopped} {
		got, err := verifySnajpagentArchiveIdle(ctx, f.services, f.lead, ref, stop.Settled{}, f.initialSeq, check, check,
			func(ctx context.Context) bool { return ctx.Err() == nil }, nil, continuity, nil, nil, nil, cut, providerconfig.Model{})
		if err != nil || got != f.stopped {
			t.Fatalf("recheck resumed writer: %v", err)
		}
	}
	if queues != 1 || f.current != 4 || f.reads.Load() != 2 {
		t.Fatalf("resumed writer Queue %d, InspectCurrent %d, pages %d", queues, f.current, f.reads.Load())
	}
}

func TestSnajpagentArchivedUploadRemainsColdOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the managed owner requires a non-root workspace UID")
	}
	s, prepared, receipt, spec := snajpagentCompositionFixture(t)
	receipt.Request.HostProvider, receipt.Request.Sensitive, receipt.Request.AutomaticGoal = "fixture-gateway", false, true
	receipt.Snajpagent.GoalPolicyV1 = true
	input := &receipt.Request.InitialInput
	input.Text = ""
	input.PayloadDigest = input.digest()
	private := &sessionview.PrivateInput{Literals: []string{prepared.Wire}}
	var err error
	input.PrivateInputSHA256, err = private.Digest(prepared.Wire)
	if err != nil {
		t.Fatal(err)
	}
	spec.WorkspaceUID = uint32(os.Geteuid())
	spec.Descriptor.AppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	installed, provider, _ := installedWorkerFixture(t, s, receipt.Request)
	installed.ManagedSessionV1, installed.GatewayTurns = true, GatewayTurnsWrite
	installed.CheckHistoryPair = func(ctx context.Context) error { return ctx.Err() }
	provider.GatewayExactTokenCountOff = true
	ini, err := providerconfig.Prepare(provider)
	if err != nil {
		t.Fatal(err)
	}
	spec.Worker.ConfigDigest = planDigest(string(ini.INI))
	receipt.Snajpagent.ConfigDigest = spec.Worker.ConfigDigest
	spec.Worker.GoalPolicyV1 = true
	spec.Worker.ManagedNewV1, err = receipt.managedCommitment()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.publishSnajpagentCreationReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	ctx, peer := t.Context(), newSnajpagentCompositionPeer()
	progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
	if err != nil {
		t.Fatal(err)
	}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	observed := compositionInputObservation(ref, *input)
	issuance, err := json.Marshal(snajpagentInitialInputIssuance{Schema: 1, ReceiptID: receipt.ReceiptID, Observation: observed.Observation,
		Owner: ref.Owner, Wire: prepared.Wire, PrivateInput: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishSnajpagentPrivateFile(s.snajpagentInitialInputPath(receipt), issuance); err != nil {
		t.Fatal(err)
	}
	progress, err = s.publishSnajpagentCreationReady(ctx, receipt, spec, peer, peer,
		func(context.Context, sessionlaunch.InitialInputRef) (snajpagentObservedInput, error) {
			return observed, nil
		})
	if err != nil || progress.Phase != sessionlaunch.Ready {
		t.Fatalf("annotated initial input was not proved: %v", err)
	}
	dir := spec.Worker.WorkingDirectory
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 8\nslug: %s\nbackend:\n  kind: snajpagent\n  contract: 1\n  session_incarnation: %s\ncreation:\n  state: ready\n  goal_sha256: %s\n  initial_goal_sent: true\nrepositories: []\n",
		receipt.Request.Slug, spec.Descriptor.Incarnation, planDigest(""))
	if err := os.WriteFile(filepath.Join(dir, session.ManifestName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.md"), []byte("---\nlifecycle: active\n---\n# Upload\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newArchiveFixtureForRetainedOrigin(t, s, receipt, spec, peer, observed.Native.Sequence)
	s, scope := f.server, f.audience.receipt
	s.config.SnajpagentNew = installed
	record, _, _ := writeTerminalSnajpagentArchiveFixture(t, f, false)
	originalApp := spec.Descriptor.AppStorePath
	if s.config.PackageRoot == originalApp {
		t.Fatal("fixture reader must differ from the original app")
	}
	inv := retainedInventory{SnajpagentInventoryScope: SnajpagentInventoryScope{RecoveryApp: s.config.PackageRoot}}
	terminal, _, err := readSnajpagentArchivedRecord(scope, record.OperationID)
	if err != nil || !inv.canRecoverArchivedApp(originalApp, terminal) {
		t.Fatalf("crossed app held the annotated cold-only archive: %v", err)
	}
	archived, err := s.openSnajpagentArchivedHistory(ctx, scope)
	if err != nil {
		t.Fatal("proved archived upload was held", err)
	}
	if !archived.audience.archived || archived.leadFork != nil || archived.leadContinuity.FirstInput != observed.Native {
		t.Error("cold read did not retain the original annotated Submit")
	}
	archived.release()
	if _, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Resume admitted cold-only coverage: %v", err)
	}
	covered := *record.Receipt
	covered.Proof.DirectCovered = true
	record.Receipt = &covered
	if _, err := snajpagentManagedResumeCut(record, supervisor.WorkerRequest{}); err != nil {
		t.Fatal("upload refusal fixture did not otherwise carry positive coverage", err)
	}
	if err := s.checkSnajpagentResumeLaunch(ctx, scope, record.Sample, supervisor.WorkerLaunchProjection{Config: ini.INI, Request: spec.Worker}, spec.Descriptor.AppStorePath); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("annotated origin was eligible for replacement: %v", err)
	}
	installed.ManagedSessionV1 = false
	if incompatible, err := s.openSnajpagentArchivedHistory(ctx, scope); !errors.Is(err, sessionlaunch.ErrHeld) {
		if incompatible != nil {
			incompatible.release()
		}
		t.Fatalf("incompatible archive reader admitted annotated upload: %v", err)
	}
}

type archiveDrainHostFixture struct {
	archiveFixtureHost
	currentReplies []hostcontroller.HostObservation
	stopReplies    []hostcontroller.HostObservation
	calls          []string
	onStop         func()
}

func (h *archiveDrainHostFixture) InspectCurrent(ctx context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	if ctx.Err() != nil || ref != h.f.lead.Running.InvocationRef || len(h.currentReplies) == 0 {
		h.t.Fatal("unexpected current inspection")
	}
	h.calls = append(h.calls, "current")
	reply := h.currentReplies[0]
	h.currentReplies = h.currentReplies[1:]
	return reply, nil
}

func (h *archiveDrainHostFixture) Inspect(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	h.t.Fatal("lifecycle caller used historical inspection as current evidence")
	return hostcontroller.HostObservation{}, nil
}

func (h *archiveDrainHostFixture) Stop(ctx context.Context, ref hostcontroller.InvocationRef) (hostcontroller.HostObservation, error) {
	if ctx.Err() != nil || ref != h.f.lead.Running.InvocationRef || len(h.stopReplies) == 0 {
		h.t.Fatal("unexpected conditional Stop")
	}
	h.calls = append(h.calls, "stop")
	reply := h.stopReplies[0]
	h.stopReplies = h.stopReplies[1:]
	if h.onStop != nil {
		h.onStop()
	}
	return reply, nil
}

func TestSnajpagentArchiveHostAcknowledgement(t *testing.T) {
	f, _ := newRetainedForkArchiveFixture(t)
	f.lock(t)
	current := sessionlifecycle.Retained{Binding: f.lead.Binding, Descriptor: f.lead.Spec.Descriptor,
		Invocation: f.lead.Running.InvocationRef}
	target := f.access.target
	running := f.lead.Running
	stopped := hostcontroller.HostObservation{InvocationRef: running.InvocationRef, Outcome: hostcontroller.Stopped}
	unknown := hostcontroller.HostObservation{InvocationRef: target.Invocation, Outcome: hostcontroller.Unknown}
	pending := unknown
	pending.ErrorCode = "current_invocation_unproved"
	crossed := stopped
	crossed.InvocationID = strings.Repeat("a", 32)
	oldBoot := stopped
	oldBoot.BootID = "00000000-0000-4000-8000-000000000001"
	noncurrent := stopped
	noncurrent.RequestID = "00000000-0000-4000-8000-000000000002"
	for _, tc := range []struct {
		name, calls    string
		active, fresh  bool
		current, stop  []hostcontroller.HostObservation
		holds, cancel  bool
		withdraw, solo bool
	}{
		{name: "passive", calls: "current", current: []hostcontroller.HostObservation{stopped}},
		{name: "fresh cohort ACK", calls: "current stop current", active: true, fresh: true,
			current: []hostcontroller.HostObservation{running, stopped}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "fresh uncertain then terminal", calls: "current stop current stop current", active: true, fresh: true,
			current: []hostcontroller.HostObservation{running, stopped, stopped}, stop: []hostcontroller.HostObservation{unknown, stopped}},
		{name: "fresh uncertain then still running", calls: "current stop current", active: true, fresh: true, holds: true,
			current: []hostcontroller.HostObservation{running, running}, stop: []hostcontroller.HostObservation{unknown}},
		{name: "fresh cancelled despite exact ACK", calls: "current stop", active: true, fresh: true, cancel: true, holds: true,
			current: []hostcontroller.HostObservation{running}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "fresh exact ACK then proof withheld", calls: "current stop current", active: true, fresh: true, holds: true,
			current: []hostcontroller.HostObservation{running, pending}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "fresh exact ACK then authority withdrawn", calls: "current stop", active: true, fresh: true, withdraw: true, holds: true,
			current: []hostcontroller.HostObservation{running}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "reopened cohort exact terminal", calls: "current stop current", active: true,
			current: []hostcontroller.HostObservation{stopped, stopped}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "reopened cohort running", calls: "current", active: true, holds: true, current: []hostcontroller.HostObservation{running}},
		{name: "reopened cohort pending", calls: "current", active: true, holds: true, current: []hostcontroller.HostObservation{pending}},
		{name: "reopened cohort wrong invocation", calls: "current", active: true, holds: true, current: []hostcontroller.HostObservation{crossed}},
		{name: "reopened cohort old boot", calls: "current", active: true, holds: true, current: []hostcontroller.HostObservation{oldBoot}},
		{name: "reopened cohort prior request no longer current", calls: "current", active: true, holds: true,
			current: []hostcontroller.HostObservation{noncurrent}},
		{name: "terminal ACK reply lost", calls: "current stop", active: true, holds: true,
			current: []hostcontroller.HostObservation{stopped}, stop: []hostcontroller.HostObservation{unknown}},
		{name: "solo terminal ACK replay", calls: "current stop current", solo: true,
			current: []hostcontroller.HostObservation{stopped, stopped}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "solo terminal stops being current", calls: "current stop current", solo: true, holds: true,
			current: []hostcontroller.HostObservation{stopped, noncurrent}, stop: []hostcontroller.HostObservation{stopped}},
		{name: "solo remains running", calls: "current", solo: true, holds: true, current: []hostcontroller.HostObservation{running}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			allowed := true
			check := func(ctx context.Context) error {
				if !allowed {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			host := &archiveDrainHostFixture{archiveFixtureHost: archiveFixtureHost{f: f, t: t}, currentReplies: tc.current,
				stopReplies: tc.stop, onStop: func() {
					if tc.cancel {
						cancel()
					}
					if tc.withdraw {
						allowed = false
					}
				}}
			var err error
			if tc.solo {
				var observed hostcontroller.HostObservation
				observed, err = observeSnajpagentArchiveStopped(ctx, host, target, check)
				if err == nil {
					err = reconcileSnajpagentArchiveStop(ctx, host, current, target, observed, check)
				}
			} else {
				_, err = stopSnajpagentArchiveCohortHost(ctx, host, current, target, running, tc.active, tc.fresh, check)
			}
			if (err != nil) != tc.holds || strings.Join(host.calls, " ") != tc.calls ||
				len(host.currentReplies) != 0 || len(host.stopReplies) != 0 {
				t.Fatalf("drain proof hold=%v, helper sequence=%v", err, host.calls)
			}
		})
	}
}

func TestArchiveRoomSealedJournalAcrossArchivedPreflights(t *testing.T) {
	f := newArchiveFixture(t)
	f.lock(t)
	f.services.turns = true
	f.readFailure = errors.New("no public page")
	f.services.verifyArchive = func(_ context.Context, got ownerlaunch.StoppedJournalSnapshot) error {
		if got != f.stopped {
			t.Fatal("different live journal")
		}
		return nil
	}
	sample, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services)
	if err != nil || f.reads.Load() != 0 {
		t.Fatal("live preflight depended on public history", err)
	}
	j := sample.Journal
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	verifier := filepath.Join(t.TempDir(), "verifier")
	id := func(v ownerlaunch.JournalFileID) map[string]uint64 {
		return map[string]uint64{"device": v.Device, "inode": v.Inode}
	}
	// The fixture journal has no public rows. Only the exact native
	// stopped proof is available to the three lifecycle consumers.
	frame, err := json.Marshal(map[string]any{
		"type": "settled_eof", "session_id": j.Owner.SessionID, "instance_id": j.Owner.InstanceID,
		"directory": id(j.Directory), "journal": id(j.Journal), "lock": id(j.Lock),
		"through": map[string]any{"seq": j.Sequence, "end": j.End, "sha256": j.SHA256},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verifier, []byte("#!"+shell+"\ntest \"$1\" = --internal-stop-evidence-v1 || exit 1\nprintf '%s\\n' '"+string(frame)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	writers := sessionlaunch.WriterContinuity{Owner: j.Owner, FirstOwner: j.Owner,
		FirstInput: sessionview.Receipt{Sequence: f.initialSeq, RequestID: f.initialID, Status: sessionview.Committed, Event: "input_received"},
		Intervals:  []sessionlaunch.WriterInterval{{Owner: j.Owner, Outgoing: &j}}}
	prove := func(path string) error {
		return proveSnajpagentStoppedCut(t.Context(), path, archiveCommunicationRef(sample), j, writers, f.initialSeq, f.initialID, nil, context.Context.Err)
	}
	if prove("") == nil {
		t.Fatal("fixture unexpectedly rendered")
	}
	receipt := snajpagentCreationReceipt{}
	receipt.Request.Team = &snajpagentNewTeam{}
	lead := f.lead
	lead.Spec.Worker.FixedPrimarySelection = true
	services := &SnajpagentNewServices{ManagedSessionV1: true}
	options := SnajpagentArchivePreflightOptions{ArchiveVerifier: verifier, Config: f.config}
	options.Config.PackageRoot = lead.Spec.Descriptor.AppStorePath
	for _, action := range []string{"archive", "revive", "delete"} {
		options.Operation = action
		options.ArchivedFrom = ""
		if action != "archive" {
			if options.useNativeRoomArchive(services, receipt, lead) {
				t.Fatal("accepted live", action)
			}
			options.ArchivedFrom = f.request.OperationID
		}
		if !options.useNativeRoomArchive(services, receipt, lead) {
			t.Fatal("missing verifier", action)
		}
		if err := prove(options.ArchiveVerifier); err != nil {
			t.Fatal(action, err)
		}
	}
	receipt.Request.Team = nil
	receipt.Request.Kind = "new"
	lead.Spec.Worker.FixedPrimarySelection = false
	lead.Spec.Worker.AllowPrimarySelection = true
	options.Operation, options.ArchivedFrom = "archive", ""
	if path := options.soloVerifier(services, receipt, lead); path != verifier || prove(path) != nil {
		t.Fatal("missing sealed Solo verification")
	}
	options.Operation = "delete"
	if options.soloVerifier(services, receipt, lead) != "" {
		t.Fatal("used archive proof for live Delete")
	}
	options.ArchivedFrom = f.request.OperationID
	if options.soloVerifier(services, receipt, lead) != filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent") {
		t.Fatal("archived Delete lost the original settled journal verifier")
	}
	options.Operation = "revive"
	if options.soloVerifier(services, receipt, lead) != "" {
		t.Fatal("archive verification used for Solo resume")
	}
	j.SHA256 = planDigest("crossed")
	if prove(verifier) == nil {
		t.Fatal("accepted another sealed journal")
	}
}

func TestSnajpagentArchiveRefusedSoloRechecksQueue(t *testing.T) {
	f := newQualifiedArchiveFixture(t, true)
	f.lock(t)
	sample, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services)
	if err != nil {
		t.Fatal(err)
	}
	previous := &SnajpagentArchiveRecord{Phase: "rejected", Sample: sample, Request: sessionview.PrepareShutdownRequest{Generation: 1}}
	previous.Receipt = &sessionview.PrepareShutdownReceipt{Request: previous.Request, Status: sessionview.Rejected, Scoped: true, Detail: "subscription credential protection is unavailable"}
	f.access.previous = previous
	called := false
	f.services.queueEmpty = func(_ context.Context, pin ownerlaunch.JournalSnapshot, _ string, _ func(context.Context) error) error {
		called = pin == f.snapshot
		return sessionlaunch.ErrHeld
	}
	if _, err := f.server.preflightSnajpagentArchive(t.Context(), f.request, f.access, f.services); !errors.Is(err, sessionlaunch.ErrHeld) || !called {
		t.Fatalf("refusal with queued input: %v, queue checked %t", err, called)
	}
}
