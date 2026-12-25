package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func testSpace(t *testing.T) Space {
	return Space{Root: t.TempDir(), Workspace: t.TempDir(), Slug: "test-session", Scope: "original", Actor: "lead", Owners: []string{"lead", "builder", "reviewer"}}
}

func run(t *testing.T, s Space, request string) Result {
	t.Helper()
	r, err := Decode([]byte(request))
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Run(t.Context(), r)
	if err != nil {
		t.Fatal(request, err)
	}
	return out
}

func reject(t *testing.T, s Space, request string) {
	t.Helper()
	r, err := Decode([]byte(request))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(t.Context(), r); err == nil {
		t.Fatalf("accepted %s", request)
	}
}

func TestSessionTasksWorkflow(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","kind":"milestone","title":"Release","description":"Users can submit reports"}`)
	run(t, s, `{"action":"create","kind":"bug","title":"Fix reports","owner":"builder","milestone":1}`)
	run(t, s, `{"action":"create","title":"Review","owner":"reviewer","depends":[2],"milestone":1}`)
	reject(t, s, `{"action":"update","id":2,"version":1,"depends":[3]}`)
	reject(t, s, `{"action":"update","id":3,"version":1,"status":"done"}`)
	reject(t, s, `{"action":"create","title":"Spoof","owner":"former"}`)
	reject(t, s, `{"action":"create","title":"Unknown","milestone":2}`)
	if out := run(t, s, `{"action":"list","owner":"reviewer","milestone":1}`); len(out.Items) != 1 || out.Items[0].Waiting[0] != 2 {
		t.Fatal(out)
	}
	s.Actor = "builder"
	reject(t, s, `{"action":"update","id":3,"version":1,"status":"doing"}`)
	reject(t, s, `{"action":"update","id":2,"version":1,"owner":"reviewer"}`)
	reject(t, s, `{"action":"update","id":2,"version":1,"status":"done"}`)
	run(t, s, `{"action":"update","id":2,"version":1,"status":"review","note":"Ready for review"}`)
	s.Actor = "lead"
	run(t, s, `{"action":"update","id":2,"version":2,"status":"done"}`)
	if out := run(t, s, `{"action":"get","id":3}`); len(out.Items[0].Waiting) != 0 {
		t.Fatal(out)
	}
	if out := run(t, s, `{"action":"get","id":2}`); len(out.History) != 3 || out.History[1].Actor != "builder" || out.History[1].Note != "Ready for review" {
		t.Fatal(out)
	}
	s.ReadOnly = true
	reject(t, s, `{"action":"create","title":"new"}`)
	if len(run(t, s, `{"action":"list"}`).Items) != 3 {
		t.Fatal("missing archived items")
	}
}

func TestSessionTasksDelivery(t *testing.T) {
	s := testSpace(t)
	calls := 0
	s.Send = func(ctx context.Context, slug, owner, id, text string) error {
		calls++
		if slug != s.Slug || owner != "builder" || id == "" || !strings.Contains(text, "Fix reports") || !strings.Contains(text, reference(1)) {
			t.Fatal("incorrect delivery", slug, owner, id, text)
		}
		saved := run(t, s, `{"action":"get","id":1}`).Items[0]
		if saved.MessageID != id || saved.Delivery != "unknown" {
			t.Fatal("send preceded commit")
		}
		if calls == 1 {
			return errors.New("lost reply")
		}
		return nil
	}
	reject(t, s, `{"action":"send","title":"Fix reports","owner":"builder"}`)
	if len(run(t, s, `{"action":"list"}`).Items) != 0 {
		t.Fatal("failed dispatch created an item")
	}
	run(t, s, `{"action":"create","title":"Fix reports","owner":"builder"}`)
	if calls != 0 {
		t.Fatal("assignment sent without request")
	}
	reject(t, s, `{"action":"send","id":1,"version":1,"status":"blocked"}`)
	out := run(t, s, `{"action":"send","id":1,"version":1}`)
	if out.Items[0].Delivery != "unknown" {
		t.Fatal(out)
	}
	reject(t, s, `{"action":"send","id":1,"version":1}`)
	if calls != 1 {
		t.Fatal("replayed delivery")
	}
	out = run(t, s, `{"action":"send","id":1,"version":2}`)
	if out.Items[0].Delivery != "sent" || calls != 2 {
		t.Fatal(out)
	}
	s.NotifyVia = "room"
	reject(t, s, `{"action":"send","id":1,"version":4}`)
	if calls != 2 {
		t.Fatal("dispatched outside team room")
	}
}

