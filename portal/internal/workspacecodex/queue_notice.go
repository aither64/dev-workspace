package workspacecodex

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

// Keep the retry tuple stable. Neither the queue payload nor its IDs are
// part of the steer. A change of head must never mint another notice.
const queueNoticeText = "Workspace scheduling notice only. A user follow-up is queued. Leave it in the queue. Finish the current safe unit and yield before taking on another package if unfinished work can safely continue. Preserve pending operations and their recovery owners. Do not change the goal or claim completion because of this notice."

var _ agentbackend.QueueNotices = (*Client)(nil)

// Use a connection without watches. Reconnecting to inspect a queue must
// never reload an idle thread. Keep advisory attempts in their own instance
// of the submission store: an uncertain hint must not fence real user input,
// retirement or provider changes in the ordinary submission ledger.
func (c *Client) queueNoticeClient() *codex.Client {
	base := filepath.Join(c.RecoveryRoot, "submissions", "queue-notices", textHash(c.socket))
	return codex.NewWithOptions(c.socket, codex.ClientOptions{
		SubmissionLedgerPath: base + ".json", SubmissionDatabasePath: base + ".sqlite",
		AllowImplicitResume: func(string) bool { return false },
	})
}

func (c *Client) ObserveQueue(ctx context.Context, thread string) (agentbackend.QueueWait, error) {
	reader := c.queueNoticeClient()
	defer reader.Close()
	wait, _, err := observeQueue(ctx, reader, thread)
	return wait, err
}

func observeQueue(ctx context.Context, reader *codex.Client, thread string) (agentbackend.QueueWait, string, error) {
	var page struct {
		Data []struct{ ID, ClientUserMessageID string }
	}
	var empty agentbackend.QueueWait
	if err := reader.Request(ctx, "thread/queue/list", map[string]any{"threadId": thread, "limit": 1}, &page); err != nil {
		return empty, "", err
	}
	if page.Data == nil || len(page.Data) > 1 {
		return empty, "", errors.New("invalid queue head response")
	}
	if len(page.Data) == 0 {
		return empty, "", nil
	}
	head := page.Data[0]
	if head.ID == "" || head.ClientUserMessageID == "" {
		return empty, "", errors.New("missing queue head identity")
	}
	turn, err := reader.ActiveTurnID(ctx, thread)
	if err != nil || turn == "" {
		return empty, "", err
	}
	return agentbackend.QueueWait{Head: head.ID, Turn: turn}, head.ClientUserMessageID, nil
}

func (c *Client) RemindQueue(ctx context.Context, thread, cwd string, wait agentbackend.QueueWait) (bool, error) {
	if !c.RetryAvailable() || !c.allowImplicitResume(thread) || wait.Head == "" || wait.Turn == "" {
		return false, nil
	}
	tx, policy, err := c.retryAdmission(ctx, thread)
	if err != nil || tx == nil {
		return false, err
	}
	defer tx.Close()
	scope := tx.State.Scope
	if cwd != filepath.Join(scope.Workspace, "work", scope.Slug) || tx.State.Pending != nil || tx.State.Fallback != nil {
		return false, nil
	}
	reader := c.queueNoticeClient()
	defer reader.Close()
	goal, err := reader.GetGoal(ctx, thread)
	if err != nil {
		return false, err
	}
	if goal != nil && (goal.Status != codex.GoalActive && goal.Status != codex.GoalComplete ||
		goal.Status == codex.GoalActive && goal.TokenBudget != nil && goal.TokensUsed >= *goal.TokenBudget) {
		return false, nil
	}
	current, clientID, err := observeQueue(ctx, reader, thread)
	if err != nil || current != wait {
		return false, err
	}
	// Only a managed Queue next submission proves user origin. A held
	// team delivery or recovery prompt can also be present in native FIFO.
	input, err := tx.State.Snapshot(clientID)
	if err != nil || input == nil || input.Origin != "queue" {
		return false, err
	}
	var metadata struct {
		Thread struct {
			ID, Cwd, ModelProvider string
			Status                 struct {
				Type        string
				ActiveFlags []string
			}
		}
	}
	if err := reader.Request(ctx, "thread/read", map[string]any{"threadId": thread, "excludeTurns": true}, &metadata); err != nil {
		return false, err
	}
	target := metadata.Thread
	if target.ID != thread || target.Cwd != cwd || target.Status.Type != "active" ||
		target.Status.ActiveFlags == nil || len(target.Status.ActiveFlags) != 0 || len(c.Prompts(thread)) != 0 {
		return false, nil
	}
	epoch, err := session.SocketIdentity(c.socket)
	b := tx.State.Binding
	if err != nil || b == nil || b.Epoch != tx.State.Epoch || b.SocketIdentity != epoch || b.Provider != target.ModelProvider ||
		b.CommonInstructions != c.retryCommonInstructions || !reflect.DeepEqual(b.Policy, policy) {
		return false, err
	}
	id := "queue-notice-" + textHash(thread+"\x00"+wait.Turn)
	if err := recordQueueNotice(tx, id); err != nil {
		return false, err
	}
	if !c.allowImplicitResume(thread) || len(c.Prompts(thread)) != 0 {
		return false, nil
	}
	_, err = reader.ConditionalSteer(ctx, thread, cwd, wait.Turn, queueNoticeText, id, "queue-notice:v1")
	return err == nil, err
}

// A steer is a contributor to native retry proof. Use the already verified
// binding without treating a reminder as new manual input (which cancels
// existing recovery). Only native item proof can fold it into the turn.
func recordQueueNotice(tx *turnretry.Transaction, id string) error {
	prior, err := tx.State.Snapshot(id)
	if err != nil {
		return err
	}
	b := tx.State.Binding
	if prior != nil {
		if prior.BindingDigest != b.Digest || prior.TextDigest != textHash(queueNoticeText) || prior.Origin != "steer" {
			return turnretry.ErrMissingProof
		}
		return nil
	}
	snapshot := turnretry.Snapshot{Epoch: b.Epoch, Version: 1, ID: id, Origin: "steer",
		Provider: b.Provider, SocketIdentity: b.SocketIdentity, CommonInstructions: b.CommonInstructions,
		Options: codex.TurnOptions{ThreadPolicy: b.Policy}, TextDigest: textHash(queueNoticeText), BindingDigest: b.Digest}
	snapshot.Digest, err = snapshot.Hash()
	if err != nil {
		return err
	}
	if err := tx.State.AdmitSnapshot(snapshot, ""); err != nil {
		return err
	}
	return tx.Save()
}
