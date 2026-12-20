//go:build live_switch_integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

const goalProductProvider = "fixture"
const goalProductCreateSearchID = "goal-search-call-0"
const goalProductSearchCallID = "goal-search-call-3"

func goalProductProviderCatalog(baseURL, tokenFile string) codexproviders.Catalog {
	return codexproviders.Catalog{Schema: 1, InitialProvider: goalProductProvider, Providers: []codexproviders.Provider{
		{ID: "openai", Label: "Unused subscription", Kind: "subscription"},
		{ID: goalProductProvider, Label: "Goal product fixture", Kind: "codex-lb", BaseURL: baseURL, TokenFile: tokenFile},
	}}
}

func goalProductNativeConfig(baseURL string) string {
	return "model_provider=\"" + goalProductProvider + "\"\nmodel=\"gpt-5.5\"\nmodel_reasoning_effort=\"low\"\napproval_policy=\"never\"\n[features]\ngoals=true\n[model_providers." + goalProductProvider + "]\nname=\"Goal product fixture\"\nbase_url=" + strconv.Quote(baseURL) + "\nwire_api=\"responses\"\nrequires_openai_auth=false\nsupports_websockets=false\nrequest_max_retries=0\nstream_max_retries=0\n"
}

func goalProductNativeInvocation(plan agentteams.RegistrationPlan, storage map[string]string, workspaceName, catalog string, appServerArgs ...string) ([]string, []string) {
	argv := append([]string(nil), plan.Argv...)
	// Storage belongs to the full native launch, separate from the MCP plan.
	argv = append(argv, "-c", "sqlite_home="+strconv.Quote(storage["sqlite"]), "-c", "log_dir="+strconv.Quote(storage["logs"]))
	argv = append(argv, "app-server", "--strict-config")
	argv = append(argv, appServerArgs...)
	home := storage["home"]
	environment := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CODEX_HOME=" + home, "CODEX_SQLITE_HOME=" + storage["sqlite"], "DEV_WORKSPACE_CODEX_HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_STATE_HOME=" + home, "XDG_CACHE_HOME=" + home, "RUST_LOG=error", "DEV_WORKSPACE_NAME=" + workspaceName, "DEV_WORKSPACES_CODEX_PROVIDERS=" + catalog}
	return argv, environment
}

func goalProductRegistrationMarker(native, pkg, workspaceName, workspace, home string, plan agentteams.RegistrationPlan) (map[string]any, map[string]string) {
	storage := map[string]string{"home": home, "sqlite": home, "logs": filepath.Join(home, "log")}
	marker := map[string]any{
		"schema":    session.AgentTeamRegistration().MarkerSchema,
		"workspace": map[string]any{"name": workspaceName, "root": workspace},
		"launch":    map[string]any{"codex_path": native, "package_root": pkg, "policy": agentteams.RegistrationPolicyVersion, "digest": plan.Digest, "argv": plan.Argv, "storage": storage, "required_native_child_threads": 0},
	}
	return marker, storage
}

// Catch malformed fixture launch evidence without building the helper or
// starting Codex. The native flow below emits this same marker builder.
func TestGoalProductNativeLaunchRegistration(t *testing.T) {
	goalProductPreflight(t)
}

