package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const ToolName = "session_tasks"
const Description = "List, get, create or update private session tasks and milestones. List with ready=true to pick unblocked to-do work in priority order, highest first. Use get for the description and notes. If compact is true, use the portal for omitted fields. Use ref (DEV- followed by the number) or numeric id. Use labels (string array) and parent (numeric task ID) to organize work or filter list. Subtasks inherit the parent task’s milestone. Set milestone to a milestone ID for tasks, or a top-level milestone ID for child milestones (one level). The milestone filter includes child branches. Milestone progress counts tasks and subtasks excluding dropped work. Clear with labels=[], parent=0 or milestone=0. If nextOffset is present, pass it as offset to read more. Pass the current id or ref and version for edits. Set owner to assign silently. Use send with an existing id and version to notify a member when notifyVia is send. For room, use irc_state then irc_send with the exact @nick. For team, use Team controls. Check unknown delivery before retrying. Members may capture unassigned work and report status or notes on their own tasks. Use note for progress and explain blockers with status=blocked. Only the lead accepts completion. Set session for read-only peer lookups. Keep internal IDs out of project history."

func Schema() map[string]any {
	props := map[string]any{}
	for _, name := range []string{"session", "title", "description", "owner", "note", "ref"} {
		props[name] = map[string]string{"type": "string"}
	}
	for _, name := range []string{"id", "version", "milestone", "offset", "parent"} {
		props[name] = map[string]string{"type": "integer"}
	}
	props["action"] = map[string]any{"type": "string", "enum": []string{"list", "get", "create", "update", "send"}}
	props["ready"] = map[string]string{"type": "boolean"}
	props["priority"] = map[string]any{"type": "string", "enum": priorities}
	props["kind"] = map[string]any{"type": "string", "enum": []string{"task", "bug", "feature", "milestone"}}
	props["status"] = map[string]any{"type": "string", "enum": []string{"todo", "doing", "blocked", "review", "done", "dropped"}}
	props["labels"] = map[string]any{"type": "array", "items": map[string]string{"type": "string"}}
	props["depends"] = map[string]any{"type": "array", "items": map[string]string{"type": "integer"}}
	return map[string]any{"type": "object", "properties": props, "required": []string{"action"}, "additionalProperties": false}
}

func Decode(data []byte) (Request, error) {
	var r Request
	if err := session.DecodePiCreationJSON(data, &r, 128<<10); err != nil || r.Action == "" {
		return r, errors.New("Check the session_tasks arguments.")
	}
	return r, nil
}

// Scope uses the immutable native origin across archive/revive and provider
// switches. A tracking-only initiative keeps its directory identity.
func Scope(m *session.Summary) (string, error) {
	if m.Backend != nil {
		if m.Schema != 8 {
			return "", ErrDenied
		}
		return m.Backend.SessionIncarnation, nil
	}
	if m.Codex.ThreadID != "" {
		return m.Codex.ThreadID, nil
	}
	return session.ObservationIdentity(m.Workspace, m.Slug, filepath.Join(m.Workspace, m.Root, m.Slug), "")
}

type Caller struct {
	Root, Workspace, Slug, Actor, Identity, DevSession, AuthorityDir, HostProfile string
	CodexThread                                                                   string
	// Browser calls must go through protected navigation for managed sessions.
	Browser, Protected bool
}

