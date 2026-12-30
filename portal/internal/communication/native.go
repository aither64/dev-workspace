package communication

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type NativeClient interface {
	ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error)
	ReadActivity(context.Context, string) (codex.ActivitySnapshot, error)
	SendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, error)
	ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error)
}

// NativeOriginalProof is optional; old operational clients stay lookup-only.
type NativeOriginalProof interface {
	SendAttemptedWithOptionsResumable(context.Context, string, string, string, string, codex.TurnOptions) (bool, error)
	IsPreparedSendWithOptions(string, string, string, string, codex.TurnOptions) (bool, error)
}

type Native struct {
	Workspace, StateRoot, AuthorityDir, Socket string
	Client                                     NativeClient
	Admission                                  func(Identity) error
}

func IdentityFor(workspace, slug string, archived bool) (Identity, error) {
	summary, err := session.Find(workspace, slug)
	if err != nil {
		return Identity{}, err
	}
	if summary.Codex.ThreadID == "" || summary.Archived && !archived {
		return Identity{}, errors.New("session has no available lead")
	}
	if !archived && summary.Creation.State == "creating" {
		return Identity{}, errors.New("session initialization has not finished")
	}
	if !archived {
		owner, err := session.PendingLifecycle(workspace, slug)
		if err != nil {
			return Identity{}, err
		}
		if owner != "" {
			return Identity{}, errors.New("session lifecycle operation is unfinished")
		}
	}
	incarnation, err := session.ObservationIdentity(workspace, slug, filepath.Join(workspace, summary.Root, slug), summary.Codex.ThreadID)
	return Identity{slug, summary.Codex.ThreadID, incarnation}, err
}

