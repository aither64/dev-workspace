package web

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

func TestQueueNoticeTrialAndDeadline(t *testing.T) {
	thread := "abcd1234-1234-1234-abcd-0123456789ab"
	if queueNoticeWatches("") != nil || queueNoticeWatches("*") != nil ||
		queueNoticeWatches(strings.Repeat(thread+" ", 17)) != nil || len(queueNoticeWatches(thread)) != 1 {
		t.Fatal("expected bounded explicit selection")
	}
	var d queueDeadline
	now := time.Now()
	wait := agentbackend.QueueWait{Head: "first", Turn: "active"}
	d.observe(now, wait)
	for i := 1; i <= 1200; i++ {
		d.observe(now.Add(time.Duration(i)*100*time.Millisecond), wait)
	}
	if d.due != now.Add(2*time.Minute) {
		t.Fatal("traffic moved the deadline")
	}
	// A temporary outage may span the deadline. Restarting a worker instead
	// begins a new observation, even if the same pair is still present.
	later := now.Add(5 * time.Minute)
	d.observe(later, wait)
	var restarted queueDeadline
	restarted.observe(later, wait)
	if d.due.After(later) || restarted.due != later.Add(queueNoticeDelay) {
		t.Fatal("incorrect deadline after disconnection or restart")
	}
	d.delivered, d.due = wait.Turn, time.Time{}
	wait.Head = "second"
	d.observe(now, wait)
	if !d.due.IsZero() {
		t.Fatal("another notice for the same turn")
	}
	wait.Turn = "next"
	d.observe(now, wait)
	if d.due.IsZero() {
		t.Fatal("new turn did not arm")
	}
	d.observe(now, agentbackend.QueueWait{})
	if !d.due.IsZero() {
		t.Fatal("deletion did not disarm")
	}
}

func TestQueueNoticeCoalescesOnlyRelevantChanges(t *testing.T) {
	changes := make(chan struct{}, 1)
	m := &activityMonitor{queueWatches: map[string]chan struct{}{"lead": changes}}
	var a queueActivity
	active := codex.ActivitySnapshot{CurrentTurnID: "one", LatestTurnStatus: "inProgress"}
	a.observe(active, changes)
	if len(changes) != 1 {
		t.Fatal("missed turn start")
	}
	<-changes
	for i := range 2000 {
		active.Messages = i
		a.observe(active, changes)
		m.queueMutation("lead", conversation.ResolveRequest{Operation: "queue/reconcile", Method: "POST", Mutation: true})
		m.queueMutation("lead", conversation.ResolveRequest{Operation: "queue", Method: "GET"})
		m.queueMutation("lead", conversation.ResolveRequest{Operation: "message", Method: "POST", Mutation: true})
		m.queueMutation("other", conversation.ResolveRequest{Operation: "queue", Method: "POST", Mutation: true})
	}
	if len(changes) != 0 {
		t.Fatal("routine traffic scheduled queue reads")
	}
	for _, op := range []conversation.ResolveRequest{
		{Operation: "queue", Method: "POST", Mutation: true},
		{Operation: "queue/start", Method: "POST", Mutation: true},
		{Operation: "queue/reconcile", Method: "DELETE", Mutation: true},
		{Operation: "queue/delete-id", Method: "DELETE", Mutation: true},
		{Operation: "respond", Method: "POST", Mutation: true},
	} {
		for range 100 {
			m.queueMutation("lead", op)
		}
		if len(changes) != 1 {
			t.Fatal("missing mutation signal", op)
		}
		<-changes
	}
	active.BlockingRequests = []codex.ActivityBlockingRequest{{Kind: "approval"}}
	a.observe(active, changes)
	active.BlockingRequests = nil
	a.observe(active, changes)
	if len(changes) != 1 {
		t.Fatal("missed approval transition")
	}
	<-changes
	a.observe(codex.ActivitySnapshot{}, changes)
	if len(changes) != 1 {
		t.Fatal("missed turn completion")
	}
}

type noticeProbe struct {
	agentbackend.QueueNotices
	budget      time.Duration
	calls       int
	thread, cwd string
}

func (p *noticeProbe) RemindQueue(ctx context.Context, thread, cwd string, _ agentbackend.QueueWait) (bool, error) {
	deadline, _ := ctx.Deadline()
	p.budget = time.Until(deadline)
	p.calls++
	p.thread, p.cwd = thread, cwd
	return true, nil
}

func TestQueueNoticeAdmission(t *testing.T) {
	f := newIdleRetryFixture(t, 1, 1)
	wait := agentbackend.QueueWait{Head: "queued", Turn: "active"}
	probe := &noticeProbe{}
	slug := f.ids[0]
	thread := f.scope(slug).Thread
	changes := make(chan struct{}, 1)
	f.s.activity = &activityMonitor{server: f.s, queueWatches: map[string]chan struct{}{thread: changes}}
	target, err := f.s.resolveConversation(context.Background(), conversation.ResolveRequest{
		ID: slug, Operation: "queue", Method: "POST", Mutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Fatal("scheduled before queue operation finished")
	}
	target.Release()
	if len(changes) != 1 {
		t.Fatal("queue mutation did not schedule inspection")
	}
	<-changes
	target.Release()
	if len(changes) != 0 {
		t.Fatal("repeated release scheduled another inspection")
	}
	if ok, err := f.s.remindQueue(context.Background(), probe, slug, thread, wait); err != nil || !ok ||
		probe.thread != thread || probe.cwd != filepath.Join(f.s.config.Workspace, "work", slug) {
		t.Fatal("current active lead refused", ok, err)
	}
	if probe.budget <= 0 || probe.budget > 500*time.Millisecond {
		t.Fatalf("unexpected lock budget: %s", probe.budget)
	}
	if ok, _ := f.s.remindQueue(context.Background(), probe, slug, "replaced", wait); ok {
		t.Fatal("stale thread admitted")
	}
	if ok, _ := f.s.remindQueue(context.Background(), probe, f.ids[1], f.scope(f.ids[1]).Thread, wait); ok {
		t.Fatal("member admitted")
	}
	f.s.config.RecoverSessions = true
	if ok, _ := f.s.remindQueue(context.Background(), probe, slug, thread, wait); ok || probe.calls != 1 {
		t.Fatal("execution hold bypassed")
	}
}
