//go:build live_switch_integration

package workspacecodex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

// Run against the same pinned binary and isolated provider as the budget
// fixture. The provider cooperates at the first safe boundary. This checks
// native consumption and ordering, not how often a real model will yield.
func TestNativeQueueNoticeFIFO(t *testing.T) {
	binary := os.Getenv("DEV_WORKSPACE_GOAL_NATIVE")
	if binary == "" {
		t.Skip("set DEV_WORKSPACE_GOAL_NATIVE to the pinned raw binary")
	}
	if data, err := os.ReadFile(binary); err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != goalBudgetBinarySHA {
		t.Fatal("wrong native binary", err)
	}
	root, err := os.MkdirTemp("/tmp", "dw-queue-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", 405)
			return
		}
		var body struct{ Input []json.RawMessage }
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		once.Do(func() { close(started) })
		select {
		case <-ctx.Done():
			return
		case <-release:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(goalBudgetResponse(3, ""))
	}))
	defer func() { cancel(); provider.Close() }()
	setup := goalBudgetNativeSetup(root, provider.URL+"/v1", os.Getenv("PATH"))
	cwd := filepath.Join(setup.cwd, "example")
	for _, dir := range []string{cwd, filepath.Join(setup.home, "log")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(setup.home, "config.toml"), []byte(setup.config), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, setup.argv...)
	cmd.Dir, cmd.Env = cwd, setup.environment
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	for {
		if info, err := os.Stat(setup.socket); err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	c := NewWithOptions(setup.socket, root, codex.ClientOptions{})
	defer c.Close()
	project, err := c.CreateProject(ctx, "Queued input", "queue-fixture")
	if err != nil {
		t.Fatal(err)
	}
	settings := setup.settings
	settings.ProjectID = project.ID
	thread, err := c.StartThreadWithSettings(ctx, cwd, map[string]string{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.BootstrapHeadlessThread(ctx, thread, cwd, project.ID, "Disposable queue lead "+thread); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"state.md": "---\nlifecycle: active\n---\n", "plan.md": "# Queue fixture\n",
		"portal.yml": fmt.Sprintf("schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.175.0\n", thread, setup.socket),
	} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c.RecoveryRoot = filepath.Join(root, "state")
	c.RetryPolicyResolver = func(context.Context, string) (codex.ThreadPolicy, error) { return settings.Policy, nil }
	recovery := session.RecoveryStore{Root: c.RecoveryRoot, Workspace: root}
	if err := recovery.Set(ctx, "example", thread, setup.socket, true, true); err != nil {
		t.Fatal(err)
	}
	if err := c.ConfirmRetryBinding(ctx, thread, settings.Policy); err != nil {
		t.Fatal(err)
	}
	var first struct{ Turn struct{ ID string } }
	if err := c.Request(ctx, "turn/start", map[string]any{"threadId": thread, "input": []any{map[string]any{"type": "text", "text": "Work on the first task."}}}, &first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ids := []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"}
	for i, id := range ids {
		if _, err := c.Queue(ctx, thread, fmt.Sprintf("Queued task %d", i), id); err != nil {
			t.Fatal(err)
		}
	}
	wait, err := c.ObserveQueue(ctx, thread)
	if err != nil || wait.Turn != first.Turn.ID || wait.Head == "" {
		t.Fatal("no active queue", wait, err)
	}
	for range 2 {
		if sent, err := c.RemindQueue(ctx, thread, cwd, wait); err != nil || !sent {
			t.Fatal("notice refused", sent, err)
		}
	}
	if q, err := c.ListQueue(ctx, thread); err != nil || len(q) != 2 || q[0].ClientUserMessageID != ids[0] || q[1].ClientUserMessageID != ids[1] {
		t.Fatal("queue changed", q, err)
	}
	close(release)
	var got []string
	for {
		var page struct {
			Data []struct {
				TurnID string
				Item   struct{ Type, ClientID string }
			}
		}
		if err := c.Request(ctx, "thread/items/list", map[string]any{"threadId": thread, "sortDirection": "asc", "limit": 100}, &page); err != nil {
			t.Fatal("list input", err)
		}
		got = nil
		for _, entry := range page.Data {
			if entry.Item.Type == "userMessage" && entry.Item.ClientID != "" {
				got = append(got, entry.Item.ClientID)
			}
		}
		if len(got) >= 3 {
			active, err := c.ActiveTurnID(ctx, thread)
			if err != nil {
				t.Fatal(err)
			}
			if active == "" {
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("queued messages were not consumed", got)
		case <-time.After(50 * time.Millisecond):
		}
	}
	want := append([]string{"queue-notice-" + textHash(thread+"\x00"+wait.Turn)}, ids...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native input order %q, want %q", got, want)
	}
}
