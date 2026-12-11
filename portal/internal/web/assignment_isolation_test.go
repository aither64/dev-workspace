package web

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// Stall only the unrelated recipient. Root requests still cross their actual
// runtime/team resolver and normal HTTP admission; no test injects those locks.
type stalledAssignmentClient struct {
	*boundRecoveryTestCodex
	stage            string
	entered, release chan struct{}
	once             sync.Once
}

func (c *stalledAssignmentClient) stall(ctx context.Context) error {
	c.once.Do(func() { close(c.entered) })
	select {
	case <-c.release:
		return errors.New("synthetic unavailable member")
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *stalledAssignmentClient) HeadlessThreadMaterialized(ctx context.Context, _, _, _ string) (bool, error) {
	if c.stage == "thread" {
		return false, c.stall(ctx)
	}
	if c.stage == "dispatch" {
		return true, nil
	}
	// The reported failure has zero turns before queue/list stalls. Do not
	// mistake that for permission to recycle a fresh member under team EX.
	return false, nil
}
func (c *stalledAssignmentClient) ForkedHeadlessThreadMaterialized(ctx context.Context, thread, cwd, _ string) (bool, error) {
	return c.HeadlessThreadMaterialized(ctx, thread, cwd, "")
}
func (c *stalledAssignmentClient) ListQueue(ctx context.Context, thread string) ([]codex.QueueEntry, error) {
	if thread == "member-child" || thread == "member-thread" {
		if c.stage == "dispatch" {
			return nil, nil
		}
		return nil, c.stall(ctx)
	}
	return c.native.ListQueue(ctx, thread)
}
func (c *stalledAssignmentClient) Send(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	if thread != "root-child" {
		return codex.SendReceipt{}, errors.New("unexpected send target")
	}
	return c.native.Send(ctx, "thread-1", text, id, action)
}
func (c *stalledAssignmentClient) PrepareSend(thread, text, id, action string, steered bool) error {
	return c.native.PrepareSend("thread-1", text, id, action, steered)
}
func (c *stalledAssignmentClient) SendAttempted(ctx context.Context, thread, text, id, action string) (bool, error) {
	return c.native.SendAttempted(ctx, "thread-1", text, id, action)
}
func (c *stalledAssignmentClient) ReconcileSend(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, bool, error) {
	return c.native.ReconcileSend(ctx, "thread-1", text, id, action)
}

func (c *stalledAssignmentClient) OriginalSendOptions(string, string, string, string) (codex.TurnOptions, bool, error) {
	return codex.TurnOptions{}, false, nil
}
func (c *stalledAssignmentClient) CompactAcceptedSendOptions(string) error { return nil }
func (c *stalledAssignmentClient) SendWithOptions(ctx context.Context, thread, _, _, _ string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	if c.stage != "dispatch" || (thread != "member-child" && thread != "member-thread") {
		return codex.SendReceipt{}, errors.New("unexpected assignment dispatch")
	}
	return codex.SendReceipt{}, c.stall(ctx)
}

// Preserve the synthetic dispatch stall when the real team caller selects its
// optional stable-member entry point instead of the embedded adapter's method.
func (c *stalledAssignmentClient) SendMemberAssignmentWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	return c.SendWithOptions(ctx, thread, text, id, action, options)
}
func (c *stalledAssignmentClient) ReconcileQueueDeletionsWithCompletion(_ context.Context, thread string, _ func(string) error) error {
	if thread != "root-child" {
		return errors.New("unexpected queue reconciliation target")
	}
	return nil
}

func TestStalledMemberAssignmentDoesNotExcludeRootActivityOrSend(t *testing.T) {
	for _, endpoint := range []string{"legacy-activity", "bound-send", "bound-queue-reconcile"} {
		for _, stage := range []string{"thread", "queue", "dispatch"} {
			t.Run(endpoint+"/"+stage, func(t *testing.T) {
				var s *Server
				var store *teamruntime.Store
				if endpoint != "legacy-activity" {
					s, store, _, _ = lifecycleBoundCaptureFixture(t)
					// Exercise ordinary warm Send admission, including binding-schema
					// team EX, rather than the separate cold-runtime recovery path.
					s.config.RecoverSessions = false
				} else {
					var base *boundMemberCodex
					s, base, store = stoppedMemberFixture(t)
					s.config.Codex = &boundRecoveryTestCodex{boundMemberCodex: base}
				}
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					r.Members[0].ProjectID = "11111111-1111-1111-1111-111111111111"
					r.Members[0].Behavior, r.Members[0].Purpose = "general", "general"
					r.Members[0].Instructions, r.Members[0].Access = "Retain the fixture task.", "workspace_write"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				c := &stalledAssignmentClient{boundRecoveryTestCodex: s.config.Codex.(*boundRecoveryTestCodex), stage: stage, entered: make(chan struct{}), release: make(chan struct{})}
				s.config.Codex = c
				s.activity = &activityMonitor{server: s, observer: &testActivityObserver{}}
				service := teamruntime.Service{Store: store, Client: c, Workspace: s.config.Workspace}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				done := make(chan error, 1)
				go func() {
					_, err := service.Assign(ctx, "example", "thread-1", "lead", "implementer0", "inspect fixture", "", "", "00000000-0000-4000-8000-000000000091")
					done <- err
				}()
				defer func() { close(c.release); cancel(); <-done }()
				select {
				case <-c.entered:
				case <-ctx.Done():
					t.Fatal("assignment did not enter recipient read")
				}
				// Match the CLI's runtime SH while its Go child inspects the member.
				lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, "example")
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if endpoint == "legacy-activity" {
					activity := retryRequest(s, ctx, http.MethodGet, "/codex/conversations/example/activity", "")
					if activity.Code != http.StatusOK {
						t.Fatal("root activity blocked on unrelated recipient", activity.Code, activity.Body.String())
					}
				} else if endpoint == "bound-queue-reconcile" {
					response := retryRequest(s, ctx, http.MethodPost, "/codex/conversations/example/queue/reconcile", `{}`)
					if response.Code != http.StatusOK {
						t.Fatal("root queue reconciliation blocked", response.Code, response.Body.String())
					}
				} else {
					message := retryRequest(s, ctx, http.MethodPost, "/codex/conversations/example/message", `{"message":"manual message","clientUserMessageId":"00000000-0000-4000-8000-000000000092"}`)
					if message.Code != http.StatusAccepted || c.native.sendCount != 1 || c.native.message != "manual message" {
						t.Fatal("root Send blocked or lost its message", message.Code, message.Body.String(), c.native.sendCount)
					}
				}
				select {
				case <-c.release:
					t.Fatal("test released recipient before root requests completed")
				default:
				}
			})
		}
	}
}
