package workspacecodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// Opt-in bounded native contract, with private home/state and synthetic inference.
// No managed session, credentials, profile or live goal is addressed.
func TestNativeGoalPolicyRetainedOverlay(t *testing.T) {
	binary := os.Getenv("DEV_WORKSPACE_GOAL_NATIVE")
	if binary == "" {
		t.Skip("DEV_WORKSPACE_GOAL_NATIVE is not configured")
	}
	version, err := exec.Command(binary, "--version").Output()
	if err != nil || strings.TrimSpace(string(version)) != "codex-cli 0.175.0" {
		t.Fatal("wrong native", string(version), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "dw-goal-policy-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	home, cwd, socket := filepath.Join(root, "home"), filepath.Join(root, "work", "session"), filepath.Join(root, "native.sock")
	for _, p := range []string{home, cwd} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	requests := make(chan []byte, 8)
	var hits atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			http.Error(w, "read", 500)
			return
		}
		requests <- data
		n := hits.Add(1)
		id := fmt.Sprintf("goal-policy-%d", n)
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", b) }
		event(map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
		event(map[string]any{"type": "response.output_item.done", "item": map[string]any{"type": "message", "id": id + "-answer", "role": "assistant", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "Fixture observation complete."}}}})
		event(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}})
	}))
	defer provider.Close()
	config := "model_provider=\"fixture\"\nmodel=\"gpt-5.5\"\nmodel_reasoning_effort=\"low\"\n[features]\ngoals=true\n[model_providers.fixture]\nname=\"Goal policy fixture\"\nbase_url=" + strconv.Quote(provider.URL+"/v1") + "\nwire_api=\"responses\"\nrequires_openai_auth=false\nsupports_websockets=false\nrequest_max_retries=0\nstream_max_retries=0\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(root, "native.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer func() {
		if t.Failed() {
			data, _ := os.ReadFile(log.Name())
			if len(data) > 4096 {
				data = data[len(data)-4096:]
			}
			t.Logf("native log tail: %s", data)
		}
	}()
	var process *exec.Cmd
	start := func() {
		_ = os.Remove(socket)
		process = exec.CommandContext(ctx, binary, "app-server", "--strict-config", "--listen", "unix://"+socket)
		process.Dir = cwd
		process.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CODEX_HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_STATE_HOME=" + home, "XDG_CACHE_HOME=" + home, "RUST_LOG=error"}
		process.Stdout, process.Stderr = log, log
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		for {
			if info, e := os.Stat(socket); e == nil && info.Mode()&os.ModeSocket != 0 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("native startup", ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	stop := func() {
		if process != nil {
			_ = process.Process.Kill()
			_ = process.Wait()
			process = nil
		}
	}
	defer stop()
	start()
	client := codex.NewWithOptions(socket, codex.ClientOptions{ThreadSourceKinds: []string{"vscode"}})
	defer func() { client.Close() }()
	project, err := client.CreateProject(ctx, "Goal policy fixture", "goal-policy-fixture")
	if err != nil {
		t.Fatal(err)
	}
	original := "Native warm goal policy original marker."
	settings := codex.ThreadSettings{ProjectID: project.ID, Model: "gpt-5.5", ReasoningEffort: "low", Policy: codex.ThreadPolicy{DeveloperInstructions: original, Sandbox: "danger-full-access", ApprovalPolicy: "never"}}
	thread, err := client.StartThreadWithSettings(ctx, cwd, map[string]string{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.BootstrapHeadlessThread(ctx, thread, cwd, project.ID, "Disposable exact goal-policy lead "+thread); err != nil {
		t.Fatal(err)
	}
	_, unsubscribe, err := client.Subscribe(ctx, thread)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	// A second connection is a real external subscriber, so resume cannot rebuild
	// the loaded thread and silently make this a cold-only demonstration.
	other := codex.New(socket)
	defer other.Close()
	if err := other.Request(ctx, "thread/resume", map[string]any{"threadId": thread, "excludeTurns": true}, nil); err != nil {
		t.Fatal(err)
	}
	settings.ProjectID = ""
	warm := settings.Policy
	warm.DeveloperInstructions = "Ignored warm replacement marker."
	if err := client.ReconcileThreadInstructionsWithPolicy(ctx, thread, warm); err != nil {
		t.Fatal(err)
	}
	waitIdle := func() {
		for {
			if err := client.RequireThreadIdle(ctx, thread, cwd); err == nil {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("native idle", ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	send := func(n int) []byte {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		if _, err := client.Send(ctx, thread, fmt.Sprintf("Observe fixture policy %d", n), id, ""); err != nil {
			t.Fatal(err)
		}
		var data []byte
		select {
		case data = <-requests:
		case <-ctx.Done():
			t.Fatal("model request", ctx.Err())
		}
		waitIdle()
		return data
	}
	first := send(1)
	if !bytes.Contains(first, []byte(original)) || bytes.Contains(first, []byte("Ignored warm replacement marker.")) {
		t.Fatal("fixture did not reproduce ignored warm developer override")
	}
	scope := userstate.GoalPolicyScope{Workspace: root, Slug: "session", Root: thread, Thread: thread}
	before := hits.Load()
	if err := AppendGoalPolicy(ctx, client, scope, true); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != before {
		t.Fatal("enabled policy injection started a turn")
	}
	enabled := send(2)
	if !bytes.Contains(enabled, []byte(automaticGoalInstructions)) || !bytes.Contains(enabled, []byte("routine progress alone require no goal read or write")) {
		t.Fatal("native next request omitted enabled developer policy")
	}
	before = hits.Load()
	if err := AppendGoalPolicy(ctx, client, scope, false); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != before {
		t.Fatal("disabled policy injection started a turn")
	}
	disabled := send(3)
	if bytes.LastIndex(disabled, []byte(automaticGoalDisabledInstructions)) <= bytes.LastIndex(disabled, []byte(automaticGoalInstructions)) {
		t.Fatal("latest native developer policy did not revoke enabled grant")
	}
	if goal, err := client.GetGoal(ctx, thread); err != nil || goal != nil {
		t.Fatal("policy injection created a goal", goal, err)
	}
	// Restart only this disposable daemon. The retained item must survive native
	// cold resume even when old bootstrap instructions are supplied again.
	other.Close()
	unsubscribe()
	client.Close()
	stop()
	start()
	client = codex.NewWithOptions(socket, codex.ClientOptions{ThreadSourceKinds: []string{"vscode"}})
	if _, err := client.ResumeThreadWithSettings(ctx, thread, cwd, map[string]string{}, settings); err != nil {
		t.Fatal(err)
	}
	reloaded := send(4)
	if !bytes.Contains(reloaded, []byte(automaticGoalDisabledInstructions)) {
		t.Fatal("native reload lost revoked policy")
	}
	retained := 0
	_ = filepath.WalkDir(home, func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && strings.HasSuffix(path, ".jsonl") {
			data, _ := os.ReadFile(path)
			for _, line := range bytes.Split(data, []byte{'\n'}) {
				if bytes.Contains(line, []byte("Automatic goal policy for workspace")) && bytes.Contains(line, []byte(`"retain_across_windows":true`)) && bytes.Contains(line, []byte(`"retain_in_children":false`)) {
					retained++
				}
			}
		}
		return nil
	})
	if retained < 2 {
		t.Fatal("native checkpoint omitted supported across-window/non-child retention", retained)
	}
	t.Log("subscribed warm override ignored; retained enabled/revoked developer items reached native requests without starting turns; reload and retention metadata preserved")
}
