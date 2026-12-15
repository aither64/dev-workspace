package workspacecodex

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/coder/websocket"
)

func TestManagedMemberAssignmentEmptyAdmissionRequiresExactMarker(t *testing.T) {
	for _, scenario := range []string{"ordinary", "wrong-thread-marker", "member", "root", "held-idle", "held-unloaded", "held-error", "held-ordinary"} {
		held := scenario == "held-idle" || scenario == "held-unloaded" || scenario == "held-error" || scenario == "held-ordinary"
		marked := scenario == "member" || (held && scenario != "held-ordinary")
		t.Run(fmt.Sprint(scenario), func(t *testing.T) {
			var armed atomic.Bool
			var resumedBeforeUpdate atomic.Bool
			var updates, queues atomic.Int32
			r := &retryRetentionWire{}
			w := newRetrySettingsWireWithServer(t, scenario != "root", "default", func(w *retrySettingsWire, conn *websocket.Conn) error {
				defer conn.CloseNow()
				if err := handshake(conn); err != nil {
					return err
				}
				for {
					request, err := readObject(conn)
					if err != nil {
						return nil
					}
					w.mu.Lock()
					method := request["method"].(string)
					var result any
					failure := ""
					var notify any
					if armed.Load() && w.turn == "" && method == "thread/turns/list" {
						result = map[string]any{"data": []any{}, "nextCursor": nil}
					} else if armed.Load() && method == "thread/read" {
						result = map[string]any{"thread": map[string]any{"id": w.thread, "cwd": w.cwd, "source": "vscode", "path": w.rollout, "modelProvider": w.provider, "model": w.model, "reasoningEffort": w.effort, "status": map[string]any{"type": w.loaded}, "ephemeral": false, "historyMode": "paginated", "projectId": "member-project"}}
					} else if armed.Load() && method == "thread/resume" {
						if updates.Load() == 0 && queues.Load() == 0 {
							resumedBeforeUpdate.Store(true)
						}
						if scenario == "held-error" {
							failure = "synthetic pin failure"
						}
						if len(w.queue) != 0 {
							entry := w.queue[0]
							w.queue = nil
							w.turn, w.status, w.loaded = "queued", "inProgress", "active"
							w.items = retrySettingsInput(w.turn, entry.ClientUserMessageID, entry.Text)
						}
						result = map[string]any{"thread": map[string]any{"id": w.thread, "cwd": w.cwd}}
					} else if armed.Load() && method == "thread/queue/add" {
						queues.Add(1)
						if scenario == "held-idle" && (!resumedBeforeUpdate.Load() || updates.Load() == 0) {
							t.Error("queue admitted before pin and policy")
						}
						result, failure, notify = w.reply(request)
					} else if armed.Load() && method == "thread/settings/update" {
						updates.Add(1)
						result = map[string]any{}
					} else if armed.Load() && method == "turn/start" {
						r.mu.Lock()
						r.sends++
						r.mu.Unlock()
						w.turn, w.status, w.loaded = "first-assignment", "inProgress", "active"
						result = map[string]any{"turn": map[string]any{"id": w.turn, "status": "inProgress"}}
					} else {
						result, failure, notify = w.reply(request)
					}
					w.mu.Unlock()
					response := map[string]any{"id": request["id"], "result": result}
					if failure != "" {
						delete(response, "result")
						response["error"] = map[string]any{"code": -32000, "message": failure}
					}
					if err := writeObject(conn, response); err != nil {
						return nil
					}
					if notify != nil {
						if err := writeObject(conn, notify); err != nil {
							return nil
						}
					}
				}
			})
			w.mu.Lock()
			w.turn, w.status, w.loaded = "", "completed", "idle"
			if scenario == "held-unloaded" {
				w.loaded = "notLoaded"
			}
			w.items = []any{}
			w.mu.Unlock()
			armed.Store(true)
			options := codex.TurnOptions{ThreadPolicy: w.policy}
			var err error
			ctx := context.Background()
			if held {
				recovery := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
				if err := recovery.Update(ctx, "example", func(r *session.Recovery) error {
					r.ActiveThreads = []string{"root"}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "wrong-thread-marker" {
				ctx = context.WithValue(ctx, memberAssignmentAdmissionKey{}, "different-native-thread")
			}
			if marked || scenario == "root" {
				_, err = w.client.SendMemberAssignmentWithOptions(ctx, w.thread, "first assignment", "first-member", "team:example:lead:implementer0", options)
			} else {
				_, err = w.client.SendWithOptions(ctx, w.thread, "first assignment", "first-member", "team:example:lead:implementer0", options)
			}
			if scenario == "held-error" {
				if err == nil || queues.Load() != 0 || !resumedBeforeUpdate.Load() || updates.Load() != 0 || w.client.allowImplicitResume(w.thread) {
					t.Fatal("failed pin admitted work", err, queues.Load(), updates.Load())
				}
				return
			}
			if held {
				if err != nil || queues.Load() != 1 || r.count() != 0 || resumedBeforeUpdate.Load() != (scenario == "held-idle") || !w.client.allowImplicitResume(w.thread) {
					t.Fatal("held assignment ordering", err, queues.Load(), r.count(), resumedBeforeUpdate.Load())
				}
				if marked {
					receipt, err := w.client.SendMemberAssignmentWithOptions(ctx, w.thread, "first assignment", "first-member", "team:example:lead:implementer0", options)
					if err != nil || receipt.ClientUserMessageID != "first-member" || queues.Load() != 1 || r.count() != 0 {
						t.Fatal("duplicate assignment", err, receipt, queues.Load(), r.count())
					}
				}
				return
			}
			if err != nil || r.count() != 1 || resumedBeforeUpdate.Load() != marked {
				t.Fatal("managed marker did not preserve first-send policy ordering", marked, err, r.count(), resumedBeforeUpdate.Load())
			}
		})
	}
}