// ResolveLead authenticates a current native lead and returns its stable grant
// identity. A former lead or a team member cannot act for the session.
func ResolveLead(workspace, thread string, stateRoots ...string) (Identity, error) {
	if thread == "" {
		return Identity{}, errors.New("native caller thread is required")
	}
	summaries, err := session.List(workspace)
	if err != nil {
		return Identity{}, err
	}
	var found Identity
	for _, summary := range summaries {
		candidate := summary.Codex.ThreadID
		if summary.Codex.BindingSchema >= 3 {
			// Select with small authority records; fully resolve only a match.
			authority, err := session.LoadRuntimeAuthority(filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority"), summary.Slug, workspace)
			if err != nil || authority.CodexActiveThreadID != thread || len(stateRoots) != 1 {
				continue
			}
			candidate, err = (Native{Workspace: workspace, StateRoot: stateRoots[0]}).CurrentLeadThread(Identity{Slug: summary.Slug, Thread: summary.Codex.ThreadID})
			if err != nil {
				return Identity{}, err
			}
		}
		if candidate == thread {
			if found.Thread != "" {
				return Identity{}, errors.New("ambiguous calling lead")
			}
			found, err = IdentityFor(workspace, summary.Slug, false)
			if err != nil {
				return Identity{}, err
			}
		}
	}
	if found.Thread == "" {
		return Identity{}, errors.New("only a current session lead can communicate with other sessions")
	}
	return found, nil
}

// Grants retain their original session identity across provider forks. Runtime
// locks keep the route stable during dispatch; resolving it grants no permission.
func (n Native) CurrentLeadThread(id Identity) (string, error) {
	store, err := teamruntime.NewStore(n.StateRoot, n.Workspace)
	if err != nil {
		return "", err
	}
	current, err := store.ResolveReadyConversation(id.Slug, id.Thread, "lead")
	return current.ThreadID, err
}

// RequireCurrentCaller rechecks native caller metadata after session-lock waits.
func (n Native) RequireCurrentCaller(id Identity, thread string) error {
	current, err := n.CurrentLeadThread(id)
	if err != nil || current != thread {
		return errors.New("calling lead is no longer current")
	}
	return nil
}

func (n Native) Service() (Service, error) {
	store, err := NewStore(n.StateRoot, n.Workspace)
	if err != nil {
		return Service{}, err
	}
	return Service{Store: store, Transport: n,
		Resolve: func(slug string) (Identity, error) { return IdentityFor(n.Workspace, slug, false) },
		Lock: func(ctx context.Context, slug string) (func(), error) {
			lock, err := session.LockRuntimeSharedContext(ctx, n.AuthorityDir, slug)
			if err != nil {
				return nil, err
			}
			return func() { _ = lock.Close() }, nil
		},
	}, nil
}

func (n Native) Ready(ctx context.Context, id Identity) (string, error) {
	if n.Admission != nil {
		if err := n.Admission(id); err != nil {
			return "Recipient provider is paused or changing. Check its provider status; delivery will retry when the operation clears.", nil
		}
	}
	authority, err := session.LoadRuntimeAuthority(n.AuthorityDir, id.Slug, n.Workspace)
	if err != nil || authority.State != "ready" || authority.CodexThreadID != id.Thread || authority.CodexSocketPath != n.Socket {
		return "Recipient runtime is stopped or unavailable. Open the recipient session and resume it if execution is authorized.", nil
	}
	thread, err := n.CurrentLeadThread(id)
	if err != nil {
		return "Recipient lead binding cannot be verified. Check its provider operation; an operator must repair an inconsistent binding.", nil
	}
	recovery, err := (session.RecoveryStore{Root: n.StateRoot, Workspace: n.Workspace}).Load(id.Slug)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "Recipient has no saved execution permission. Open the recipient session and use Resume if execution is authorized.", nil
		}
		return "Recipient execution permission cannot be read. An operator must repair recovery state; delivery will retry.", nil
	}
	epoch, err := session.SocketIdentity(n.Socket)
	if err != nil {
		return "Recipient runtime socket is unavailable. An operator must restore the runtime; delivery will retry.", nil
	}
	if recovery.ThreadID != id.Thread || recovery.SocketPath != n.Socket {
		return "Recipient recovery identity does not match the session. An operator must repair recovery state; delivery remains held.", nil
	}
	if recovery.SocketIdentity != epoch {
		return "Recipient execution permission belongs to an earlier runtime. Open the recipient session and use Resume if execution is authorized.", nil
	}
	if !recovery.Active(thread, epoch) {
		return "Recipient lead execution is held. Open the recipient session and use Resume if execution is authorized; delivery will retry.", nil
	}
	metadata, err := n.Client.ReadThreadMetadata(ctx, thread, false)
	if err != nil || metadata.ID != thread || metadata.Cwd != filepath.Join(n.Workspace, "work", id.Slug) {
		return "Recipient conversation identity cannot be verified. An operator must check the current lead binding; delivery remains held.", nil
	}
	activity, err := n.Client.ReadActivity(ctx, thread)
	if err != nil || activity.Stale || activity.ThreadID != thread {
		return "Recipient activity is unavailable. Delivery will retry when fresh activity can be read.", nil
	}
	if activity.WaitReason == "userInput" {
		return "Recipient is waiting for an answer. Respond in the recipient session; delivery will retry afterward.", nil
	}
	if activity.WaitReason == "approval" {
		return "Recipient is waiting for approval. Approve or deny the request in the recipient session; delivery will retry afterward.", nil
	}
	if activity.CurrentState != "idle" && activity.CurrentState != "working" && activity.CurrentState != "waiting" {
		return "Recipient activity is unavailable. Delivery will retry when fresh activity can be read.", nil
	}
	return "", nil
}

func (n Native) Prepare(ctx context.Context, id Identity) (codex.TurnOptions, error) {
	store, err := teamruntime.NewStore(n.StateRoot, n.Workspace)
	if err != nil {
		return codex.TurnOptions{}, err
	}
	instructions := ""
	roster, err := store.Load(id.Slug, id.Thread)
	if err == nil {
		instructions = roster.LeadInstructions
	} else if !errors.Is(err, os.ErrNotExist) {
		return codex.TurnOptions{}, err
	}
	policy, err := workspacecodex.CurrentLeadThreadPolicy(ctx, n.StateRoot, n.Workspace, id.Slug, id.Thread, instructions)
	if err != nil {
		return codex.TurnOptions{}, err
	}
	return codex.TurnOptions{ThreadPolicy: policy}, nil
}

