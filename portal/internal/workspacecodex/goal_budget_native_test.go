//go:build live_switch_integration

package workspacecodex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
)

const (
	goalBudgetSource     = "58a34cdec07973026e933ce8ee6d436df11d22b9"
	goalBudgetBinarySHA  = "a7a026cc54e2270db709f2e2f4420eb62c3e2fc3000c077b3044127e49abcfd8"
	goalBudgetObjective  = "Finish the disposable finite-budget sapphire fixture"
	goalBudgetCommentary = "I am inspecting the unfinished sapphire fixture before wrapping up."
	goalBudgetSearchID   = "budget-search-goal"
	goalBudgetCallID     = "budget-get-goal-call-2"
)

type goalBudgetSetup struct {
	home, cwd, socket, config string
	argv, environment         []string
	settings                  codex.ThreadSettings
}

// Match the successful leaf native setup, without a profile, MCP or feature override.
func goalBudgetNativeSetup(root, endpoint, path string) goalBudgetSetup {
	home := filepath.Join(root, "home")
	socket := filepath.Join(root, "native.sock")
	return goalBudgetSetup{
		home: home, cwd: filepath.Join(root, "work"), socket: socket,
		config:      "model_provider=\"fixture\"\nmodel=\"gpt-5.5\"\nmodel_reasoning_effort=\"low\"\n[model_providers.fixture]\nname=\"Finite budget fixture\"\nbase_url=" + strconv.Quote(endpoint) + "\nwire_api=\"responses\"\nrequires_openai_auth=false\nsupports_websockets=false\nrequest_max_retries=0\nstream_max_retries=0\n",
		argv:        []string{"-c", "sqlite_home=" + strconv.Quote(home), "-c", "log_dir=" + strconv.Quote(filepath.Join(home, "log")), "app-server", "--strict-config", "--listen", "unix://" + socket},
		environment: []string{"PATH=" + path, "HOME=" + home, "CODEX_HOME=" + home, "CODEX_SQLITE_HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_STATE_HOME=" + home, "XDG_CACHE_HOME=" + home, "RUST_LOG=error"},
		settings:    codex.ThreadSettings{Model: "gpt-5.5", ModelProvider: "fixture", ReasoningEffort: "low", Policy: codex.ThreadPolicy{Sandbox: "danger-full-access", ApprovalPolicy: "never"}},
	}
}

// After a zero-usage discovery, native records R1 usage before its next sampling iteration. The R2
// get_goal completion hook then accounts that usage and injects budget steering.
func goalBudgetResponse(n int, namespace string) []byte {
	id := fmt.Sprintf("budget-response-%d", n)
	phase, text, input, output, endTurn := "commentary", goalBudgetCommentary, 30, 10, false
	if n == 3 {
		phase, text, input, output, endTurn = "final_answer", "The budget is exhausted and the fixture remains unfinished. Next, inspect the sapphire requirement before authorizing more work.", 1, 1, true
	}
	item := map[string]any{"type": "message", "role": "assistant", "id": id + "-item", "phase": phase, "content": []any{map[string]any{"type": "output_text", "text": text}}}
	if n == 0 {
		input, output = 0, 0
		item = map[string]any{"type": "tool_search_call", "id": id + "-item", "call_id": goalBudgetSearchID, "execution": "client", "arguments": map[string]any{"query": "goal"}}
	}
	if n == 2 {
		input, output = 0, 0
		item = map[string]any{"type": "function_call", "id": id + "-item", "call_id": goalBudgetCallID, "name": "get_goal", "arguments": "{}"}
		if namespace != "" {
			item["namespace"] = namespace
		}
	}
	var data bytes.Buffer
	for _, event := range []any{
		map[string]any{"type": "response.created", "response": map[string]any{"id": id}},
		map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item},
		map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item},
		map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "end_turn": endTurn, "usage": map[string]any{"input_tokens": input, "output_tokens": output, "total_tokens": input + output, "input_tokens_details": map[string]any{"cached_tokens": 0}}}},
	} {
		encoded, _ := json.Marshal(event)
		fmt.Fprintf(&data, "data: %s\n\n", encoded)
	}
	return data.Bytes()
}

