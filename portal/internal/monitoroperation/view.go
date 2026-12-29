package monitoroperation

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/aither64/codex-web/codex"
)

// View is a deliberate browser projection. Private records and diagnostics must
// never be serialized through this read interface.
type View struct {
	ID             string           `json:"id"`
	Label          string           `json:"label"`
	CreatedAt      time.Time        `json:"createdAt"`
	Owner          ViewOwner        `json:"owner"`
	Recipient      ViewRecipient    `json:"recipient"`
	ExecutionOwner string           `json:"executionOwner"`
	Source         ViewSource       `json:"source"`
	Phase          string           `json:"phase"`
	Effective      bool             `json:"effective"`
	Health         ViewHealth       `json:"health"`
	Result         *ViewResult      `json:"result,omitempty"`
	Notification   ViewNotification `json:"notification"`
}
type ViewOwner struct {
	Member   string `json:"member"`
	ThreadID string `json:"threadId"`
}
type ViewRecipient struct {
	ViewOwner
	Current bool `json:"current"`
}
type ViewSource struct {
	Kind       string `json:"kind"`
	Provider   string `json:"provider,omitempty"`
	Repository string `json:"repository,omitempty"`
	WorkflowID string `json:"workflowId,omitempty"`
	RunID      string `json:"runId,omitempty"`
	RunAttempt int    `json:"runAttempt,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Revision   string `json:"revision,omitempty"`
	URL        string `json:"url,omitempty"`
}
type ViewHealth struct {
	State         string     `json:"state"`
	ObservedAt    *time.Time `json:"observedAt,omitempty"`
	LastAttemptAt *time.Time `json:"lastAttemptAt,omitempty"`
	Supported     bool       `json:"supported"`
	Reason        string     `json:"reason,omitempty"`
}
type ViewResult struct {
	ElapsedMillis *int64    `json:"elapsedMillis,omitempty"`
	Detail        string    `json:"detail,omitempty"`
	Outcome       string    `json:"outcome"`
	Conclusion    string    `json:"conclusion,omitempty"`
	ExitStatus    *int      `json:"exitStatus,omitempty"`
	RecordedAt    time.Time `json:"recordedAt"`
}
type ViewNotification struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// ViewScope separates retained session admission from proof of a current live
// recipient. A missing Current owner never hides otherwise valid history.
type ViewScope struct {
	Owner     Owner
	Current   *Owner
	PiSession *PiSessionRecord
	PiLead    *PiConversationRecord
}
type ViewNativeReader interface {
	ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error)
	ReadTurnState(context.Context, string) (codex.TurnState, error)
}
type ViewReader struct {
	Store    *Store
	Native   ViewNativeReader
	OwnsPoll func(string, PollReceipt) bool
}

// Read uses atomic strict snapshots, never Get/status, receipt recovery or a
// runtime loader. The caller supplies a cancellable total budget.
func (reader ViewReader) Read(ctx context.Context, scope ViewScope, clock func() time.Time) ([]View, error) {
	slug := scope.Owner.Slug
	if scope.PiSession != nil {
		slug = scope.PiSession.Slug
	}
	ops, err := reader.Store.List(ctx, slug)
	if err != nil {
		return nil, err
	}
	observers, err := reader.Store.ListObservers(ctx, slug)
	if err != nil {
		return nil, err
	}
	// An observer can publish a successful poll while either snapshot is read.
	// Evaluate freshness afterward so that update is not mistaken for future data.
	now := clock()
	items := make([]View, 0, len(ops)+len(observers))
	var probes []struct {
		index int
		op    Operation
	}
	for _, op := range ops {
		if op.Pi != nil {
			p := op.Pi
			if scope.PiSession == nil || p.Owner.Session != *scope.PiSession {
				continue
			}
			v := baseView(p.ID, p.Source, p.CreatedAt, p.Owner.Lead.NativeID, scope.PiLead != nil && p.Owner.Lead == *scope.PiLead)
			v.Health.Reason = "Live utility activity is not supported."
			v.Phase = launchPhase(p.Launch.State, p.Launch.TerminatedAt, p.Disposition)
			for _, event := range p.Events {
				projectViewEvent(&v, event.CreatedAt, event.Report, event.Delivery.Status)
			}
			finishView(&v, p.CanceledAt)
			items = append(items, v)
			continue
		}
		if scope.PiSession != nil || !viewSessionOwner(op.Workspace, op.Owner, reader.Store.workspace, scope.Owner) {
			continue
		}
		current := viewCurrentOwner(op.Owner, scope.Current)
		v := baseView(op.ID, op.Source, op.CreatedAt, op.Owner.LeadTarget(), current)
		v.Phase = launchPhase(op.Launch.State, op.Launch.TerminatedAt, op.Disposition)
		v.Health.Supported = reader.Native != nil
		if v.Phase == "starting" {
			v.Health.State = "pending"
		}
		for _, event := range op.Events {
			projectViewEvent(&v, event.CreatedAt, event.Report, event.Delivery.Status)
		}
		finishView(&v, op.CanceledAt)
		if current && scope.Current.Provider != "" && op.Owner.SocketEpoch == scope.Current.SocketEpoch && op.Owner.Provider == scope.Current.Provider && op.Launch.State == "running" && op.Launch.TerminatedAt == nil && op.Disposition == "" && v.Result == nil && op.CanceledAt == nil && reader.Native != nil {
			probes = append(probes, struct {
				index int
				op    Operation
			}{len(items), op})
		}
		items = append(items, v)
	}
	for _, record := range observers {
		if scope.PiSession != nil || !viewSessionOwner(record.Workspace, record.Owner, reader.Store.workspace, scope.Owner) {
			continue
		}
		v := baseView(record.ID, record.Source, record.CreatedAt, record.Owner.LeadTarget(), viewCurrentOwner(record.Owner, scope.Current))
		v.ExecutionOwner, v.Phase = "runtime-ci", "observing"
		v.Health = ViewHealth{Supported: true, State: "pending"}
		if record.Poll != nil {
			at := record.Poll.StartedAt
			v.Health.LastAttemptAt = &at
		}
		if record.Remote != nil {
			at := record.Remote.ObservedAt
			v.Health.ObservedAt = &at
			v.Health.State = "stale"
			failedPoll := record.Detail != "" || record.Poll != nil && record.Poll.State == "joined" && (record.Poll.ExitStatus == nil || *record.Poll.ExitStatus != 0)
			pollKnown := record.Poll != nil && (record.Poll.State == "joined" && record.Poll.ExitStatus != nil && *record.Poll.ExitStatus == 0 || record.Poll.State != "joined" && reader.OwnsPoll != nil && reader.OwnsPoll(record.ID, *record.Poll))
			if now.Sub(at) >= 0 && now.Sub(at) <= 60*time.Second && !failedPoll && pollKnown {
				v.Health.State = "current"
			}
			if !pollKnown && !failedPoll {
				v.Health.State, v.Health.Reason = "unknown", "Current source observation cannot be verified."
			}
			if failedPoll {
				v.Health.Reason = "The latest source update is unavailable."
			}
			if record.Remote.Status == "completed" {
				v.Phase = "terminal"
			}
		}
		if record.Phase != "observing" {
			v.Phase, v.Health.State = "detached", "held"
		}
		for _, event := range record.Events {
			projectViewEvent(&v, event.CreatedAt, event.Report, event.Delivery.Status)
		}
		finishView(&v, record.CanceledAt)
		v.Effective = v.Recipient.Current && v.Phase == "observing" && v.Health.State == "current" && record.CanceledAt == nil
		items = append(items, v)
	}
	// Four workers bound native cold reads without adding a background observer.
	var workers sync.WaitGroup
	jobs := make(chan int)
	for range min(4, len(probes)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				p := probes[i]
				reader.probe(ctx, p.op, &items[p.index], now)
			}
		}()
	}
	for i := range probes {
		select {
		case jobs <- i:
		case <-ctx.Done():
		}
	}
	close(jobs)
	workers.Wait()
	// A probe timeout degrades its item; snapshot failures above remain errors.
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

func viewSessionOwner(workspace string, saved Owner, expectedWorkspace string, expected Owner) bool {
	return workspace == expectedWorkspace && saved.Slug == expected.Slug && saved.RootThreadID == expected.RootThreadID && saved.Incarnation == expected.Incarnation
}
func viewCurrentOwner(saved Owner, current *Owner) bool {
	return current != nil && SameLeadOwner(saved, *current)
}
func baseView(id string, source Source, at time.Time, target string, current bool) View {
	owner := ViewOwner{Member: "lead", ThreadID: target}
	s := ViewSource{Kind: source.Kind}
	label := "Local check"
	if source.Kind == "ci" {
		s.Provider, s.Repository, s.WorkflowID, s.RunID, s.RunAttempt, s.Commit = source.Provider, source.Repository, source.WorkflowID, source.RunID, source.RunAttempt, source.Commit
		label = "CI run " + source.RunID
		if ValidateDirectCISource(source) == nil {
			s.URL = fmt.Sprintf("https://github.com/%s/actions/runs/%s/attempts/%d", source.Repository, source.RunID, source.RunAttempt)
		}
	} else if bounded(source.Revision, 256) {
		s.Revision = source.Revision
	}
	return View{ID: id, Label: label, CreatedAt: at, Owner: owner, Recipient: ViewRecipient{ViewOwner: owner, Current: current}, ExecutionOwner: "native", Source: s, Phase: "unknown", Health: ViewHealth{State: "unknown"}, Notification: ViewNotification{State: "none"}}
}
func launchPhase(state string, terminated *time.Time, disposition string) string {
	if disposition == "archived" {
		return "archived"
	}
	if disposition != "" {
		return "detached"
	}
	if terminated != nil || state == "terminated" {
		return "unknown"
	}
	if state == "running" {
		return "observing"
	}
	if state == "held" {
		return "unknown"
	}
	return "starting"
}
func projectViewEvent(v *View, at time.Time, report ReportRequest, delivery string) {
	// The terminal slot always wins over an escalation regardless of array order.
	if report.Slot != "terminal" && v.Result != nil {
		return
	}
	if report.Slot == "terminal" {
		v.Phase = "terminal"
		v.Result = &ViewResult{Outcome: report.Outcome, ExitStatus: report.ExitStatus, RecordedAt: at}
		if slices.Contains([]string{"success", "failure", "cancelled", "canceled", "timed_out", "neutral", "skipped", "action_required", "stale", "startup_failure"}, report.Conclusion) {
			v.Result.Conclusion = report.Conclusion
		}
	}
	v.Notification.State = delivery
	if delivery == "held" {
		v.Notification.Reason = "Automatic notification is held."
	}
}
func finishView(v *View, canceled *time.Time) {
	if !v.Recipient.Current {
		v.Health.State, v.Health.Reason = "held", "The saved recipient is not currently active."
	}
	if canceled != nil && v.Notification.State != "accepted" {
		v.Notification = ViewNotification{State: "canceled", Reason: "Automatic notification was canceled."}
	}
}
func (reader ViewReader) probe(ctx context.Context, op Operation, v *View, now time.Time) {
	v.Health.State, v.Health.Reason = "unknown", "Live utility activity is unavailable."
	if op.Launch.Receipt == nil || op.Launch.Receipt.TurnID == "" || op.Launch.ThreadID == "" || op.Launch.ProjectID == "" {
		return
	}
	metadata, err := reader.Native.ReadThreadMetadata(ctx, op.Launch.ThreadID, true)
	if err != nil || metadata.ID != op.Launch.ThreadID || metadata.Cwd != filepath.Join(op.Workspace, "work", op.Owner.Slug) || metadata.ProjectID == nil || *metadata.ProjectID != op.Launch.ProjectID {
		return
	}
	state, err := reader.Native.ReadTurnState(ctx, op.Launch.ThreadID)
	if err != nil || state.ThreadID != op.Launch.ThreadID || state.LatestTurnID != op.Launch.Receipt.TurnID {
		return
	}
	if (state.Status == "active" || state.Status == "idle") && state.LatestTurnStatus == "inProgress" {
		v.Health.State, v.Health.Reason, v.Health.ObservedAt, v.Effective = "current", "", &now, true
	}
}
