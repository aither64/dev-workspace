package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"

	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestNamingRuntimeChildFixture(t *testing.T) {
	mode := os.Getenv("NAMING_RUNTIME_TEST_CHILD")
	if mode == "" {
		return
	}
	switch mode {
	case "provider-arguments":
		options, present := os.LookupEnv("RUBYOPT")
		data, _ := json.Marshal(map[string]any{"args": os.Args, "cwd": mustNamingCwd(), "options": options, "optionsPresent": present, "home": os.Getenv("CODEX_HOME"), "sqlite": os.Getenv("CODEX_SQLITE_HOME"), "provider": os.Getenv("NAMING_TEST_PROVIDER")})
		if namingTestPublish(os.Getenv("NAMING_TEST_RECORD"), data) != nil {
			os.Exit(3)
		}
		if _, err := os.Stdout.Write([]byte(`{"argv":[]}`)); err != nil {
			os.Exit(3)
		}
	case "hold":
		data, _ := json.Marshal(map[string]any{"args": os.Args, "cwd": mustNamingCwd(), "home": os.Getenv("CODEX_HOME"), "sqlite": os.Getenv("CODEX_SQLITE_HOME"), "remote": os.Getenv("CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED"), "provider": os.Getenv("NAMING_TEST_PROVIDER"), "pid": os.Getpid()})
		if namingTestPublish(os.Getenv("NAMING_TEST_RECORD"), data) != nil {
			os.Exit(3)
		}
		for {
			time.Sleep(time.Second)
		}
	case "exit":
		os.Exit(0)
	case "descendant":
		child := exec.Command(os.Args[0], "-test.run=^TestNamingRuntimeChildFixture$")
		child.Env = append(os.Environ(), "NAMING_RUNTIME_TEST_CHILD=hold")
		if child.Start() != nil {
			os.Exit(3)
		}
		if namingTestPublish(os.Getenv("NAMING_TEST_PID"), []byte(strconv.Itoa(child.Process.Pid))) != nil {
			os.Exit(3)
		}
		// Let the parent test observe the live group before the leader exits.
		for {
			if _, err := os.Stat(os.Getenv("NAMING_TEST_RELEASE")); err == nil {
				os.Exit(0)
			}
			time.Sleep(time.Millisecond)
		}
	}
	os.Exit(0)
}
func mustNamingCwd() string { cwd, _ := os.Getwd(); return cwd }

// Readers must see complete synthetic evidence, never the create/write window.
// CreateTemp owns a mode-0600 sibling; rename publishes it in the same directory.
func namingTestPublish(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".naming-evidence-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func namingTestWait(t *testing.T, path string) []byte {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			return data
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("synthetic child did not publish bounded fixture evidence")
	return nil
}