func goalProductPreflight(t *testing.T) (string, []string, []string) {
	t.Helper()
	root := t.TempDir()
	pkg, stateRoot, workspace := filepath.Join(root, "package"), filepath.Join(root, "state"), filepath.Join(root, "workspace")
	profile, home := filepath.Join(stateRoot, "profile"), filepath.Join(root, "home")
	cwd := filepath.Join(workspace, "work", "example")
	contract, err := os.ReadFile("../../internal/session/runtime-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	contractPath := filepath.Join(pkg, "share/workspace-portal/runtime-contract.json")
	for _, dir := range []string{filepath.Dir(contractPath), stateRoot, cwd, filepath.Join(home, "log")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(contractPath, contract, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pkg, profile); err != nil {
		t.Fatal(err)
	}
	plan, err := (agentteams.RegistrationPlan{}).WithWorkspaceReporting(pkg, stateRoot, workspace, profile)
	if err != nil {
		t.Fatal(err)
	}
	marker, storage := goalProductRegistrationMarker("/fixture/native/codex", pkg, "registered", workspace, home, plan)
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	var emitted struct {
		Launch struct {
			Storage map[string]string `json:"storage"`
		} `json:"launch"`
	}
	if err := json.Unmarshal(data, &emitted); err != nil || len(emitted.Launch.Storage) != 3 || emitted.Launch.Storage["home"] != home || emitted.Launch.Storage["sqlite"] != home || emitted.Launch.Storage["logs"] != filepath.Join(home, "log") {
		t.Fatal("fixture did not emit its actual storage triple", emitted, err)
	}
	path := filepath.Join(root, "registration.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := agentteams.RequireAutomaticGoalRegistration(path, stateRoot, "registered", workspace, profile); err != nil {
		t.Fatal("fixture launch registration", err)
	}
	// An inert loopback address is sufficient for parsing; this check starts no
	// HTTP server and must not send a model request.
	const baseURL = "http://127.0.0.1:1/v1"
	catalogPath, tokenFile := filepath.Join(root, "providers.json"), filepath.Join(root, "provider-token")
	if err := os.WriteFile(tokenFile, []byte("synthetic-only"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(goalProductProviderCatalog(baseURL, tokenFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	state, err := codexproviders.ReadState(stateRoot, "registered", workspace, filepath.Join(root, "native.sock"), catalog)
	if err != nil || state.Provider("example", "unstarted-root") != goalProductProvider || len(state.Sessions) != 0 || len(state.Bindings) != 0 {
		t.Fatal("fixture default requires provider adoption or disagrees with native config", state, err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(goalProductNativeConfig(baseURL)), 0600); err != nil {
		t.Fatal(err)
	}
	args, environment := goalProductNativeInvocation(plan, storage, "registered", catalogPath, "--print-startup-config")
	return cwd, args, environment
}

func TestGoalProductNativeStartupConfig(t *testing.T) {
	native := os.Getenv("DEV_WORKSPACE_GOAL_NATIVE")
	if native == "" {
		t.Skip("set DEV_WORKSPACE_GOAL_NATIVE for pinned config-only validation")
	}
	data, err := os.ReadFile(native)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != "a7a026cc54e2270db709f2e2f4420eb62c3e2fc3000c077b3044127e49abcfd8" {
		t.Fatal("config validation requires the exact pinned raw native", err)
	}
	cwd, args, environment := goalProductPreflight(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, native, args...)
	command.Dir, command.Env = cwd, environment
	var output, diagnostic bytes.Buffer
	command.Stdout, command.Stderr = &output, &diagnostic
	if err := command.Run(); err != nil || !json.Valid(output.Bytes()) {
		t.Fatalf("pinned config-only validation: %v (context=%v)\nstdout: %s\nstderr: %s", err, ctx.Err(), output.Bytes(), diagnostic.Bytes())
	}
	t.Logf("pinned --print-startup-config accepted shared fixture inputs (%d JSON bytes); no app-server/helper/model started", output.Len())
}

// Match the normal selected command chain, including the host dispatcher and
// actual Ruby support. Neither a placeholder nor a live installed command can
// establish that this private package is ready for MCP initialization.
func goalProductBuildPackage(t *testing.T, ctx context.Context, pkg string) string {
	t.Helper()
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Fatal(err)
	}
	ruby, err = filepath.EvalSymlinks(ruby)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	scripts, err := filepath.Glob(filepath.Join(repo, "libexec", "*.rb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range scripts {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"libexec", "libexec/workspace-portal"} {
			write(filepath.Join(pkg, dir, filepath.Base(source)), data, 0600)
		}
	}
	for source, target := range map[string]string{"workspace-host": "libexec/workspace-host", "dev-session": "libexec/workspace-portal/dev-session"} {
		data, err := os.ReadFile(filepath.Join(repo, "libexec", source))
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(pkg, target), bytes.Replace(data, []byte("#!/usr/bin/env ruby"), []byte("#!"+ruby), 1), 0700)
	}
	wrapper := "#!" + ruby + "\nENV['DEV_WORKSPACE_HOST_MODE']='dev-session'\nENV['DEV_WORKSPACES_EXTENSION_CATALOG']=File.expand_path('../share/dev-workspace/extensions.json', __dir__)\nexec(" + strconv.Quote(ruby) + ", File.expand_path('../libexec/workspace-host', __dir__), *ARGV)\n"
	write(filepath.Join(pkg, "bin/dev-session"), []byte(wrapper), 0700)
	for source, target := range map[string]string{"portal/internal/session/runtime-contract.json": "share/workspace-portal/runtime-contract.json", "nix/empty-extensions.json": "share/dev-workspace/extensions.json"} {
		data, err := os.ReadFile(filepath.Join(repo, source))
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(pkg, target), data, 0600)
	}
	write(filepath.Join(pkg, "share/dev-workspace/package.json"), []byte(`{"schema":1,"activationEnvironmentAliases":["DEV_WORKSPACES"],"routerSocket":"/run/dev-workspaces/router.sock","userNamespace":"dev-workspaces","agent_teams":{"managed":false}}`), 0600)
	helper := filepath.Join(pkg, "bin/workspace-portal")
	buildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	build := exec.CommandContext(buildCtx, "go", "build", "-mod=readonly", "-o", helper, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build production helper: %v\n%s", err, output)
	}
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("production helper=%s sha256=%x", helper, sha256.Sum256(data))
	return helper
}

func goalProductMCPInvocation(t *testing.T, overrides []string) (string, []string) {
	t.Helper()
	var command string
	var args []string
	seenCommand, seenArgs := false, false
	for n := 0; n+1 < len(overrides); n++ {
		if overrides[n] != "-c" {
			continue
		}
		key, value, _ := strings.Cut(overrides[n+1], "=")
		switch key {
		case "mcp_servers.team_reporting.command":
			if seenCommand || json.Unmarshal([]byte(value), &command) != nil {
				t.Fatal("invalid emitted MCP command")
			}
			seenCommand = true
		case "mcp_servers.team_reporting.args":
			if seenArgs || json.Unmarshal([]byte(value), &args) != nil {
				t.Fatal("invalid emitted MCP arguments")
			}
			seenArgs = true
		}
	}
	if !seenCommand || !seenArgs || command == "" || len(args) == 0 {
		t.Fatal("MCP invocation missing from actual registration plan")
	}
	return command, args
}

func goalProductCheckMCPStartup(t *testing.T, ctx context.Context, overrides, environment []string, cwd string) {
	t.Helper()
	command, args := goalProductMCPInvocation(t, overrides)
	var profile string
	for n := 0; n+1 < len(args); n++ {
		if args[n] == "--host-profile" {
			profile = args[n+1]
		}
	}
	if profile == "" {
		t.Fatal("MCP invocation has no selected host profile")
	}
	// This is only --help through the real wrapper/host/internal command chain.
	// It loads support and metadata without a registered command or delivery.
	helpCtx, cancelHelp := context.WithTimeout(ctx, 5*time.Second)
	defer cancelHelp()
	help := exec.CommandContext(helpCtx, filepath.Join(profile, "bin/dev-session"), "--help")
	help.Dir, help.Env = cwd, environment
	var helpOut, helpErr bytes.Buffer
	help.Stdout, help.Stderr = boundedMCPWriter{&helpOut, 64 << 10}, boundedMCPWriter{&helpErr, 64 << 10}
	if err := help.Run(); err != nil || helpOut.Len() == 0 {
		t.Fatalf("private selected command --help: %v\nstdout: %s\nstderr: %s", err, helpOut.Bytes(), helpErr.Bytes())
	}
	input := teamMCPRequestLine(t, 1, "initialize", map[string]any{"protocolVersion": teamMCPProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "goal-product-startup", "version": "1"}}) +
		"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n" + teamMCPRequestLine(t, 2, "tools/list", map[string]any{})
	stdioCtx, cancelStdio := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStdio()
	process := exec.CommandContext(stdioCtx, command, args...)
	process.Dir, process.Env, process.Stdin = cwd, environment, strings.NewReader(input)
	var output, diagnostics bytes.Buffer
	process.Stdout, process.Stderr = boundedMCPWriter{&output, 64 << 10}, boundedMCPWriter{&diagnostics, 64 << 10}
	// Run owns the only Wait; its stdin copier closes the pipe at EOF.
	if err := process.Run(); err != nil {
		t.Fatalf("emitted MCP initialize/EOF: %v\nstdout: %s\nstderr: %s", err, output.Bytes(), diagnostics.Bytes())
	}
	responses := teamMCPResponses(t, output.String())
	if len(responses) != 2 {
		t.Fatalf("MCP startup response count: %s\nstderr: %s", output.Bytes(), diagnostics.Bytes())
	}
	for n, response := range responses {
		if response["jsonrpc"] != "2.0" || response["id"] != float64(n+1) || response["error"] != nil {
			t.Fatal("MCP startup response correlation/error", response, diagnostics.String())
		}
	}
	if teamMCPResult(t, responses[0])["protocolVersion"] != teamMCPProtocolVersion {
		t.Fatal("MCP initialization did not negotiate the supported protocol")
	}
	tools, _ := teamMCPResult(t, responses[1])["tools"].([]any)
	maintain := false
	for _, tool := range tools {
		value, _ := tool.(map[string]any)
		maintain = maintain || value["name"] == "maintain_goal"
	}
	if !maintain {
		t.Fatal("real helper did not expose maintain_goal", tools)
	}
	t.Log("private selected command --help and emitted real MCP initialize/tools-list/EOF exited0; no tools/call or native started")
}

func TestGoalProductMCPStartup(t *testing.T) {
	cwd, overrides, environment := goalProductPreflight(t)
	command, _ := goalProductMCPInvocation(t, overrides)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if goalProductBuildPackage(t, ctx, filepath.Dir(filepath.Dir(command))) != command {
		t.Fatal("built helper differs from emitted startup command")
	}
	goalProductCheckMCPStartup(t, ctx, overrides, environment, cwd)
}

// TestNativeGoalProductComposition uses synthetic inference, but every goal,
// turn, policy checkpoint, submission, MCP call and Stop effect is production
// code against a disposable real daemon. It proves composition, not the model's
// ability to decide which requests deserve a goal. Run only after final review.
func TestNativeGoalProductComposition(t *testing.T) {
	native := os.Getenv("DEV_WORKSPACE_GOAL_NATIVE")
	if native == "" {
		t.Skip("set DEV_WORKSPACE_GOAL_NATIVE to the pinned raw 0.177.3 binary")
	}
	nativeReportingRequireBinary(t, native, "0.177.3", "a7a026cc54e2270db709f2e2f4420eb62c3e2fc3000c077b3044127e49abcfd8")
	// Keep the Unix socket below sockaddr_un's bound regardless of -test.tmpdir.
	root, err := os.MkdirTemp("/tmp", "goal-product-")
	if err != nil {
		t.Fatal(err)
	}
	quiescent := true
	t.Cleanup(func() {
		if quiescent {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained private fixture root for uncertain process cleanup: %s", root)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	workspace, stateRoot := filepath.Join(root, "workspace"), filepath.Join(root, "state")
	home, pkg := filepath.Join(root, "home"), filepath.Join(root, "package")
	const slug, registered = "example", "registered"
	cwd := filepath.Join(workspace, "work", slug)
	socket := filepath.Join(root, registered, "app-server.sock")
	authorityDir := filepath.Join(filepath.Dir(socket), "authority")
	profile := filepath.Join(stateRoot, "profile")
	helper := filepath.Join(pkg, "bin", "workspace-portal")
	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		write(path, data, 0600)
	}
	for _, dir := range []string{cwd, home, authorityDir, filepath.Dir(helper), stateRoot} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(pkg, profile); err != nil {
		t.Fatal(err)
	}
	// Build the real selected helper once and supply the normal private package.
	goalProductBuildPackage(t, ctx, pkg)
	t.Logf("fixture root=%s", root)
	catalog := filepath.Join(root, "providers.json")
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	t.Setenv("DEV_WORKSPACE_NAME", registered)
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", home)
	t.Setenv("DEV_SESSION_AUTHORITY_DIR", authorityDir)
	write(filepath.Join(stateRoot, "transition.lock"), nil, 0600)
	plan, err := (agentteams.RegistrationPlan{}).WithWorkspaceReporting(pkg, stateRoot, workspace, profile)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(socket), "registration.json")
	launchMarker, storage := goalProductRegistrationMarker(native, pkg, registered, workspace, home, plan)
	writeJSON(marker, launchMarker)
	if err := os.MkdirAll(storage["logs"], 0700); err != nil {
		t.Fatal(err)
	}
	markerBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentteams.RequireAutomaticGoalRegistration(marker, stateRoot, registered, workspace, profile); err != nil {
		t.Fatal("private native launch proof", err)
	}

	const objective = "Implement the disposable colour fixture"
	const followup = "Also preserve the exact sapphire colour requirement."
	const amended = objective + "\n" + followup
	const budget int64 = 100000
	requests := make(chan goalProductRequest, 8)
	providerFailures := make(chan error, 1)
	releaseFollowup, releaseFinal := make(chan struct{}), make(chan struct{})
	var originalCreatedAt atomic.Int64
	var hits atomic.Int32
	var continuationCanceled atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		var body map[string]any
		if readErr != nil || json.Unmarshal(data, &body) != nil || !strings.HasSuffix(r.URL.Path, "/responses") {
			http.Error(w, "invalid fixture Responses request", http.StatusBadRequest)
			return
		}
		// Request zero discovers the native goal tools before creation.
		n := int(hits.Add(1)) - 1
		select {
		case requests <- goalProductRequest{n, data}:
		case <-ctx.Done():
			return
		}
		// Hold after native create, after real MCP amendment, then during the
		// independently observed continuation. A steer may cancel request two.
		var gate <-chan struct{}
		switch n {
		case 2:
			gate = releaseFollowup
		case 5:
			gate = releaseFinal
		case 6:
			select {
			case <-r.Context().Done():
				continuationCanceled.Store(true)
			case <-ctx.Done():
			}
			return
		}
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			case <-ctx.Done():
				return
			}
		}
		if n > 6 {
			http.Error(w, "unexpected goal product request", http.StatusConflict)
			return
		}
		fail := func(err error) {
			select {
			case providerFailures <- fmt.Errorf("native request %d: %w; %s", n, err, goalProductRequestDiagnostic(body)):
			default:
			}
			http.Error(w, err.Error(), http.StatusConflict)
		}
		var item map[string]any
		if n == 0 || n == 3 {
			var err error
			if n == 0 {
				item, err = goalProductDiscoveryCall(body["tools"], "goal", goalProductCreateSearchID)
			} else {
				item, err = goalProductDiscoveryCall(body["tools"], "maintain_goal", goalProductSearchCallID)
			}
			if err != nil {
				fail(err)
				return
			}
		} else if n == 1 || n == 4 {
			name, args := "create_goal", map[string]any{"objective": objective, "token_budget": budget}
			var tool string
			callID, expectedNamespace := goalProductCreateSearchID, "goals"
			if n == 4 {
				name, args = "maintain_goal", map[string]any{"action": "extend", "expectedObjective": objective, "expectedCreatedAt": originalCreatedAt.Load(), "expectedStatus": "active", "objective": followup}
				callID, expectedNamespace = goalProductSearchCallID, "mcp__team_reporting"
			}
			var err error
			tool, err = goalProductDiscoveredNamespace(body["input"], callID, name, expectedNamespace)
			if err != nil {
				fail(err)
				return
			}
			encoded, _ := json.Marshal(args)
			item = map[string]any{"type": "function_call", "id": fmt.Sprintf("goal-tool-%d", n), "call_id": fmt.Sprintf("goal-call-%d", n), "name": name, "arguments": string(encoded)}
			if tool != "" {
				item["namespace"] = tool
			}
		} else {
			item = map[string]any{"type": "message", "role": "assistant", "id": fmt.Sprintf("goal-answer-%d", n), "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "The disposable fixture still has unfinished work."}}}
		}
		goalProductResponse(w, n, item)
	}))
	baseURL, tokenFile := provider.URL+"/v1", filepath.Join(root, "provider-token")
	write(tokenFile, []byte("synthetic-only"), 0600)
	writeJSON(catalog, goalProductProviderCatalog(baseURL, tokenFile))
	var daemon *exec.Cmd
	var daemonDone chan struct{}
	var daemonWaitErr error
	var raw *codex.Client
	var client *workspacecodex.Client
	var server *portalweb.Server
	nativeLog := filepath.Join(root, "native.log")
	logFile, err := os.Create(nativeLog)
	if err != nil {
		provider.Close()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if server != nil {
			server.Close()
		}
		if client != nil {
			client.Close()
		}
		if raw != nil {
			raw.Close()
		}
		if daemon != nil {
			group := -daemon.Process.Pid
			_ = syscall.Kill(group, syscall.SIGKILL)
			<-daemonDone
			deadline := time.Now().Add(5 * time.Second)
			for syscall.Kill(group, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if err := syscall.Kill(group, 0); err != syscall.ESRCH {
				t.Errorf("private native/MCP process group is not quiescent: %v", err)
			} else {
				quiescent = true
			}
		}
		provider.Close()
		_ = logFile.Close()
		if t.Failed() {
			data, _ := os.ReadFile(nativeLog)
			if len(data) > 8192 {
				data = data[len(data)-8192:]
			}
			t.Logf("native log tail: %s", data)
		}
		t.Log("private provider/portal/clients closed, daemon joined and native/MCP process group quiescent")
	}()
	// Native and the absent-state production route select the same custom
	// provider; built-in provider IDs cannot be overridden by configuration.
	write(filepath.Join(home, "config.toml"), []byte(goalProductNativeConfig(baseURL)), 0600)
	argv, environment := goalProductNativeInvocation(plan, storage, registered, catalog, "--listen", "unix://"+socket)
	goalProductCheckMCPStartup(t, ctx, plan.Argv, environment, cwd)
	daemon = exec.CommandContext(ctx, native, argv...)
	daemon.Dir = cwd
	daemon.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Deliberately omit the host environment, auth, live session and endpoints.
	daemon.Env = environment
	daemon.Stdout, daemon.Stderr = logFile, logFile
	if err := daemon.Start(); err != nil {
		daemon = nil
		t.Fatal(err)
	}
	daemonDone = make(chan struct{})
	go func() {
		daemonWaitErr = daemon.Wait()
		close(daemonDone)
	}()
	quiescent = false
	startup, stopStartup := context.WithTimeout(ctx, 10*time.Second)
	defer stopStartup()
	for {
		select {
		case <-daemonDone:
			data, _ := os.ReadFile(nativeLog)
			if len(data) > 8192 {
				data = data[len(data)-8192:]
			}
			t.Fatalf("native exited before socket: %v (status=%v)\n%s", daemonWaitErr, daemon.ProcessState, data)
		default:
		}
		info, err := os.Stat(socket)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		select {
		case <-daemonDone:
		case <-startup.Done():
			t.Fatal("native socket", startup.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	stopStartup()
	raw = codex.NewWithOptions(socket, codex.ClientOptions{ThreadSourceKinds: []string{"vscode"}, PreserveThreadInstructionsOnResume: true})
	project, err := raw.CreateProject(ctx, "Disposable goal product", "goal-product")
	if err != nil {
		t.Fatal(err)
	}
	settings := rootThreadSettings("gpt-5.5", "low", slug, workspace, "")
	settings.ProjectID, settings.ModelProvider = project.ID, goalProductProvider
	thread, err := raw.StartThreadWithSettings(ctx, cwd, map[string]string{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.BootstrapHeadlessThread(ctx, thread, cwd, project.ID, "Disposable exact product lead "+thread); err != nil {
		t.Fatal(err)
	}
	readSettings := func() codex.ThreadSettings {
		t.Helper()
		value, err := raw.ReadThreadSettings(ctx, thread)
		if err != nil {
			t.Fatal(err)
		}
		// ReadThreadSettings deliberately omits lifecycle provider overrides.
		// Check the saved native provider as well, rather than comparing blanks.
		var metadata struct {
			Thread struct {
				ID       string `json:"id"`
				Provider string `json:"modelProvider"`
			} `json:"thread"`
		}
		if err := raw.Request(ctx, "thread/read", map[string]any{"threadId": thread, "excludeTurns": true}, &metadata); err != nil || metadata.Thread.ID != thread || metadata.Thread.Provider == "" {
			t.Fatal("saved native provider unavailable", metadata, err)
		}
		value.ModelProvider = metadata.Thread.Provider
		return value
	}
	beforeSettings := readSettings()
	const incarnation = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	// These are disposable runtime/accepted-ID fixture records, not effective
	// policy or goal state. An accepted empty root has no initial-input receipt.
	manifest := func(phase string) []byte {
		return []byte(fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.177.3\ncreation:\n  state: %s\n", slug, thread, socket, phase))
	}
	write(filepath.Join(cwd, "portal.yml"), manifest("creating"), 0600)
	write(filepath.Join(cwd, "state.md"), []byte("---\nlifecycle: active\n---\n"), 0600)
	write(filepath.Join(cwd, "plan.md"), []byte("Disposable native goal product fixture.\n"), 0600)
	bindingPath, err := codexproviders.StatePath(stateRoot, registered)
	if err != nil {
		t.Fatal(err)
	}
	// An inherited default provider has neither Sessions nor Bindings. Do not
	// manufacture provider adoption to make the goal operation available.
	if _, err := os.Stat(bindingPath); !os.IsNotExist(err) {
		t.Fatal("fixture unexpectedly has provider state", err)
	}
	client = newCodexClient(socket, workspace, stateRoot)
	client.PackageRoot, client.HostProfile, client.CodexHome = pkg, profile, home
	// Exercise the real inherited owner proof around the accepted-ID helper.
	lockPath := filepath.Join(authorityDir, slug+".lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_SESSION_LIFECYCLE_OPERATION", "creation-goal-policy")
	t.Setenv("DEV_SESSION_LIFECYCLE_LOCK_FD", fmt.Sprint(lock.Fd()))
	t.Setenv("DEV_SESSION_LIFECYCLE_LOCK_PATH", lockPath)
	parent, err := inheritedForkParentLock(workspace, authorityDir, slug, "creation-goal-policy")
	if err != nil || parent == nil {
		t.Fatal("accepted creation owner", err)
	}
	parent.Close()
	runtime := threadRuntime{Workspace: workspace, Slug: slug, WorkDir: cwd, CodexSocket: socket, AuthorityDir: authorityDir}
	if err := prepareCreationGoalPolicy(ctx, client, runtime, stateRoot, thread, true); err != nil {
		t.Fatal("production explicit-enabled preparation", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	afterSettings := readSettings()
	if !reflect.DeepEqual(beforeSettings, afterSettings) {
		t.Fatal("preparation changed native model/provider/effort", beforeSettings, afterSettings)
	}
	scope, err := workspacecodex.GoalPolicyScope(workspace, slug, thread, thread, stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	store := userstate.GoalPolicyStore{Root: stateRoot, Workspace: workspace}
	policy, err := store.Load(scope)
	if err != nil || !policy.Enabled || policy.Pending || hits.Load() != 0 {
		t.Fatal("preparation was not effective and passive", policy, hits.Load(), err)
	}
	if goal, err := raw.GetGoal(ctx, thread); err != nil || goal != nil {
		t.Fatal("preparation created a native goal", goal, err)
	}
	var initialTurns struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := raw.Request(ctx, "thread/turns/list", map[string]any{"threadId": thread}, &initialTurns); err != nil || len(initialTurns.Data) != 0 {
		t.Fatal("preparation started a native turn", initialTurns, err)
	}
	write(filepath.Join(cwd, "portal.yml"), manifest("ready"), 0600)
	authority := session.RuntimeAuthority{Schema: 1, State: "ready", Slug: slug, Workspace: workspace, TmuxSocket: filepath.Join(root, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: incarnation, CodexThreadID: thread, CodexSocketPath: socket, CodexClientVersion: "0.177.3"}
	writeJSON(filepath.Join(authorityDir, slug+".json"), authority)
	tmux := filepath.Join(root, "tmux")
	line := strings.Join([]string{"$1", slug, "1", slug, workspace, slug, authority.TmuxSocket, thread, socket, "0.177.3", "%1", incarnation}, "\t")
	write(tmux, []byte("#!/bin/sh\ncase \"$*\" in\n*'pane_dead'*) printf '%s\\n' '%1\t$1\t1\tsh\t/bin/sh';;\n*) printf '%s\\n' '"+line+"';;\nesac\n"), 0700)
	noLifecycle := filepath.Join(root, "no-lifecycle")
	write(noLifecycle, []byte("#!/bin/sh\nexit 1\n"), 0700)
	recovery := session.RecoveryStore{Root: stateRoot, Workspace: workspace}
	if err := recovery.Set(ctx, slug, thread, socket, true, true); err != nil {
		t.Fatal(err)
	}
	startPortal := func(packageRoot string) {
		t.Helper()
		var err error
		server, err = portalweb.New(portalweb.Config{
			Workspace: workspace, BaseURL: "https://fixture.local", UserStateRoot: stateRoot, AuthorityDir: authorityDir,
			HostProfile: profile, TransitionLock: filepath.Join(stateRoot, "transition.lock"), DevSession: noLifecycle,
			Tmux: tmux, Codex: client, CodexSocket: socket, CodexVersion: "0.177.3", PackageRoot: packageRoot,
			WorkspaceName: registered, RegistrationMarker: marker, VerifyThread: client.VerifyThread,
			RecoverSessions: true, Logger: log.New(logFile, "portal ", 0),
		})
		if err != nil {
			t.Fatal("production portal setup", err)
		}
	}
	startPortal(pkg)
	httpCall := func(method, path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "https://fixture.local"+path, strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Origin", "https://fixture.local")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w.Body.Bytes()
	}
	next := func(n int) []byte {
		t.Helper()
		select {
		case request := <-requests:
			if request.number != n {
				t.Fatalf("provider request %d, want %d", request.number, n)
			}
			return request.body
		case err := <-providerFailures:
			t.Fatal(err)
			return nil
		case <-ctx.Done():
			t.Fatalf("provider request %d: %v", n, ctx.Err())
			return nil
		}
	}
	conversationPath := "/codex/conversations/" + slug
	send := func(message, id string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"message": message, "clientUserMessageId": id})
		httpCall(http.MethodPost, conversationPath+"/message", string(body), http.StatusAccepted)
	}
	send("Implement the disposable colour fixture. Use a token budget of 100000.", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	first := next(0)
	if !goalProductInputContains(first, workspacecodex.GoalPolicyInstructions(scope, true)) {
		t.Fatal("first ordinary model input omitted exact-lead enabled permission")
	}
	next(1) // Only the correlated discovery result can authorize creation.
	next(2) // The native create_goal call has completed; keep its turn active.
	original, err := raw.GetGoal(ctx, thread)
	if err != nil || original == nil || original.Objective != objective || original.Status != codex.GoalActive || original.TokenBudget == nil || *original.TokenBudget != budget {
		t.Fatal("native offered create_goal did not create the expected goal", original, err)
	}
	originalCreatedAt.Store(original.CreatedAt)
	send(followup, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	// The native process still has the launch helper in its argv. Change the
	// selected executable path before the next tool call on this active turn.
	selected := filepath.Join(root, "selected")
	if err := os.CopyFS(selected, os.DirFS(pkg)); err != nil {
		t.Fatal(err)
	}
	// The portal is bound to the profile symlink generation. Replace it
	// and its client just as a live switch does, keeping native Codex,
	// its registered helper and the independent observer connected.
	server.Close()
	client.Close()
	if err := os.Symlink(selected, profile+".next"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(profile+".next", profile); err != nil {
		t.Fatal(err)
	}
	if err := agentteams.RequireAutomaticGoalRegistration(marker, stateRoot, registered, workspace, profile); err != nil {
		t.Fatal(err)
	}
	client = newCodexClient(socket, workspace, stateRoot)
	client.PackageRoot, client.HostProfile, client.CodexHome = selected, profile, home
	startPortal(selected)
	close(releaseFollowup)
	third := next(3)
	if !goalProductInputContains(third, followup) {
		t.Fatal("ordinary user follow-up absent from actual native model input")
	}
	next(4)          // Native discovery returned the exact goal tool before its call.
	fifth := next(5) // Real stdio maintain_goal returned, without deadlocking Send.
	var afterMCP map[string]any
	if err := json.Unmarshal(fifth, &afterMCP); err != nil {
		t.Fatal("invalid native request after MCP", err)
	}
	if err := goalProductAmendmentOutput(afterMCP["input"], amended); err != nil {
		t.Fatalf("actual MCP result absent from next native request: %v; %s", err, goalProductRequestDiagnostic(afterMCP))
	}
	updated, err := raw.GetGoal(ctx, thread)
	if err != nil || updated == nil || updated.ThreadID != thread || updated.Objective != amended || updated.Status != original.Status || updated.CreatedAt != original.CreatedAt || updated.TokenBudget == nil || *updated.TokenBudget != *original.TokenBudget || updated.TokensUsed < original.TokensUsed || updated.TimeUsedSeconds < original.TimeUsedSeconds || updated.TokensUsed <= 0 {
		t.Fatal("production callback lost native identity/status/budget/accounting", original, updated, err)
	}
	turnBeforeFinal, err := raw.ActiveTurnID(ctx, thread)
	if err != nil || turnBeforeFinal == "" {
		t.Fatal("amendment turn is not active", turnBeforeFinal, err)
	}
	close(releaseFinal)
	next(6) // No test Send/Resume/continue after releaseFinal.
	continuation, err := raw.ActiveTurnID(ctx, thread)
	if err != nil || continuation == "" || continuation == turnBeforeFinal {
		t.Fatal("same-turn tool follow-up is not native goal continuation", turnBeforeFinal, continuation, err)
	}
	beforeStop, err := recovery.Load(slug)
	if err != nil {
		t.Fatal("read recovery permission before composer Stop", err)
	}
	assertRecoveryUnchanged := func(stage string) {
		t.Helper()
		current, err := recovery.Load(slug)
		if err != nil || !reflect.DeepEqual(beforeStop, current) {
			t.Fatal(stage+" changed recovery permission", beforeStop, current, err)
		}
	}
	stopResponse := httpCall(http.MethodPost, conversationPath+"/interrupt", "{}", http.StatusAccepted)
	var idleErr error
	defer func() {
		if !t.Failed() {
			return
		}
		// Run before the earlier private-process cleanup, even if the outer
		// test deadline expired. These bounded observations never resume work.
		diagnosticCtx, stopDiagnostic := context.WithTimeout(context.Background(), time.Second)
		defer stopDiagnostic()
		state, stateErr := raw.ReadTurnState(diagnosticCtx, thread)
		goal, goalErr := raw.GetGoal(diagnosticCtx, thread)
		diagnostic := fmt.Sprintf("Stop body=%s; idle error=%v; native=%+v (%v); goal=%+v (%v); model requests=%d; continuation request canceled=%t", stopResponse, idleErr, state, stateErr, goal, goalErr, hits.Load(), continuationCanceled.Load())
		if len(diagnostic) > 16<<10 {
			diagnostic = diagnostic[:16<<10] + " [truncated]"
		}
		t.Log(diagnostic)
	}()
	// This owner uses the current SQLite submission store. The raw observer's
	// default legacy ledger has already been fenced by production preparation.
	idleCtx, stopIdle := context.WithTimeout(ctx, 5*time.Second)
	idleErr = goalProductWait(idleCtx, func(checkCtx context.Context) error {
		if !continuationCanceled.Load() {
			return fmt.Errorf("continuation request has not observed cancellation")
		}
		return client.RequireThreadIdle(checkCtx, thread, cwd)
	})
	stopIdle()
	if idleErr != nil {
		t.Fatal("Stop native idle", idleErr)
	}
	stopped, err := raw.GetGoal(ctx, thread)
	if err != nil || stopped == nil || stopped.Status != codex.GoalPaused || stopped.Objective != amended || stopped.CreatedAt != original.CreatedAt {
		t.Fatal("production Stop did not preserve and pause the native goal", stopped, err)
	}
	var turns struct {
		Data []struct{ ID, Status string } `json:"data"`
	}
	if err := raw.Request(ctx, "thread/turns/list", map[string]any{"threadId": thread}, &turns); err != nil {
		t.Fatal(err)
	}
	interrupted := false
	for _, turn := range turns.Data {
		interrupted = interrupted || turn.ID == continuation && turn.Status == "interrupted"
	}
	if !interrupted {
		t.Fatal("Stop did not interrupt the observed continuation", turns)
	}
	// Composer Stop pauses native work. Current-socket subscription permission
	// is separate and must survive Stop and passive policy refresh unchanged.
	assertRecoveryUnchanged("composer Stop")
	policyPath := "/api/sessions/" + slug + "/goal-policy"
	httpCall(http.MethodPost, policyPath, `{"enabled":false,"expectedEnabled":true,"expectedPending":false}`, http.StatusOK)
	assertRecoveryUnchanged("setting off")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	httpCall(http.MethodPost, policyPath, `{"enabled":true,"expectedEnabled":false,"expectedPending":false}`, http.StatusConflict)
	policy, err = store.Load(scope)
	if err != nil || !policy.Pending || !policy.Enabled {
		t.Fatal("registration refusal did not retain desired pending checkpoint", policy, err)
	}
	assertRecoveryUnchanged("pending setting")
	httpCall(http.MethodGet, policyPath, "", http.StatusOK)
	httpCall(http.MethodGet, conversationPath+"/goal", "", http.StatusOK)
	// Ordinary new work must fail through production admission while pending.
	beforeDenied, err := client.ExportSubmissionAttempts(thread)
	if err != nil {
		t.Fatal(err)
	}
	logStart, err := logFile.Stat()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "https://fixture.local"+conversationPath+"/message", strings.NewReader(`{"message":"Do not start this pending work","clientUserMessageId":"cccccccc-cccc-4ccc-8ccc-cccccccccccc"}`)).WithContext(ctx)
	r.Header.Set("Origin", "https://fixture.local")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, r)
	// The public response redacts adapter errors. The same synchronous request
	// logs its private cause before returning; isolate only that new log section.
	pendingLog, err := io.ReadAll(io.NewSectionReader(logFile, logStart.Size(), 16<<10))
	if err != nil {
		t.Fatal(err)
	}
	if err := goalProductPendingRefusal(w.Code, w.Body.Bytes(), pendingLog, conversationPath+"/message"); err != nil {
		t.Fatal("ordinary pending work refusal", err, w.Code, w.Body.String(), string(pendingLog))
	}
	if err := client.RequireSubmissionAttemptsResolved(ctx, thread); err != nil {
		t.Fatal("pending refusal left an unresolved input preparation", err)
	}
	afterDenied, err := client.ExportSubmissionAttempts(thread)
	if err != nil || !bytes.Equal(beforeDenied, afterDenied) {
		t.Fatal("pending refusal changed configured submission state", err)
	}
	assertRecoveryUnchanged("pending reads and input refusal")
	write(marker, markerBytes, 0600) // Same proof, same live daemon/MCP argv.
	httpCall(http.MethodPost, policyPath, `{"enabled":true,"expectedEnabled":true,"expectedPending":true}`, http.StatusOK)
	policy, err = store.Load(scope)
	if err != nil || policy.Pending || !policy.Enabled {
		t.Fatal("explicit same-choice Retry was not effective", policy, err)
	}
	assertRecoveryUnchanged("setting Retry")
	goal, err := raw.GetGoal(ctx, thread)
	if err != nil || goal == nil || goal.Status != codex.GoalPaused || hits.Load() != 7 {
		t.Fatal("setting operations restarted goal work", goal, hits.Load(), err)
	}
	finalIdleCtx, stopFinalIdle := context.WithTimeout(ctx, 5*time.Second)
	idleErr = goalProductWait(finalIdleCtx, func(checkCtx context.Context) error { return client.RequireThreadIdle(checkCtx, thread, cwd) })
	stopFinalIdle()
	if idleErr != nil {
		t.Fatal("final native idle", idleErr)
	}
	finalTurns := turns
	finalTurns.Data = nil
	if err := raw.Request(ctx, "thread/turns/list", map[string]any{"threadId": thread}, &finalTurns); err != nil || !reflect.DeepEqual(turns, finalTurns) {
		t.Fatal("idle settings created or changed a native turn", turns, finalTurns, err)
	}
	afterSettings = readSettings()
	if afterSettings.Model != beforeSettings.Model || afterSettings.ModelProvider != beforeSettings.ModelProvider || afterSettings.ReasoningEffort != beforeSettings.ReasoningEffort {
		t.Fatal("product flow changed native model/provider/effort", beforeSettings, afterSettings)
	}
	if summary, err := session.Find(workspace, slug); err != nil || summary.Codex.BindingSchema != 0 {
		t.Fatal("native product flow manufactured a marked binding", summary, err)
	}
	if _, err := os.Stat(bindingPath); !os.IsNotExist(err) {
		t.Fatal("native product flow manufactured provider state", err)
	}
	t.Logf("exact native lead=%s amended turn=%s continuation=%s; preparation passive; native create/MCP amend/continuation/Stop and idle off/pending/Retry passed with %d model requests", thread, turnBeforeFinal, continuation, hits.Load())
}

type goalProductRequest struct {
	number int
	body   []byte
}

// Match the pinned native's client-side discovery wire shape (58a34cde,
// protocol/src/models.rs tool_search_call), without inventing an MCP tool.
func goalProductDiscoveryCall(tools any, query, callID string) (map[string]any, error) {
	specs, _ := tools.([]any)
	for _, spec := range specs {
		tool, _ := spec.(map[string]any)
		if tool["type"] == "tool_search" && tool["execution"] == "client" {
			return map[string]any{"type": "tool_search_call", "id": callID + "-item", "call_id": callID, "execution": "client", "arguments": map[string]any{"query": query}}, nil
		}
	}
	return nil, fmt.Errorf("omitted offered client tool_search")
}

func goalProductToolOutput(input any, kind, callID string) (map[string]any, error) {
	items, _ := input.([]any)
	var result map[string]any
	for _, item := range items {
		value, _ := item.(map[string]any)
		if value["type"] == kind && value["call_id"] == callID {
			if result != nil {
				return nil, fmt.Errorf("duplicate %s for %s", kind, callID)
			}
			result = value
		}
	}
	if result == nil {
		return nil, fmt.Errorf("missing %s for %s", kind, callID)
	}
	return result, nil
}

func goalProductDiscoveredNamespace(input any, callID, name, expected string) (string, error) {
	result, err := goalProductToolOutput(input, "tool_search_output", callID)
	if err != nil {
		return "", err
	}
	if result["status"] != "completed" || result["execution"] != "client" {
		return "", fmt.Errorf("goal discovery did not complete as a client search")
	}
	namespace, found := goalProductOfferedTool(result["tools"], "", name)
	if !found || namespace != expected {
		return "", fmt.Errorf("goal discovery omitted %s.%s", expected, name)
	}
	return namespace, nil
}

func goalProductAmendmentOutput(input any, amended string) error {
	result, err := goalProductToolOutput(input, "function_call_output", "goal-call-4")
	if err != nil {
		return err
	}
	output, ok := result["output"].([]any)
	if !ok {
		return fmt.Errorf("correlated MCP output did not contain text items")
	}
	var receipt struct {
		Outcome             string `json:"outcome"`
		ReconciledObjective string `json:"reconciledObjective"`
	}
	found := false
	for index, item := range output {
		block, _ := item.(map[string]any)
		text, ok := block["text"].(string)
		if !ok || block["type"] != "input_text" {
			return fmt.Errorf("correlated MCP output contained an unexpected content item")
		}
		// Codex can send its elapsed-time header as a separate first item.
		if index == 0 && strings.HasPrefix(text, "Wall time: ") && strings.HasSuffix(text, "\nOutput:") {
			continue
		}
		if found || json.Unmarshal([]byte(text), &receipt) != nil {
			return fmt.Errorf("correlated MCP output did not contain one reconciliation receipt")
		}
		found = true
	}
	if !found || receipt.Outcome != "applied" || receipt.ReconciledObjective != amended {
		return fmt.Errorf("correlated MCP output omitted applied reconciliation or amended objective")
	}
	return nil
}

func goalProductRequestDiagnostic(body map[string]any) string {
	var outputs []any
	input, _ := body["input"].([]any)
	for _, item := range input {
		value, _ := item.(map[string]any)
		if value["type"] == "tool_search_output" || value["type"] == "function_call_output" {
			outputs = append(outputs, value)
		}
	}
	data, _ := json.Marshal(map[string]any{"outputs": outputs, "tools": body["tools"]})
	if len(data) > 16<<10 {
		data = append(data[:16<<10], []byte(" [truncated]")...)
	}
	return string(data)
}

func TestGoalProductToolDiscovery(t *testing.T) {
	decode := func(data string) map[string]any {
		t.Helper()
		var value map[string]any
		if err := json.Unmarshal([]byte(data), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	// These are pinned native protocol shapes, not recovered G7 request bodies.
	request := decode(`{"tools":[{"type":"tool_search","execution":"client","parameters":{"type":"object"}}]}`)
	call, err := goalProductDiscoveryCall(request["tools"], "maintain_goal", goalProductSearchCallID)
	want := decode(`{"type":"tool_search_call","id":"goal-search-call-3-item","call_id":"goal-search-call-3","execution":"client","arguments":{"query":"maintain_goal"}}`)
	got, _ := json.Marshal(call)
	if err != nil || !reflect.DeepEqual(decode(string(got)), want) {
		t.Fatal("client discovery call did not use the pinned typed/object-argument shape", call, err)
	}
	for _, tools := range []string{`[]`, `[{"type":"function","name":"tool_search"}]`, `[{"type":"tool_search","execution":"server"}]`} {
		if _, err := goalProductDiscoveryCall(decode(`{"tools":` + tools + `}`)["tools"], "maintain_goal", goalProductSearchCallID); err == nil {
			t.Fatal("accepted unoffered client discovery", tools)
		}
	}
	const result = `{"type":"tool_search_output","call_id":"goal-search-call-3","status":"completed","execution":"client","tools":[{"type":"namespace","name":"mcp__team_reporting","tools":[{"type":"function","name":"maintain_goal","parameters":{"type":"object"}}]}]}`
	input := decode(`{"input":[{"type":"tool_search_output","call_id":"unrelated","status":"completed","execution":"client","tools":[]},` + result + `]}`)["input"]
	if namespace, err := goalProductDiscoveredNamespace(input, goalProductSearchCallID, "maintain_goal", "mcp__team_reporting"); err != nil || namespace != "mcp__team_reporting" {
		t.Fatal("correlated native discovery did not select the returned MCP identity", namespace, err)
	}
	for _, tc := range []struct{ name, input string }{
		{"missing", `[{"role":"user","content":"mcp__team_reporting maintain_goal"}]`},
		{"cross-call", `[` + strings.Replace(result, "goal-search-call-3", "other-call", 1) + `]`},
		{"foreign-namespace", `[` + strings.Replace(result, "mcp__team_reporting", "mcp__foreign", 1) + `]`},
		{"incomplete", `[` + strings.Replace(result, "completed", "in_progress", 1) + `]`},
		{"server-output", `[` + strings.Replace(result, "client", "server", 1) + `]`},
		{"duplicate", `[` + result + `,` + result + `]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := goalProductDiscoveredNamespace(decode(`{"input":` + tc.input + `}`)["input"], goalProductSearchCallID, "maintain_goal", "mcp__team_reporting"); err == nil {
				t.Fatal("accepted invalid discovery result", tc.input)
			}
		})
	}
	const amended = "Preserve sapphire\nWait for the operator."
	const output = `{"type":"function_call_output","call_id":"goal-call-4","output":[{"type":"input_text","text":"{\"outcome\":\"applied\",\"reconciledObjective\":\"Preserve sapphire\\nWait for the operator.\"}"}]}`
	withTiming := strings.Replace(output, `"output":[`, `"output":[{"type":"input_text","text":"Wall time: 0.1250 seconds\nOutput:"},`, 1)
	for _, wire := range []string{output, withTiming} {
		if err := goalProductAmendmentOutput(decode(`{"input":[` + wire + `]}`)["input"], amended); err != nil {
			t.Fatal("correlated multiline MCP output was not observed", err)
		}
	}
	for _, input := range []string{
		`[` + strings.Replace(output, "goal-call-4", "other-call", 1) + `]`,
		`[` + strings.Replace(output, "applied", "not_applied", 1) + `]`,
		`[` + strings.Replace(output, "Wait for the operator.", "Wait for the operator. Extra scope.", 1) + `]`,
		`[` + output + `,` + output + `]`,
		`[{"type":"function_call","call_id":"goal-call-4","arguments":"Preserve sapphire"},{"type":"function_call_output","call_id":"goal-call-4","output":"unchanged"}]`,
	} {
		if err := goalProductAmendmentOutput(decode(`{"input":` + input + `}`)["input"], amended); err == nil {
			t.Fatal("uncorrelated output or call arguments masqueraded as an MCP result", input)
		}
	}
}

// The production owner migrates even an empty predecessor. A raw observer must
// not use that fenced legacy ledger as the oracle for application idleness.
func TestGoalProductIdleSubmissionOwner(t *testing.T) {
	root := t.TempDir()
	socket, workspace, stateRoot := filepath.Join(root, "absent.sock"), filepath.Join(root, "workspace"), filepath.Join(root, "state")
	client := newCodexClient(socket, workspace, stateRoot)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Empty attempt maps return without any RPC; there is no native socket.
	if err := client.RequireSubmissionAttemptsResolved(ctx, "unstarted-thread"); err != nil {
		t.Fatal("configured owner could not open its empty submission store", err)
	}
	data, err := os.ReadFile(socket + ".submission-attempts-v3.json")
	if err != nil {
		t.Fatal(err)
	}
	var fence struct {
		Schema   int    `json:"schema"`
		Storage  string `json:"storage"`
		Database string `json:"database"`
	}
	identity := sha256.Sum256([]byte(socket))
	database := filepath.Join(stateRoot, "submissions", fmt.Sprintf("%x.sqlite", identity))
	if err := json.Unmarshal(data, &fence); err != nil || fence.Schema != 4 || fence.Storage != "sqlite" || fence.Database != database {
		t.Fatal("production owner did not fence the exact private predecessor", fence, err)
	}
	raw := codex.New(socket)
	defer raw.Close()
	if err := raw.RequireSubmissionAttemptsResolved(ctx, "unstarted-thread"); err == nil || !strings.Contains(err.Error(), "decode queue attempt ledger") {
		t.Fatal("legacy raw observer did not refuse the migrated submission store at decoding", err)
	} else {
		t.Log("legacy observer refusal after real production migration:", err)
	}
	if err := client.RequireSubmissionAttemptsResolved(ctx, "unstarted-thread"); err != nil {
		t.Fatal("configured owner lost its authoritative empty store", err)
	}
}

func goalProductPendingRefusal(status int, body, diagnostic []byte, path string) error {
	var result struct {
		Code    string `json:"code"`
		NotSent bool   `json:"notSent"`
	}
	if status != http.StatusServiceUnavailable || json.Unmarshal(body, &result) != nil || result.Code != "message_not_sent" || !result.NotSent || bytes.Contains(body, []byte(userstate.ErrGoalPolicyPending.Error())) {
		return fmt.Errorf("pending input was not positively refused before submission")
	}
	want := fmt.Sprintf("conversation POST %q: conversation service operation failed: message was not sent: %s", path, userstate.ErrGoalPolicyPending.Error())
	for _, line := range strings.Split(string(diagnostic), "\n") {
		if strings.HasSuffix(line, want) {
			return nil
		}
	}
	return fmt.Errorf("same-request diagnostic did not establish the pending policy cause")
}

func TestGoalProductPendingRefusal(t *testing.T) {
	const path = "/codex/conversations/example/message"
	const body = `{"code":"message_not_sent","error":"The message was not sent.","notSent":true,"retryable":false}`
	const diagnostic = "portal conversation POST \"/codex/conversations/example/message\": conversation service operation failed: message was not sent: automatic goal policy activation is pending\n"
	if err := goalProductPendingRefusal(503, []byte(body), []byte(diagnostic), path); err != nil {
		t.Fatal("redacted pending refusal lost its exact request-owned cause", err)
	}
	for _, tc := range []struct {
		name       string
		status     int
		body, logs string
	}{
		{"accepted", 202, body, diagnostic},
		{"unknown-delivery", 409, `{"code":"message_delivery_unknown","notSent":false}`, diagnostic},
		{"invalid-body", 503, `{`, diagnostic},
		{"no-nonsubmission-proof", 503, `{"code":"message_not_sent","notSent":false}`, diagnostic},
		{"private-cause-exposed", 503, `{"code":"message_not_sent","notSent":true,"error":"automatic goal policy activation is pending"}`, diagnostic},
		{"unrelated-cause", 503, body, strings.Replace(diagnostic, "automatic goal policy activation is pending", "runtime unavailable", 1)},
		{"other-request", 503, body, strings.Replace(diagnostic, "/example/", "/another/", 1)},
		{"other-method", 503, body, strings.Replace(diagnostic, "POST", "GET", 1)},
		{"split-cause", 503, body, "portal conversation POST \"/codex/conversations/example/message\": runtime unavailable\n" + strings.Replace(diagnostic, "/example/", "/another/", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := goalProductPendingRefusal(tc.status, []byte(tc.body), []byte(tc.logs), path); err == nil {
				t.Fatal("accepted an unrelated or unproved refusal")
			}
		})
	}
}

// Native Responses exposes namespaced tools as nested function definitions.
// Select the tool actually offered by this native version; never infer a
// flattened mcp__ prefix or issue an unoffered fixture function.
func goalProductOfferedTool(value any, namespace, wanted string) (string, bool) {
	switch v := value.(type) {
	case []any:
		for _, child := range v {
			if ns, ok := goalProductOfferedTool(child, namespace, wanted); ok {
				return ns, true
			}
		}
	case map[string]any:
		if ns, ok := v["namespace"].(string); ok {
			namespace = ns
		}
		if v["type"] == "namespace" {
			namespace, _ = v["name"].(string)
		}
		if v["name"] == wanted && v["type"] == "function" {
			return namespace, true
		}
		for _, key := range []string{"tools", "functions", "function"} {
			if ns, ok := goalProductOfferedTool(v[key], namespace, wanted); ok {
				return ns, true
			}
		}
	}
	return "", false
}

func goalProductInputContains(data []byte, wanted string) bool {
	var request map[string]any
	if json.Unmarshal(data, &request) != nil {
		return false
	}
	var contains func(any) bool
	contains = func(value any) bool {
		switch v := value.(type) {
		case string:
			return strings.Contains(v, wanted)
		case []any:
			for _, child := range v {
				if contains(child) {
					return true
				}
			}
		case map[string]any:
			for _, child := range v {
				if contains(child) {
					return true
				}
			}
		}
		return false
	}
	return contains(request["input"])
}

func goalProductResponse(w http.ResponseWriter, n int, item map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(value any) {
		data, _ := json.Marshal(value)
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
	id := fmt.Sprintf("goal-product-%d", n)
	event(map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
	event(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
	event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	event(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "usage": map[string]any{"input_tokens": 30, "output_tokens": 10, "total_tokens": 40}}})
}

func goalProductWait(ctx context.Context, ready func(context.Context) error) error {
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w; last idle error: %v", err, lastErr)
		}
		err := ready(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() == nil || lastErr == nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w; last idle error: %v", ctx.Err(), lastErr)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
