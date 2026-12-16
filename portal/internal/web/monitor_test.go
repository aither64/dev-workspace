package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type monitorPortalClient struct {
	communicationTestClient
	settings     codex.ThreadSettings
	readSettings func(context.Context, string) (codex.ThreadSettings, error)
}

func (c monitorPortalClient) ReadThreadSettings(ctx context.Context, thread string) (codex.ThreadSettings, error) {
	if c.readSettings != nil {
		return c.readSettings(ctx, thread)
	}
	return c.settings, nil
}
func (monitorPortalClient) ReadTurnState(context.Context, string) (codex.TurnState, error) {
	return codex.TurnState{}, errors.New("unexpected utility observation")
}
func (monitorPortalClient) IsPreparedSendWithOptions(string, string, string, string, codex.TurnOptions) (bool, error) {
	return false, errors.New("unexpected monitor preparation proof")
}
func (monitorPortalClient) DiscardPreparedSendWithOptions(string, string, string, string, codex.TurnOptions) (bool, error) {
	return false, errors.New("unexpected monitor preparation discard")
}

func TestMonitorPortalPreparesCurrentRetainedLeadSettings(t *testing.T) {
	s := newTestServer(t)
	s.config.Codex = monitorPortalClient{settings: codex.ThreadSettings{Model: "saved-model", ReasoningEffort: "xhigh"}}
	const slug, root = "2026-11-03-monitor", "retained-lead"
	dir := filepath.Join(s.config.Workspace, "work", slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"plan.md": "Monitoring fixture\n", "state.md": "---\nlifecycle: active\n---\n",
		"portal.yml": fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n", slug, root),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), slug, root, true, func(r *teamruntime.Roster) error {
		r.PresetID, r.CatalogDigest, r.TeamDigest = "solo", strings.Repeat("a", 64), strings.Repeat("b", 64)
		r.LeadModel, r.LeadEffort = "older-model", "high"
		r.LeadInstructions = "Preserve the current lead's task and constraints."
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner := monitoroperation.Owner{Slug: slug, RootThreadID: root}
	options, err := s.prepareMonitorLead(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if options.Model != "saved-model" || options.ReasoningEffort != "xhigh" || !strings.Contains(options.ThreadPolicy.DeveloperInstructions, "Preserve the current lead's task and constraints.") {
		t.Fatal("monitor completion changed the lead's settings or instructions")
	}
	service, err := s.monitorDeliveryService()
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := service.LockSession(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug); err == nil {
		lock.Close()
		unlock()
		t.Fatal("monitor dispatch did not exclude lifecycle admission")
	}
	unlock()
	lock, err := session.LockRuntimeExclusiveContext(context.Background(), s.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
}

func TestMonitorPortalPreparesBoundCurrentLeadWithOriginalInstructions(t *testing.T) {
	s, _, _, store, _ := boundRecoveryFixture(t)
	const slug, origin, child = "example", "thread-1", "root-child"
	if _, err := store.Update(context.Background(), slug, origin, false, func(r *teamruntime.Roster) error {
		r.PresetID, r.CatalogDigest, r.TeamDigest = "solo", strings.Repeat("a", 64), strings.Repeat("b", 64)
		r.LeadModel, r.LeadEffort = "old-model", "high"
		r.LeadInstructions = "Keep original roster policy and task."
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	s.config.Codex = monitorPortalClient{readSettings: func(_ context.Context, thread string) (codex.ThreadSettings, error) {
		reads++
		if thread != child {
			t.Fatalf("settings targeted %q", thread)
		}
		return codex.ThreadSettings{Model: "child-model", ReasoningEffort: "xhigh"}, nil
	}}
	authority := monitoroperation.NativeAuthority{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot, AuthorityDir: s.config.AuthorityDir, Socket: s.config.CodexSocket}
	owner, err := authority.Resolve(slug)
	if err != nil {
		t.Fatal(err)
	}
	if owner.RootThreadID != origin || owner.LeadThreadID != child || owner.RuntimeSchema != 3 {
		t.Fatal("wrong bound owner", owner)
	}
	service, err := s.monitorDeliveryService()
	if err != nil {
		t.Fatal(err)
	}
	release, err := service.LockSession(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	options, err := s.prepareMonitorLead(context.Background(), owner)
	if err != nil || options.Model != "child-model" || options.ReasoningEffort != "xhigh" || !strings.Contains(options.ThreadPolicy.DeveloperInstructions, "Keep original roster policy and task.") {
		release()
		t.Fatal("bound preparation lost current settings/original policy", options, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	if unlock, err := store.LockOperation(ctx, slug); err == nil {
		unlock()
		cancel()
		release()
		t.Fatal("preparation omitted team exclusion")
	}
	cancel()
	release()
	wrong := owner
	wrong.LeadThreadID = origin
	if _, err := s.prepareMonitorLead(context.Background(), wrong); err == nil {
		t.Fatal("ancestor saved target admitted")
	}
	path := filepath.Join(s.config.AuthorityDir, slug+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"codex_binding_revision":2`, `"codex_binding_revision":1`, 1))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.prepareMonitorLead(context.Background(), owner); err == nil {
		t.Fatal("stale authority admitted")
	}
	if reads != 1 {
		t.Fatalf("invalid proof reached settings owner: %d", reads)
	}
}

type monitorGapClient struct {
	monitorPortalClient
	entered  chan time.Time
	returned chan time.Time
	release  <-chan struct{}
	first    bool
}

func (c *monitorGapClient) ReconcileSendWithOptions(ctx context.Context, _, _, _, _ string, _ codex.TurnOptions) (codex.SendReceipt, bool, error) {
	select {
	case c.entered <- time.Now():
	case <-ctx.Done():
		return codex.SendReceipt{}, false, ctx.Err()
	}
	if !c.first {
		c.first = true
		select {
		case <-c.release:
		case <-ctx.Done():
			return codex.SendReceipt{}, false, ctx.Err()
		}
		c.returned <- time.Now()
	}
	return codex.SendReceipt{}, false, errors.New("fixture receipt remains unknown")
}

func TestMonitorPortalWorkerWaitsAfterSlowPass(t *testing.T) {
	f := newSchedulingFixture(t, 0, 1, 0)
	s := newTestServer(t)
	s.config.Workspace, s.config.UserStateRoot, s.config.HostProfile = f.server.config.Workspace, f.server.config.UserStateRoot, f.server.config.HostProfile
	s.hostProfile = f.server.hostProfile
	release := make(chan struct{})
	client := &monitorGapClient{entered: make(chan time.Time, 2), returned: make(chan time.Time, 1), release: release}
	s.config.Codex = client
	const slug = "monitor-test"
	id := fmt.Sprintf("%032x", 10000)
	record, err := f.delivery.Store.GetObserver(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	record.Events[0].Delivery.Status = "submitting"
	record.Events[0].Delivery.Options = &codex.TurnOptions{Model: "retained-model", ReasoningEffort: "xhigh"}
	original := record.Events[0].Delivery
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.config.UserStateRoot, "monitor-operations", schedulingDigestRaw(s.config.Workspace), "observers", id+".json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s.startMonitorOperations()
	select {
	case <-client.entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("worker did not enter receipt reconciliation")
	}
	// Keep the actual pass beyond the old ticker interval. Channels identify its
	// entry and release; this record never claims new-send readiness.
	longPass := time.NewTimer(2*time.Second + 50*time.Millisecond)
	<-longPass.C
	close(release)
	var returned time.Time
	select {
	case returned = <-client.returned:
	case <-time.After(time.Second):
		t.Fatal("reconciliation did not return after release")
	}
	lockCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	runtime, err := session.LockRuntimeExclusiveContext(lockCtx, s.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal("pass retained runtime lock while waiting", err)
	}
	team, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		runtime.Close()
		t.Fatal(err)
	}
	unlock, err := team.LockOperation(lockCtx, slug)
	if err != nil {
		runtime.Close()
		t.Fatal("pass retained team lock while waiting", err)
	}
	unlock()
	runtime.Close()
	select {
	case at := <-client.entered:
		t.Fatalf("worker immediately reacquired after slow pass: gap=%s", at.Sub(returned))
	case <-time.After(250 * time.Millisecond):
	}
	saved, err := f.delivery.Store.GetObserver(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	got := saved.Events[0].Delivery
	if got.Status != "submitting" || got.MessageID != original.MessageID || !reflect.DeepEqual(got.Options, original.Options) || got.Receipt != nil {
		t.Fatal("unknown receipt changed identity/options or became accepted")
	}
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not cancel promptly during post-pass gap")
	}
	t.Logf("slow pass yielded session/team locks and retained unknown receipt; post-pass gap=%s", time.Since(returned))
}

func TestMonitorPortalWorkerClosesWithoutBrowserOrNativeActivation(t *testing.T) {
	s := newTestServer(t)
	s.config.Codex = monitorPortalClient{}
	s.startMonitorOperations()
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("monitor worker ignored portal cancellation")
	}
}

type monitorWorkerLaunchClient struct {
	monitoroperation.LaunchClient
	projects                                map[string]string
	threads                                 map[string]codex.ThreadMetadata
	bootstraps, verifies, sends, reconciles int
	loseReply, exposeReceipt                bool
	receipt                                 codex.SendReceipt
}

func (c *monitorWorkerLaunchClient) CreateProject(_ context.Context, name, key string) (codex.ProjectMetadata, error) {
	c.projects[key] = name
	return codex.ProjectMetadata{ID: key, Name: name}, nil
}
func (c *monitorWorkerLaunchClient) ReadProject(_ context.Context, id string) (codex.ProjectMetadata, error) {
	return codex.ProjectMetadata{ID: id, Name: c.projects[id]}, nil
}
func (c *monitorWorkerLaunchClient) StartThreadWithSettings(_ context.Context, cwd string, _ map[string]string, settings codex.ThreadSettings) (string, error) {
	id, project := "utility-"+settings.ProjectID, settings.ProjectID
	c.threads[id] = codex.ThreadMetadata{ID: id, Cwd: cwd, ProjectID: &project, ModelProvider: settings.ModelProvider, Source: "vscode"}
	return id, nil
}
func (c *monitorWorkerLaunchClient) ReadThreadMetadata(_ context.Context, id string, _ bool) (codex.ThreadMetadata, error) {
	return c.threads[id], nil
}
func (c *monitorWorkerLaunchClient) BootstrapHeadlessThread(context.Context, string, string, string, string) error {
	c.bootstraps++
	return nil
}
func (c *monitorWorkerLaunchClient) VerifyHeadlessBootstrap(context.Context, string, string, string, string) error {
	c.verifies++
	return nil
}
func (c *monitorWorkerLaunchClient) SendWithOptions(_ context.Context, thread, _, id, _ string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	c.sends++
	c.receipt = codex.SendReceipt{ClientUserMessageID: id, TurnID: "turn-" + thread}
	if c.loseReply {
		return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("fixture withheld acknowledgement")}
	}
	return c.receipt, nil
}
func (c *monitorWorkerLaunchClient) ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error) {
	c.reconciles++
	if c.exposeReceipt {
		return c.receipt, true, nil
	}
	if c.loseReply {
		return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("fixture history has not included the accepted input yet")}
	}
	return codex.SendReceipt{}, false, nil
}

type monitorWorkerTransport struct {
	blockedSlug     string
	blocked         bool
	blockedErr      error
	blockedDeadline time.Time
	ready           []string
	prepared        []string
	sends           int
	sentSlug        string
	sentEventID     string
	sentMessageID   string
}

func (f *monitorWorkerTransport) Ready(ctx context.Context, owner monitoroperation.Owner) (string, error) {
	f.ready = append(f.ready, owner.Slug)
	if owner.Slug == f.blockedSlug {
		f.blocked = true
		f.blockedDeadline, _ = ctx.Deadline()
		<-ctx.Done()
		f.blockedErr = ctx.Err()
		return "", f.blockedErr
	}
	return "", nil
}
func (f *monitorWorkerTransport) Prepare(_ context.Context, owner monitoroperation.Owner) (codex.TurnOptions, error) {
	f.prepared = append(f.prepared, owner.Slug)
	return codex.TurnOptions{}, nil
}
func (f *monitorWorkerTransport) Send(_ context.Context, owner monitoroperation.Owner, event monitoroperation.Event) (codex.SendReceipt, error) {
	f.sends++
	f.sentSlug, f.sentEventID, f.sentMessageID = owner.Slug, event.ID, event.Delivery.MessageID
	return codex.SendReceipt{ClientUserMessageID: event.Delivery.MessageID, TurnID: "accepted-lead-turn"}, nil
}
func (*monitorWorkerTransport) Reconcile(context.Context, monitoroperation.Owner, monitoroperation.Event) (codex.SendReceipt, bool, error) {
	return codex.SendReceipt{}, false, errors.New("unexpected receipt reconciliation")
}

type monitorWorkerObserver struct {
	blockedOperation string
	blocked          bool
	blockedErr       error
	blockedDeadline  time.Time
	observed         []string
}

func (f *monitorWorkerObserver) ObserveUtility(ctx context.Context, op monitoroperation.Operation) (string, bool, error) {
	f.observed = append(f.observed, op.Owner.Slug)
	if op.ID == f.blockedOperation {
		f.blocked = true
		f.blockedDeadline, _ = ctx.Deadline()
		<-ctx.Done()
		f.blockedErr = ctx.Err()
		return "", false, f.blockedErr
	}
	return "", false, nil
}

func TestMonitorPortalWorkerDeliversPastBlockedOperation(t *testing.T) {
	for _, blockedStage := range []string{"observation", "dispatch"} {
		t.Run(blockedStage, func(t *testing.T) {
			s := newTestServer(t)
			store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			owners := map[string]monitoroperation.Owner{}
			client := &monitorWorkerLaunchClient{projects: map[string]string{}, threads: map[string]codex.ThreadMetadata{}}
			launch := &monitoroperation.Service{Store: store, Client: client,
				ResolveLead: func(_ context.Context, caller string) (monitoroperation.Owner, error) { return owners[caller], nil },
				Resolve:     func(slug string) (monitoroperation.Owner, error) { return owners[slug], nil },
				LockSession: func(context.Context, string) (func(), error) { return func() {}, nil },
				Policy: func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
					return monitoroperation.UtilityPolicy{PackageRoot: s.config.Workspace, CatalogDigest: strings.Repeat("a", 64), NativeName: "watcher", Model: "gpt-6-luna", Effort: "low", Instructions: "Observe only", Sandbox: "danger-full-access", ApprovalPolicy: "never", MaxConcurrent: 1}, nil
				},
				Admit:    func(context.Context, monitoroperation.Owner) error { return nil },
				Activate: func(context.Context, monitoroperation.Owner, string) error { return nil },
			}
			var ops []monitoroperation.Operation
			for _, letter := range []string{"a", "b"} {
				owner := monitoroperation.Owner{Slug: "fixture-" + letter, RootThreadID: "lead-" + letter, Incarnation: "incarnation-" + letter, OriginTurnID: "origin", Socket: filepath.Join(s.config.Workspace, "native.sock"), SocketEpoch: "epoch", RuntimeSchema: 1}
				owners[owner.Slug], owners[owner.RootThreadID] = owner, owner
				id := strings.Repeat(letter, 32)
				op, err := launch.Start(context.Background(), owner.RootThreadID, monitoroperation.StartRequest{ID: id, Brief: "Observe this disposable fixture", Source: monitoroperation.Source{Kind: "local", Argv: []string{"fixture-check"}, Cwd: s.config.Workspace, InputIdentity: "fixture-input", Revision: "fixture-revision", InvocationID: id}})
				if err != nil {
					t.Fatal(err)
				}
				if letter == "b" || blockedStage == "dispatch" {
					exit := 0
					op, err = launch.Report(context.Background(), op.Launch.ThreadID, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &exit})
					if err != nil {
						t.Fatal(err)
					}
				}
				ops = append(ops, op)
			}
			transport, observer := &monitorWorkerTransport{}, &monitorWorkerObserver{}
			if blockedStage == "observation" {
				observer.blockedOperation = ops[0].ID
			} else {
				transport.blockedSlug = ops[0].Owner.Slug
			}
			service := &monitoroperation.DeliveryService{Store: store, Resolve: launch.Resolve, LockSession: func(ctx context.Context, slug string) (func(), error) {
				// Cursor advancement precedes observation admission. Exercise an
				// expired admission before B reaches the native observer, while
				// retaining its already accepted original outcome delivery.
				if blockedStage == "observation" && observer.blocked && slug == ops[1].Owner.Slug {
					return nil, context.DeadlineExceeded
				}
				return launch.LockSession(ctx, slug)
			}, Transport: transport, Observer: observer}
			nextOperation, nextEvent := 0, 0
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			logPassOnFailure := func(pass string, started time.Time, batchErr error, savedA, savedB monitoroperation.Operation, errA, errB error) {
				statuses := [2][]string{}
				for i, op := range []monitoroperation.Operation{savedA, savedB} {
					for _, event := range op.Events {
						statuses[i] = append(statuses[i], event.Delivery.Status)
					}
				}
				details := fmt.Sprintf("pass=%s batchErr=%v parentErr=%v elapsed=%s operations=%d events=%d ready=%v prepared=%v observed=%v sends=%d sent=%s/%s/%s blockedErr=%v blockedDeadline=%s observerErr=%v observerDeadline=%s A=%v AreadErr=%v B=%v BreadErr=%v", pass, batchErr, ctx.Err(), time.Since(started), nextOperation, nextEvent, transport.ready, transport.prepared, observer.observed, transport.sends, transport.sentSlug, transport.sentEventID, transport.sentMessageID, transport.blockedErr, transport.blockedDeadline, observer.blockedErr, observer.blockedDeadline, statuses[0], errA, statuses[1], errB)
				t.Cleanup(func() {
					if t.Failed() {
						t.Log(details)
					}
				})
			}
			checkObservationCursor := func(before int, visits []string) {
				attempted := nextOperation - before
				if attempted < 0 || attempted > len(ops) || len(visits) > attempted {
					t.Fatalf("observation cursor does not bound callbacks: before=%d after=%d visits=%v", before, nextOperation, visits)
				}
				// Admission or a store read can expire after selection but before
				// ObserveUtility. Actual callbacks remain an ordered subsequence
				// of those attempts, never a second cursor or duplicate visit.
				selected := 0
				for _, slug := range visits {
					for selected < attempted && slug != ops[(before+selected)%len(ops)].Owner.Slug {
						selected++
					}
					if selected == attempted {
						t.Fatalf("observation order changed: before=%d after=%d visits=%v", before, nextOperation, visits)
					}
					selected++
				}
			}
			if blockedStage == "observation" {
				started := time.Now()
				batchErr := s.runMonitorOperations(ctx, service, &nextOperation, &nextEvent, 250*time.Millisecond, 50*time.Millisecond)
				saved, err := store.Get(ctx, ops[1].ID)
				logPassOnFailure("observation", started, batchErr, monitoroperation.Operation{}, saved, nil, err)
				if err != nil {
					t.Fatal(err)
				}
				if !observer.blocked || !errors.Is(observer.blockedErr, context.DeadlineExceeded) {
					t.Fatal("fixture did not cancel the blocked observer")
				}
				if len(saved.Events) != 1 || saved.Events[0].Delivery.Status != "accepted" || saved.Events[0].Delivery.MessageID != ops[1].Events[0].Delivery.MessageID || transport.sends != 1 {
					t.Fatalf("blocked observation starved or duplicated persisted outcome B, sends=%d", transport.sends)
				}
				if nextOperation != 2 || nextEvent != 1 || !reflect.DeepEqual(transport.ready, []string{ops[1].Owner.Slug}) {
					t.Fatalf("cursor did not advance past blocked item: operations=%d events=%d", nextOperation, nextEvent)
				}
				checkObservationCursor(0, observer.observed)
				return
			}

			// The worker retains its cursors across bounded passes. Expire A's
			// delivery batch so the next pass must start with untouched B.
			started := time.Now()
			batchErr := s.runMonitorOperations(ctx, service, &nextOperation, &nextEvent, 50*time.Millisecond, 50*time.Millisecond)
			saved, err := store.Get(ctx, ops[1].ID)
			savedA, errA := store.Get(ctx, ops[0].ID)
			logPassOnFailure("dispatch1", started, batchErr, savedA, saved, errA, err)
			// A bounded item may time out; parent cancellation and every
			// persisted delivery/cursor assertion still fail the test.
			if (batchErr != nil && !errors.Is(batchErr, context.DeadlineExceeded)) || ctx.Err() != nil {
				t.Fatalf("dispatch pass1 failed: batchErr=%v parentErr=%v", batchErr, ctx.Err())
			}
			if err != nil || errA != nil {
				t.Fatalf("dispatch pass1 snapshot failed: A=%v B=%v", errA, err)
			}
			if !transport.blocked || !errors.Is(transport.blockedErr, context.DeadlineExceeded) || !reflect.DeepEqual(transport.ready, []string{ops[0].Owner.Slug}) || len(transport.prepared) != 0 || transport.sends != 0 || nextEvent != 1 {
				t.Fatal("dispatch pass1 did not yield after blocked A without attempting B")
			}
			if len(savedA.Events) != 1 || savedA.Events[0].Delivery.Status != "held" || len(saved.Events) != 1 || saved.Events[0].Delivery.Status != "pending" || !reflect.DeepEqual(saved.Events, ops[1].Events) {
				t.Fatal("dispatch pass1 did not persist held A and untouched original B")
			}
			checkObservationCursor(0, observer.observed)

			beforeOperation, beforeEvent := nextOperation, nextEvent
			beforeReady, beforeObserved := len(transport.ready), len(observer.observed)
			started = time.Now()
			batchErr = s.runMonitorOperations(ctx, service, &nextOperation, &nextEvent, 250*time.Millisecond, 50*time.Millisecond)
			final, finalErr := store.Get(ctx, ops[1].ID)
			logPassOnFailure("dispatch2", started, batchErr, savedA, final, errA, finalErr)
			if (batchErr != nil && !errors.Is(batchErr, context.DeadlineExceeded)) || ctx.Err() != nil {
				t.Fatalf("dispatch pass2 failed: batchErr=%v parentErr=%v", batchErr, ctx.Err())
			}
			ready := transport.ready[beforeReady:]
			if len(ready) == 0 || len(ready) > 2 || ready[0] != ops[1].Owner.Slug || (len(ready) == 2 && ready[1] != ops[0].Owner.Slug) || nextEvent != beforeEvent+len(ready) {
				t.Fatalf("dispatch pass2 did not resume B first with retained cursor: before=%d after=%d ready=%v", beforeEvent, nextEvent, ready)
			}
			if !errors.Is(transport.blockedErr, context.DeadlineExceeded) || !reflect.DeepEqual(transport.prepared, []string{ops[1].Owner.Slug}) || transport.sends != 1 || transport.sentSlug != ops[1].Owner.Slug || transport.sentEventID != ops[1].Events[0].ID || transport.sentMessageID != ops[1].Events[0].Delivery.MessageID {
				t.Fatal("dispatch pass2 did not send B's original event exactly once without sending A")
			}
			if finalErr != nil {
				t.Fatal(finalErr)
			}
			if len(final.Events) != 1 || final.Events[0].Delivery.Status != "accepted" || final.Events[0].Delivery.MessageID != saved.Events[0].Delivery.MessageID || final.Events[0].Delivery.Receipt == nil || final.Events[0].Delivery.Receipt.ClientUserMessageID != saved.Events[0].Delivery.MessageID || final.Events[0].Delivery.Receipt.TurnID != "accepted-lead-turn" {
				t.Fatal("dispatch pass2 did not persist the original B acceptance receipt")
			}
			checkObservationCursor(beforeOperation, observer.observed[beforeObserved:])
		})
	}
}
