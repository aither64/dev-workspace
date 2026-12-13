package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

const (
	queueNoticeDelay = 2 * time.Minute
	// Advisory delivery shares admission with Stop and normal input. Bound
	// even the SDK's history reconciliation after a lost acknowledgement.
	queueNoticeBudget = 500 * time.Millisecond
)

// Trial selection is deliberately tied to exact native leads. A fork,
// replacement or provider switch cannot inherit it from a reused slug.
func queueNoticeWatches(selection string) map[string]chan struct{} {
	threads := strings.Fields(selection)
	if len(threads) == 0 || len(threads) > 16 {
		return nil
	}
	watches := make(map[string]chan struct{}, len(threads))
	for _, thread := range threads {
		if !queueClientMessageIDPattern.MatchString(thread) {
			return nil
		}
		watches[thread] = make(chan struct{}, 1)
	}
	return watches
}

// Use the activity summaries already read by the portal. A raw observer
// tap copies every notification in the workspace before it can filter.
type queueActivity struct {
	turn    string
	blocked bool
}

func (a *queueActivity) observe(snapshot codex.ActivitySnapshot, changes chan<- struct{}) {
	if snapshot.Stale || snapshot.Refreshing {
		return
	}
	var next queueActivity
	if snapshot.LatestTurnStatus == "inProgress" {
		next.turn = snapshot.CurrentTurnID
		next.blocked = len(snapshot.BlockingRequests) > 0
	}
	if *a != next {
		*a = next
		signalQueueChange(changes)
	}
}

// Check after the portal releases a queue mutation, even on an uncertain
// response. Browsing the queue and ordinary team traffic never schedule a read.
func (m *activityMonitor) queueMutation(thread string, request conversation.ResolveRequest) {
	if m == nil || !request.Mutation || m.queueWatches[thread] == nil {
		return
	}
	// Each browser refresh posts queue/reconcile before reading the queue.
	// DELETE can address an entry with that same name.
	if (request.Method == http.MethodPost && (request.Operation == "queue" || request.Operation == "queue/start" || request.Operation == "respond")) ||
		(request.Method == http.MethodDelete && strings.HasPrefix(request.Operation, "queue/")) {
		signalQueueChange(m.queueWatches[thread])
	}
}

func signalQueueChange(changes chan<- struct{}) {
	select {
	case changes <- struct{}{}:
	default:
	}
}

type queueDeadline struct {
	wait      agentbackend.QueueWait
	due       time.Time
	delivered string
}

// The App Server exposes no enqueue timestamp. Start at the first positive
// observation of this head and turn by this worker. A transient read
// failure does not erase it. A new worker starts its own observation.
func (d *queueDeadline) observe(now time.Time, wait agentbackend.QueueWait) {
	if d.wait != wait {
		d.wait, d.due = wait, time.Time{}
		if wait.Head != "" && wait.Turn != "" && wait.Turn != d.delivered {
			d.due = now.Add(queueNoticeDelay)
		}
	}
}

// One worker per selected live lead, sharing the activity watch's lifetime.
// Portal mutations and activity transitions coalesce into one pending read.
// No deadline or polling remains for an empty queue.
func (m *activityMonitor) watchQueue(ctx context.Context, slug, thread string, changes <-chan struct{}, client agentbackend.QueueNotices) {
	defer m.wg.Done()
	var deadline queueDeadline
	var failures int
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-timer.C:
		}
		timer.Stop()
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		wait, err := client.ObserveQueue(call, thread)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			deadline.observe(time.Now(), wait)
			if deadline.due.IsZero() {
				failures = 0
				continue
			}
			if delay := time.Until(deadline.due); delay > 0 {
				failures = 0
				timer.Reset(delay)
				continue
			}
			var delivered bool
			delivered, err = m.server.remindQueue(ctx, client, slug, thread, wait)
			if delivered {
				deadline.delivered, deadline.due = wait.Turn, time.Time{}
			}
		}
		if err == nil {
			failures = 0
			continue
		}
		// A subsequent queue mutation or turn transition allows a fresh check.
		// Bound independent retries, especially on uncertain native receipts.
		if failures < 3 {
			failures++
			timer.Reset(time.Duration(failures) * 10 * time.Second)
		} else if failures == 3 && ctx.Err() == nil {
			failures++
			m.server.config.Logger.Printf("queue reminder deferred for %s", slug)
		}
	}
}

func (s *Server) remindQueue(ctx context.Context, client agentbackend.QueueNotices, slug, thread string, wait agentbackend.QueueWait) (bool, error) {
	if _, member, valid := parseTeamConversationID(slug); !valid || member != "" {
		return false, errors.New("queue notices require a session lead")
	}
	ctx, cancel := context.WithTimeout(ctx, queueNoticeBudget)
	defer cancel()
	target, err := s.resolveConversationOnce(ctx, conversation.ResolveRequest{
		ID: slug, Operation: "queue-notice", Method: http.MethodPost, Mutation: true,
	})
	if err != nil {
		return false, err
	}
	defer target.Release()
	if target.ThreadID != thread || !target.Capabilities.Interrupt || s.recoveryHeld(slug, thread) {
		return false, errors.New("queue notice target changed or held")
	}
	if err := target.MutationLock.Lock(ctx); err != nil {
		return false, err
	}
	defer target.MutationLock.Unlock()
	return client.RemindQueue(ctx, thread, target.Directory, wait)
}
