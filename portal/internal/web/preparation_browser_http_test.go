package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// Run in the ordinary package suite: no Playwright flag or mocked POST route.
func TestSessionPreparationShippedBrowserHTTP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is supplied by the Nix check environment")
	}
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("managed=%t", managed), func(t *testing.T) {
			server := creationSettingsTestServer(t)
			server.config.PackageRoot = t.TempDir()
			contractPath := filepath.Join(server.config.PackageRoot, "share/workspace-portal/runtime-contract.json")
			if err := os.MkdirAll(filepath.Dir(contractPath), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(contractPath, []byte(`{"codexAutomaticGoals":1,"workspaceReportingPolicy":4}`), 0600); err != nil {
				t.Fatal(err)
			}
			if !managed {
				server.installedTeams = nil
			}
			httpServer := httptest.NewUnstartedServer(nil)
			server.config.BaseURL = "http://" + httpServer.Listener.Addr().String()
			server.trustedOrigins = []string{server.config.BaseURL}
			httpServer.Config.Handler = server.Handler()
			httpServer.Start()
			defer httpServer.Close()
			command := exec.Command(node, "preparation_browser_http_test.cjs", httpServer.URL, strconv.FormatBool(managed))
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("shipped preparation HTTP contract: %v\n%s", err, output)
			} else {
				t.Log(string(output))
			}
			server.operationMu.Lock()
			defer server.operationMu.Unlock()
			for index, provider := range []string{"openai", "pool", ""} {
				id := preparationTestID(index + 1)
				record, found := server.preparations[id]
				if !found || record.Snapshot == nil || record.Snapshot.Input.Provider != provider {
					t.Fatalf("request %s: provider not durably accepted: %#v", id, record)
				}
				choice := record.Snapshot.Input.AutomaticGoals
				if index == 0 && choice != nil || index > 0 && (choice == nil || *choice != (index == 1)) {
					t.Fatalf("request %s: automatic goal choice was not retained", id)
				}
			}
		})
	}
}

func TestSessionPreparationMountedWriterRecovery(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run the mounted preparation regression")
	}
	for _, mode := range []string{"observer-to-owner", "owner-only", "owner-loss"} {
		t.Run(mode, func(t *testing.T) {
			owner := creationSettingsTestServer(t)
			// creationSettingsTestServer installs its team catalogue directly
			// for UI tests. Supply the complete restart tuple for the other
			// handlers, on the same writer and upload directories as owner.
			config := &owner.config
			config.UserStateRoot = filepath.Dir(filepath.Dir(owner.operationStore.directory))
			app, err := filepath.EvalSymlinks(config.HostProfile)
			if err != nil {
				t.Fatal(err)
			}
			config.PackageRoot = app
			runtimeDir := t.TempDir()
			config.RegistrationMarker = filepath.Join(runtimeDir, "registration.json")
			config.CodexSocket = filepath.Join(runtimeDir, "codex.sock")
			packageFile := filepath.Join(app, "share", "dev-workspace", "package.json")
			if err := os.MkdirAll(filepath.Dir(packageFile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(packageFile, []byte(`{"schema":1,"activationEnvironmentAliases":[],"routerSocket":"/fixture/router.sock","userNamespace":"fixture","agent_teams":{"managed":false}}`), 0600); err != nil {
				t.Fatal(err)
			}

			var writes atomic.Int32
			var faultCleared atomic.Bool
			owner.preparationSync = func(directory string) error {
				if directory == owner.preparationDirectory(false) && writes.Add(1) >= 2 && !faultCleared.Load() {
					return errors.New("fixture interruption confirming running preparation")
				}
				return syncPreparationDirectory(directory)
			}
			var dispatches atomic.Int32
			owner.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
				dispatches.Add(1)
				<-ctx.Done()
				return "", ctx.Err()
			}
			httpServer := httptest.NewUnstartedServer(nil)
			owner.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
			owner.trustedOrigins = []string{owner.config.BaseURL}
			if err := owner.initUploads(t.Context()); err != nil {
				t.Fatal(err)
			}
			owner.uploadStore.MinFreeBytes = 0
			observer := reopenManagedNewServer(t, owner.config)
			ownerHandler, observerHandler := owner.Handler(), observer.Handler()
			var cold atomic.Pointer[Server]
			httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/fixture/cold" && mode == "owner-loss" {
					if dispatches.Load() != 0 {
						http.Error(w, "fixture dispatched before loss", http.StatusConflict)
						return
					}
					observer.Close()
					owner.Close()
					reopen, err := New(owner.config)
					if err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					cold.Store(reopen)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if reopen := cold.Load(); reopen != nil {
					reopen.Handler().ServeHTTP(w, r)
					return
				}
				switch r.Header.Get("X-Fixture-Portal") {
				case "observer":
					observerHandler.ServeHTTP(w, r)
				case "owner-recovery":
					faultCleared.Store(true)
					ownerHandler.ServeHTTP(w, r)
				default:
					ownerHandler.ServeHTTP(w, r)
				}
			})
			httpServer.StartTLS()
			defer func() {
				httpServer.Close()
				if reopen := cold.Load(); reopen != nil {
					reopen.Close()
				}
			}()

			command := exec.CommandContext(t.Context(), "node", "preparation_browser_http_test.cjs", httpServer.URL, mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("mounted preparation recovery: %v\n%s", err, output)
			}
			if dispatches.Load() != 1 {
				t.Fatalf("original request dispatched %d times", dispatches.Load())
			}
			observer.operationMu.Lock()
			defer observer.operationMu.Unlock()
			if len(observer.preparationWork) != 0 || len(observer.preparations) != 0 {
				t.Fatal("foreign observation adopted preparation custody")
			}
		})
	}
}