func TestSessionTasksConcurrentEditAndVersion(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","title":"Fix reports"}`)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.Run(t.Context(), Request{Action: "update", ID: 1, Version: 1, Note: "progress"})
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if !(a == nil && errors.Is(b, ErrConflict) || b == nil && errors.Is(a, ErrConflict)) {
		t.Fatal(a, b)
	}
	db, err := open(t.Context(), s.Root, s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version=9"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reject(t, s, `{"action":"list"}`)
}

func TestSessionTasksIsolation(t *testing.T) {
	c := Caller{AuthorityDir: t.TempDir(), Root: t.TempDir(), Workspace: t.TempDir(), Slug: "one", Actor: "operator"}
	if err := os.Chmod(c.AuthorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	fixture := func(slug, root string) {
		dir := filepath.Join(c.Workspace, "work", slug)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"portal.yml": "schema: 1\nslug: " + slug + "\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: " + root + "\n", "plan.md": "Plan", "state.md": "---\nlifecycle: active\n---\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fixture("one", "original")
	fixture("two", "fork")
	create := Request{Action: "create", Title: ptr("Private")}
	original, err := c.Execute(t.Context(), create, "")
	if err != nil {
		t.Fatal(err)
	}
	native := c
	native.Actor, native.Identity, native.CodexThread = "lead", "original", "retired"
	if _, err := native.Execute(t.Context(), create, ""); !errors.Is(err, ErrDenied) {
		t.Fatal("accepted replaced thread", err)
	}
	lock, err := session.LockRuntimeExclusive(c.AuthorityDir, c.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Execute(t.Context(), create, ""); !errors.Is(err, ErrDenied) {
		t.Fatal("write during lifecycle", err)
	}
	lock.Close()
	c.Slug = "two"
	if current, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || len(current.Items) != 0 {
		t.Fatal(current, err)
	}
	if peer, err := c.Execute(t.Context(), Request{Action: "list", Session: "one"}, ""); err != nil || !peer.ReadOnly || len(peer.Items) != 1 {
		t.Fatal(peer, err)
	}
	create.Session = "one"
	if _, err := c.Execute(t.Context(), create, ""); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	c.Slug = "one"
	if err := os.Mkdir(filepath.Join(c.Workspace, "archive"), 0700); err != nil {
		t.Fatal(err)
	}
	active, archive := filepath.Join(c.Workspace, "work", "one"), filepath.Join(c.Workspace, "archive", "one")
	if err := os.WriteFile(filepath.Join(active, "state.md"), []byte("---\nlifecycle: archived\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(active, "portal.yml")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, append(data, []byte("finalized_at: '2026-12-22T00:00:00Z'\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(active, archive); err != nil {
		t.Fatal(err)
	}
	if past, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || !past.ReadOnly || len(past.Items) != 1 {
		t.Fatal(past, err)
	}
	if err := os.Rename(archive, active); err != nil {
		t.Fatal(err)
	}
	fixture("one", "original")
	if now, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || now.ReadOnly || len(now.Items) != 1 {
		t.Fatal(now, err)
	}
	fixture("one", "replacement")
	if _, err := c.Execute(t.Context(), create, original.Scope); !errors.Is(err, ErrScopeChanged) {
		t.Fatal(err)
	}
	if now, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || len(now.Items) != 0 {
		t.Fatal(now, err)
	}
	if err := Delete(t.Context(), c.Root, c.Workspace, "one"); err != nil {
		t.Fatal(err)
	}
	fixture("one", "original")
	if now, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || len(now.Items) != 0 {
		t.Fatal(now, err)
	}
}

func threadlessCaller(t *testing.T) Caller {
	c := Caller{Workspace: t.TempDir(), Root: t.TempDir(), Slug: "large", Actor: "operator", AuthorityDir: t.TempDir()}
	if err := os.Chmod(c.AuthorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Workspace, "work", c.Slug)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"portal.yml": "schema: 1\nslug: large\nrepositories: []\nartifacts: []\n", "state.md": "---\nlifecycle: active\n---\n", "plan.md": "Plan"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestSessionTasksRetainedCreation(t *testing.T) {
	c := threadlessCaller(t)
	if _, err := c.Execute(t.Context(), Request{Action: "create", Title: ptr("Review"), Note: "Preserve"}, ""); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(c.Workspace, "work", c.Slug, "portal.yml"), []byte("slug: large\nrepositories: []\nartifacts: []\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	hash := strings.Repeat("a", 64)
	adopt := func() error { return Adopt(t.Context(), c.Root, c.Workspace, c.Slug, hash) }
	write("schema: 1\ncodex:\n  thread_id: unrelated\n")
	if !errors.Is(adopt(), ErrDenied) {
		t.Fatal("adopted without retained creation")
	}
	write("schema: 2\ncodex:\n  thread_id: first\ncreation:\n  state: creating\n  initial_goal_attempted: true\n  initial_goal_sent: false\n  goal_sha256: " + hash + "\n  tracking_origin: retained\n  tracking_plan_sha256: " + hash + "\n  tracking_state_sha256: " + hash + "\n")
	for range 2 {
		if err := adopt(); err != nil {
			t.Fatal(err)
		}
	}
	write("schema: 1\ncodex:\n  thread_id: first\n")
	got, err := c.Execute(t.Context(), Request{Action: "get", ID: 1}, "")
	if err != nil || len(got.History) != 1 || got.History[0].Note != "Preserve" || got.Items[0].Title != "Review" {
		t.Fatal(got, err)
	}
	write("schema: 1\ncodex:\n  thread_id: unrelated\n")
	if got, err := c.Execute(t.Context(), Request{Action: "list"}, ""); err != nil || len(got.Items) != 0 {
		t.Fatal(got, err)
	}
}

func TestSessionTasksPredecessorCreatedConversation(t *testing.T) {
	c := threadlessCaller(t)
	if _, err := c.Execute(t.Context(), Request{Action: "create", Title: ptr("Review")}, ""); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	ready := "schema: 1\nslug: large\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: first\ncreation:\n  state: ready\n  initial_goal_sent: true\n  goal_sha256: " + hash + "\n"
	if err := os.WriteFile(filepath.Join(c.Workspace, "work", c.Slug, "portal.yml"), []byte(ready), 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(Adopt(t.Context(), c.Root, c.Workspace, c.Slug, strings.Repeat("a", 64)), ErrDenied) {
		t.Fatal("adopted mismatched goal")
	}
	if err := Adopt(t.Context(), c.Root, c.Workspace, c.Slug, hash); err != nil {
		t.Fatal(err)
	}
	got, err := c.Execute(t.Context(), Request{Action: "get", ID: 1}, "")
	if err != nil || len(got.History) != 1 || got.Items[0].Title != "Review" {
		t.Fatal(got, err)
	}
}

func TestSessionTasksConflictingAdoption(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","title":"Old list"}`)
	s.Scope = "attached"
	run(t, s, `{"action":"create","title":"New list"}`)
	if err := changeScope(t.Context(), s.Root, s.Workspace, s.Slug, "original", s.Scope); err == nil {
		t.Fatal("merged two different lists")
	}
	for scope, title := range map[string]string{"original": "Old list", "attached": "New list"} {
		s.Scope = scope
		got := run(t, s, `{"action":"get","id":1}`)
		if len(got.History) != 1 || got.Items[0].Title != title {
			t.Fatal(got)
		}
	}
}

func TestSessionTasksToolPaging(t *testing.T) {
	c := threadlessCaller(t)
	r := Request{Action: "create", Title: ptr("Review"), Note: strings.Repeat("x", 16000)}
	for i := 0; i < 10; i++ {
		if _, err := c.Execute(t.Context(), r, ""); err != nil {
			t.Fatal(err)
		}
		r.Action, r.ID, r.Version = "update", 1, i+1
	}
	var total int
	for {
		text, failed := c.Tool(t.Context(), Request{Action: "get", ID: 1, Offset: total})
		var out Result
		if failed || len(text) > 127<<10 || json.Unmarshal([]byte(text), &out) != nil {
			t.Fatal("failed tool page")
		}
		total += len(out.History)
		if out.NextOffset == 0 {
			break
		}
		if out.NextOffset != total || len(out.History) == 0 {
			t.Fatal("invalid offset")
		}
	}
	if total != 10 {
		t.Fatal(total)
	}
}

func ptr(value string) *string { return &value }

func TestSessionTasksPriority(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","title":"A","priority":"low"}`)
	run(t, s, `{"action":"create","title":"B"}`)
	run(t, s, `{"action":"create","title":"C","priority":"high","depends":[1]}`)
	run(t, s, `{"action":"create","title":"D","priority":"high"}`)
	run(t, s, `{"action":"create","title":"E","priority":"high"}`)
	run(t, s, `{"action":"create","title":"F","priority":"lowest"}`)
	run(t, s, `{"action":"create","title":"G","priority":"highest"}`)
	tasks := run(t, s, `{"action":"list","ready":true}`).Items
	if len(tasks) != 6 || tasks[0].ID != 7 || tasks[1].ID != 4 || tasks[2].ID != 5 || tasks[3].Priority != "normal" || tasks[4].ID != 1 || tasks[5].ID != 6 {
		t.Fatal(tasks)
	}
	for _, priority := range []string{"highest", "lowest"} {
		got := run(t, s, `{"action":"list","priority":"`+priority+`"}`).Items
		if len(got) != 1 || got[0].Priority != priority {
			t.Fatal(got)
		}
	}
	run(t, s, `{"action":"update","id":1,"version":1,"status":"done"}`)
	if got := run(t, s, `{"action":"list","ready":true,"priority":"high"}`).Items[0].ID; got != 3 {
		t.Fatal(got)
	}
	reject(t, s, `{"action":"update","id":3,"version":1,"priority":"urgent"}`)
}

func TestChildMilestones(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","kind":"milestone","title":"Launch"}`)
	run(t, s, `{"action":"create","kind":"milestone","title":"Portal","milestone":1}`)
	run(t, s, `{"action":"create","kind":"milestone","title":"Next"}`)
	run(t, s, `{"action":"create","title":"Direct","milestone":1,"status":"done"}`)
	run(t, s, `{"action":"create","title":"Feature","milestone":2}`)
	run(t, s, `{"action":"create","title":"Review","parent":5,"status":"blocked"}`)
	run(t, s, `{"action":"create","title":"Obsolete","parent":5,"status":"dropped"}`)
	for _, request := range []string{
		`{"action":"create","kind":"milestone","title":"Deep","milestone":2}`,
		`{"action":"create","kind":"milestone","title":"Wrong","milestone":4}`,
		`{"action":"update","id":1,"version":1,"milestone":3}`,
		`{"action":"update","id":1,"version":1,"milestone":2}`,
		`{"action":"update","id":3,"version":1,"milestone":3}`,
		`{"action":"update","id":2,"version":2,"milestone":0}`,
	} {
		reject(t, s, request)
	}
	member := s
	member.Actor = "builder"
	reject(t, member, `{"action":"update","id":2,"version":1,"milestone":3}`)
	check := func(id string, want Progress) {
		t.Helper()
		item := run(t, s, `{"action":"get","id":`+id+`}`).Items[0]
		if item.Progress == nil || *item.Progress != want || item.Subtasks != nil {
			t.Fatal(item)
		}
	}
	check("1", Progress{Done: 1, Total: 3, Blocked: 1})
	check("2", Progress{Total: 2, Blocked: 1})
	if got := run(t, s, `{"action":"list","milestone":1}`).Items; len(got) != 5 {
		t.Fatal(got)
	}
	if got := run(t, s, `{"action":"list","milestone":1,"ready":true}`).Items; len(got) != 1 || got[0].ID != 5 {
		t.Fatal(got)
	}
	if got := run(t, s, `{"action":"list","milestone":2}`).Items; len(got) != 3 {
		t.Fatal(got)
	}
	run(t, s, `{"action":"update","id":2,"version":1,"milestone":3}`)
	check("1", Progress{Done: 1, Total: 1})
	check("3", Progress{Total: 2, Blocked: 1})
	run(t, s, `{"action":"update","id":2,"version":2,"milestone":0}`)
	check("3", Progress{})
	check("2", Progress{Total: 2, Blocked: 1})
	if sub := run(t, s, `{"action":"get","id":6}`).Items[0]; sub.Milestone != 2 || sub.Version != 1 {
		t.Fatal(sub)
	}
}

func TestSessionTasksOrganization(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","kind":"milestone","title":"Ship"}`)
	parent := run(t, s, `{"action":"create","kind":"feature","title":"Reports","milestone":1,"labels":[" API ","api","needs review"]}`).Items[0]
	if parent.Ref != reference(2) || strings.Join(parent.Labels, ",") != "api,needs review" {
		t.Fatal(parent)
	}
	for _, request := range []string{
		`{"action":"create","title":"Missing","parent":9}`,
		`{"action":"create","title":"Wrong","parent":1}`,
		`{"action":"create","kind":"milestone","title":"Goal","parent":2}`,
		`{"action":"create","title":"Empty","labels":[" "]}`,
		`{"action":"create","title":"Bad","labels":["a,b"]}`,
		`{"action":"update","id":2,"version":1,"parent":2}`,
		`{"action":"get","ref":"2"}`,
		`{"action":"get","ref":"DEV-"}`,
		`{"action":"get","id":1,"ref":"` + parent.Ref + `"}`,
	} {
		reject(t, s, request)
	}
	sub := run(t, s, `{"action":"create","title":"Export","parent":2,"labels":["api"],"owner":"builder"}`).Items[0]
	if sub.Milestone != 1 || sub.Parent != 2 {
		t.Fatal(sub)
	}
	run(t, s, `{"action":"create","title":"Preview","parent":2,"status":"done"}`)
	run(t, s, `{"action":"create","title":"Charts","parent":2,"status":"dropped"}`)
	run(t, s, `{"action":"create","title":"Later","kind":"milestone"}`)
	reject(t, s, `{"action":"update","id":3,"version":1,"milestone":6}`)
	reject(t, s, `{"action":"update","id":2,"version":1,"parent":3}`)
	reject(t, s, `{"action":"create","title":"Nested","parent":3}`)
	got := run(t, s, `{"action":"list","labels":["API","needs review"]}`).Items
	if len(got) != 1 || *got[0].Subtasks != (Progress{Done: 1, Total: 2}) {
		t.Fatal(got)
	}
	run(t, s, `{"action":"update","ref":"`+parent.Ref+`","version":1,"milestone":6,"labels":[]}`)
	if got := run(t, s, `{"action":"list","parent":2,"milestone":6,"labels":["api"],"ready":true}`).Items; len(got) != 1 || got[0].ID != 3 {
		t.Fatal(got)
	}
	s.Actor = "builder"
	reject(t, s, `{"action":"update","id":3,"version":1,"labels":["other"]}`)
	reject(t, s, `{"action":"update","id":3,"version":1,"parent":0}`)
	run(t, s, `{"action":"update","ref":"`+sub.Ref+`","version":1,"status":"blocked","note":"Needs review"}`)
	run(t, s, `{"action":"update","id":3,"version":2,"note":"Waiting for input"}`)
	s.Actor = "lead"
	run(t, s, `{"action":"update","id":3,"version":3,"parent":0}`)
	item := run(t, s, `{"action":"get","ref":"`+sub.Ref+`"}`)
	row := item.Items[0]
	if row.Milestone != 0 || row.Parent != 0 || row.Latest == nil || *row.Latest != item.History[2] || row.Latest.Actor != "builder" || row.Latest.Note != "Waiting for input" || row.Latest.Status != "blocked" {
		t.Fatal(item)
	}
	if row := run(t, s, `{"action":"get","id":2}`).Items[0]; row.Subtasks.Done != 1 || row.Subtasks.Total != 1 || len(row.Labels) != 0 {
		t.Fatal(row)
	}
}

func TestSessionTasksUpgrade(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","title":"Legacy","note":"Saved before upgrade"}`)
	db, err := open(t.Context(), s.Root, s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE items SET body=json_remove(body, '$.latest'); PRAGMA user_version=1`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	run(t, s, `{"action":"update","id":1,"version":1,"labels":["visible"]}`)
	got := run(t, s, `{"action":"get","id":1}`)
	if len(got.History) != 2 || got.Items[0].Title != "Legacy" || got.Items[0].Labels[0] != "visible" || got.Items[0].Latest == nil || got.Items[0].Latest.Note != "Saved before upgrade" {
		t.Fatal(got)
	}
	db, err = open(t.Context(), s.Root, s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatal(version, err)
	}
}

func TestSessionTasksUpgradeFromThreePriorities(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","kind":"milestone","title":"Launch"}`)
	run(t, s, `{"action":"create","title":"Legacy","milestone":1,"priority":"low","note":"Saved before upgrade"}`)
	db, err := open(t.Context(), s.Root, s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA user_version=2"); err != nil {
		t.Fatal(err)
	}
	run(t, s, `{"action":"create","title":"Later","milestone":1,"priority":"lowest"}`)
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatal(version, err)
	}
	got := run(t, s, `{"action":"get","id":2}`)
	if got.Items[0].Milestone != 1 || got.Items[0].Priority != "low" || len(got.History) != 1 || got.History[0].Note != "Saved before upgrade" {
		t.Fatal(got)
	}
	if items := run(t, s, `{"action":"list","ready":true}`).Items; len(items) != 2 || items[0].ID != 2 || items[1].ID != 3 {
		t.Fatal(items)
	}
}

func TestSessionTasksLargeNativeItem(t *testing.T) {
	c := threadlessCaller(t)
	text := strings.Repeat("<", 16000)
	labels := []string{text}
	tool := func(req Request) Result {
		t.Helper()
		data, failed := c.Tool(t.Context(), req)
		encoded, _ := json.Marshal(data)
		var got Result
		if failed || len(encoded) >= 127<<10 || json.Unmarshal([]byte(data), &got) != nil || len(got.Items) != 1 {
			t.Fatalf("reply failed=%v bytes=%d", failed, len(encoded))
		}
		return got
	}
	created := tool(Request{Action: "create", Title: ptr("Review"), Description: &text, Labels: &labels, Note: text})
	if !created.Compact || created.Items[0].Version != 1 {
		t.Fatal("missing successful write receipt")
	}
	list := tool(Request{Action: "list"})
	if list.Items[0].Latest == nil || !strings.HasSuffix(list.Items[0].Latest.Note, "…") {
		t.Fatal("missing preview")
	}
	got := tool(Request{Action: "get", ID: 1})
	if !got.Compact || len(got.History) != 1 || got.History[0].Note != text {
		t.Fatal("missing history")
	}
	full, err := c.Execute(t.Context(), Request{Action: "get", ID: 1}, "")
	if err != nil || full.Items[0].Description != text || full.Items[0].Labels[0] != text || full.Items[0].Latest.Note != text {
		t.Fatal("stored data changed", err)
	}
}

func TestSessionTasksCompactSave(t *testing.T) {
	item := Item{ID: 5, Version: 7, Title: strings.Repeat("x", 130<<10), Delivery: "unknown"}
	data, err := formatToolResult(Request{Action: "send"}, Result{Items: []Item{item}})
	var got Result
	if err != nil || json.Unmarshal(data, &got) != nil || !got.Compact || len(got.Items) != 1 ||
		got.Items[0].ID != 5 || got.Items[0].Version != 7 || got.Items[0].Delivery != "unknown" {
		t.Fatalf("missing saved revision: %s %v", data, err)
	}
}

func TestSessionTasksUncertainConfirmation(t *testing.T) {
	s := testSpace(t)
	run(t, s, `{"action":"create","title":"Review","owner":"builder"}`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	s.Send = func(context.Context, string, string, string, string) error {
		calls++
		cancel()
		return nil
	}
	_, err := s.Run(ctx, Request{Action: "send", ID: 1, Version: 1})
	if !Uncertain(err) || calls != 1 {
		t.Fatalf("after delivery: %v, %d sends", err, calls)
	}
	saved := run(t, s, `{"action":"get","id":1}`).Items[0]
	if saved.Delivery != "unknown" || saved.Version != 2 {
		t.Fatal(saved)
	}
	if _, err := s.Run(t.Context(), Request{Action: "send", ID: 1, Version: 1}); !errors.Is(err, ErrConflict) || Uncertain(err) || calls != 1 {
		t.Fatalf("duplicate send: %v, %d sends", err, calls)
	}
}
