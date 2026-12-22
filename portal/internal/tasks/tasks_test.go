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
		if slug != s.Slug || owner != "builder" || id == "" || !strings.Contains(text, "Fix reports") {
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
	if _, err := c.Execute(t.Context(), create, original.Scope); !errors.Is(err, ErrConflict) {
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
	tasks := run(t, s, `{"action":"list","ready":true}`).Items
	if len(tasks) != 4 || tasks[0].ID != 4 || tasks[1].ID != 5 || tasks[2].Priority != "normal" || tasks[3].ID != 1 {
		t.Fatal(tasks)
	}
	run(t, s, `{"action":"update","id":1,"version":1,"status":"done"}`)
	if got := run(t, s, `{"action":"list","ready":true,"priority":"high"}`).Items[0].ID; got != 3 {
		t.Fatal(got)
	}
	reject(t, s, `{"action":"update","id":3,"version":1,"priority":"urgent"}`)
}