func TestManagedNewShippedBrowserHTTP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is supplied by the Nix check environment")
	}
	for _, sensitive := range []bool{false, true} {
		t.Run(fmt.Sprintf("sensitive=%t", sensitive), func(t *testing.T) {
			testManagedNewShippedBrowserHTTP(t, node, sensitive)
		})
	}
}

func testManagedNewShippedBrowserHTTP(t *testing.T, node string, sensitive bool) {
	t.Helper()
	original, _, runtime := managedNewFixture(t)
	catalogPath := filepath.Join(t.TempDir(), "codex-providers.json")
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
	statePath, err := codexproviders.StatePath(original.config.UserStateRoot, original.config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	peer := newSnajpagentCompositionPeer()
	runtime.host = peer
	trackingFailure := filepath.Join(t.TempDir(), "hold-ready-tracking")
	t.Setenv("SNAJPAGENT_FIXTURE_HOLD_TRACKING", trackingFailure)
	tracking := filepath.Join(original.config.PackageRoot, "libexec", "workspace-portal", "dev-session")
	if err := os.MkdirAll(filepath.Dir(tracking), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("../../../libexec/dev-session")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tracking, []byte(`#!/bin/sh
for last do :; done
if [ "$last" = ready ] && [ -f "$SNAJPAGENT_FIXTURE_HOLD_TRACKING" ]; then exit 23; fi
`+"exec ruby "+strconv.Quote(source)+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// The production tracking writer sets Git exclusions for sensitive files.
	if sensitivitySetup := exec.Command("git", "-C", original.config.Workspace, "init", "-q"); sensitive {
		if output, err := sensitivitySetup.CombinedOutput(); err != nil {
			t.Fatalf("initialize disposable tracking fixture: %v: %s", err, output)
		}
	}
	var roots, submits, lookups, authorityReads atomic.Int32
	var actionOff, readOff atomic.Bool
	type progressDeadlineKey struct{}
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		if actionOff.Load() {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		if !register {
			return nil
		}
		roots.Add(1)
		return os.Symlink(app, root)
	}
	done := make(chan error, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var current atomic.Pointer[Server]
	runtime.verifyOwner = func(_ context.Context, dotdir, _ string, owner ownerlaunch.Owner) error {
		if owner != peer.owner {
			return sessionlaunch.ErrConflict
		}
		directory := filepath.Join(dotdir, "sessions", owner.SessionID)
		if _, err := os.Stat(directory); err == nil {
			return nil
		}
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		record, err := current.Load().readManagedPreparation(preparationTestID(1))
		if err != nil {
			return err
		}
		receipt := record.managedReceipt()
		operation := receipt.Request.InitialInput.OperationID
		startSnajpagentNewRuntimePeer(t, directory, done, func(w *initialInputWirePeer, index int) error {
			if err := w.hello(owner.SessionID, owner.InstanceID); err != nil {
				return err
			}
			final := initialInputFrame{"type": "result", "id": operation, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}
			if index == 0 {
				if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
					return err
				}
				if err := w.expect(initialInputFrame{"type": "submit", "generation": 7, "id": operation, "text": "Sealed browser text"}); err != nil {
					return err
				}
				submits.Add(1)
				select {
				case <-release:
				case <-t.Context().Done():
					return t.Context().Err()
				}
				return w.reply(final)
			}
			lookups.Add(1)
			if index == 1 {
				final = initialInputFrame{"type": "result", "id": operation, "status": "pending"}
			}
			return w.exchange(initialInputFrame{"type": "receipt", "id": operation}, final)
		})
		return nil
	}

	web := httptest.NewUnstartedServer(nil)
	config := original.config
	config.BaseURL = "https://" + web.Listener.Addr().String()
	config.SnajpagentHistory = &SnajpagentHistoryServices{
		HostStateRoot: runtime.HostStateRoot,
		protected: &snajpagentProtectedHistoryServices{host: peer, checkPair: func(ctx context.Context) error {
			authorityReads.Add(1)
			if readOff.Load() {
				return sessionlaunch.ErrHeld
			}
			if remaining, ok := ctx.Value(progressDeadlineKey{}).(*int); ok {
				*remaining -= 1
				if *remaining == 0 {
					<-ctx.Done()
					return ctx.Err()
				}
			}
			return nil
		}},
	}
	config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: "fixture-gateway"}
	original.Close()
	readOnly := config
	readOnly.snajpagentWebNew = nil
	uncoupled := reopenManagedNewServer(t, readOnly)
	refused := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, readOnly.BaseURL+"/sessions", strings.NewReader("backend=snajpagent"))
	request.Header.Set("Origin", readOnly.BaseURL)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	uncoupled.Handler().ServeHTTP(refused, request)
	if refused.Code != http.StatusNotFound {
		t.Fatalf("read-only composition activated managed New: %d", refused.Code)
	}
	uncoupled.Close()
	current.Store(reopenManagedNewServer(t, config))
	foreign := reopenManagedNewServer(t, config)
	web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fixture/release":
			releaseOnce.Do(func() { close(release) })
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/disable":
			actionOff.Store(true)
			current.Load().Close()
			disabled := config
			// Retain the tested worker adapter for passive receipt lookup,
			// but remove action admission from the new portal.
			passive := *config.snajpagentWebNew
			passive.runtime.managedPolicy = nil
			disabled.snajpagentWebNew = &passive
			reopened, err := New(disabled)
			if err != nil {
				http.Error(w, "cold fixture failed", http.StatusInternalServerError)
				return
			}
			current.Store(reopened)
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/hold-tracking":
			if err := os.WriteFile(trackingFailure, nil, 0600); err != nil {
				http.Error(w, "tracking fixture setup", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/verify-tracking-window":
			server := current.Load()
			record, err := server.readManagedPreparation(preparationTestID(1))
			if err != nil {
				http.Error(w, "missing original preparation", http.StatusInternalServerError)
				return
			}
			receipt := record.managedReceipt()
			spec := newSnajpagentLaunchSpec(receipt, runtime)
			controller := sessionlaunch.Controller{Bindings: session.BackendBindingStore{Root: config.UserStateRoot, Workspace: config.Workspace}}
			progress, err := controller.Inspect(spec)
			summary, trackingErr := session.FindSnajpagentTracking(config.Workspace, record.Slug)
			if err != nil || trackingErr != nil || progress.Phase != sessionlaunch.Ready || progress.Lead != peer.owner ||
				progress.Input.Sequence != 25 || !matchesSnajpagentTracking(summary, receipt, "prepare") ||
				server.proveSnajpagentReadyInput(receipt, progress) != nil {
				http.Error(w, "fixture did not stop after original committed input", http.StatusInternalServerError)
				return
			}
			if err := os.Remove(trackingFailure); err != nil {
				http.Error(w, "tracking fixture setup", http.StatusInternalServerError)
				return
			}
			foreign.Close()
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/custody":
			server := current.Load()
			record, err := server.readManagedPreparation(preparationTestID(1))
			if err != nil {
				http.Error(w, "missing original preparation", http.StatusInternalServerError)
				return
			}
			receipt := record.managedReceipt()
			proof := r.URL.Query().Get("proof")
			path := filepath.Join(config.Workspace, "work", record.Slug, session.ManifestName)
			if proof == "issuance" {
				path = server.snajpagentInitialInputPath(receipt)
			}
			if r.URL.Query().Get("restore") == "true" {
				err = os.Rename(path+".fixture", path)
			} else {
				err = os.Rename(path, path+".fixture")
				if err == nil && proof == "foreign" {
					var raw []byte
					raw, err = os.ReadFile(path + ".fixture")
					foreign := strings.Replace(string(raw), receipt.Snajpagent.SessionIncarnation, strings.Repeat("b", 64), 1)
					if err == nil && foreign == string(raw) {
						err = errors.New("original incarnation missing from tracking fixture")
					}
					if err == nil {
						err = os.WriteFile(path, []byte(foreign), 0600)
					}
				}
			}
			if err != nil {
				http.Error(w, "custody fixture setup", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/codex-reserved":
			if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
				http.Error(w, "provider fixture setup", http.StatusInternalServerError)
				return
			}
			const catalogJSON = `{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`
			state := codexproviders.State{Schema: 1, Workspace: config.WorkspaceName, Root: config.Workspace, Socket: config.CodexSocket, Active: "openai",
				Operation: &codexproviders.Operation{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: "openai", CatalogDigest: strings.Repeat("a", 64), Phase: "applying"}}
			raw, err := json.Marshal(state)
			if err == nil {
				err = os.WriteFile(catalogPath, []byte(catalogJSON), 0600)
			}
			if err == nil {
				err = os.WriteFile(statePath, raw, 0600)
			}
			server := current.Load()
			_, observed, readErr := server.providerState()
			if err != nil || readErr != nil || !observed.Operation.Reserved() || server.requireProviderAdmission() == nil {
				http.Error(w, "Codex fixture did not establish its independent reservation", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/codex-missing":
			if err := os.Remove(catalogPath); err != nil {
				http.Error(w, "provider fixture setup", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/codex-clear":
			if err := os.Remove(statePath); err != nil {
				http.Error(w, "provider fixture setup", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/fixture/counts":
			current.Load().writeJSON(w, http.StatusOK, map[string]int32{
				"authority": authorityReads.Load(), "roots": roots.Load(), "submits": submits.Load(), "lookups": lookups.Load(),
			})
		case "/fixture/revoke-read":
			readOff.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			if checks := r.Header.Get("X-Fixture-Progress-Deadline"); checks != "" {
				remaining, err := strconv.Atoi(checks)
				if err != nil || remaining < 2 {
					http.Error(w, "invalid final progress proof count", http.StatusBadRequest)
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), progressDeadlineKey{}, &remaining))
			}
			if r.Header.Get("X-Fixture-Portal") == "foreign" {
				foreign.Handler().ServeHTTP(w, r)
				return
			}
			current.Load().Handler().ServeHTTP(w, r)
		}
	})
	wrongHost := httptest.NewRequest(http.MethodPost, "https://alias.invalid/sessions", strings.NewReader("backend=snajpagent"))
	wrongHost.Header.Set("Origin", config.BaseURL)
	wrongHost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refusal := httptest.NewRecorder()
	current.Load().Handler().ServeHTTP(refusal, wrongHost)
	if refusal.Code != http.StatusNotFound {
		t.Fatalf("managed POST on wrong host = %d: %s", refusal.Code, refusal.Body.String())
	}
	web.Start()
	defer web.Close()
	defer func() { current.Load().Close() }()
	command := exec.Command(node, "preparation_browser_http_test.cjs", web.URL, "snajpagent", strconv.FormatBool(sensitive))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("shipped managed New HTTP: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("original-owner observation did not finish")
	}
	s := current.Load()
	record, err := s.readManagedPreparation(preparationTestID(1))
	if err != nil || record.Snapshot.Input.Sensitive != sensitive || record.Snapshot.Input.BrowserNotificationsEnabled == nil ||
		*record.Snapshot.Input.BrowserNotificationsEnabled || record.Snapshot.Input.AutomaticGoals == nil || *record.Snapshot.Input.AutomaticGoals {
		t.Fatalf("frozen request lost presence or privacy: %v", err)
	}
	writeCompletedRemovalMarker(t, s, record.Slug, strings.Repeat("c", 64), time.Now())
	readOff.Store(false)
	goneRequest := httptest.NewRequest(http.MethodGet, s.config.BaseURL+"/api/session-creations/"+record.RequestID, nil)
	goneRequest.Header.Set("X-Workspace-Preparation-Receipt", record.ReceiptID)
	gone := httptest.NewRecorder()
	s.Handler().ServeHTTP(gone, goneRequest)
	var status preparationStatus
	if gone.Code != http.StatusOK || json.Unmarshal(gone.Body.Bytes(), &status) != nil ||
		status.State != "gone" || status.ReceiptID != record.ReceiptID || status.Slug != "" || status.CanonicalURL != "" {
		t.Fatalf("gone original published destination or lost identity: %d %s", gone.Code, gone.Body.String())
	}
	s.Close()
	if roots.Load() != 1 || submits.Load() != 1 || lookups.Load() != 2 || peer.started != 1 || peer.workersStarted != 1 {
		t.Fatalf("effects: roots=%d submits=%d lookups=%d starts=%d workers=%d", roots.Load(), submits.Load(), lookups.Load(), peer.started, peer.workersStarted)
	}
}

func TestManagedNewHTTPShutdownJoinsAcceptedWorker(t *testing.T) {
	original, _, runtime := managedNewFixture(t)
	peer := newSnajpagentCompositionPeer()
	runtime.host = peer
	entered, stopped := make(chan struct{}), make(chan struct{})
	type requestOwner struct{}
	runtime.managedPolicy = func(ctx context.Context, _ snajpagentCreationReceipt) error {
		if ctx.Value(requestOwner{}) != nil {
			return nil
		}
		close(entered)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	}
	config := original.config
	config.SnajpagentHistory = &SnajpagentHistoryServices{HostStateRoot: runtime.HostStateRoot,
		protected: &snajpagentProtectedHistoryServices{host: peer, checkPair: func(context.Context) error { return nil }}}
	config.snajpagentWebNew = &snajpagentWebNew{runtime: runtime, gateway: "fixture-gateway"}
	original.Close()
	s := reopenManagedNewServer(t, config)

	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), requestOwner{}, true))
	defer cancel()
	id := preparationTestID(1)
	body := "clientRequestId=" + id + "&backend=snajpagent&uploadScope=&name=managed&creation_date=2026-10-18&goal=Test&provider=fixture-gateway&model=fixture-model&effort=low"
	request := httptest.NewRequest(http.MethodPost, config.BaseURL+"/sessions", strings.NewReader(body)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", config.BaseURL)
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("managed handoff: %d %s", response.Code, response.Body.String())
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request cancellation stopped the accepted worker")
	}
	select {
	case <-stopped:
		t.Fatal("worker inherited the request context")
	default:
	}
	s.Close()
	select {
	case <-stopped:
	default:
		t.Fatal("shutdown returned before the managed worker joined")
	}
	if record, err := s.readManagedPreparation(id); err != nil || record.State != "handed_off" ||
		peer.started != 0 || peer.workersStarted != 0 {
		t.Fatalf("shutdown changed the accepted owner or started runtime: %s %v", record.State, err)
	}
}
