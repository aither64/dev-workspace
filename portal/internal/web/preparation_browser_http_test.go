package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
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