// Native search results keep defer_loading on the returned definitions.
func goalBudgetOfferedRead(tools any) (string, error) {
	count, namespace := 0, ""
	var visit func(any, string)
	visit = func(value any, parent string) {
		switch value := value.(type) {
		case []any:
			for _, child := range value {
				visit(child, parent)
			}
		case map[string]any:
			if ns, ok := value["namespace"].(string); ok {
				parent = ns
			}
			if value["type"] == "namespace" {
				ns, _ := value["name"].(string)
				visit(value["tools"], ns)
			} else if value["type"] == "function" && value["name"] == "get_goal" && value["defer_loading"] == true {
				count++
				namespace = parent
			}
		}
	}
	visit(tools, "")
	if count != 1 {
		return "", fmt.Errorf("expected one actually offered get_goal, got %d", count)
	}
	return namespace, nil
}

func goalBudgetDiscoveredRead(body map[string]any) (string, error) {
	input, _ := body["input"].([]any)
	var result map[string]any
	for _, item := range input {
		value, _ := item.(map[string]any)
		if value["type"] == "tool_search_output" && value["call_id"] == goalBudgetSearchID {
			if result != nil {
				return "", errors.New("duplicate goal search result")
			}
			result = value
		}
	}
	if result["execution"] != "client" || result["status"] != "completed" {
		return "", errors.New("missing completed goal search")
	}
	namespace, err := goalBudgetOfferedRead(result["tools"])
	if err != nil || namespace != "goals" {
		return "", fmt.Errorf("missing discovered goals.get_goal: %s %v", namespace, err)
	}
	return namespace, nil
}

func goalBudgetRequestTurn(body map[string]any) (string, error) {
	metadata, _ := body["client_metadata"].(map[string]any)
	turn, _ := metadata["turn_id"].(string)
	reasoning, _ := body["reasoning"].(map[string]any)
	if turn == "" || body["model"] != "gpt-5.5" || reasoning["effort"] != "low" {
		return "", fmt.Errorf("request lost native turn/model/effort: %v/%v/%v", turn, body["model"], reasoning["effort"])
	}
	return turn, nil
}

func goalBudgetHasCommentary(input any) bool {
	items, _ := input.([]any)
	for _, item := range items {
		message, _ := item.(map[string]any)
		if message["type"] != "message" || message["role"] != "assistant" || message["phase"] != "commentary" {
			continue
		}
		content, _ := message["content"].([]any)
		for _, part := range content {
			text, _ := part.(map[string]any)
			if text["type"] == "output_text" && text["text"] == goalBudgetCommentary {
				return true
			}
		}
	}
	return false
}

// Inspect only the correlated tool output and native goal-owned user context,
// rather than matching a phrase in arbitrary history, arguments or tool help.
func goalBudgetWrapUpInput(input any, thread string) error {
	items, _ := input.([]any)
	outputs, steering := 0, 0
	for _, item := range items {
		value, _ := item.(map[string]any)
		if value["type"] == "function_call_output" && value["call_id"] == goalBudgetCallID {
			outputs++
			text, ok := value["output"].(string)
			var result struct {
				Goal *codex.Goal `json:"goal"`
			}
			if !ok || json.Unmarshal([]byte(text), &result) != nil || result.Goal == nil || result.Goal.Validate(thread) != nil || result.Goal.Objective != goalBudgetObjective || result.Goal.TokenBudget == nil || *result.Goal.TokenBudget != 32 {
				return errors.New("correlated native get_goal output has wrong goal identity/budget")
			}
			// The read's own result may precede the on_tool_finish accounting hook.
		}
		if value["type"] != "message" || value["role"] != "user" {
			continue
		}
		content, _ := value["content"].([]any)
		for _, part := range content {
			part, _ := part.(map[string]any)
			text, _ := part["text"].(string)
			if part["type"] != "input_text" || !strings.HasPrefix(text, "<codex_internal_context source=\"goal\">\n") || !strings.HasSuffix(strings.TrimSpace(text), "</codex_internal_context>") {
				continue
			}
			complete := true
			for _, required := range []string{"The active thread goal has reached its token budget.", "<objective>\n" + goalBudgetObjective + "\n</objective>", "\n- Tokens used: 40\n", "\n- Token budget: 32\n", "The system has marked the goal as budget_limited, so do not start new substantive work for this goal. Wrap up this turn soon: summarize useful progress, identify remaining work or blockers, and leave the user with a clear next step."} {
				complete = complete && strings.Contains(text, required)
			}
			if complete {
				steering++
			}
		}
	}
	if outputs != 1 || steering != 1 {
		return fmt.Errorf("expected one correlated get_goal output and native budget steering, got %d/%d", outputs, steering)
	}
	return nil
}