func (n Native) Send(ctx context.Context, m Message) (codex.SendReceipt, error) {
	thread, err := n.CurrentLeadThread(m.To)
	if err != nil {
		return codex.SendReceipt{}, err
	}
	return n.Client.SendWithOptions(ctx, thread, m.Envelope, m.ID, "communication:"+m.GrantID, *m.Options)
}

func (n Native) Reconcile(ctx context.Context, m Message) (codex.SendReceipt, bool, error) {
	if m.Options == nil {
		return codex.SendReceipt{}, false, errors.New("missing saved delivery options")
	}
	store, err := teamruntime.NewStore(n.StateRoot, n.Workspace)
	if err != nil {
		return codex.SendReceipt{}, false, err
	}
	// Receipt lookup stays available after Stop/archive and during transitions.
	// This history-only route grants no execution or resubmission permission.
	current, err := store.ResolveHistoryConversation(m.To.Slug, m.To.Thread, "lead", m.To.Thread)
	if err != nil {
		return codex.SendReceipt{}, false, err
	}
	// The managed client finds the original owner across provider history and
	// refuses to dispatch an unresolved ancestor reservation.
	return n.Client.ReconcileSendWithOptions(ctx, current.ThreadID, m.Envelope, m.ID, "communication:"+m.GrantID, *m.Options)
}

func (n Native) CanSubmitOriginal(ctx context.Context, m Message) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	proof, ok := n.Client.(NativeOriginalProof)
	if !ok || m.Options == nil || m.Envelope == "" {
		return false, errors.New("original submission proof unavailable")
	}
	thread, err := n.CurrentLeadThread(m.To)
	if err != nil {
		return false, err
	}
	attempted, err := proof.SendAttemptedWithOptionsResumable(ctx, thread, m.Envelope, m.ID, "communication:"+m.GrantID, *m.Options)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !attempted {
		return true, nil
	}
	prepared, err := proof.IsPreparedSendWithOptions(thread, m.Envelope, m.ID, "communication:"+m.GrantID, *m.Options)
	if canceled := ctx.Err(); canceled != nil {
		return false, canceled
	}
	return prepared, err
}

// LeadExchange serves a Codex caller from the selected viewer while the
// installed profile still has an older communication command. The caller
// holds the package transition and selection through the write.
func (n Native) LeadExchange(ctx context.Context, id Identity, thread string, req Request) (EndpointView, error) {
	s, err := n.Service()
	if err != nil {
		return EndpointView{}, err
	}
	caller := EndpointRecord{Codex: &id}
	s.ResolveEndpoint = func(slug string) (EndpointRecord, error) { return EndpointFor(n.Workspace, n.StateRoot, slug, false) }
	check := func() error { return n.RequireCurrentCaller(id, thread) }
	if err := check(); err != nil {
		return EndpointView{}, err
	}
	s.AuthorizeEndpoint = func(context.Context, EndpointRecord) error { return check() }
	s.Store.Schema2Write = func(_ context.Context, run func() error) error {
		if err := check(); err != nil {
			return err
		}
		return run()
	}
	var view EndpointView
	if req.Action == "list" || req.Action == "history" {
		view, err = s.ReadEndpoint(ctx, caller)
	} else {
		peer, lookup := s.ResolveEndpoint(req.Peer)
		if lookup != nil {
			return EndpointView{}, lookup
		}
		view, err = s.RunLeadExchange(ctx, caller, req, LeadPairScope(caller, peer))
	}
	if err != nil {
		return EndpointView{}, err
	}
	return view.LeadMessages(req), check()
}