func (c Caller) Execute(ctx context.Context, r Request, expected string) (Result, error) {
	var zero Result
	slug := c.Slug
	if r.Session != "" {
		slug = r.Session
	}
	peer := slug != c.Slug
	read := r.Action == "list" || r.Action == "get"
	if peer && !read {
		return zero, ErrDenied
	}
	if !read || c.CodexThread != "" {
		dir := c.AuthorityDir
		if dir == "" {
			// Codex reporting calls run outside the session shell.
			m, err := session.Find(c.Workspace, c.Slug)
			if err != nil || !filepath.IsAbs(m.Codex.SocketPath) {
				return zero, ErrDenied
			}
			dir = filepath.Join(filepath.Dir(m.Codex.SocketPath), "authority")
		}
		lock, err := session.LockRuntimeShared(dir, c.Slug)
		if err != nil {
			return zero, ErrDenied
		}
		defer lock.Close()
		if c.CodexThread != "" {
			store, err := teamruntime.NewStore(c.Root, c.Workspace)
			if err != nil {
				return zero, err
			}
			// Roster edits share runtime admission. Hold the member's seat
			// through use. Only the lead can start a delivery subprocess.
			if c.Actor != "lead" {
				release, err := store.TryLockOperationShared(ctx, c.Slug)
				if err != nil {
					return zero, ErrDenied
				}
				defer release()
			}
			current, err := store.ResolveReadyConversation(c.Slug, c.Identity, c.Actor)
			if err != nil || current.ThreadID != c.CodexThread {
				return zero, ErrDenied
			}
		}
	}
	origin, err := session.FindTracking(c.Workspace, c.Slug)
	if err != nil {
		return zero, ErrDenied
	}
	identity, err := Scope(origin)
	if err != nil || c.Browser && c.Protected != (origin.Backend != nil) || c.Identity != "" && identity != c.Identity || c.Actor != "operator" && (origin.Archived || origin.Terminal || origin.Creation.State == "creating") {
		return zero, ErrDenied
	}
	target := origin
	if peer {
		target, err = session.FindTracking(c.Workspace, slug)
		if err != nil {
			return zero, ErrDenied
		}
	}
	scope, err := Scope(target)
	if err != nil {
		return zero, err
	}
	if expected != "" && expected != scope {
		return zero, ErrScopeChanged
	}
	s := Space{Root: c.Root, Workspace: c.Workspace, Slug: slug, Scope: scope, Actor: c.Actor,
		NotifyVia: "send", ReadOnly: peer || target.Archived || target.Terminal || target.Creation.State == "creating", Owners: []string{"lead"}}
	if !read {
		pending, err := session.PendingLifecycle(c.Workspace, slug)
		if err != nil || pending != "" {
			return zero, ErrDenied
		}
	}
	if !peer && !s.ReadOnly {
		store, err := teamruntime.NewStore(c.Root, c.Workspace)
		if err != nil {
			return zero, err
		}
		if target.Backend != nil {
			roster, err := store.LoadSnajpagent(slug)
			if err == nil {
				if roster.SessionIncarnation != scope {
					return zero, ErrDenied
				}
				// Managed team assignment starts a writer and commits its initial
				// input under exclusive custody. Keep that in the Team controls.
				s.NotifyVia = "team"
				if roster.RoomIRC != nil {
					s.NotifyVia = "room"
				}
				for _, m := range roster.Members {
					if m.Ready != nil && m.Ready.Startup != nil {
						s.NotifyVia = "room"
					}
					s.Owners = append(s.Owners, m.Selection.Address)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return zero, ErrDenied
			}
		} else if target.Codex.ThreadID != "" {
			roster, err := store.Load(slug, scope)
			if err == nil {
				for _, m := range roster.Members {
					if m.State == "ready" && m.RemovedAt == nil && m.RetireIntent == "" {
						s.Owners = append(s.Owners, m.Address)
					}
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return zero, ErrDenied
			}
		}
	}
	if !read && c.Actor != "operator" && !slices.Contains(s.Owners, c.Actor) {
		return zero, ErrDenied
	}
	if c.DevSession != "" && target.Backend == nil {
		s.Send = func(ctx context.Context, slug, owner, id, text string) error {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, c.DevSession, "team", "assign", slug, "--as-is", "--to", owner, "--message-id", id, "--message-stdin")
			cmd.Dir = c.Workspace
			cmd.WaitDelay = 5 * time.Second
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "DEV_SESSION_") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "DEV_WORKSPACES_STATE="+c.Root)
			if c.HostProfile != "" {
				cmd.Env = append(cmd.Env, "DEV_WORKSPACES_PROFILE="+c.HostProfile)
			}
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
	}
	return s.Run(ctx, r)
}

func (c Caller) Tool(ctx context.Context, r Request) (string, bool) {
	data, err := c.ToolResult(ctx, r)
	if err != nil {
		return PublicError(err), true
	}
	return string(data), false
}

// ToolResult runs a request once and returns a bounded JSON object. Delivery
// confirmation can fail after commit, even if a notification was received.
func (c Caller) ToolResult(ctx context.Context, r Request) (json.RawMessage, error) {
	result, err := c.Execute(ctx, r, "")
	if err != nil {
		return nil, err
	}
	return formatToolResult(r, result)
}

func Uncertain(err error) bool { return errors.Is(err, errUncertain) }

func formatToolResult(r Request, result Result) (json.RawMessage, error) {
	// Keep native replies inside the managed writer's 128 KiB result
	// packet, including the second JSON encoding of the text field.
	for i := range result.Items {
		item := &result.Items[i]
		// History already contains the complete note. Avoid duplicating it
		// on get, and only preview the latest update on the queue.
		if r.Action == "get" {
			item.Latest = nil
		} else if r.Action == "list" {
			item.Description = ""
			if item.Latest != nil {
				if text := []rune(item.Latest.Note); len(text) > 256 {
					item.Latest.Note = string(text[:256]) + "…"
				}
			}
		}
	}
	for {
		data, err := json.Marshal(result)
		if err != nil {
			return nil, errors.Join(errUncertain, err)
		}
		encoded, err := json.Marshal(string(data))
		if err == nil && len(encoded) < 127<<10 {
			return data, nil
		}
		switch {
		case r.Action == "list" && len(result.Items) > 1:
			result.Items = result.Items[:len(result.Items)/2]
			result.NextOffset = r.Offset + len(result.Items)
		case r.Action == "get" && len(result.History) > 1:
			result.History = result.History[:len(result.History)/2]
			result.NextOffset = r.Offset + len(result.History)
		case len(result.Items) == 1 && !result.Compact:
			// One escaped note can occupy most of the packet. Preserve its
			// history and the saved revision even when metadata cannot fit.
			item := &result.Items[0]
			item.Description, item.Latest, item.Labels = "", nil, nil
			item.Depends, item.Waiting = nil, nil
			result.Owners = nil
			result.Compact = true
		default:
			if len(result.Items) == 1 && (r.Action == "create" || r.Action == "update" || r.Action == "send") {
				item := result.Items[0]
				return json.Marshal(map[string]any{"compact": true, "items": []map[string]any{{
					"id": item.ID, "version": item.Version, "delivery": item.Delivery,
				}}})
			}
			return nil, problem("The task is too large for this tool. Check it in the portal before retrying.")
		}
	}
}