// Opt-in native accounting/steering fidelity only. Production automatic
// creation/MCP/Stop are independently covered by the unchanged G10 fixture.
func TestNativeGoalBudgetWrapUp(t *testing.T) {
	binary := os.Getenv("DEV_WORKSPACE_GOAL_NATIVE")
	if binary == "" {
		t.Skip("set DEV_WORKSPACE_GOAL_NATIVE to pinned raw 0.177.3")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := os.ReadFile(binary)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != goalBudgetBinarySHA {
		t.Fatal("wrong native binary hash", err)
	}
	versionCtx, stopVersion := context.WithTimeout(ctx, 5*time.Second)
	version, err := exec.CommandContext(versionCtx, binary, "--version").Output()
	stopVersion()
	if err != nil || strings.TrimSpace(string(version)) != "codex-cli 0.177.3" {
		t.Fatal("wrong native version", string(version), err)
	}
	root, err := os.MkdirTemp("/tmp", "dw-goal-budget-")
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan map[string]any, 3)
	failures := make(chan error, 1)
	gates := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var hits atomic.Int32
	var diagnosticMu sync.Mutex
	var requestDiagnostics []string
	fail := func(err error) {
		select {
		case failures <- err:
		default:
		}
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(hits.Add(1)) - 1
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, (2<<20)+1))
		var body map[string]any
		if err != nil || len(bodyBytes) > 2<<20 || json.Unmarshal(bodyBytes, &body) != nil || r.URL.Path != "/v1/responses" || n > 3 {
			fail(fmt.Errorf("unexpected provider request %d/path=%s/bytes=%d/read=%v", n, r.URL.Path, len(bodyBytes), err))
			http.Error(w, "invalid budget fixture request", http.StatusConflict)
			return
		}
		if n == 0 {
			specs, _ := body["tools"].([]any)
			for _, spec := range specs {
				tool, _ := spec.(map[string]any)
				if tool["type"] == "tool_search" && tool["execution"] == "client" {
					w.Header().Set("Content-Type", "text/event-stream")
					if _, err := w.Write(goalBudgetResponse(0, "")); err != nil {
						fail(err)
					}
					return
				}
			}
			fail(errors.New("native request omitted client tool search"))
			http.Error(w, "missing discovery", http.StatusConflict)
			return
		}
		var relevant []any
		items, _ := body["input"].([]any)
		for _, item := range items {
			value, _ := item.(map[string]any)
			encoded, _ := json.Marshal(value)
			if value["type"] == "function_call_output" || bytes.Contains(encoded, []byte("codex_internal_context")) {
				relevant = append(relevant, value)
			}
		}
		diagnosticNamespace, toolErr := goalBudgetDiscoveredRead(body)
		encoded, _ := json.Marshal(map[string]any{"number": n, "client_metadata": body["client_metadata"], "offered_get_goal_namespace": diagnosticNamespace, "tool_error": fmt.Sprint(toolErr), "input": relevant})
		if len(encoded) > 4096 {
			encoded = append(encoded[:4096], []byte(" [truncated]")...)
		}
		diagnosticMu.Lock()
		requestDiagnostics = append(requestDiagnostics, string(encoded))
		diagnosticMu.Unlock()
		select {
		case requests <- body:
		case <-ctx.Done():
			return
		case <-r.Context().Done():
			return
		}
		select {
		case <-gates[n-1]:
		case <-ctx.Done():
			return
		case <-r.Context().Done():
			return
		}
		namespace := ""
		if n == 2 {
			namespace, err = goalBudgetDiscoveredRead(body)
			if err != nil {
				fail(err)
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := w.Write(goalBudgetResponse(n, namespace)); err != nil {
			fail(err)
		}
	}))
	setup := goalBudgetNativeSetup(root, provider.URL+"/v1", os.Getenv("PATH"))
	var daemon *exec.Cmd
	var daemonDone chan struct{}
	var daemonWaitErr error
	var client *codex.Client
	var nativeLog *os.File
	stage, thread, turn := "setup", "", ""
	var lastGoal *codex.Goal
	var lastState codex.TurnState
	defer func() {
		if t.Failed() {
			diagnosticCtx, stop := context.WithTimeout(context.Background(), time.Second)
			if client != nil && thread != "" {
				lastGoal, _ = client.GetGoal(diagnosticCtx, thread)
				lastState, _ = client.ReadTurnState(diagnosticCtx, thread)
			}
			stop()
			diagnosticMu.Lock()
			diagnostics := strings.Join(requestDiagnostics, "\n")
			diagnosticMu.Unlock()
			pid, exit := 0, "not started"
			if daemon != nil {
				pid = daemon.Process.Pid
				select {
				case <-daemonDone:
					exit = fmt.Sprintf("%v/%v", daemon.ProcessState, daemonWaitErr)
				default:
					exit = "running"
				}
			}
			logBytes, _ := os.ReadFile(filepath.Join(root, "native.log"))
			if len(logBytes) > 4096 {
				logBytes = logBytes[len(logBytes)-4096:]
			}
			diagnostic := fmt.Sprintf("stage=%s source=%s rawSHA=%s root=%s nativePID=%d exit=%s thread=%s turn=%s goal=%+v state=%+v requests=%d\n%s\nnative log tail: %s", stage, goalBudgetSource, goalBudgetBinarySHA, root, pid, exit, thread, turn, lastGoal, lastState, hits.Load(), diagnostics, logBytes)
			if len(diagnostic) > 16<<10 {
				diagnostic = diagnostic[:16<<10] + " [truncated]"
			}
			t.Log(diagnostic)
		}
		cancel()
		if client != nil {
			client.Close()
		}
		quiescent := true
		if daemon != nil {
			group := -daemon.Process.Pid
			_ = syscall.Kill(group, syscall.SIGKILL)
			joined := false
			until := time.Now().Add(5 * time.Second)
			deadline := time.NewTimer(5 * time.Second)
			select {
			case <-daemonDone:
				joined = true
			case <-deadline.C:
			}
			deadline.Stop()
			for joined && syscall.Kill(group, 0) == nil && time.Now().Before(until) {
				time.Sleep(10 * time.Millisecond)
			}
			quiescent = joined && syscall.Kill(group, 0) == syscall.ESRCH
		}
		provider.Close()
		if nativeLog != nil {
			_ = nativeLog.Close()
		}
		if quiescent {
			_ = os.RemoveAll(root)
			t.Log("private provider/client closed, native joined/process group quiescent")
		} else {
			t.Errorf("uncertain private native cleanup; retained %s", root)
		}
	}()
	for _, dir := range []string{setup.home, setup.cwd, filepath.Join(setup.home, "log")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(setup.home, "config.toml"), []byte(setup.config), 0600); err != nil {
		t.Fatal(err)
	}
	nativeLog, err = os.Create(filepath.Join(root, "native.log"))
	if err != nil {
		t.Fatal(err)
	}
	daemon = exec.CommandContext(ctx, binary, setup.argv...)
	daemon.Dir, daemon.Env, daemon.Stdout, daemon.Stderr = setup.cwd, setup.environment, nativeLog, nativeLog
	daemon.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := daemon.Start(); err != nil {
		daemon = nil
		t.Fatal(err)
	}
	daemonDone = make(chan struct{})
	go func() { daemonWaitErr = daemon.Wait(); close(daemonDone) }()
	t.Logf("source=%s rawSHA=%s nativePID=%d private root=%s", goalBudgetSource, goalBudgetBinarySHA, daemon.Process.Pid, root)
	wait := func(label string, check func(context.Context) error) {
		t.Helper()
		stage = label
		bounded, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		var last error
		for {
			select {
			case err := <-failures:
				t.Fatal(err)
			case <-daemonDone:
				t.Fatalf("native exited: %v", daemonWaitErr)
			default:
			}
			if last = check(bounded); last == nil {
				return
			}
			select {
			case err := <-failures:
				t.Fatal(err)
			case <-daemonDone:
				t.Fatalf("native exited: %v", daemonWaitErr)
			case <-bounded.Done():
				t.Fatalf("%s: %v (last: %v)", label, bounded.Err(), last)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("socket startup", func(context.Context) error {
		info, err := os.Stat(setup.socket)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		return fmt.Errorf("native socket unavailable: %v", err)
	})
	client = codex.NewWithOptions(setup.socket, codex.ClientOptions{ThreadSourceKinds: []string{"vscode"}})
	stage = "private headless bootstrap"
	bootstrapCtx, stopBootstrap := context.WithTimeout(ctx, 5*time.Second)
	defer stopBootstrap()
	project, err := client.CreateProject(bootstrapCtx, "Finite budget fixture", "goal-budget-fixture")
	if err != nil {
		t.Fatal(err)
	}
	settings := setup.settings
	settings.ProjectID = project.ID
	thread, err = client.StartThreadWithSettings(bootstrapCtx, setup.cwd, map[string]string{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.BootstrapHeadlessThread(bootstrapCtx, thread, setup.cwd, project.ID, "Disposable finite budget lead "+thread); err != nil {
		t.Fatal(err)
	}
	stopBootstrap()
	if hits.Load() != 0 {
		t.Fatal("bootstrap started model work", hits.Load())
	}
	budget, objective, active := int64(32), goalBudgetObjective, codex.GoalActive
	stage = "deliberate API goal activation"
	activateCtx, stopActivate := context.WithTimeout(ctx, 5*time.Second)
	initial, err := client.SetGoal(activateCtx, thread, codex.GoalSetParams{Objective: &objective, Status: &active, TokenBudget: codex.GoalBudgetUpdate{Present: true, Value: &budget}, Origin: codex.GoalOriginUser})
	stopActivate()
	if err != nil || initial.ThreadID != thread || initial.Objective != objective || initial.Status != active || initial.TokenBudget == nil || *initial.TokenBudget != 32 || initial.TokensUsed != 0 {
		t.Fatal("initial native goal", initial, err)
	}
	next := func(n int) map[string]any {
		t.Helper()
		stage = fmt.Sprintf("request %d", n)
		bounded, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		select {
		case body := <-requests:
			if hits.Load() != int32(n+1) {
				t.Fatalf("request count %d want %d", hits.Load(), n+1)
			}
			return body
		case err := <-failures:
			t.Fatal(err)
		case <-daemonDone:
			t.Fatalf("native exited: %v", daemonWaitErr)
		case <-bounded.Done():
			t.Fatal(stage, bounded.Err())
		}
		return nil
	}
	first := next(1)
	turn, err = goalBudgetRequestTurn(first)
	if err != nil {
		t.Fatal(err)
	}
	readCtx, stopRead := context.WithTimeout(ctx, 5*time.Second)
	actualTurn, err := client.ActiveTurnID(readCtx, thread)
	stopRead()
	if err != nil || actualTurn != turn {
		t.Fatal("API did not start exact native turn", turn, actualTurn, err)
	}
	close(gates[0])
	second := next(2)
	if same, err := goalBudgetRequestTurn(second); err != nil || same != turn || !goalBudgetHasCommentary(second["input"]) {
		t.Fatal("second request lost same turn/nonfinal commentary", same, err)
	}
	if _, err := goalBudgetDiscoveredRead(second); err != nil {
		t.Fatal(err)
	}
	close(gates[1])
	third := next(3)
	if same, err := goalBudgetRequestTurn(third); err != nil || same != turn {
		t.Fatal("wrap-up changed native turn", same, err)
	}
	if err := goalBudgetWrapUpInput(third["input"], thread); err != nil {
		t.Fatal(err)
	}
	readCtx, stopRead = context.WithTimeout(ctx, 5*time.Second)
	lastGoal, err = client.GetGoal(readCtx, thread)
	stopRead()
	if err != nil || lastGoal == nil || lastGoal.Status != codex.GoalBudgetLimited || lastGoal.TokensUsed != 40 || lastGoal.CreatedAt != initial.CreatedAt || lastGoal.Objective != objective || lastGoal.TokenBudget == nil || *lastGoal.TokenBudget != 32 {
		t.Fatal("native hook did not limit prior40 usage", lastGoal, err)
	}
	limited := *lastGoal
	close(gates[2])
	wait("same turn completed and limited42", func(check context.Context) error {
		var err error
		lastGoal, err = client.GetGoal(check, thread)
		if err != nil {
			return err
		}
		lastState, err = client.ReadTurnState(check, thread)
		if err != nil {
			return err
		}
		if lastGoal == nil || lastGoal.ThreadID != thread || lastGoal.Objective != objective || lastGoal.CreatedAt != initial.CreatedAt || lastGoal.Status != codex.GoalBudgetLimited || lastGoal.TokenBudget == nil || *lastGoal.TokenBudget != 32 || lastGoal.TokensUsed != 42 || lastGoal.TimeUsedSeconds < limited.TimeUsedSeconds || lastGoal.UpdatedAt < limited.UpdatedAt || lastState.Status != "idle" || lastState.LatestTurnID != turn || lastState.LatestTurnStatus != "completed" {
			return fmt.Errorf("goal=%+v turn=%+v", lastGoal, lastState)
		}
		return nil
	})
	type turnEntry struct{ ID, Status string }
	var turns struct {
		Data []turnEntry `json:"data"`
	}
	if err := client.Request(ctx, "thread/turns/list", map[string]any{"threadId": thread}, &turns); err != nil || len(turns.Data) != 1 || turns.Data[0].ID != turn || turns.Data[0].Status != "completed" {
		t.Fatal("unexpected turn list", turns, err)
	}
	final, state := *lastGoal, lastState
	stage = "passive no-reactivation checkpoints"
	for n := 0; n < 3; n++ {
		if n > 0 {
			select {
			case err := <-failures:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(250 * time.Millisecond):
			}
		}
		check, stop := context.WithTimeout(ctx, 5*time.Second)
		goal, goalErr := client.GetGoal(check, thread)
		current, stateErr := client.ReadTurnState(check, thread)
		var currentTurns struct {
			Data []turnEntry `json:"data"`
		}
		turnErr := client.Request(check, "thread/turns/list", map[string]any{"threadId": thread}, &currentTurns)
		stop()
		if goalErr != nil || stateErr != nil || turnErr != nil || goal == nil || !reflect.DeepEqual(final, *goal) || !reflect.DeepEqual(state, current) || !reflect.DeepEqual(turns, currentTurns) || hits.Load() != 4 {
			t.Fatal("passive reads reactivated/changed limited work", goal, current, currentTurns, hits.Load(), goalErr, stateErr, turnErr)
		}
		select {
		case err := <-failures:
			t.Fatal(err)
		default:
		}
	}
	t.Logf("same native turn=%s completed; budget32 charged40 + wrap-up2 = limited42; native steering/correlated get_goal and three passive checkpoints over500ms passed; requests=%d", turn, hits.Load())
}

func TestGoalBudgetNativeFixture(t *testing.T) {
	setup := goalBudgetNativeSetup("/private/budget", "http://127.0.0.1:1234/v1", "/fixture/bin")
	if setup.home != "/private/budget/home" || setup.cwd != "/private/budget/work" || setup.socket != "/private/budget/native.sock" || setup.settings.Model != "gpt-5.5" || setup.settings.ModelProvider != "fixture" || setup.settings.ReasoningEffort != "low" || setup.settings.Policy.Sandbox != "danger-full-access" || setup.settings.Policy.ApprovalPolicy != "never" {
		t.Fatal(setup)
	}
	for _, required := range []string{"model_provider=\"fixture\"", "model=\"gpt-5.5\"", "model_reasoning_effort=\"low\"", "[model_providers.fixture]", "base_url=\"http://127.0.0.1:1234/v1\"", "requires_openai_auth=false", "supports_websockets=false", "request_max_retries=0", "stream_max_retries=0"} {
		if !strings.Contains(setup.config, required) {
			t.Fatal("missing setup input", required)
		}
	}
	for _, forbidden := range []string{"[features]", "model_providers.openai", "token_budget", "api_key", "token_file"} {
		if strings.Contains(setup.config, forbidden) {
			t.Fatal("unexpected config override", forbidden)
		}
	}
	if !reflect.DeepEqual(setup.argv, []string{"-c", "sqlite_home=\"/private/budget/home\"", "-c", "log_dir=\"/private/budget/home/log\"", "app-server", "--strict-config", "--listen", "unix:///private/budget/native.sock"}) || !reflect.DeepEqual(setup.environment, []string{"PATH=/fixture/bin", "HOME=/private/budget/home", "CODEX_HOME=/private/budget/home", "CODEX_SQLITE_HOME=/private/budget/home", "XDG_CONFIG_HOME=/private/budget/home", "XDG_STATE_HOME=/private/budget/home", "XDG_CACHE_HOME=/private/budget/home", "RUST_LOG=error"}) {
		t.Fatal("storage/environment/argv mismatch", setup)
	}
	for n := 0; n <= 3; n++ {
		var events []map[string]any
		for _, line := range bytes.Split(goalBudgetResponse(n, "functions"), []byte{'\n'}) {
			if bytes.HasPrefix(line, []byte("data: ")) {
				var event map[string]any
				if err := json.Unmarshal(line[6:], &event); err != nil {
					t.Fatal(err)
				}
				events = append(events, event)
			}
		}
		if len(events) != 4 {
			t.Fatal(events)
		}
		item := events[2]["item"].(map[string]any)
		response := events[3]["response"].(map[string]any)
		usage := response["usage"].(map[string]any)
		wantInput, wantOutput := []int{0, 30, 0, 1}[n], []int{0, 10, 0, 1}[n]
		if response["id"] != fmt.Sprintf("budget-response-%d", n) || response["end_turn"] != (n == 3) || usage["input_tokens"] != float64(wantInput) || usage["output_tokens"] != float64(wantOutput) || usage["total_tokens"] != float64(wantInput+wantOutput) || usage["input_tokens_details"].(map[string]any)["cached_tokens"] != float64(0) {
			t.Fatal("wrong usage/end-turn", response)
		}
		if n == 2 && (item["type"] != "function_call" || item["name"] != "get_goal" || item["namespace"] != "functions" || item["call_id"] != goalBudgetCallID || item["arguments"] != "{}") {
			t.Fatal("wrong native read call", item)
		}
		if n == 0 && (item["type"] != "tool_search_call" || item["call_id"] != goalBudgetSearchID || item["execution"] != "client") {
			t.Fatal("wrong native search", item)
		}
		if n != 0 && n != 2 && (item["type"] != "message" || item["role"] != "assistant" || item["phase"] != map[bool]string{true: "final_answer", false: "commentary"}[n == 3]) {
			t.Fatal("wrong assistant phase", item)
		}
	}
	tools := []any{map[string]any{"type": "namespace", "name": "goals", "tools": []any{map[string]any{"type": "function", "name": "get_goal", "defer_loading": true}}}}
	search := map[string]any{"type": "tool_search_output", "call_id": goalBudgetSearchID, "execution": "client", "status": "completed", "tools": tools}
	result := map[string]any{"input": []any{search}}
	if ns, err := goalBudgetDiscoveredRead(result); err != nil || ns != "goals" {
		t.Fatal(ns, err)
	}
	for _, bad := range []any{nil, []any{map[string]any{"type": "function", "name": "get_goal"}}, append(tools, tools...)} {
		search["tools"] = bad
		if _, err := goalBudgetDiscoveredRead(result); err == nil {
			t.Fatal("accepted missing, unqualified or duplicate read", bad)
		}
	}
	search["tools"], search["call_id"] = tools, "other-call"
	if _, err := goalBudgetDiscoveredRead(result); err == nil {
		t.Fatal("accepted an unrelated discovery result")
	}
	request := map[string]any{"model": "gpt-5.5", "reasoning": map[string]any{"effort": "low"}, "client_metadata": map[string]any{"turn_id": "budget-turn"}}
	if turn, err := goalBudgetRequestTurn(request); err != nil || turn != "budget-turn" {
		t.Fatal("fixture lost native request identity", turn, err)
	}
	for _, field := range []string{"model", "reasoning", "client_metadata"} {
		data, _ := json.Marshal(request)
		var bad map[string]any
		_ = json.Unmarshal(data, &bad)
		delete(bad, field)
		if _, err := goalBudgetRequestTurn(bad); err == nil {
			t.Fatal("accepted missing native request proof", field)
		}
	}
	var firstResponse map[string]any
	lines := bytes.Split(goalBudgetResponse(1, ""), []byte{'\n'})
	_ = json.Unmarshal(bytes.TrimPrefix(lines[4], []byte("data: ")), &firstResponse)
	if !goalBudgetHasCommentary([]any{firstResponse["item"]}) || goalBudgetHasCommentary([]any{map[string]any{"type": "message", "role": "user", "phase": "commentary", "content": []any{map[string]any{"type": "output_text", "text": goalBudgetCommentary}}}}) {
		t.Fatal("nonfinal commentary check accepted the wrong role or lost R1")
	}
	goal := codex.Goal{ThreadID: "budget-thread", Objective: goalBudgetObjective, Status: codex.GoalActive, CreatedAt: 1, UpdatedAt: 1}
	budget := int64(32)
	goal.TokenBudget = &budget
	encoded, _ := json.Marshal(map[string]any{"goal": goal})
	steering := "<codex_internal_context source=\"goal\">\nThe active thread goal has reached its token budget.\n<objective>\n" + goalBudgetObjective + "\n</objective>\n- Tokens used: 40\n- Token budget: 32\nThe system has marked the goal as budget_limited, so do not start new substantive work for this goal. Wrap up this turn soon: summarize useful progress, identify remaining work or blockers, and leave the user with a clear next step.\n</codex_internal_context>"
	input := []any{map[string]any{"type": "function_call_output", "call_id": goalBudgetCallID, "output": string(encoded)}, map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": steering}}}}
	if err := goalBudgetWrapUpInput(input, "budget-thread"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"missing-output", "wrong-call", "duplicate-output", "wrong-thread", "malformed-output", "missing-steering", "wrong-role", "wrong-source", "wrong-objective", "wrong-budget", "wrong-usage", "missing-wrap-up"} {
		t.Run(kind, func(t *testing.T) {
			data, _ := json.Marshal(input)
			var changed []any
			_ = json.Unmarshal(data, &changed)
			output := changed[0].(map[string]any)
			message := changed[1].(map[string]any)
			content := message["content"].([]any)[0].(map[string]any)
			switch kind {
			case "missing-output":
				changed = changed[1:]
			case "wrong-call":
				output["call_id"] = "other-call"
			case "duplicate-output":
				changed = append(changed, output)
			case "wrong-thread":
				output["output"] = strings.Replace(string(encoded), "budget-thread", "foreign-thread", 1)
			case "malformed-output":
				output["output"] = "not a goal result"
			case "missing-steering":
				changed = changed[:1]
			case "wrong-role":
				message["role"] = "assistant"
			case "wrong-source":
				content["text"] = strings.Replace(steering, "source=\"goal\"", "source=\"other\"", 1)
			case "wrong-objective":
				content["text"] = strings.Replace(steering, goalBudgetObjective, "foreign objective", 1)
			case "wrong-budget":
				content["text"] = strings.Replace(steering, "budget: 32", "budget: 320", 1)
			case "wrong-usage":
				content["text"] = strings.Replace(steering, "used: 40", "used: 4", 1)
			case "missing-wrap-up":
				content["text"] = strings.Replace(steering, "Wrap up this turn soon", "Continue work", 1)
			}
			if err := goalBudgetWrapUpInput(changed, "budget-thread"); err == nil {
				t.Fatal("accepted invalid budget evidence", kind)
			}
		})
	}
}