func TestNamingProviderArgumentsEnvironment(t *testing.T) {
	for _, test := range []struct {
		name, options string
		present       bool
	}{
		{name: "absent"},
		{name: "empty", present: true},
		{name: "custom", options: "--enable-did_you_mean -rfixture-feature", present: true},
		{name: "whitespace", options: " \t ", present: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			cwd := t.TempDir()
			t.Chdir(cwd)
			t.Setenv("RUBYOPT", test.options)
			if !test.present {
				if err := os.Unsetenv("RUBYOPT"); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("CODEX_HOME", "/caller/home")
			t.Setenv("CODEX_SQLITE_HOME", "/caller/sqlite")
			t.Setenv("NAMING_TEST_PROVIDER", "unchanged-provider")
			t.Setenv("NAMING_RUNTIME_TEST_CHILD", "provider-arguments")
			record := filepath.Join(root, "record")
			t.Setenv("NAMING_TEST_RECORD", record)
			if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nexec " + strconv.Quote(os.Args[0]) + " -test.run=^TestNamingRuntimeChildFixture$ -- \"$@\"\n"
			if err := os.WriteFile(filepath.Join(root, "bin/workspace-host"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			arguments, err := namingProviderArguments(context.Background(), context.Background(), root, "fixture", log.New(io.Discard, "", 0), time.Now())
			if err != nil || arguments == nil || len(arguments) != 0 {
				t.Fatalf("provider projection failed: %v", err)
			}
			var evidence struct {
				Args                                 []string
				OptionsPresent                       bool
				Cwd, Options, Home, SQLite, Provider string
			}
			if err := json.Unmarshal(namingTestWait(t, record), &evidence); err != nil {
				t.Fatal(err)
			}
			wantOptions := test.options
			if wantOptions == "" {
				wantOptions = "--disable-error_highlight --disable-did_you_mean --disable-syntax_suggest"
			}
			if !evidence.OptionsPresent || evidence.Options != wantOptions || evidence.Cwd != cwd || evidence.Home != "/caller/home" || evidence.SQLite != "/caller/sqlite" || evidence.Provider != "unchanged-provider" {
				t.Fatal("helper changed inherited environment or working directory")
			}
			if len(evidence.Args) != 6 || strings.Join(evidence.Args[2:], "\n") != "--\nprovider\nnative-args\nfixture" {
				t.Fatal("helper invocation changed")
			}
			if options, present := os.LookupEnv("RUBYOPT"); options != test.options || present != test.present || mustNamingCwd() != cwd || os.Getenv("CODEX_HOME") != "/caller/home" || os.Getenv("CODEX_SQLITE_HOME") != "/caller/sqlite" || os.Getenv("NAMING_TEST_PROVIDER") != "unchanged-provider" {
				t.Fatal("helper changed parent environment or working directory")
			}
		})
	}
	t.Run("startup deadline", func(t *testing.T) {
		root := t.TempDir()
		record := filepath.Join(root, "record")
		if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf '%s' \"$$\" > " + strconv.Quote(record+".tmp") + "\nmv " + strconv.Quote(record+".tmp") + " " + strconv.Quote(record) + "\nexec sleep 90\n"
		if err := os.WriteFile(filepath.Join(root, "bin/workspace-host"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		lifetime, closeLifetime := context.WithCancel(context.Background())
		defer closeLifetime()
		startup, stopStartup := context.WithTimeout(lifetime, 250*time.Millisecond)
		defer stopStartup()
		var diagnostics bytes.Buffer
		arguments, err := namingProviderArguments(lifetime, startup, root, "fixture", log.New(&diagnostics, "", 0), time.Now())
		if err == nil || arguments != nil || lifetime.Err() != nil || !errors.Is(startup.Err(), context.DeadlineExceeded) {
			t.Fatal("export did not inherit the startup deadline independently of its lifetime")
		}
		pid, err := strconv.Atoi(string(namingTestWait(t, record)))
		if err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			t.Fatal("startup-limited export was not joined")
		}
		if !strings.Contains(diagnostics.String(), "stage=provider event=result outcome=deadline ") || strings.Contains(diagnostics.String(), "owner_canceled") || strings.Contains(diagnostics.String(), root) {
			t.Fatal("export lost its deadline owner or exposed private data")
		}
	})
}

func TestNamingRuntimeStartupAndLifetime(t *testing.T) {
	for _, mode := range []string{"hold", "slow export", "slow version", "version canceled", "version deadline", "bad version", "predecessor version", "old naming version", "exit", "missing native", "provider failure", "invalid provider export", "oversized provider export", "provider canceled", "provider deadline", "provider start failure"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			home := t.TempDir()
			runtimeParent := t.TempDir()
			t.Setenv("DEV_WORKSPACE_CODEX_HOME", home)
			t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
			t.Setenv("CODEX_HOME", "/unselected/home")
			t.Setenv("CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED", "0")
			t.Setenv("NAMING_TEST_PROVIDER", "synthetic-provider")
			record := filepath.Join(t.TempDir(), "record")
			t.Setenv("NAMING_TEST_RECORD", record)
			count := filepath.Join(t.TempDir(), "count")
			t.Setenv("NAMING_TEST_COUNT", count)
			exportCount := filepath.Join(t.TempDir(), "export-count")
			t.Setenv("NAMING_TEST_EXPORT", exportCount)
			native := filepath.Join(root, "libexec/codex/libexec/codex/bin/codex")
			catalog := filepath.Join(root, "share/workspace-portal/codex-models.json")
			os.MkdirAll(filepath.Dir(native), 0700)
			os.MkdirAll(filepath.Dir(catalog), 0700)
			if err := os.WriteFile(catalog, []byte("public fixture catalog"), 0444); err != nil {
				t.Fatal(err)
			}
			childMode := mode
			if mode == "slow export" || mode == "slow version" || strings.HasPrefix(mode, "version ") || mode == "bad version" || mode == "predecessor version" || mode == "old naming version" {
				childMode = "hold"
			}
			version := "codex-cli 0.180.0"
			if mode == "bad version" {
				version = "codex-cli 0.164.1"
			} else if mode == "predecessor version" {
				version = "codex-cli 0.163.0"
			} else if mode == "old naming version" {
				version = "codex-cli 0.177.3"
			}
			// Only a synthetic test executable runs; no Codex/provider is contacted.
			versionPrelude := ""
			if mode == "slow version" {
				versionPrelude = "sleep 3\n"
			} else if strings.HasPrefix(mode, "version ") {
				versionPrelude = "printf '%s' \"$$\" > \"$NAMING_TEST_RECORD.tmp\"\nmv \"$NAMING_TEST_RECORD.tmp\" \"$NAMING_TEST_RECORD\"\nexec sleep 90\n"
			}
			script := "#!/bin/sh\nif [ \"$1\" = --version ]; then\n" + versionPrelude + "printf '%s\\n' " + strconv.Quote(version) + "\nexit 0\nfi\nprintf 'started\\n' >> \"$NAMING_TEST_COUNT\"\nexec " + strconv.Quote(os.Args[0]) + " -test.run=^TestNamingRuntimeChildFixture$ -- \"$@\"\n"
			if mode != "missing native" {
				if err := os.WriteFile(native, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			// The same host command used by ordinary native launch owns all
			// provider configuration; the naming owner forwards its JSON argv.
			exported := `{"argv":["-c","model_provider=\"primary\"","-c","model_providers.alternate.base_url=\"http://fixture.invalid\""]}`
			hostScript := "#!/bin/sh\n[ \"$*\" = 'provider native-args fixture' ] || exit 2\nprintf 'exported\\n' >> \"$NAMING_TEST_EXPORT\"\nprintf '%s' '" + exported + "'\n"
			switch mode {
			case "slow export":
				hostScript = "#!/bin/sh\nsleep 6\n" + strings.TrimPrefix(hostScript, "#!/bin/sh\n")
			case "provider failure":
				hostScript = "#!/bin/sh\nprintf 'private-stderr-canary\\n' >&2\nexit 1\n"
			case "invalid provider export":
				hostScript = "#!/bin/sh\nprintf '{}'\n"
			case "oversized provider export":
				hostScript = "#!/bin/sh\nhead -c 262145 /dev/zero\n"
			case "provider canceled", "provider deadline":
				hostScript = "#!/bin/sh\nprintf '%s' \"$$\" > \"$NAMING_TEST_RECORD.tmp\"\nmv \"$NAMING_TEST_RECORD.tmp\" \"$NAMING_TEST_RECORD\"\nexec sleep 90\n"
			}
			// A paired viewer has the native and catalog but no workspace-host.
			hostRoot := t.TempDir()
			if err := os.MkdirAll(filepath.Join(hostRoot, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if mode != "provider start failure" {
				if err := os.WriteFile(filepath.Join(hostRoot, "bin/workspace-host"), []byte(hostScript), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("NAMING_RUNTIME_TEST_CHILD", childMode)
			var diagnostics bytes.Buffer
			started := time.Now()
			owner := startNamingRuntime(root, hostRoot, filepath.Join(runtimeParent, "portal.sock"), "fixture", "0.180.0", log.New(&diagnostics, "", 0))
			if mode == "missing native" {
				if owner != nil {
					t.Fatal("adopted nonexistent native")
				}
				return
			}
			if owner == nil {
				t.Fatal("owner unavailable")
			}
			defer owner.Close()
			if mode == "hold" || mode == "slow export" || mode == "slow version" {
				if mode == "slow export" || mode == "slow version" {
					// Exercise admission beyond the old phase cutoff using only
					// the existing synthetic startup child.
					formerCutoff := 5 * time.Second
					if mode == "slow version" {
						formerCutoff = 2 * time.Second
					}
					deadline := time.Now().Add(8 * time.Second)
					for {
						if _, err := os.Stat(record); err == nil {
							break
						}
						if time.Now().After(deadline) {
							t.Fatal("slow export did not reach native startup")
						}
						time.Sleep(time.Millisecond)
					}
					if time.Since(started) <= formerCutoff {
						t.Fatal("slow prerequisite did not cross its former cutoff")
					}
				}
				data := namingTestWait(t, record)
				var evidence struct {
					Args                                []string
					Cwd, Home, SQLite, Remote, Provider string
					PID                                 int
				}
				if json.Unmarshal(data, &evidence) != nil {
					t.Fatal("bad evidence")
				}
				args := strings.Join(evidence.Args, "\n")
				if !strings.Contains(args, "model_catalog_json="+strconv.Quote(catalog)) || !strings.Contains(args, "app-server\n--strict-config\n--listen\nunix://"+owner.socket) {
					t.Fatal("startup argv differs", args)
				}
				if !strings.Contains(args, "sqlite_home="+strconv.Quote(home)) || !strings.Contains(args, "log_dir="+strconv.Quote(filepath.Join(home, "log"))) {
					t.Fatal("native storage override missing")
				}
				if !strings.Contains(args, "model_provider=\"primary\"") || !strings.Contains(args, "model_providers.alternate.base_url=\"http://fixture.invalid\"") {
					t.Fatal("host provider definitions were not forwarded")
				}
				if evidence.Cwd != filepath.Join(owner.directory, "cwd") || evidence.Home != home || evidence.SQLite != home || evidence.Remote != "1" || evidence.Provider != "synthetic-provider" {
					t.Fatal("child inherited incorrect trusted environment", evidence)
				}
				if evidence.PID <= 0 || syscall.Kill(evidence.PID, 0) != nil {
					t.Fatal("startup-context release terminated the lifetime child")
				}
				if os.Getenv("CODEX_HOME") != "/unselected/home" || os.Getenv("CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED") != "0" {
					t.Fatal("parent environment changed")
				}
				for _, path := range []string{owner.directory, evidence.Cwd} {
					info, err := os.Stat(path)
					if err != nil || info.Mode().Perm() != 0700 {
						t.Fatal("private startup placement")
					}
				}
				if entries, _ := os.ReadDir(evidence.Cwd); len(entries) != 0 {
					t.Fatal("startup cwd is not empty")
				}
				if _, err := os.Stat(owner.socket); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("synthetic not-listening fixture unexpectedly listened")
				}
			} else if mode == "provider canceled" || mode == "version canceled" {
				pid, err := strconv.Atoi(string(namingTestWait(t, record)))
				if err != nil {
					t.Fatal(err)
				}
				closing := time.Now()
				owner.Close()
				if time.Since(closing) > 2*time.Second || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					t.Fatal("owner cancellation did not promptly kill and join the export")
				}
			} else {
				wait := time.Second
				if mode == "provider deadline" {
					wait = namingProviderStartupTimeout + 2*time.Second
				} else if mode == "version deadline" {
					wait = namingStartupTimeout + 2*time.Second
				}
				select {
				case <-owner.done:
				case <-time.After(wait):
					t.Fatal("failed startup did not stop")
				}
			}
			owner.Close()
			owner.Close()
			stage := "provider"
			category := map[string]string{"hold": "success", "slow export": "success", "slow version": "success", "version canceled": "owner_canceled", "version deadline": "deadline", "provider failure": "nonzero_exit", "invalid provider export": "invalid_output", "oversized provider export": "oversized_output", "provider canceled": "owner_canceled", "provider deadline": "deadline", "provider start failure": "start_error"}[mode]
			if strings.HasPrefix(mode, "version ") {
				stage = "version"
				pid, err := strconv.Atoi(string(namingTestWait(t, record)))
				if err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					t.Fatal("refused version probe was not joined")
				}
				if mode == "version deadline" && time.Since(started) < namingStartupTimeout {
					t.Fatal("version probe did not use the actual startup allocation")
				}
				if _, err := os.Stat(exportCount); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refused version probe reached provider export")
				}
			}
			if category != "" && !strings.Contains(diagnostics.String(), "stage="+stage+" event=result outcome="+category+" ") {
				t.Fatalf("missing safe helper category %s: %s", category, diagnostics.String())
			}
			for _, private := range []string{home, root, "fixture.invalid", "synthetic-provider", "private-stderr-canary"} {
				if strings.Contains(diagnostics.String(), private) {
					t.Fatal("startup diagnostics exposed private command data")
				}
			}
			if _, err := os.Stat(owner.directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("owned lifetime directory retained", err)
			}
			if mode == "bad version" || mode == "predecessor version" || mode == "old naming version" || strings.Contains(mode, "provider") || strings.HasPrefix(mode, "version ") {
				if _, err := os.Stat(count); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed prerequisite started native child")
				}
			} else {
				data, err := os.ReadFile(count)
				if err != nil || string(data) != "started\n" {
					t.Fatal("owner respawned or failed to start exact one child")
				}
			}
		})
	}
}

func TestNamingRuntimeLeaderExitKillsResidualGroup(t *testing.T) {
	root := t.TempDir()
	pidPath := filepath.Join(root, "pid")
	release := filepath.Join(root, "release")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := exec.Command(os.Args[0], "-test.run=^TestNamingRuntimeChildFixture$")
	command.Env = append(os.Environ(), "NAMING_RUNTIME_TEST_CHILD=descendant", "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0", "NAMING_TEST_PID="+pidPath, "NAMING_TEST_RELEASE="+release, "NAMING_TEST_RECORD="+filepath.Join(root, "record"))
	done := make(chan error, 1)
	go func() { done <- runNamingChild(ctx, command) }()
	pid, err := strconv.Atoi(string(namingTestWait(t, pidPath)))
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("synthetic descendant never alive")
	}
	os.WriteFile(release, nil, 0600)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("early exit treated as available")
		}
	case <-time.After(time.Second):
		t.Fatal("leader waiter stuck")
	}
	// Linux reports zombies to kill(0), so use the proc state to distinguish a
	// killed, awaiting-reaper child from a live residual process.
	deadline := time.Now().Add(time.Second)
	for {
		state, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if os.IsNotExist(err) || err == nil && strings.Contains(string(state), ") Z ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("residual owned descendant still alive")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNamingRuntimeMissingSelection(t *testing.T) {
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", "")
	if owner := startNamingRuntime(t.TempDir(), "", filepath.Join(t.TempDir(), "portal.sock"), "", "0.180.0", log.New(io.Discard, "", 0)); owner != nil {
		owner.Close()
		t.Fatal("missing package/home acquired child")
	}
}

func TestNamingRuntimeConstructorFailureClosesOwnedLifetime(t *testing.T) {
	root := t.TempDir()
	runtimeParent := t.TempDir()
	home := t.TempDir()
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", home)
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	native := filepath.Join(root, "libexec/codex/libexec/codex/bin/codex")
	catalog := filepath.Join(root, "share/workspace-portal/codex-models.json")
	os.MkdirAll(filepath.Dir(native), 0700)
	os.MkdirAll(filepath.Dir(catalog), 0700)
	if err := os.WriteFile(native, []byte("#!/bin/sh\nprintf '%s\\n' 'codex-cli 0.180.0'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, []byte("synthetic"), 0444); err != nil {
		t.Fatal(err)
	}
	err := serve([]string{"--unix-socket", filepath.Join(runtimeParent, "portal.sock"), "--package-root", root, "--user-state-root", t.TempDir(), "--workspace-name", "fixture", "--registration-marker", filepath.Join(runtimeParent, "registration"), "--workspace", t.TempDir(), "--base-url", "invalid"})
	if err == nil {
		t.Fatal("invalid constructor unexpectedly served")
	}
	entries, err := os.ReadDir(runtimeParent)
	if err != nil || len(entries) != 0 {
		t.Fatal("constructor failure retained owned lifetime state", err)
	}
}

func TestNamingRuntimeHTTPExitKeepsChildForWorkerCleanup(t *testing.T) {
	// This generic portal fixture has no registered workspace/provider state.
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "unconfigured.json"))
	for _, mode := range []string{"signal context", "HTTP listener failure"} {
		t.Run(mode, func(t *testing.T) {
			childCtx, stopChild := context.WithCancel(context.Background())
			defer stopChild()
			record := filepath.Join(t.TempDir(), "child")
			child := exec.Command(os.Args[0], "-test.run=^TestNamingRuntimeChildFixture$")
			child.Env = append(os.Environ(), "NAMING_RUNTIME_TEST_CHILD=hold", "NAMING_TEST_RECORD="+record, "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
			childDone := make(chan struct{})
			go func() { _ = runNamingChild(childCtx, child); close(childDone) }()
			defer func() { stopChild(); <-childDone }()
			var evidence struct{ PID int }
			if json.Unmarshal(namingTestWait(t, record), &evidence) != nil || evidence.PID == 0 {
				t.Fatal("missing live child")
			}
			profile := filepath.Join(t.TempDir(), "profile")
			if err := os.Symlink(t.TempDir(), profile); err != nil {
				t.Fatal(err)
			}
			authority := filepath.Join(t.TempDir(), "authority")
			if err := os.Mkdir(authority, 0700); err != nil {
				t.Fatal(err)
			}
			entered, cleanup := make(chan struct{}), make(chan bool, 1)
			application, err := portalweb.New(portalweb.Config{
				Workspace: t.TempDir(), UserStateRoot: t.TempDir(), AuthorityDir: authority, BaseURL: "https://workspace.example.test", DevSession: "/missing/dev-session", HostProfile: profile, Logger: log.New(io.Discard, "", 0),
				SessionNamer: func(ctx context.Context, _ string, _ string) (string, error) {
					close(entered)
					<-ctx.Done()
					cleanup <- syscall.Kill(evidence.PID, 0) == nil
					return "", ctx.Err()
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer application.Close()
			values := url.Values{"clientRequestId": {"00000000-0000-4000-8000-000000000001"}, "goal": {"Synthetic naming request"}, "creation_date": {"2026-10-03"}, "name": {""}}
			request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(values.Encode()))
			request.Header.Set("Origin", "https://workspace.example.test")
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			application.Handler().ServeHTTP(response, request)
			if response.Code != http.StatusAccepted {
				t.Fatal("synthetic admission failed", response.Code, response.Body.String())
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("worker did not enter injected boundary")
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "signal context" {
				cancel()
			} else {
				listener.Close()
			}
			err = servePortalHTTP(ctx, application, listener, log.New(io.Discard, "", 0), "https://workspace.example.test")
			if mode == "signal context" && err != nil {
				t.Fatal("graceful HTTP stop failed", err)
			}
			if mode == "HTTP listener failure" && err == nil {
				t.Fatal("closed listener error lost")
			}
			select {
			case alive := <-cleanup:
				if !alive {
					t.Fatal("owned child stopped before worker cleanup")
				}
			default:
				t.Fatal("HTTP exit skipped application cleanup")
			}
			// Application cleanup is complete before the owner's final cancel/join.
			stopChild()
			select {
			case <-childDone:
			case <-time.After(time.Second):
				t.Fatal("owned child did not stop")
			}
		})
	}
}

func TestNamingRuntimeRequiresMatchingOrdinaryNativeBeforeAnyExecution(t *testing.T) {
	for _, version := range []string{"", "0.163.0", "0.164.0", "0.165.0", "0.165.1", "0.167.0", "0.171.0", "0.172.0", "0.172.1", "0.172.0-extra", "0.174.0", "0.174.1", "0.175.0", "0.175.1", "0.175.0-extra", "0.177.2", "0.177.3", "0.177.4", "0.177.3-extra", "0.179.0", "0.180.1", "0.180.0-extra"} {
		t.Run(version, func(t *testing.T) {
			root := t.TempDir()
			marker := filepath.Join(t.TempDir(), "executed")
			native := filepath.Join(root, "libexec/codex/libexec/codex/bin/codex")
			catalog := filepath.Join(root, "share/workspace-portal/codex-models.json")
			for _, directory := range []string{filepath.Dir(native), filepath.Dir(catalog)} {
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(catalog, []byte("public fixture catalog"), 0444); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEV_WORKSPACE_CODEX_HOME", t.TempDir())
			// Record every invocation, including --version, and let the matching
			// control reach the normal child launch without running a real native.
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + strconv.Quote(marker) + "\nif [ \"$1\" = --version ]; then printf 'codex-cli 0.180.0\\n'; fi\n"
			if err := os.WriteFile(native, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(t.TempDir(), "portal.sock")
			owner := startNamingRuntime(root, root, socket, "", version, log.New(io.Discard, "", 0))
			if owner != nil {
				owner.Close()
				t.Fatal("mismatched ordinary native admitted naming child")
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("bundled native executed before active-version check", err)
			}
			owner = startNamingRuntime(root, root, socket, "", "0.180.0", log.New(io.Discard, "", 0))
			if owner == nil {
				t.Fatal("matching version could not reach startup with the same prerequisites")
			}
			defer owner.Close()
			select {
			case <-owner.done:
			case <-time.After(time.Second):
				t.Fatal("matching synthetic child did not settle")
			}
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			calls := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(calls) != 2 || calls[0] != "--version" || !strings.Contains(calls[1], "app-server --strict-config --listen unix://"+owner.socket) {
				t.Fatal("matching control did not reach version probe and normal child", string(data))
			}
		})
	}
}
