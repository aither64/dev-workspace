package monitoroperation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
)

type viewNativeFixture struct {
	mu            sync.Mutex
	op            Operation
	state         codex.TurnState
	metadataError bool
	reads         int
	block         bool
}

func (f *viewNativeFixture) ReadThreadMetadata(ctx context.Context, id string, exclude bool) (codex.ThreadMetadata, error) {
	f.mu.Lock()
	f.reads++
	f.mu.Unlock()
	if !exclude {
		return codex.ThreadMetadata{}, errors.New("turn history must be excluded")
	}
	if f.block {
		<-ctx.Done()
		return codex.ThreadMetadata{}, ctx.Err()
	}
	if f.metadataError {
		return codex.ThreadMetadata{}, errors.New("private diagnostic /secret/path")
	}
	return codex.ThreadMetadata{ID: id, Cwd: filepath.Join(f.op.Workspace, "work", f.op.Owner.Slug), ProjectID: &f.op.Launch.ProjectID}, nil
}
func (f *viewNativeFixture) ReadTurnState(context.Context, string) (codex.TurnState, error) {
	return f.state, nil
}

func viewFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[path] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func viewClock(at time.Time) func() time.Time {
	return func() time.Time { return at }
}

func TestMonitorViewEmptyStrictAndReadOnly(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	reader := ViewReader{Store: s.Store}
	items, err := reader.Read(context.Background(), ViewScope{Owner: *owner}, time.Now)
	if err != nil || items == nil || len(items) != 0 || len(viewFiles(t, s.Store.directory)) != 0 {
		t.Fatal(items, err)
	}
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	before := viewFiles(t, s.Store.directory)
	items, err = reader.Read(context.Background(), ViewScope{Owner: *owner}, time.Now)
	if err != nil || len(items) != 1 || items[0].Recipient.Current || items[0].Effective {
		t.Fatal(items, err)
	}
	data, _ := json.Marshal(items)
	for _, secret := range []string{req.Brief, "argv", "inputIdentity", "utilityPolicy", "envelope", "receipt", op.Source.Cwd, "socket"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("private data in projection", secret, string(data))
		}
	}
	if !reflect.DeepEqual(before, viewFiles(t, s.Store.directory)) {
		t.Fatal("read changed files")
	}
	path, _ := s.Store.path(op.ID)
	if err := os.WriteFile(path, []byte(`{"schema":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(context.Background(), ViewScope{Owner: *owner}, time.Now); err == nil {
		t.Fatal("malformed state became empty")
	}
}

func TestMonitorViewNativeExactColdHealthAndTerminalPrecedence(t *testing.T) {
	s, launches, req, owner := operationFixture(t)
	owner.Provider = "saved-provider"
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	f := &viewNativeFixture{op: op, state: codex.TurnState{ThreadID: op.Launch.ThreadID, Status: "active", LatestTurnID: op.Launch.Receipt.TurnID, LatestTurnStatus: "inProgress"}}
	reader := ViewReader{Store: s.Store, Native: f}
	scope := ViewScope{Owner: *owner, Current: owner}
	before := viewFiles(t, s.Store.directory)
	for _, test := range []struct {
		name, status, turn, turnStatus string
		error, effective               bool
	}{
		{"active", "active", op.Launch.Receipt.TurnID, "inProgress", false, true},
		{"idle native lag", "idle", op.Launch.Receipt.TurnID, "inProgress", false, true},
		{"cold", "notLoaded", op.Launch.Receipt.TurnID, "inProgress", false, false},
		{"wrong turn", "active", "different", "inProgress", false, false},
		{"terminal", "idle", op.Launch.Receipt.TurnID, "completed", false, false},
		{"failed read", "active", op.Launch.Receipt.TurnID, "inProgress", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.state.Status, f.state.LatestTurnID, f.state.LatestTurnStatus, f.metadataError = test.status, test.turn, test.turnStatus, test.error
			items, err := reader.Read(context.Background(), scope, time.Now)
			if err != nil || len(items) != 1 || items[0].Effective != test.effective {
				t.Fatal(items, err)
			}
		})
	}
	if !reflect.DeepEqual(before, viewFiles(t, s.Store.directory)) || launches.sends != 1 || launches.starts != 1 {
		t.Fatal("read changed execution or files")
	}
	// Old retained running labels cannot override termination or terminal report.
	tx, err := s.Store.Lock(context.Background(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	tx.Operation.Launch.TerminatedAt = &at
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	reads := f.reads
	items, err := reader.Read(context.Background(), scope, time.Now)
	if err != nil || items[0].Effective || f.reads != reads {
		t.Fatal(items, err, "terminated utility was probed")
	}
}

func TestMonitorViewCurrentTargetAndIncarnation(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	if _, err := s.Start(context.Background(), "lead", req); err != nil {
		t.Fatal(err)
	}
	current := *owner
	current.RuntimeSchema = 3
	current.LeadThreadID = "provider-child"
	items, err := (ViewReader{Store: s.Store}).Read(context.Background(), ViewScope{Owner: current, Current: &current}, time.Now)
	if err != nil || len(items) != 1 || items[0].Recipient.Current || items[0].Recipient.ThreadID != "lead" {
		t.Fatal(items, err)
	}
	current.Incarnation = "replacement"
	items, err = (ViewReader{Store: s.Store}).Read(context.Background(), ViewScope{Owner: current, Current: &current}, time.Now)
	if err != nil || len(items) != 0 {
		t.Fatal("previous incarnation leaked", items, err)
	}
	// A schema-3 record remains bound to its saved child after replacement.
	s2, _, req2, o2 := operationFixture(t)
	o2.RuntimeSchema = 3
	o2.LeadThreadID = "old-child"
	s2.ResolveLead = func(context.Context, string) (Owner, error) { return *o2, nil }
	if _, err := s2.Start(context.Background(), "old-child", req2); err != nil {
		t.Fatal(err)
	}
	next := *o2
	next.LeadThreadID = "new-child"
	items, err = (ViewReader{Store: s2.Store}).Read(context.Background(), ViewScope{Owner: next, Current: &next}, time.Now)
	if err != nil || len(items) != 1 || items[0].Recipient.Current || items[0].Recipient.ThreadID != "old-child" {
		t.Fatal(items, err)
	}
}

func TestMonitorViewCIAndNotificationStates(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	req = ciRequest(req)
	record, err := s.StartCIObservation(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	zero := 0
	reader := ViewReader{Store: s.Store}
	scope := ViewScope{Owner: *owner, Current: owner}
	for _, test := range []struct {
		name      string
		remote    *CISnapshot
		detail    string
		canceled  bool
		effective bool
		state     string
	}{
		{"pending", nil, "", false, false, "pending"},
		{"fresh", &CISnapshot{Status: "in_progress", ObservedAt: now.Add(-time.Second)}, "", false, true, "current"},
		{"stale", &CISnapshot{Status: "in_progress", ObservedAt: now.Add(-61 * time.Second)}, "", false, false, "stale"},
		{"poll failure", &CISnapshot{Status: "in_progress", ObservedAt: now.Add(-time.Second)}, "secret poll error", false, false, "stale"},
		{"canceled continuation", &CISnapshot{Status: "in_progress", ObservedAt: now.Add(-time.Second)}, "", true, false, "current"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := record
			r.Remote = test.remote
			r.Detail = test.detail
			finished := now.Add(-time.Second)
			r.Poll = &PollReceipt{ID: strings.Repeat("a", 32), OwnerEpoch: "poll-epoch", State: "joined", StartedAt: now.Add(-2 * time.Second), FinishedAt: &finished, ExitStatus: &zero, Handle: "owned"}
			if test.canceled {
				r.CanceledAt = &now
			}
			if err := writeViewObserver(s.Store, r); err != nil {
				t.Fatal(err)
			}
			before := viewFiles(t, s.Store.directory)
			items, err := reader.Read(context.Background(), scope, viewClock(now))
			if err != nil || len(items) != 1 || items[0].Effective != test.effective || items[0].Health.State != test.state {
				t.Fatal(items, err)
			}
			if items[0].Source.URL != "https://github.com/example/project/actions/runs/34/attempts/1" {
				t.Fatal(items)
			}
			if !reflect.DeepEqual(before, viewFiles(t, s.Store.directory)) {
				t.Fatal("read modified CI records")
			}
		})
	}
	for _, delivery := range []string{"pending", "held", "submitting", "accepted", "canceled"} {
		r := record
		event := Event{ID: derivedID(r.ID, "terminal"), CreatedAt: now, Report: ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero}}
		event.Delivery = Delivery{Status: delivery, MessageID: event.ID, Context: "monitor:" + r.ID + ":" + event.ID}
		r.Events = []Event{event}
		if err := writeViewObserver(s.Store, r); err != nil {
			t.Fatal(err)
		}
		items, err := reader.Read(context.Background(), scope, viewClock(now))
		if err != nil || items[0].Phase != "terminal" || items[0].Effective || items[0].Result.Outcome != "passed" || items[0].Notification.State != delivery {
			t.Fatal(items, err)
		}
	}
}

func TestMonitorViewFreshnessClockFollowsBothSnapshots(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	if _, err := s.Start(context.Background(), "lead", req); err != nil {
		t.Fatal(err)
	}
	var records []ObserverRecord
	for _, id := range []string{"2", "3"} {
		req := ciRequest(req)
		req.ID = strings.Repeat(id, 32)
		record, err := s.StartCIObservation(context.Background(), "lead", req)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	requestStart := time.Now().UTC()
	evaluatedAt := requestStart.Add(time.Second)
	zero := 0
	for i := range records {
		finished := requestStart
		records[i].Poll = &PollReceipt{ID: strings.Repeat("a", 32), OwnerEpoch: "poll-epoch", State: "joined", StartedAt: requestStart.Add(-time.Second), FinishedAt: &finished, ExitStatus: &zero, Handle: "owned"}
		records[i].Remote = &CISnapshot{Status: "in_progress", ObservedAt: requestStart}
	}
	if err := writeViewObserver(s.Store, records[0]); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, state, detail string
		observedAt          time.Time
		effectiveCount      int
	}{
		{"poll during read window", "current", "", requestStart.Add(500 * time.Millisecond), 2},
		{"genuinely future", "stale", "", evaluatedAt.Add(time.Nanosecond), 1},
		{"exact freshness cutoff", "current", "", evaluatedAt.Add(-60 * time.Second), 2},
		{"past freshness cutoff", "stale", "", evaluatedAt.Add(-60*time.Second - time.Nanosecond), 1},
		{"failed poll in read window", "stale", "private poll failure", requestStart.Add(500 * time.Millisecond), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := records[1]
			record.Remote = &CISnapshot{Status: "in_progress", ObservedAt: test.observedAt}
			record.Detail = test.detail
			if err := writeViewObserver(s.Store, record); err != nil {
				t.Fatal(err)
			}
			before := viewFiles(t, s.Store.directory)
			reads, samples := s.Store.RecordReads(), 0
			clock := func() time.Time {
				samples++
				// One native record and two observer records must have completed
				// their strict reads before the evaluation clock advances.
				if got := s.Store.RecordReads() - reads; got != 3 {
					t.Fatalf("clock sampled before both snapshots: %d record reads", got)
				}
				return evaluatedAt
			}
			items, err := (ViewReader{Store: s.Store}).Read(context.Background(), ViewScope{Owner: *owner, Current: owner}, clock)
			if err != nil || len(items) != 3 || samples != 1 {
				t.Fatal(items, err, samples)
			}
			count := 0
			for _, item := range items {
				if item.Recipient.Current && item.Effective {
					count++
				}
				if item.ID == record.ID && item.Health.State != test.state {
					t.Fatal(item.Health)
				}
			}
			if count != test.effectiveCount {
				t.Fatal("current recipient monitoring count", count, test.effectiveCount)
			}
			if !reflect.DeepEqual(before, viewFiles(t, s.Store.directory)) {
				t.Fatal("read modified monitor records")
			}
		})
	}
}

func TestMonitorViewPiRetainsFactsWithoutHealth(t *testing.T) {
	store, p, gate := piOperationFixture(t)
	if _, err := store.ReservePi(context.Background(), gate, gate.generation, p); err != nil {
		t.Fatal(err)
	}
	before := viewFiles(t, store.directory)
	items, err := (ViewReader{Store: store}).Read(context.Background(), ViewScope{PiSession: &p.Owner.Session, PiLead: &p.Owner.Lead}, time.Now)
	if err != nil || len(items) != 1 || !items[0].Recipient.Current || items[0].Health.Supported || items[0].Effective {
		t.Fatal(items, err)
	}
	if !reflect.DeepEqual(before, viewFiles(t, store.directory)) {
		t.Fatal("Pi read changed records")
	}
	foreign := p.Owner.Session
	foreign.Incarnation = strings.Repeat("9", 64)
	items, err = (ViewReader{Store: store}).Read(context.Background(), ViewScope{PiSession: &foreign}, time.Now)
	if err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestMonitorViewProbeTimeoutPreservesRows(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	owner.Provider = "saved-provider"
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	items, err := (ViewReader{Store: s.Store, Native: &viewNativeFixture{op: op, block: true}}).Read(ctx, ViewScope{Owner: *owner, Current: owner}, time.Now)
	if err != nil || len(items) != 1 || items[0].Effective || items[0].Health.State != "unknown" {
		t.Fatal(items, err)
	}
}

func writeViewObserver(store *Store, record ObserverRecord) error {
	path, err := store.observerPath(record.ID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func TestMonitorViewNativePiTerminalParity(t *testing.T) {
	now := time.Now().UTC()
	zero := 0
	report := ReportRequest{Slot: "terminal", Outcome: "passed", ExitStatus: &zero, Conclusion: "success"}
	s, _, req, owner := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.Store.Lock(context.Background(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := AddEvent(tx.Operation, report, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	tx.Close()
	native, err := (ViewReader{Store: s.Store}).Read(context.Background(), ViewScope{Owner: *owner, Current: owner}, viewClock(now))
	if err != nil {
		t.Fatal(err)
	}
	store, p, gate := piOperationFixture(t)
	if err := AddPiEvent(&p, report, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReservePi(context.Background(), gate, gate.generation, p); err != nil {
		t.Fatal(err)
	}
	pi, err := (ViewReader{Store: store}).Read(context.Background(), ViewScope{PiSession: &p.Owner.Session, PiLead: &p.Owner.Lead}, viewClock(now))
	if err != nil || len(pi) != 1 || len(native) != 1 || !reflect.DeepEqual(pi[0].Result, native[0].Result) || pi[0].Notification != native[0].Notification || pi[0].Phase != "terminal" || pi[0].Effective || native[0].Effective {
		t.Fatal(pi, native, err)
	}
}

func TestMonitorViewMultipleAttemptsAndPartialProbe(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	owner.Provider = "saved-provider"
	req = ciRequest(req)
	for attempt := 1; attempt <= 2; attempt++ {
		req.ID = strings.Repeat(fmt.Sprint(attempt+1), 32)
		req.Source.RunAttempt = attempt
		if _, err := s.StartCIObservation(context.Background(), "lead", req); err != nil {
			t.Fatal(err)
		}
	}
	local := StartRequest{ID: strings.Repeat("1", 32), Brief: "Private local check", Source: Source{Kind: "local", Argv: []string{"check"}, Cwd: s.Store.workspace, Revision: "head", InputIdentity: "input", InvocationID: strings.Repeat("1", 32)}}
	op, err := s.Start(context.Background(), "lead", local)
	if err != nil {
		t.Fatal(err)
	}
	before := viewFiles(t, s.Store.directory)
	items, err := (ViewReader{Store: s.Store, Native: &viewNativeFixture{op: op, metadataError: true}}).Read(context.Background(), ViewScope{Owner: *owner, Current: owner}, time.Now)
	if err != nil || len(items) != 3 || items[0].Effective || items[0].Health.State != "unknown" || items[1].Source.RunAttempt != 1 || items[2].Source.RunAttempt != 2 {
		t.Fatal(items, err)
	}
	if !reflect.DeepEqual(before, viewFiles(t, s.Store.directory)) {
		t.Fatal("partial failed read changed files")
	}
}

func TestMonitorViewDetachedAndArchivedHistory(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	req = ciRequest(req)
	r, err := s.StartCIObservation(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	r.Phase = "detached"
	r.Archive = &ArchiveAuthority{Slug: owner.Slug, RootThreadID: owner.RootThreadID, OperationID: strings.Repeat("a", 64), TargetID: "target", Mode: "archive"}
	r.LocalProof = &LocalProof{Kind: "runtime-joined", At: at, Evidence: []string{"joined"}, Detail: "source stopped"}
	if err := writeViewObserver(s.Store, r); err != nil {
		t.Fatal(err)
	}
	items, err := (ViewReader{Store: s.Store}).Read(context.Background(), ViewScope{Owner: *owner, Current: owner}, viewClock(at))
	if err != nil || len(items) != 1 || items[0].Phase != "detached" || items[0].Effective {
		t.Fatal(items, err)
	}
	if phase := launchPhase("running", nil, "archived"); phase != "archived" {
		t.Fatal(phase)
	}
}

func TestMonitorViewReactivatedSameRecipientKeepsIdentity(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	req = ciRequest(req)
	req.ID = strings.Repeat("2", 32)
	record, err := s.StartCIObservation(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	finished := now.Add(-time.Second)
	zero := 0
	record.Remote = &CISnapshot{Status: "in_progress", ObservedAt: now}
	record.Poll = &PollReceipt{ID: strings.Repeat("a", 32), OwnerEpoch: "observer", State: "joined", StartedAt: now.Add(-2 * time.Second), FinishedAt: &finished, ExitStatus: &zero, Handle: "owned"}
	if err := writeViewObserver(s.Store, record); err != nil {
		t.Fatal(err)
	}
	current := *owner
	current.SocketEpoch = "reactivated"
	current.Provider = "new-provider"
	native := &viewNativeFixture{op: op}
	items, err := (ViewReader{Store: s.Store, Native: native}).Read(context.Background(), ViewScope{Owner: *owner, Current: &current}, viewClock(now))
	if err != nil || len(items) != 2 || !items[0].Recipient.Current || items[0].Effective || native.reads != 0 || !items[1].Recipient.Current || !items[1].Effective {
		t.Fatal(items, err)
	}
	for _, state := range []string{"intent", "running"} {
		record.Poll.State = state
		record.Poll.FinishedAt = nil
		record.Poll.ExitStatus = nil
		if state == "intent" {
			record.Poll.Handle = ""
		} else {
			record.Poll.Handle = "owned"
		}
		if err := writeViewObserver(s.Store, record); err != nil {
			t.Fatal(err)
		}
		for _, owned := range []bool{false, true} {
			reader := ViewReader{Store: s.Store, OwnsPoll: func(id string, p PollReceipt) bool { return owned && id == record.ID && p.ID == record.Poll.ID }}
			items, err := reader.Read(context.Background(), ViewScope{Owner: *owner, Current: &current}, viewClock(now))
			if err != nil || items[1].Effective != owned || !items[1].Recipient.Current {
				t.Fatal(items, err)
			}
		}
	}
}

func TestMonitorViewUnknownProviderKeepsRecipientWithoutNativeProbe(t *testing.T) {
	s, _, req, owner := operationFixture(t)
	op, err := s.Start(context.Background(), "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	native := &viewNativeFixture{op: op}
	items, err := (ViewReader{Store: s.Store, Native: native}).Read(context.Background(), ViewScope{Owner: *owner, Current: owner}, time.Now)
	if err != nil || len(items) != 1 || !items[0].Recipient.Current || items[0].Effective || items[0].Health.State != "unknown" || native.reads != 0 {
		t.Fatal(items, err, "unknown provider must not authorize a probe")
	}
}
