// Package tasks owns the private, per-session development checklist.
package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type Request struct {
	Action      string    `json:"action"`
	Offset      int       `json:"offset,omitempty"`
	Priority    string    `json:"priority,omitempty"`
	Ready       bool      `json:"ready,omitempty"`
	Session     string    `json:"session,omitempty"`
	ID          int       `json:"id,omitempty"`
	Ref         string    `json:"ref,omitempty"`
	Labels      *[]string `json:"labels,omitempty"`
	Parent      *int      `json:"parent,omitempty"`
	Version     int       `json:"version,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	Title       *string   `json:"title,omitempty"`
	Description *string   `json:"description,omitempty"`
	Owner       *string   `json:"owner,omitempty"`
	Status      string    `json:"status,omitempty"`
	Milestone   *int      `json:"milestone,omitempty"`
	Depends     *[]int    `json:"depends,omitempty"`
	Note        string    `json:"note,omitempty"`
}

type Progress struct {
	Done    int `json:"done"`
	Total   int `json:"total"`
	Blocked int `json:"blocked,omitempty"`
}

func (p *Progress) add(t Item) {
	if t.Status != "dropped" {
		p.Total++
	}
	switch t.Status {
	case "done":
		p.Done++
	case "blocked":
		p.Blocked++
	}
}

type Item struct {
	Ref         string    `json:"ref,omitempty"`
	Labels      []string  `json:"labels,omitempty"`
	Parent      int       `json:"parent,omitempty"`
	Subtasks    *Progress `json:"subtasks,omitempty"`
	Progress    *Progress `json:"progress,omitempty"`
	Latest      *Event    `json:"latest,omitempty"`
	ID          int       `json:"id"`
	Version     int       `json:"version"`
	Kind        string    `json:"kind"`
	Priority    string    `json:"priority"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Owner       string    `json:"owner,omitempty"`
	Status      string    `json:"status"`
	Milestone   int       `json:"milestone,omitempty"`
	Depends     []int     `json:"depends,omitempty"`
	Waiting     []int     `json:"waiting,omitempty"`
	Delivery    string    `json:"delivery,omitempty"`
	MessageID   string    `json:"messageId,omitempty"`
}

type Event struct {
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
	Action   string    `json:"action"`
	Priority string    `json:"priority"`
	Status   string    `json:"status"`
	Owner    string    `json:"owner,omitempty"`
	Note     string    `json:"note,omitempty"`
}

type Result struct {
	Session    string   `json:"session"`
	NextOffset int      `json:"nextOffset,omitempty"`
	Compact    bool     `json:"compact,omitempty"`
	Scope      string   `json:"scope"`
	ReadOnly   bool     `json:"readOnly"`
	Owners     []string `json:"owners,omitempty"`
	NotifyVia  string   `json:"notifyVia,omitempty"`
	Items      []Item   `json:"items"`
	History    []Event  `json:"history,omitempty"`
}

// The adapter resolves the caller and roster. No tool argument selects a role.
type Space struct {
	Root, Workspace, Slug, Scope, Actor string
	ReadOnly                            bool
	NotifyVia                           string
	Owners                              []string
	Send                                func(ctx context.Context, slug, owner, messageID, text string) error
}

var ErrScopeChanged = errors.New("Session identity changed. Reload the session.")
var errUncertain = errors.New("task outcome unknown")
var ErrConflict = errors.New("The task changed. Refresh and check the latest version before saving.")
var ErrDenied = errors.New("You cannot make this change in this session.")

