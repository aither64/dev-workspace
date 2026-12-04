package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/coder/websocket"
)

func maintenanceIdleHostFixture(t *testing.T, scenario string) (maintenanceControl, maintenance.Operation) {
	t.Helper()
	m, o := maintenanceWorkerFixture(t, false)
	cwd := filepath.Join(m.workspace, "work", "actor")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	socket := threadCommandAppServer(t, func(conn *websocket.Conn) error {
		if err := threadCommandHandshake(conn); err != nil {
			return err
		}
		for {
			r, err := threadCommandReadObject(conn)
			if err != nil {
				return nil
			}
			var result any
			if strings.HasPrefix(scenario, "pause-utility") {
				params, _ := r["params"].(map[string]any)
				if params["threadId"] == "utility-"+strings.Repeat("1", 32) {
					t.Errorf("pause classified independent utility as a child: %v", r["method"])
					return errors.New("utility received child activity/effect request")
				}
			}
			if scenario == "native-unavailable" && r["method"] == "thread/list" || scenario == "loaded-unavailable" && r["method"] == "thread/loaded/list" || scenario == "turn-unavailable" && r["method"] == "thread/turns/list" {
				if err := threadCommandWriteObject(conn, map[string]any{"id": r["id"], "error": map[string]any{"code": -32000, "message": "ambiguous native child ownership PRIVATE-SENTINEL /peer native payload"}}); err != nil {
					return err
				}
				continue
			}
			switch r["method"] {
			case "thread/read":
				metadata := threadCommandFreshMetadata("thread", cwd, filepath.Join(cwd, "rollout.jsonl"))
				if scenario == "cold-empty" || scenario == "final-missing" || scenario == "final-missing-under-successor" {
					metadata["status"] = map[string]any{"type": "notLoaded"}
				}
				result = map[string]any{"thread": metadata}
			case "thread/turns/list":
				turns := []any{map[string]any{"id": "captured", "status": "completed", "completedAt": 101}}
				if scenario == "cold-empty" || scenario == "loaded-empty" || scenario == "final-missing" {
					turns = []any{}
				}
				if scenario == "missing-under-successor" || scenario == "final-missing-under-successor" {
					turns = []any{map[string]any{"id": "successor", "status": "completed", "completedAt": 102}}
				}
				if scenario == "normalized-interrupted" {
					turns = []any{map[string]any{"id": "captured", "status": "interrupted", "completedAt": nil}}
				}
				result = map[string]any{"data": turns}
			case "thread/loaded/list":
				ids := []string{"thread"}
				if strings.HasPrefix(scenario, "pause-utility") {
					ids = append(ids, "utility-"+strings.Repeat("1", 32))
				}
				if scenario == "pause-utility-unknown" {
					ids = append(ids, "unknown")
				}
				if scenario == "owned-child" {
					ids = append(ids, "child")
				}
				if scenario == "unknown-loaded" || scenario == "mixed-blockers" {
					ids = []string{"unowned"}
				}
				if scenario == "cold-empty" || scenario == "final-missing" || scenario == "final-missing-under-successor" {
					ids = []string{}
				}
				result = map[string]any{"data": ids}
			case "thread/list":
				rows := []any{}
				if strings.HasPrefix(scenario, "pause-utility") {
					rows = append(rows, map[string]any{"id": "utility-" + strings.Repeat("1", 32)})
				}
				if scenario == "owned-child" || scenario == "child-ownership" {
					rows = append(rows, map[string]any{"id": "child"})
				}
				result = map[string]any{"data": rows}
			case "thread/items/list", "thread/queue/list":
				result = map[string]any{"data": []any{}}
			default:
				return fmt.Errorf("idle host consumer sent nonpassive request: %s", r["method"])
			}
			if err := threadCommandWriteObject(conn, map[string]any{"id": r["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	for name, content := range map[string]string{
		"plan.md":    "Synthetic idle proof fixture\n",
		"state.md":   "---\nlifecycle: active\n---\n",
		"portal.yml": fmt.Sprintf("schema: 1\nslug: actor\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: thread\n  socket_path: %s\n  client_version: 0.165.0\n", socket),
	} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inc, err := trackingIncarnation(m.workspace, "actor")
	if err != nil {
		t.Fatal(err)
	}
	process, err := processIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	o.CutoverIntent, o.Phase = false, "pausing"
	o.Services = []maintenance.Service{{Workspace: m.workspace, Unit: "source", PID: os.Getpid(), ProcessIdentity: process, Native: exe, Socket: socket, SocketEpoch: epoch}}
	o.Participants = []maintenance.Participant{{Workspace: m.workspace, Slug: "actor", Incarnation: inc, Root: "thread", Thread: "thread", Cwd: cwd, SocketEpoch: epoch, SourceTurn: "captured", NoticeID: controlOperationID, NoticeText: "notice", NoticeAction: "maintenance", NoticeDisposition: "skipped", ContinuationID: controlOperationID, ContinuationDisposition: "suppressed"}}
	if scenario == "cold-empty" {
		o.Participants = []maintenance.Participant{}
	}
	return m, o
}

func TestMaintenanceInventoryRefusesUnknownAndKeepsOwnedChildrenSeparate(t *testing.T) {
	for _, scenario := range []string{"unknown-loaded", "owned-child"} {
		t.Run(scenario, func(t *testing.T) {
			m, o := maintenanceIdleHostFixture(t, scenario)
			err := m.inventory(context.Background(), &o)
			if scenario == "unknown-loaded" {
				if err == nil {
					t.Fatal("unknown loaded writer adopted")
				}
				return
			}
			if err != nil || len(o.Participants) != 0 || len(o.Children) != 1 || o.Children[0].Thread != "child" {
				t.Fatal(o, err)
			}
		})
	}
}

func TestMaintenancePrepareInventoryDiagnosticsAndNoWrites(t *testing.T) {
	for _, scenario := range []struct{ name, reason string }{
		{"unknown-loaded", "prepare-inventory-blocked:unowned-loaded-writer"},
		{"native-unavailable", "prepare-inventory-native-proof-unavailable"},
		{"loaded-unavailable", "prepare-inventory-native-proof-unavailable"},
		{"turn-unavailable", "prepare-inventory-native-proof-unavailable"},
		{"metadata", "prepare-inventory-metadata-unavailable"},
		{"ownership", "prepare-inventory-ownership-ambiguous"},
		{"child-ownership", "prepare-inventory-ownership-ambiguous"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			m, o := maintenanceIdleHostFixture(t, scenario.name)
			m.store.Root = t.TempDir()
			o.Phase, o.SourcesStopped = "prepared", false
			o.CandidatePackage = t.TempDir()
			writeHeldTarget(t, o.CandidatePackage, "1")
			o.Preparation, _ = json.Marshal(map[string]any{"candidatePackage": o.CandidatePackage})
			if scenario.name == "metadata" {
				path := filepath.Join(userstate.WorkspaceDirectory(m.store.Root, "codex-teams", m.workspace), "actor.json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("PRIVATE-SENTINEL"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.name == "ownership" || scenario.name == "child-ownership" {
				path := filepath.Join(m.workspace, "work", "other", "portal.yml")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(filepath.Join(m.workspace, "work", "actor", "portal.yml"))
				if err != nil {
					t.Fatal(err)
				}
				data = []byte(strings.Replace(string(data), "slug: actor", "slug: other", 1))
				if scenario.name == "child-ownership" {
					data = []byte(strings.Replace(string(data), "thread_id: thread", "thread_id: other-thread", 1))
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"plan.md", "state.md"} {
					data, err := os.ReadFile(filepath.Join(m.workspace, "work", "actor", name))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, err := m.worker(context.Background(), maintenance.Request{Schema: 1, Action: "prepare", OperationID: o.OperationID, Operation: &o})
			if err == nil {
				t.Fatal("invalid inventory prepared")
			}
			if got := maintenanceControlFailureReason(err); got != scenario.reason {
				t.Fatalf("reason %q, want %q: %v", got, scenario.reason, err)
			}
			requireNoMaintenancePreparation(t, m, o.OperationID)
		})
	}
}

func TestMaintenancePrepareMixedInventoryBlockersAreBoundedAndDeterministic(t *testing.T) {
	m, o, _, f, _, _ := maintenanceMonitorFixture(t, "mixed-blockers")
	store, err := teamruntime.NewStore(m.store.Root, m.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "actor", "thread", true, func(r *teamruntime.Roster) error {
		r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Index: 0, State: "creating", Model: "gpt-6.1-sol", Effort: "xhigh", Access: "workspace_write", Behavior: "implementer", Purpose: "implementation", Instructions: "Implement assigned work", AddedAt: time.Now().UTC()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := m.store.Load(o.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	mutations := f.mutations
	err = m.inventory(context.Background(), &o)
	want := "prepare-inventory-blocked:monitor-operation-unresolved,retained-member-transition,unowned-loaded-writer"
	if err == nil || !strings.HasPrefix(maintenanceControlFailureReason(err), want+";monitor-stage=") || len(maintenanceControlFailureReason(err)) > 1024 {
		t.Fatalf("lost mixed blocker: %v", err)
	}
	after, err := m.store.Load(o.OperationID)
	if err != nil || !reflect.DeepEqual(before, after) || f.mutations != mutations {
		t.Fatal("inventory changed evidence/effects", err)
	}
	// Every subset has fixed order, no duplicates, and no unrecognized values.
	categories := []string{"monitor-operation-unresolved", "retained-member-transition", "unowned-loaded-writer"}
	for mask := 0; mask < 8; mask++ {
		input, expected := []string{"PRIVATE-SENTINEL"}, []string{}
		for i := 2; i >= 0; i-- {
			if mask&(1<<i) != 0 {
				input = append(input, categories[i], categories[i])
			}
		}
		for i, category := range categories {
			if mask&(1<<i) != 0 {
				expected = append(expected, category)
			}
		}
		want := "prepare-inventory-failed"
		if len(expected) != 0 {
			want = "prepare-inventory-blocked:" + strings.Join(expected, ",")
		}
		if got := maintenanceControlFailureReason(maintenanceInventoryBlockers(input)); got != want {
			t.Fatalf("subset %d: %q, want %q", mask, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(m.store.Root, "maintenance", "startup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("inventory wrote startup", err)
	}
}

// The only native seam is the existing disposable App Server. Provider authority,
// original roster, execution resolver and private operation store are real.
type maintenanceBindingTest struct {
	m                        maintenanceControl
	o                        maintenance.Operation
	state                    codexproviders.State
	authority                session.RuntimeAuthority
	statePath, authorityPath string
	active                   map[string]bool
	loaded                   []string
	children                 []string
	childPages               map[string][]string
	events                   []string
	reply                    func(*websocket.Conn, map[string]any) bool
	mu                       sync.Mutex
}

func maintenanceBindingFixture(t *testing.T, active bool) *maintenanceBindingTest {
	t.Helper()
	f := &maintenanceBindingTest{active: map[string]bool{"current-root": active, "current-member": active}, loaded: []string{"origin-root", "origin-member", "current-root", "current-member"}}
	f.m, f.o = maintenanceWorkerFixture(t, false)
	cwd := filepath.Join(f.m.workspace, "work", "actor")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	socket := threadCommandAppServer(t, func(c *websocket.Conn) error {
		if err := threadCommandHandshake(c); err != nil {
			return err
		}
		for {
			r, err := threadCommandReadObject(c)
			if err != nil {
				return nil
			}
			if f.reply != nil && !f.reply(c, r) {
				continue
			}
			p, _ := r["params"].(map[string]any)
			thread, _ := p["threadId"].(string)
			f.mu.Lock()
			var result any
			switch r["method"] {
			case "thread/loaded/list":
				result = map[string]any{"data": f.loaded}
			case "thread/list":
				rows := []any{}
				ids := f.children
				if f.childPages != nil {
					ids = f.childPages[fmt.Sprint(p["ancestorThreadId"])]
				}
				for _, id := range ids {
					if id == p["ancestorThreadId"] {
						continue
					}
					rows = append(rows, map[string]any{"id": id})
				}
				result = map[string]any{"data": rows}
			case "thread/read", "thread/resume":
				row := threadCommandFreshMetadata(thread, cwd, filepath.Join(cwd, "rollout.jsonl"))
				if f.active[thread] {
					row["status"] = map[string]any{"type": "active"}
				}
				result = map[string]any{"thread": row}
			case "thread/turns/list":
				status := "completed"
				if f.active[thread] {
					status = "inProgress"
				}
				result = map[string]any{"data": []any{map[string]any{"id": "turn-" + thread, "status": status, "completedAt": 101}}}
			case "thread/items/list", "thread/queue/list":
				result = map[string]any{"data": []any{}}
			case "turn/steer":
				f.events = append(f.events, "steer:"+thread+":"+fmt.Sprint(p["expectedTurnId"]))
				f.active[thread] = false
				result = map[string]any{"turnId": "turn-" + thread}
			case "turn/interrupt":
				f.events = append(f.events, "interrupt:"+thread)
				f.active[thread] = false
				result = map[string]any{}
			case "turn/start":
				f.events = append(f.events, "send:"+thread+":"+fmt.Sprint(p["clientUserMessageId"]))
				result = map[string]any{"turn": map[string]any{"id": "resume-" + thread, "status": "inProgress"}}
			default:
				f.mu.Unlock()
				return fmt.Errorf("unexpected bound maintenance RPC %s", r["method"])
			}
			f.mu.Unlock()
			if err := threadCommandWriteObject(c, map[string]any{"id": r["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	for name, body := range map[string]string{
		"portal.yml": fmt.Sprintf("schema: 7\nslug: actor\nrepositories: []\ncodex:\n  thread_id: origin-root\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 4\n  binding_origin_schema: 1\n", socket),
		"state.md":   "---\nlifecycle: active\n---\n", "plan.md": "Bound maintenance fixture\n",
	} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := teamruntime.NewStore(f.m.store.Root, f.m.workspace)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), "actor", "origin-root", true, func(r *teamruntime.Roster) error {
		r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: "origin-member", State: "ready", AddedAt: time.Now().UTC(), Behavior: "implementer", Access: "workspace_write"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog := filepath.Join(f.m.store.Root, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"Source","kind":"subscription"},{"id":"pool","label":"Target","kind":"codex-lb","baseURL":"https://pool.invalid/v1","tokenFile":"/private/token"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	incarnation := strings.Repeat("a", 64)
	key := codexproviders.BindingKey{Workspace: f.m.workspace, Slug: "actor", RootThreadID: "origin-root", Member: "implementer0", OriginalThreadID: "origin-member", Incarnation: incarnation}
	op := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	f.state = codexproviders.State{Schema: 4, Workspace: filepath.Base(filepath.Dir(socket)), Root: f.m.workspace, Socket: socket, Active: "openai", BindingRevision: 2,
		Workers: map[string]codexproviders.WorkerSelection{codexproviders.WorkerSelectionID(key): {Key: key, Provider: "pool"}},
		Bindings: map[string]codexproviders.SessionBinding{"actor": {RootThreadID: "origin-root", Incarnation: incarnation, Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{
			"origin-root":   {Member: "lead", ThreadID: "current-root", Provider: "openai", OperationID: op, EvidenceDigest: strings.Repeat("c", 64)},
			"origin-member": {Member: "implementer0", ThreadID: "current-member", Provider: "pool", OperationID: op, EvidenceDigest: strings.Repeat("c", 64)},
		}}}}
	f.statePath, err = codexproviders.StatePath(f.m.store.Root, f.state.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	f.authorityPath = filepath.Join(filepath.Dir(socket), "authority", "actor.json")
	f.authority = session.RuntimeAuthority{Schema: 4, State: "ready", Slug: "actor", Workspace: f.m.workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: incarnation, CodexThreadID: "origin-root", CodexActiveThreadID: "current-root", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
	f.writeBinding(t)
	epoch, err := session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := processIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	f.o.CutoverIntent, f.o.SourcesStopped, f.o.Phase = false, false, "prepared"
	f.o.Preparation = json.RawMessage(`{"pauseTimeout":90}`)
	f.o.Services = []maintenance.Service{{Workspace: f.m.workspace, Unit: "source", PID: os.Getpid(), ProcessIdentity: identity, Native: exe, Socket: socket, SocketEpoch: epoch}}
	return f
}
func (f *maintenanceBindingTest) writeBinding(t *testing.T) {
	t.Helper()
	for path, value := range map[string]any{f.statePath: f.state, f.authorityPath: f.authority} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
func (f *maintenanceBindingTest) capture(t *testing.T) {
	t.Helper()
	if err := f.m.inventory(context.Background(), &f.o); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error { *o = f.o; return nil }); err != nil {
		t.Fatal(err)
	}
}
func TestMaintenanceBoundInventoryAndCurrentEffects(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprint(active), func(t *testing.T) {
			f := maintenanceBindingFixture(t, active)
			f.capture(t)
			if len(f.o.Participants) != map[bool]int{false: 0, true: 2}[active] {
				t.Fatal(f.o.Participants)
			}
			if !active {
				return
			}
			for _, p := range f.o.Participants {
				if p.Root != "origin-root" || p.Binding == nil || p.Thread != p.Binding.Current.ThreadID || p.SourceTurn != "turn-"+p.Thread {
					t.Fatal(p)
				}
				if p.Member == "implementer0" && p.Binding.Current.Provider != "pool" {
					t.Fatal("mixed provider lost", p)
				}
			}
			if _, err := f.m.pause(context.Background(), f.o.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error { o.CancelRequested = true; return nil }); err != nil {
				t.Fatal(err)
			}
			if _, err := f.m.continueParticipants(context.Background(), f.o.OperationID); err != nil {
				t.Fatal(err)
			}
			log := fmt.Sprint(f.events)
			if !strings.Contains(log, "steer:current-root:turn-current-root") || !strings.Contains(log, "steer:current-member:turn-current-member") || strings.Contains(log, "origin-") {
				t.Fatal(log)
			}
			before := len(f.events)
			if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error {
				o.ContinuationsSettled = false
				for i := range o.Participants {
					o.Participants[i].ContinuationDisposition = "unknown"
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.m.continueParticipants(context.Background(), f.o.OperationID); err != nil || len(f.events) != before {
				t.Fatal("receipt recovery replayed", err, f.events)
			}
			recovery := session.RecoveryStore{Root: f.m.store.Root, Workspace: f.m.workspace}
			record, err := recovery.Load("actor")
			if err != nil || record.ThreadID != "origin-root" || !slices.Contains(record.ActiveThreads, "current-root") || !slices.Contains(record.ActiveThreads, "current-member") {
				t.Fatal(record, err)
			}
		})
	}
}
func TestMaintenanceBoundInventoryRefusesUnknownOrActiveOrigin(t *testing.T) {
	for _, fault := range []string{"unknown", "active-origin", "duplicate", "unfinished"} {
		t.Run(fault, func(t *testing.T) {
			f := maintenanceBindingFixture(t, false)
			switch fault {
			case "unknown":
				f.loaded = append(f.loaded, "foreign")
			case "active-origin":
				f.active["origin-member"] = true
			case "duplicate":
				b := f.state.Bindings["actor"]
				v := b.Conversations["origin-member"]
				v.ThreadID = "current-root"
				b.Conversations["origin-member"] = v
				f.state.Bindings["actor"] = b
				f.writeBinding(t)
			case "unfinished":
				f.state.Operation = &codexproviders.Operation{ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Target: "pool", CatalogDigest: strings.Repeat("d", 64), Strategy: "fork-v1", Phase: "waiting", Stage: "waiting", Sessions: []string{"actor"}, Roots: map[string]string{"actor": "origin-root"}, Blockers: []string{}, CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z"}
				f.writeBinding(t)
			}
			if err := f.m.inventory(context.Background(), &f.o); err == nil {
				t.Fatal("invalid ownership admitted")
			}
			if len(f.events) != 0 {
				t.Fatal(f.events)
			}
		})
	}
}
func TestMaintenanceFrozenBindingRefusesDriftBeforeEffects(t *testing.T) {
	for _, fault := range []string{"revision", "provider", "target", "incarnation", "removed", "retiring", "tracking", "socket", "missing-proof"} {
		t.Run(fault, func(t *testing.T) {
			f := maintenanceBindingFixture(t, true)
			f.capture(t)
			p := f.o.Participants[0]
			for _, actor := range f.o.Participants {
				if actor.Member == "implementer0" {
					p = actor
				}
			}
			b := f.state.Bindings["actor"]
			v := b.Conversations["origin-member"]
			switch fault {
			case "revision":
				b.Revision++
				f.state.BindingRevision++
				f.authority.CodexBindingRevision++
			case "provider":
				v.Provider = "openai"
				delete(f.state.Workers, codexproviders.WorkerSelectionID(p.Binding.Current.Key))
			case "target":
				v.ThreadID = "later-member"
			case "incarnation":
				b.Incarnation = strings.Repeat("e", 64)
				f.authority.TmuxIdentity = b.Incarnation
			case "removed", "retiring":
				store, _ := teamruntime.NewStore(f.m.store.Root, f.m.workspace)
				_, err := store.Update(context.Background(), "actor", "origin-root", false, func(r *teamruntime.Roster) error {
					if fault == "removed" {
						r.Members = nil
					} else {
						r.Members[0].RetireIntent = "remove"
						r.Members[0].ProjectID = "11111111-1111-4111-8111-111111111111"
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			case "tracking":
				p.Incarnation = "another-inode"
			case "socket":
				p.Binding.Current.Socket = "/other/app-server.sock"
			case "missing-proof":
				p.Binding = nil
			}
			b.Conversations["origin-member"] = v
			f.state.Bindings["actor"] = b
			f.writeBinding(t)
			if err := f.m.identity(context.Background(), f.o, p); err == nil {
				t.Fatal("drift accepted")
			}
			if fault != "tracking" && fault != "socket" && fault != "missing-proof" {
				if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error {
					o.CancelRequested = true
					o.Participants = []maintenance.Participant{p}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.m.continueParticipants(context.Background(), f.o.OperationID); err == nil {
					t.Fatal("drift recovery retargeted")
				}
			}
			if len(f.events) != 0 {
				t.Fatal(f.events)
			}
		})
	}
}

func TestMaintenanceBoundIdleMemberNeverBecomesInterruptedChild(t *testing.T) {
	f := maintenanceBindingFixture(t, true)
	f.active["current-member"] = false
	f.children = []string{"current-member"}
	f.capture(t)
	if len(f.o.Participants) != 1 || f.o.Participants[0].Thread != "current-root" {
		t.Fatal(f.o.Participants)
	}
	if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error { o.PauseDeadline = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.pause(context.Background(), f.o.OperationID); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.events) != "[interrupt:current-root]" {
		t.Fatal(f.events)
	}
}
func TestMaintenanceBoundAncestryUnionAndPause(t *testing.T) {
	f := maintenanceBindingFixture(t, true)
	f.childPages = map[string][]string{
		"origin-root":  {"origin-child", "shared-child", "origin-member"},
		"current-root": {"current-child", "shared-child", "current-member"},
	}
	f.loaded = append(f.loaded, "origin-child", "shared-child", "current-child")
	f.capture(t)
	expected := []maintenance.Child{
		{Workspace: f.m.workspace, Parent: "current-root", Thread: "current-child"},
		{Workspace: f.m.workspace, Parent: "current-root", Thread: "origin-child"},
		{Workspace: f.m.workspace, Parent: "current-root", Thread: "shared-child"},
	}
	if !reflect.DeepEqual(f.o.Children, expected) {
		t.Fatal("ancestry union or dedup changed", f.o.Children)
	}
	// A child created after capture uses the same original anchor at pause time.
	f.childPages["origin-root"] = append(f.childPages["origin-root"], "late-child")
	f.loaded = append(f.loaded, "late-child")
	f.active["late-child"] = true
	if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error { o.PauseDeadline = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.pause(context.Background(), f.o.OperationID); err != nil {
		t.Fatal(err)
	}
	got := append([]string(nil), f.events...)
	slices.Sort(got)
	want := []string{"interrupt:current-member", "interrupt:current-root", "interrupt:late-child"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("pause changed frozen targets or missed original child", got)
	}
}

func TestMaintenanceBoundAncestryPriorityAndAmbiguity(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		t.Run(fmt.Sprint(ambiguous), func(t *testing.T) {
			f := maintenanceBindingFixture(t, false)
			f.childPages = map[string][]string{
				"origin-root":  {"child", "utility", "origin-member", "current-member"},
				"current-root": {"child"},
			}
			if ambiguous {
				f.childPages["origin-member"] = []string{"child"}
			}
			actors := map[string]maintenance.Participant{}
			for _, identity := range []struct{ member, thread string }{{"", "origin-root"}, {"implementer0", "origin-member"}} {
				inc, _ := trackingIncarnation(f.m.workspace, "actor")
				actor, err := f.m.captureParticipant(maintenance.Participant{Workspace: f.m.workspace, Slug: "actor", Root: "origin-root", Thread: identity.thread, Member: identity.member, Incarnation: inc}, f.o.Services[0])
				if err != nil {
					t.Fatal(err)
				}
				actors[actor.Thread] = actor
			}
			client := f.m.client(f.o, maintenance.Participant{Workspace: f.m.workspace})
			defer client.Close()
			children, err := maintenanceChildren(context.Background(), client, actors, map[string]bool{"utility": true})
			if ambiguous {
				if err == nil || err.Error() != "ambiguous native child ownership" {
					t.Fatal(children, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(children, []maintenance.Child{{Parent: "current-root", Thread: "child"}}) {
				t.Fatal("independent actor/utility lost priority", children, err)
			}
			if len(f.events) != 0 {
				t.Fatal("discovery emitted native effects", f.events)
			}
		})
	}
}

func TestMaintenanceBoundTerminalSyncKeepsOriginalRootAndLeadStop(t *testing.T) {
	for _, mode := range []string{"active", "idle", "stopped", "drift"} {
		t.Run(mode, func(t *testing.T) {
			f := maintenanceBindingFixture(t, mode != "idle")
			f.capture(t)
			selected := t.TempDir()
			if err := os.Symlink(selected, f.m.store.Profile); err != nil {
				t.Fatal(err)
			}
			inc, _ := trackingIncarnation(f.m.workspace, "actor")
			if _, err := f.m.store.Update(context.Background(), f.o.OperationID, 0, func(o *maintenance.Operation) error {
				o.SourcePackage = selected
				o.CancelRequested = true
				o.WorkerInvocation = "owner"
				o.ContinuationsSettled = true
				o.NoticeCleanupComplete = true
				o.TerminalIntents = []maintenance.TerminalIntent{{Workspace: f.m.workspace, Slug: "actor", Root: "origin-root", Incarnation: inc}}
				for i := range o.Participants {
					o.Participants[i].ContinuationDisposition = "suppressed"
					o.Participants[i].NoticeDisposition = "skipped"
					if mode == "stopped" && o.Participants[i].Member == "" {
						o.Participants[i].StopRevision = 1
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := (maintenance.Controller{Store: f.m.store, WorkerInvocation: "owner"}).BeginRestoration(context.Background(), f.o.OperationID, maintenance.RestorationIntent{Outcome: "cancelled", Package: selected, ProfileToken: f.o.SourceProfileToken}); err != nil {
				t.Fatal(err)
			}
			recovery := session.RecoveryStore{Root: f.m.store.Root, Workspace: f.m.workspace}
			if err := recovery.Set(context.Background(), "actor", "origin-root", f.state.Socket, true, false); err != nil {
				t.Fatal(err)
			}
			if mode == "drift" {
				b := f.state.Bindings["actor"]
				b.Revision++
				f.state.Bindings["actor"] = b
				f.state.BindingRevision++
				f.authority.CodexBindingRevision++
				f.writeBinding(t)
			}
			f.m.invocation = "owner"
			response, err := f.m.terminalSync(context.Background(), maintenance.Request{Schema: 1, OperationID: f.o.OperationID, Invocation: "owner", Slug: "actor", ThreadID: "origin-root"})
			if mode == "drift" {
				if err == nil {
					t.Fatal("terminal followed drift")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			record, err := recovery.Load("actor")
			if err != nil || record.ThreadID != "origin-root" {
				t.Fatal(record, err)
			}
			if mode == "stopped" {
				if response.Status != "terminal-sync-suppressed" || slices.Contains(record.ActiveThreads, "current-root") {
					t.Fatal(response, record)
				}
			} else if response.Status != "terminal-sync-admitted" || !slices.Contains(record.ActiveThreads, "current-root") {
				t.Fatal(response, record)
			}
		})
	}
}
func TestMaintenanceBoundDestinationIdentityKeepsFrozenRoute(t *testing.T) {
	f := maintenanceBindingFixture(t, true)
	f.capture(t)
	selected := t.TempDir()
	if err := os.Symlink(selected, f.m.store.Profile); err != nil {
		t.Fatal(err)
	}
	native, _ := os.Readlink("/proc/self/exe")
	marker, _ := json.Marshal(map[string]any{"launch": map[string]string{"codex_path": native}})
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.state.Socket), "registration.json"), marker, 0600); err != nil {
		t.Fatal(err)
	}
	o := f.o
	o.ActivationPackage = selected
	o.ActivationNative = native
	service := o.Services[0]
	service.DestinationEpoch = service.SocketEpoch
	service.SocketEpoch = "old-epoch"
	service.DestinationPID, service.DestinationProcessIdentity, service.DestinationNative = service.PID, service.ProcessIdentity, service.Native
	o.Services[0] = service
	p := o.Participants[0]
	p.SocketEpoch = "old-epoch"
	if epoch, err := f.m.destinationIdentity(o, p); err != nil || epoch != service.DestinationEpoch {
		t.Fatal(epoch, err)
	}
	b := f.state.Bindings["actor"]
	b.Revision++
	f.state.Bindings["actor"] = b
	f.state.BindingRevision++
	f.authority.CodexBindingRevision++
	f.writeBinding(t)
	if _, err := f.m.destinationIdentity(o, p); err == nil {
		t.Fatal("destination rewrote frozen proof")
	}
}

func TestMaintenanceIdlePreparationBridge(t *testing.T) {
	for _, mode := range []string{"idle", "origin-idle-child", "origin-active-child", "participant", "child", "unknown", "binding", "source", "executor", "token", "claim", "preparation", "partial", "startup", "active", "action"} {
		t.Run(mode, func(t *testing.T) {
			f := maintenanceBindingFixture(t, false)
			// Only the disposable fixture's initially created journal is removed.
			if err := os.RemoveAll(filepath.Join(f.m.store.Root, "maintenance")); err != nil {
				t.Fatal(err)
			}
			f.o.SourcePackage = filepath.Join(f.m.store.Root, "source-package")
			legacy := os.Getenv("MAINTENANCE_LEGACY_PACKAGE")
			accepted := mode == "idle" || mode == "origin-idle-child"
			if accepted && legacy != "" {
				f.o.SourcePackage = legacy
			}
			f.o.CandidatePackage = filepath.Join(f.m.store.Root, "candidate-package")
			writeHeldTarget(t, f.o.CandidatePackage, `1`)
			if err := os.MkdirAll(f.o.SourcePackage, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.o.SourcePackage, f.m.store.Profile); err != nil {
				t.Fatal(err)
			}
			prepared := map[string]any{"pauseTimeout": 90, "source": f.m.workspace, "sourcePackage": f.o.SourcePackage, "candidatePackage": f.o.CandidatePackage, "profileToken": f.o.SourceProfileToken, "plansDigest": f.o.PlansDigest, "switchOperationId": f.o.OperationID, "coordinationEnvironment": map[string]string{"DEV_WORKSPACE_CLAIM_ID": controlOperationID, "DEV_SESSION_SLUG": "actor", "DEV_SESSION_WORKSPACE": f.m.workspace}}
			source, executor := f.o.SourcePackage, f.o.CandidatePackage
			action := "prepare"
			switch mode {
			case "origin-idle-child", "origin-active-child":
				f.childPages = map[string][]string{"origin-root": {"origin-child"}}
				f.loaded = append(f.loaded, "origin-child")
				f.active["origin-child"] = mode == "origin-active-child"
			case "participant":
				f.active["current-member"] = true
			case "child":
				// Unknown active descendants are tested through the same ancestry seam
				// with only the lead retained, avoiding ambiguous parent ownership.
				roster, _ := teamruntime.NewStore(f.m.store.Root, f.m.workspace)
				_, err := roster.Update(context.Background(), "actor", "origin-root", false, func(r *teamruntime.Roster) error { r.Members = nil; return nil })
				if err != nil {
					t.Fatal(err)
				}
				f.children = []string{"child"}
				f.active["child"] = true
				f.loaded = []string{"current-root", "origin-root", "child"}
			case "unknown":
				f.loaded = append(f.loaded, "foreign")
			case "binding":
				delete(f.state.Bindings, "actor")
				f.writeBinding(t)
			case "source":
				source = f.m.workspace
			case "executor":
				executor = f.m.workspace
			case "token":
				prepared["profileToken"] = "changed"
			case "claim":
				prepared["coordinationEnvironment"] = map[string]string{}
			case "preparation":
				prepared["switchOperationId"] = maintenanceUUID("changed")
			case "partial":
				if err := os.MkdirAll(filepath.Dir(f.m.store.Path(f.o.OperationID)), 0700); err != nil {
					t.Fatal(err)
				}
			case "startup":
				if err := f.m.store.StageStartup(context.Background(), maintenanceUUID("startup"), f.o.CandidatePackage, "token", true); err != nil {
					t.Fatal(err)
				}
			case "active":
				other := f.o
				other.OperationID = maintenanceUUID("active")
				other.Participants = []maintenance.Participant{}
				if err := f.m.store.Create(context.Background(), other); err != nil {
					t.Fatal(err)
				}
			case "action":
				action = "inspect"
			}
			f.o.Preparation, _ = json.Marshal(prepared)
			request := maintenance.Request{Schema: 1, Action: action, OperationID: f.o.OperationID, Operation: &f.o}
			err := maintenanceIdlePreparation(f.m.store, request, source, executor)
			if err == nil {
				if accepted {
					// Run the actual command routing seam from the candidate's bin
					// directory, with this test executable as its disposable control.
					bin := filepath.Join(executor, "bin")
					if err := os.MkdirAll(bin, 0700); err != nil {
						t.Fatal(err)
					}
					binary, err := os.Executable()
					if err != nil {
						t.Fatal(err)
					}
					linked := filepath.Join(bin, "controller")
					if err := os.Link(binary, linked); err != nil {
						t.Fatal(err)
					}
					if legacy == "" {
						if err := os.MkdirAll(filepath.Join(source, "bin"), 0700); err != nil {
							t.Fatal(err)
						}
						for _, name := range []string{"workspace-portal", "workspace-host"} {
							if err := os.WriteFile(filepath.Join(source, "bin", name), []byte("#!/bin/sh\nexit 64\n"), 0700); err != nil {
								t.Fatal(err)
							}
						}
					}
					raw, _ := json.Marshal(request)
					command := exec.Command(linked, "-test.run=^TestStartupControlTransportHelper$", "--", "maintenance-control", "--user-state-root", f.m.store.Root, "--host-profile", f.m.store.Profile, "--workspace", f.m.workspace, "--worker", "--repair-idle-preparation-source", source)
					command.Env = append(os.Environ(), "STARTUP_CONTROL_TRANSPORT_HELPER=1")
					command.Stdin = bytes.NewReader(raw)
					output, callErr := command.CombinedOutput()
					var response maintenance.Response
					if callErr != nil || json.Unmarshal(output, &response) != nil || response.Status != "prepared" {
						t.Fatalf("candidate prepare routing refused: %s %v", output, callErr)
					}
				} else {
					f.m.idlePreparation = true
					_, err = f.m.worker(context.Background(), request)
				}
			}
			if !accepted {
				if err == nil {
					t.Fatal("unsafe bridge accepted", mode)
				}
				if _, err := os.Stat(f.m.store.Path(f.o.OperationID)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refusal created operation", err)
				}
				if len(f.events) != 0 {
					t.Fatal("refusal sent native effect", f.events)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			saved, err := f.m.store.Load(f.o.OperationID)
			if err != nil || len(saved.Participants) != 0 || saved.SourcePackage != source || string(saved.Preparation) != string(f.o.Preparation) {
				t.Fatal(saved, err)
			}
			if mode == "origin-idle-child" && !reflect.DeepEqual(saved.Children, []maintenance.Child{{Workspace: f.m.workspace, Parent: "current-root", Thread: "origin-child"}}) {
				t.Fatal("original child ownership lost", saved.Children)
			}
			encoded, _ := os.ReadFile(f.m.store.Path(f.o.OperationID))
			if bytes.Contains(encoded, []byte(`"binding"`)) {
				t.Fatal("new proof escaped idle bridge")
			}
			if err := maintenanceIdlePreparation(f.m.store, request, source, executor); err == nil {
				t.Fatal("bridge reused after Create")
			}
			if err := maintenance.RequireAdmission(f.m.store.Root, f.m.store.Profile, f.m.workspace); err == nil {
				t.Fatal("created operation did not fence work")
			}
			if legacy != "" {
				for _, action := range []string{"status", "active", "worker-claim", "source-current", "pause", "writers-drained", "stop-intent", "cancel"} {
					request := maintenance.Request{Schema: 1, Action: action, OperationID: saved.OperationID, Invocation: "legacy-fixture", Operation: &saved}
					raw, _ := json.Marshal(request)
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					args := []string{"maintenance-control", "--user-state-root", f.m.store.Root, "--host-profile", f.m.store.Profile, "--workspace", f.m.workspace}
					if action != "status" && action != "cancel" {
						args = append(args, "--worker")
					}
					command := exec.CommandContext(ctx, filepath.Join(legacy, "bin/workspace-portal"), args...)
					command.Stdin = bytes.NewReader(raw)
					output, err := command.CombinedOutput()
					cancel()
					var response maintenance.Response
					if err != nil || json.Unmarshal(output, &response) != nil || response.Status == "refused" {
						t.Fatalf("retained owner %s refused: %s %v", action, output, err)
					}
				}
				// The effectful cutover belongs to Ruby and is never executed by this test.
				if len(f.events) != 0 {
					t.Fatal("legacy empty participant worker emitted effects", f.events)
				}
				return
			}
			if _, err := (maintenance.Controller{Store: f.m.store}).Cancel(context.Background(), saved.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.m.pause(context.Background(), saved.OperationID); err != nil {
				t.Fatal(err)
			}
			if len(f.events) != 0 {
				t.Fatal("empty bridge emitted participant effects", f.events)
			}
		})
	}
}