// Unfinished reads only the current session's menu count. Opening another
// portal section must not create or upgrade a task database.
func Unfinished(ctx context.Context, root string, m *session.Summary, expected string) (int, error) {
	scope, err := Scope(m)
	if err != nil || scope == "" || !filepath.IsAbs(root) || !filepath.IsAbs(m.Workspace) {
		return 0, ErrDenied
	}
	if expected != "" && scope != expected {
		return 0, ErrScopeChanged
	}
	dir := userstate.WorkspaceDirectory(root, "tasks", m.Workspace)
	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "tasks.sqlite")}
	if _, err := os.Stat(uri.Path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", uri.String()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var version, count int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 && version != 3 {
		return 0, ErrDenied
	}
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM items WHERE slug=? AND scope=?
		AND json_extract(body, '$.kind') != 'milestone'
		AND json_extract(body, '$.status') NOT IN ('done','dropped')`, m.Slug, scope).Scan(&count)
	return count, err
}

func open(ctx context.Context, root, workspace string) (*sql.DB, error) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(workspace) {
		return nil, ErrDenied
	}
	dir := userstate.WorkspaceDirectory(root, "tasks", workspace)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "tasks.sqlite")}
	db, err := sql.Open("sqlite", uri.String()+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		var version int
		if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err == nil {
			switch version {
			case 0:
				_, err = tx.ExecContext(ctx, `CREATE TABLE items(slug TEXT, scope TEXT, id INTEGER, body TEXT NOT NULL, PRIMARY KEY(slug,scope,id));
    CREATE TABLE history(slug TEXT, scope TEXT, id INTEGER, version INTEGER, body TEXT NOT NULL, PRIMARY KEY(slug,scope,id,version));
    PRAGMA user_version = 3`)
			case 1:
				// The prototype rewrites the whole item on edits. Fence it
				// before adding fields it would silently discard.
				_, err = tx.ExecContext(ctx, `UPDATE items AS item SET body=json_set(body, '$.latest', json((
                    SELECT h.body FROM history AS h WHERE h.slug=item.slug AND h.scope=item.scope AND h.id=item.id
                    AND trim(json_extract(h.body, '$.note')) <> '' ORDER BY h.version DESC LIMIT 1
                )));
                PRAGMA user_version = 3`)
			case 2:
				// Earlier clients rank unknown priorities first and can
				// detach a child milestone on an unrelated edit.
				_, err = tx.ExecContext(ctx, "PRAGMA user_version = 3")
			case 3:
			default:
				err = errors.New("Unsupported task database version.")
			}
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// The lifecycle owner holds the exclusive slug lock for both operations.
func Delete(ctx context.Context, root, workspace, slug string) error {
	return changeScope(ctx, root, workspace, slug, "", "")
}

// Adopt moves tracking-only work when the retained conversation becomes
// ready. The lifecycle owner supplies the validated journal's goal digest,
// including when an older package completed creation without moving tasks.
func Adopt(ctx context.Context, root, workspace, slug, goal string) error {
	m, err := session.Find(workspace, slug)
	if err != nil || m.Archived || m.Terminal || m.ForkedFrom != "" || m.Codex.ThreadID == "" ||
		goal == "" || m.Creation.GoalSHA256 != goal ||
		!(m.Creation.State == "creating" && m.Creation.TrackingOrigin != "" ||
			m.Creation.State == "ready" && m.Creation.InitialGoalSent) {
		return ErrDenied
	}
	old, err := session.ObservationIdentity(workspace, slug, filepath.Join(workspace, m.Root, slug), "")
	if err != nil {
		return err
	}
	return changeScope(ctx, root, workspace, slug, old, m.Codex.ThreadID)
}

func changeScope(ctx context.Context, root, workspace, slug, old, next string) error {
	if !session.ValidSlug(slug) {
		return ErrDenied
	}
	db, err := open(ctx, root, workspace)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"history", "items"} {
		if next == "" {
			_, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE slug=?", slug)
		} else {
			_, err = tx.ExecContext(ctx, "UPDATE "+table+" SET scope=? WHERE slug=? AND scope=?", next, slug, old)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s Space) Run(ctx context.Context, r Request) (Result, error) {
	out := Result{Session: s.Slug, Scope: s.Scope, Owners: s.Owners, ReadOnly: s.ReadOnly, NotifyVia: s.NotifyVia, Items: []Item{}}
	if s.Scope == "" || s.Actor == "" || !session.ValidSlug(s.Slug) || r.Session != "" && r.Session != s.Slug {
		return out, ErrDenied
	}
	if r.Ref != "" {
		id, err := strconv.Atoi(strings.TrimPrefix(r.Ref, "DEV-"))
		if err != nil || id < 1 || reference(id) != r.Ref || r.ID != 0 && r.ID != id || r.Action == "list" {
			return out, problem("Use one valid task reference for this item.")
		}
		r.ID = id
	}
	read := r.Action == "list" || r.Action == "get"
	if r.Offset < 0 || !read && r.Offset != 0 {
		return out, problem("Use a nonnegative offset with list or get.")
	}
	if !read && s.ReadOnly {
		return out, ErrDenied
	}
	db, err := open(ctx, s.Root, s.Workspace)
	if err != nil {
		return out, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT body FROM items WHERE slug=? AND scope=? ORDER BY id", s.Slug, s.Scope)
	if err != nil {
		return out, err
	}
	items := map[int]Item{}
	for rows.Next() {
		var data []byte
		var t Item
		if err := rows.Scan(&data); err != nil {
			return out, err
		}
		if err := json.Unmarshal(data, &t); err != nil {
			return out, err
		}
		items[t.ID] = t
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	var labels []string
	if r.Labels != nil {
		labels, err = normalizeLabels(*r.Labels)
		if err != nil {
			return out, err
		}
	}
	// Compute membership once, before filtering or paging. Never persist
	// inherited milestones or counts when editing an item.
	milestoneID := func(t Item) int {
		if t.Parent != 0 {
			return items[t.Parent].Milestone
		}
		return t.Milestone
	}
	progress := make(map[int]*Progress)
	add := func(id int, t Item) {
		if progress[id] == nil {
			progress[id] = &Progress{}
		}
		progress[id].add(t)
	}
	for _, task := range items {
		if task.Kind == "milestone" {
			continue
		}
		if task.Parent != 0 {
			add(task.Parent, task)
		}
		if id := milestoneID(task); id != 0 {
			add(id, task)
			if root := items[id].Milestone; root != 0 {
				add(root, task)
			}
		}
	}
	present := func(t Item) Item {
		t.Ref = reference(t.ID)
		if t.Kind == "milestone" {
			t.Progress = progress[t.ID]
			if t.Progress == nil {
				t.Progress = &Progress{}
			}
		} else {
			t.Subtasks = progress[t.ID]
			t.Milestone = milestoneID(t)
		}
		t.Waiting = waiting(t, items)
		return t
	}
	if r.Action == "list" {
		for i := 1; i <= len(items); i++ {
			t := present(items[i])
			if r.Parent != nil && t.Parent != *r.Parent || slices.ContainsFunc(labels, func(l string) bool { return !slices.Contains(t.Labels, l) }) {
				continue
			}
			if r.Milestone != nil && *r.Milestone != t.Milestone && (*r.Milestone == 0 || items[t.Milestone].Milestone != *r.Milestone) {
				continue
			}
			if r.Owner != nil && *r.Owner != t.Owner || r.Status != "" && r.Status != t.Status || r.Kind != "" && r.Kind != t.Kind {
				continue
			}
			if r.Priority != "" && t.Priority != r.Priority || r.Ready && !t.ready() {
				continue
			}
			out.Items = append(out.Items, t)
		}
		slices.SortStableFunc(out.Items, func(a, b Item) int {
			if a.ready() != b.ready() {
				if a.ready() {
					return -1
				}
				return 1
			}
			return slices.Index(priorities, a.Priority) - slices.Index(priorities, b.Priority)
		})
		out.Items = out.Items[min(r.Offset, len(out.Items)):]
		return out, nil
	}
	t, exists := items[r.ID]
	if r.Action == "get" && exists {
		rows, err := tx.QueryContext(ctx, "SELECT body FROM history WHERE slug=? AND scope=? AND id=? ORDER BY version LIMIT -1 OFFSET ?", s.Slug, s.Scope, t.ID, r.Offset)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var data []byte
			var event Event
			if err := rows.Scan(&data); err != nil {
				return out, err
			}
			if err := json.Unmarshal(data, &event); err != nil {
				return out, err
			}
			out.History = append(out.History, event)
		}
		if err := rows.Err(); err != nil {
			return out, err
		}
		out.Items = []Item{present(t)}
		return out, nil
	}
	manager := s.Actor == "lead" || s.Actor == "operator"
	switch r.Action {
	case "create":
		if r.ID != 0 || r.Version != 0 {
			return out, ErrConflict
		}
		t = Item{ID: len(items) + 1, Kind: r.Kind, Status: "todo", Priority: "normal"}
		if t.Kind == "" {
			t.Kind = "task"
		}
	case "update", "send":
		if !exists || t.Version != r.Version {
			return out, ErrConflict
		}
		if r.Kind != "" && r.Kind != t.Kind {
			return out, ErrDenied
		}
	default:
		return out, problem("Choose list, get, create, update or send and check the item ID.")
	}
	if !manager {
		if r.Labels != nil || r.Parent != nil || r.Priority != "" || r.Owner != nil || r.Milestone != nil || r.Depends != nil || t.Kind == "milestone" ||
			r.Action == "send" || r.Status == "done" || r.Status == "dropped" ||
			exists && (t.Owner != s.Actor || closed(t) || r.Title != nil || r.Description != nil) ||
			!exists && r.Status != "" && r.Status != "todo" {
			return out, ErrDenied
		}
	}
	if r.Title != nil {
		t.Title = strings.TrimSpace(*r.Title)
	}
	if r.Description != nil {
		t.Description = strings.TrimSpace(*r.Description)
	}
	if r.Owner != nil && *r.Owner != t.Owner {
		if *r.Owner != "" && !slices.Contains(s.Owners, *r.Owner) {
			return out, problem("Choose a current team member.")
		}
		t.Owner = *r.Owner
		t.Delivery, t.MessageID = "", ""
	}
	if r.Priority != "" {
		if !slices.Contains(priorities, r.Priority) {
			return out, problem("Choose a priority of highest, high, normal, low or lowest.")
		}
		t.Priority = r.Priority
	}
	if r.Status != "" {
		t.Status = r.Status
	}
	if r.Labels != nil {
		t.Labels = labels
	}
	if r.Milestone != nil {
		t.Milestone = *r.Milestone
	}
	if r.Parent != nil {
		t.Parent = *r.Parent
	}
	if t.Parent != 0 {
		parent, ok := items[t.Parent]
		if !ok || t.Kind == "milestone" || parent.Kind == "milestone" || parent.Parent != 0 || parent.ID == t.ID || progress[t.ID] != nil {
			return out, problem("Choose a top-level task, bug or feature. A subtask cannot have its own subtasks.")
		}
		if r.Milestone != nil && *r.Milestone != 0 && *r.Milestone != parent.Milestone {
			return out, problem("Subtasks share their parent's milestone.")
		}
		t.Milestone = 0
	}
	if r.Depends != nil {
		t.Depends = *r.Depends
	}
	if !slices.Contains([]string{"task", "bug", "feature", "milestone"}, t.Kind) ||
		!slices.Contains([]string{"todo", "doing", "blocked", "review", "done", "dropped"}, t.Status) ||
		t.Title == "" || strings.ContainsAny(t.Title, "\r\n\x00") || len(t.Title) > 512 || len(t.Description) > 16000 || len(r.Note) > 16000 ||
		strings.ContainsRune(t.Description+r.Note, 0) {
		return out, problem("Check the kind, status and text. Use a single-line title up to 512 bytes and up to 16,000 bytes per description or note.")
	}
	if t.Milestone != 0 && items[t.Milestone].Kind != "milestone" {
		return out, problem("Choose an existing milestone.")
	}
	if t.Kind == "milestone" && t.Milestone != 0 {
		if t.Milestone == t.ID || items[t.Milestone].Milestone != 0 {
			return out, problem("Choose a different top-level milestone.")
		}
		for _, other := range items {
			if other.Kind == "milestone" && other.Milestone == t.ID {
				return out, problem("Move the child milestones first. Only one level of child milestones is allowed.")
			}
		}
	}
	items[t.ID] = t
	if err := validateDependencies(t, items); err != nil {
		return out, err
	}
	if r.Action == "send" {
		if s.NotifyVia == "team" {
			return out, problem("Save the owner, then use Team to start the member or send a follow-up.")
		}
		if s.NotifyVia == "room" {
			return out, problem("Use an @mention in the team room to send this assignment.")
		}
		if s.Send == nil || closed(t) || t.Status == "blocked" || t.Owner == "" || t.Owner == "lead" || !slices.Contains(s.Owners, t.Owner) || len(waiting(t, items)) > 0 {
			return out, problem("Choose a current team member and clear outstanding dependencies before sending.")
		}
		t.Delivery, t.MessageID = "unknown", uuid.NewString()
	}
	if err := s.save(ctx, tx, &t, r.Action, r.Note); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, errors.Join(errUncertain, err)
	}
	// A transport failure can mean the recipient already received the input.
	// Reserve the version first and never retry or hold SQLite across a send.
	if r.Action == "send" {
		message := fmt.Sprintf("Internal task %s (%s, %s priority): %s\n%s\nRead the latest details in the session task list and report progress. Keep task references out of project history.", reference(t.ID), t.Kind, t.Priority, t.Title, t.Description)
		if s.Send(ctx, s.Slug, t.Owner, t.MessageID, message) == nil {
			if err := s.confirm(ctx, db, &t); err != nil {
				return out, errors.Join(errUncertain, err)
			}
		}
	}
	out.Items = []Item{present(t)}
	return out, nil
}

func (s Space) save(ctx context.Context, tx *sql.Tx, t *Item, action, note string) error {
	t.Version++
	change := Event{time.Now().UTC(), s.Actor, action, t.Priority, t.Status, t.Owner, note}
	if strings.TrimSpace(note) != "" {
		t.Latest = &change
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO items VALUES(?,?,?,?)", s.Slug, s.Scope, t.ID, string(data)); err != nil {
		return err
	}
	event, err := json.Marshal(change)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO history VALUES(?,?,?,?,?)", s.Slug, s.Scope, t.ID, t.Version, string(event))
	return err
}

func (s Space) confirm(ctx context.Context, db *sql.DB, t *Item) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var data []byte
	if err := tx.QueryRowContext(ctx, "SELECT body FROM items WHERE slug=? AND scope=? AND id=?", s.Slug, s.Scope, t.ID).Scan(&data); err != nil {
		return err
	}
	var current Item
	if err := json.Unmarshal(data, &current); err != nil {
		return err
	}
	if current.MessageID != t.MessageID {
		return ErrConflict
	}
	current.Delivery = "sent"
	if err := s.save(ctx, tx, &current, "sent", ""); err != nil {
		return err
	}
	*t = current
	return tx.Commit()
}

func reference(id int) string { return "DEV-" + strconv.Itoa(id) }

func normalizeLabels(input []string) ([]string, error) {
	var labels []string
	size := 0
	seen := map[string]bool{}
	for _, value := range input {
		label := strings.ToLower(strings.TrimSpace(value))
		if seen[label] {
			continue
		}
		size += len(label)
		if label == "" || strings.ContainsAny(label, ",\r\n\x00") || size > 16000 {
			return nil, problem("Use nonempty labels without commas or line breaks, up to 16,000 bytes in total.")
		}
		labels = append(labels, label)
		seen[label] = true
	}
	return labels, nil
}

var priorities = []string{"highest", "high", "normal", "low", "lowest"}

func (t Item) ready() bool { return t.Kind != "milestone" && t.Status == "todo" && len(t.Waiting) == 0 }
func closed(t Item) bool   { return t.Status == "done" || t.Status == "dropped" }
func waiting(t Item, items map[int]Item) []int {
	var ids []int
	for _, id := range t.Depends {
		if !closed(items[id]) {
			ids = append(ids, id)
		}
	}
	return ids
}

func validateDependencies(t Item, items map[int]Item) error {
	seen := map[int]bool{}
	var reaches func(int) bool
	reaches = func(id int) bool {
		if id == t.ID {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		return slices.ContainsFunc(items[id].Depends, reaches)
	}
	for i, id := range t.Depends {
		if items[id].ID == 0 || slices.Contains(t.Depends[:i], id) || reaches(id) {
			return problem("Dependencies must be distinct existing items and cannot form a cycle.")
		}
	}
	if t.Status == "done" && len(waiting(t, items)) > 0 {
		return problem("Finish the dependencies before marking this item done.")
	}
	return nil
}

type problem string

func (p problem) Error() string { return string(p) }
func PublicError(err error) string {
	var p problem
	if errors.As(err, &p) || errors.Is(err, ErrConflict) || errors.Is(err, ErrDenied) {
		return err.Error()
	}
	return "Task operation could not be confirmed. Refresh before retrying."
}
