package communication

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type nativeFixture struct {
	NativeClient
	metadata   codex.ThreadMetadata
	activity   codex.ActivitySnapshot
	reads      []string
	sends      []Message
	reconciles []string
	confirmed  bool
}

func (f *nativeFixture) ReadThreadMetadata(_ context.Context, thread string, _ bool) (codex.ThreadMetadata, error) {
	f.reads = append(f.reads, "metadata:"+thread)
	return f.metadata, nil
}
func (f *nativeFixture) ReadActivity(_ context.Context, thread string) (codex.ActivitySnapshot, error) {
	f.reads = append(f.reads, "activity:"+thread)
	return f.activity, nil
}

func (f *nativeFixture) SendWithOptions(_ context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	f.sends = append(f.sends, Message{ID: id, To: Identity{Thread: thread}, Envelope: text, Options: &options})
	return codex.SendReceipt{ClientUserMessageID: id, TurnID: "received"}, nil
}
func (f *nativeFixture) ReconcileSendWithOptions(_ context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, bool, error) {
	f.reconciles = append(f.reconciles, thread)
	if f.confirmed {
		return codex.SendReceipt{ClientUserMessageID: id, TurnID: "original-turn"}, true, nil
	}
	return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("original ancestor reservation cannot dispatch")}
}
func writeNativeManifest(t *testing.T, root, slug, body string) {
	t.Helper()
	path := filepath.Join(root, "work", slug)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"portal.yml": body, "state.md": "---\nlifecycle: active\n---\n", "plan.md": "fixture\n"} {
		if err := os.WriteFile(filepath.Join(path, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativePreservesRecipientSettingsAndHolds(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	authority := filepath.Join(root, "authority")
	if err := os.Mkdir(authority, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(root, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	id := Identity{"receiver", "receiver-thread", "identity"}
	writeNativeManifest(t, root, id.Slug, "schema: 1\nslug: receiver\ncodex:\n  thread_id: receiver-thread\nrepositories: []\n")
	client := &nativeFixture{metadata: codex.ThreadMetadata{ID: id.Thread, Cwd: filepath.Join(root, "work", id.Slug)}, activity: codex.ActivitySnapshot{CurrentState: "idle"}}
	n := Native{Workspace: root, StateRoot: root, AuthorityDir: authority, Socket: socket, Client: client}
	a := session.RuntimeAuthority{Schema: 1, State: "ready", Slug: id.Slug, Workspace: root, TmuxSocket: filepath.Join(root, "tmux"), TmuxSessionID: "$1", CodexThreadID: id.Thread, CodexSocketPath: socket, CodexClientVersion: "0.160.0"}
	data, _ := json.Marshal(a)
	if err := os.WriteFile(filepath.Join(authority, id.Slug+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	recovery := session.RecoveryStore{Root: root, Workspace: root}
	if err := recovery.Set(ctx, id.Slug, id.Thread, socket, true, true); err != nil {
		t.Fatal(err)
	}
	for _, activity := range []codex.ActivitySnapshot{{CurrentState: "idle"}, {CurrentState: "working"}, {CurrentState: "waiting", WaitReason: "sleep"}} {
		activity.ThreadID = id.Thread
		client.activity = activity
		if reason, err := n.Ready(ctx, id); reason != "" || err != nil {
			t.Fatalf("eligible recipient held: %s %v", reason, err)
		}
	}
	for _, reason := range []string{"approval", "userInput"} {
		client.activity = codex.ActivitySnapshot{ThreadID: id.Thread, CurrentState: "waiting", WaitReason: reason}
		if held, _ := n.Ready(ctx, id); held == "" {
			t.Fatalf("%s was not held", reason)
		}
	}
	client.activity = codex.ActivitySnapshot{ThreadID: id.Thread, CurrentState: "idle"}
	if err := recovery.Set(ctx, id.Slug, id.Thread, socket, false, false); err != nil {
		t.Fatal(err)
	}
	if held, _ := n.Ready(ctx, id); held == "" {
		t.Fatal("stopped recipient activated")
	}
	store, err := teamruntime.NewStore(root, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(ctx, id.Slug, id.Thread, true, func(r *teamruntime.Roster) error {
		r.PresetID = "solo"
		r.CatalogDigest = strings.Repeat("a", 64)
		r.TeamDigest = strings.Repeat("b", 64)
		r.LeadModel = "retained-model"
		r.LeadEffort = "xhigh"
		r.LeadInstructions = "Keep the recipient task constraints."
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	options, err := n.Prepare(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if options.Model != "" || options.ReasoningEffort != "" {
		t.Fatal("delivery overrides retained settings")
	}
	if !strings.Contains(options.ThreadPolicy.DeveloperInstructions, "Keep the recipient task constraints.") {
		t.Fatal("delivery dropped retained instructions")
	}
}

type nativeProofFixture struct {
	NativeClient
	attempted, prepared bool
	err                 error
	cancel              context.CancelFunc
	calls               []string
	message             Message
}

func (f *nativeProofFixture) SendAttemptedWithOptionsResumable(_ context.Context, thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	f.calls = append(f.calls, "history")
	if thread != f.message.To.Thread || text != f.message.Envelope || id != f.message.ID || action != "communication:"+f.message.GrantID || !reflect.DeepEqual(options, *f.message.Options) {
		return false, errors.New("changed original")
	}
	if f.cancel != nil {
		f.cancel()
	}
	return f.attempted, f.err
}
func (f *nativeProofFixture) IsPreparedSendWithOptions(thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	f.calls = append(f.calls, "prepared")
	if thread != f.message.To.Thread || text != f.message.Envelope || id != f.message.ID || action != "communication:"+f.message.GrantID || !reflect.DeepEqual(options, *f.message.Options) {
		return false, errors.New("changed prepared original")
	}
	return f.prepared, f.err
}
func TestNativeOriginalSubmissionRequiresPositiveProof(t *testing.T) {
	root := t.TempDir()
	writeNativeManifest(t, root, "receiver", "schema: 1\nslug: receiver\ncodex:\n  thread_id: original-thread\nrepositories: []\n")
	m := Message{ID: strings.Repeat("a", 32), GrantID: strings.Repeat("b", 32), To: Identity{Slug: "receiver", Thread: "original-thread"}, Envelope: "exact envelope", Options: &codex.TurnOptions{Model: "original-model"}}
	for _, tc := range []struct {
		name                      string
		attempted, prepared, want bool
		err                       error
		cancel                    bool
	}{
		{name: "complete-negative", want: true}, {name: "exact-prepared", attempted: true, prepared: true, want: true},
		{name: "native-attempt", attempted: true}, {name: "incomplete", err: context.DeadlineExceeded}, {name: "canceled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &nativeProofFixture{message: m, attempted: tc.attempted, prepared: tc.prepared, err: tc.err}
			if tc.cancel {
				f.cancel = cancel
			}
			got, err := (Native{Client: f, Workspace: root, StateRoot: root}).CanSubmitOriginal(ctx, m)
			if got != tc.want || tc.want && err != nil {
				t.Fatal(got, err)
			}
			if (tc.err != nil || tc.cancel) && err == nil {
				t.Fatal("incomplete proof lost its error")
			}
			if !tc.attempted && len(f.calls) != 1 {
				t.Fatal(f.calls)
			}
		})
	}
	if ok, err := (Native{Client: &nativeFixture{}}).CanSubmitOriginal(context.Background(), m); ok || err == nil {
		t.Fatal("old client supplied proof")
	}
}

// A provider fork changes the native lead while the grant identity stays put.
func boundCommunicationFixture(t *testing.T) (Native, Identity, *nativeFixture, session.RecoveryStore) {
	t.Helper()
	// Keep Unix socket paths below the platform limit, including subtest names.
	root, err := os.MkdirTemp("", "comm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	socket := filepath.Join(root, "runtime", "fixture", "app-server.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	authorityDir := filepath.Join(filepath.Dir(socket), "authority")
	if err := os.MkdirAll(authorityDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeNativeManifest(t, root, "receiver", fmt.Sprintf("schema: 6\nslug: receiver\nrepositories: []\ncodex:\n  thread_id: origin\n  socket_path: %s\n  client_version: 0.174.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", socket))
	catalog := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(catalog, []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
	incarnation := strings.Repeat("a", 64)
	state := codexproviders.State{Schema: 3, Workspace: "fixture", Root: root, Socket: socket, Active: "openai", BindingRevision: 2,
		Bindings: map[string]codexproviders.SessionBinding{"receiver": {RootThreadID: "origin", Incarnation: incarnation, Revision: 2,
			Conversations: map[string]codexproviders.ConversationBinding{"origin": {Member: "lead", ThreadID: "current", Provider: "openai", OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", EvidenceDigest: strings.Repeat("c", 64)}}}}}
	authority := session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "receiver", Workspace: root, TmuxSocket: filepath.Join(root, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: incarnation, CodexThreadID: "origin", CodexActiveThreadID: "current", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.174.0"}
	statePath, err := codexproviders.StatePath(root, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Workspace: "fixture", Root: root, Socket: socket, PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("e", 64), Participants: []codexproviders.BindingParticipant{{Key: codexproviders.BindingKey{Workspace: root, Slug: "receiver", RootThreadID: "origin", Incarnation: incarnation, Member: "lead", OriginalThreadID: "origin"}, OldThreadID: "origin", NewThreadID: "current", OldProvider: "openai", NewProvider: "openai"}}}
	sealed, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	binding := state.Bindings["receiver"]
	conversation := binding.Conversations["origin"]
	conversation.EvidenceDigest = fmt.Sprintf("%x", sha256.Sum256(sealed))
	binding.Conversations["origin"] = conversation
	state.Bindings["receiver"] = binding
	if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), evidence.OperationID+".snapshot.json.evidence"), sealed, 0600); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string]any{statePath: state, filepath.Join(authorityDir, "receiver.json"): authority} {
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
	recovery := session.RecoveryStore{Root: root, Workspace: root}
	if err := recovery.Set(context.Background(), "receiver", "origin", socket, true, true); err != nil {
		t.Fatal(err)
	}
	if err := recovery.Update(context.Background(), "receiver", func(r *session.Recovery) error { r.ActiveThreads = []string{"current"}; return nil }); err != nil {
		t.Fatal(err)
	}
	id, err := IdentityFor(root, "receiver", false)
	if err != nil {
		t.Fatal(err)
	}
	client := &nativeFixture{metadata: codex.ThreadMetadata{ID: "current", Cwd: filepath.Join(root, "work", "receiver")}, activity: codex.ActivitySnapshot{ThreadID: "current", CurrentState: "idle"}}
	return Native{Workspace: root, StateRoot: root, AuthorityDir: authorityDir, Socket: socket, Client: client}, id, client, recovery
}

func TestNativePrepareCurrentLeadGoalPolicy(t *testing.T) {
	n, receiver, client, _ := boundCommunicationFixture(t)
	ctx := context.Background()
	store, err := teamruntime.NewStore(n.StateRoot, n.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	const role = "Keep this retained recipient role."
	if _, err := store.Update(ctx, receiver.Slug, receiver.Thread, true, func(r *teamruntime.Roster) error {
		r.PresetID, r.CatalogDigest, r.TeamDigest = "solo", strings.Repeat("a", 64), strings.Repeat("b", 64)
		r.LeadModel, r.LeadEffort, r.LeadInstructions = "retained-model", "xhigh", role
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Communication keeps the original grant identity; goal permission belongs
	// to its exact current native lead and durable provider-binding incarnation.
	scope, err := workspacecodex.GoalPolicyScope(n.Workspace, receiver.Slug, receiver.Thread, "current", n.StateRoot)
	if err != nil {
		t.Fatal(err)
	}
	policies := userstate.GoalPolicyStore{Root: n.StateRoot, Workspace: n.Workspace}
	base := workspacecodex.LeadThreadPolicy(receiver.Slug, n.Workspace, role)
	for _, tc := range []struct {
		name             string
		enabled, pending bool
		instruction      string
	}{
		{"enabled", true, false, "Automatic goal maintenance is enabled for this exact session lead."},
		{"off", false, false, "Automatic goal maintenance is disabled for this session lead."},
		{"pending", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := policies.Save(userstate.GoalPolicy{Schema: 1, Scope: scope, Enabled: tc.enabled, Pending: tc.pending}); err != nil {
				t.Fatal(err)
			}
			options, err := n.Prepare(ctx, receiver)
			if tc.pending {
				if !errors.Is(err, userstate.ErrGoalPolicyPending) {
					t.Fatal("pending current-lead policy admitted communication", options, err)
				}
				return
			}
			if err != nil || !strings.Contains(options.ThreadPolicy.DeveloperInstructions, tc.instruction) || !strings.Contains(options.ThreadPolicy.DeveloperInstructions, role) {
				t.Fatal("current native lead setting or retained role missing", options, err)
			}
			if options.Model != "" || options.ReasoningEffort != "" || options.ThreadPolicy.Sandbox != base.Sandbox || options.ThreadPolicy.ApprovalPolicy != base.ApprovalPolicy || options.ThreadPolicy.MCPServer != base.MCPServer {
				t.Fatal("goal preparation replaced retained settings or access", options)
			}
		})
	}
	if len(client.reads) != 0 || len(client.sends) != 0 || len(client.reconciles) != 0 {
		t.Fatal("policy preparation touched native execution or receipts", client)
	}
}

func TestNativeCurrentLeadKeepsGrantAndQueuedDelivery(t *testing.T) {
	n, receiver, client, recovery := boundCommunicationFixture(t)
	ctx := context.Background()
	if reason, err := n.Ready(ctx, receiver); reason != "" || err != nil {
		t.Fatal(reason, err)
	}
	if !reflect.DeepEqual(client.reads, []string{"metadata:current", "activity:current"}) {
		t.Fatal(client.reads)
	}
	for _, thread := range []string{"origin", "member", "unknown"} {
		if _, err := ResolveLead(n.Workspace, thread, n.StateRoot); err == nil {
			t.Fatalf("accepted former/foreign caller %s", thread)
		}
	}
	if caller, err := ResolveLead(n.Workspace, "current", n.StateRoot); err != nil || caller != receiver {
		t.Fatal(caller, err)
	}
	if err := n.RequireCurrentCaller(receiver, "origin"); err == nil {
		t.Fatal("accepted old caller after a wait")
	}
	writeNativeManifest(t, n.Workspace, "sender", "schema: 1\nslug: sender\ncodex:\n  thread_id: sender-thread\nrepositories: []\n")
	sender, err := IdentityFor(n.Workspace, "sender", false)
	if err != nil {
		t.Fatal(err)
	}
	service, err := n.Service()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Run(ctx, sender, Request{Action: "allow", Peer: receiver.Slug, Approval: "fixture user approved the pair"}); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("d", 32)
	if _, err := service.Run(ctx, sender, Request{Action: "send", Peer: receiver.Slug, MessageID: id, Message: "retained handoff"}); err != nil {
		t.Fatal(err)
	}
	client.reads = nil
	if err := recovery.Update(ctx, receiver.Slug, func(r *session.Recovery) error { r.ActiveThreads = []string{}; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := service.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	view, err := service.Read(ctx, sender)
	if err != nil {
		t.Fatal(err)
	}
	if view.Messages[0].Status != "held" || !strings.Contains(view.Messages[0].Detail, "Resume") || len(client.sends) != 0 || len(client.reads) != 0 {
		t.Fatal(view, client.reads)
	}
	if err := recovery.Update(ctx, receiver.Slug, func(r *session.Recovery) error { r.ActiveThreads = []string{"current"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := service.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := service.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	view, err = service.Read(ctx, sender)
	if err != nil {
		t.Fatal(err)
	}
	if view.Messages[0].Status != "delivered" || view.Messages[0].To != receiver || len(client.sends) != 1 || client.sends[0].To.Thread != "current" || client.sends[0].ID != id {
		t.Fatal(view, client.sends)
	}
	// Captured receipt recovery resolves the current lineage without changing
	// the saved options or sending again on an unknown ancestor outcome.
	captured := Message{ID: strings.Repeat("e", 32), GrantID: view.Grants[0].ID, From: sender, To: receiver, Status: "submitting", Text: "original", CreatedAt: time.Now().UTC(), Envelope: "original", Options: &codex.TurnOptions{Model: "saved-model"}}
	if err := service.Store.locked(ctx, true, func(st *state) error { st.Messages = append(st.Messages, captured); return service.Store.save(st) }); err != nil {
		t.Fatal(err)
	}
	if err := service.Dispatch(ctx, captured.ID); err != nil {
		t.Fatal(err)
	}
	if len(client.sends) != 1 || !reflect.DeepEqual(client.reconciles, []string{"current"}) {
		t.Fatal(client.sends, client.reconciles)
	}
	if err := service.Store.locked(ctx, false, func(st *state) error {
		m := st.Messages[1]
		if m.Status != "submitting" || m.Envelope != captured.Envelope || !reflect.DeepEqual(m.Options, captured.Options) {
			t.Fatal(m)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A reply retains the same pair approval and logical source after switching.
	if _, err := service.Run(ctx, receiver, Request{Action: "reply", Peer: sender.Slug, MessageID: strings.Repeat("f", 32), ReplyTo: id, Message: "reply"}); err != nil {
		t.Fatal(err)
	}
}

func TestNativeHoldReasonsDistinguishPermissionFailures(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*session.Recovery)
	}{
		{"held", "lead execution is held", func(r *session.Recovery) { r.ActiveThreads = []string{"origin"} }},
		{"epoch", "earlier runtime", func(r *session.Recovery) { r.SocketIdentity = "old-epoch" }},
		{"identity", "recovery identity", func(r *session.Recovery) { r.ThreadID = "another-root" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, id, client, recovery := boundCommunicationFixture(t)
			if err := recovery.Update(context.Background(), id.Slug, func(r *session.Recovery) error { tc.change(r); return nil }); err != nil {
				t.Fatal(err)
			}
			reason, err := n.Ready(context.Background(), id)
			if err != nil || !strings.Contains(reason, tc.want) || len(client.reads) != 0 {
				t.Fatal(reason, err, client.reads)
			}
		})
	}
	for _, mode := range []string{"missing", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			n, id, client, _ := boundCommunicationFixture(t)
			path := filepath.Join(n.StateRoot, "session-recovery", fmt.Sprintf("%x", sha256.Sum256([]byte(n.Workspace))), id.Slug+".json")
			want := "cannot be read"
			if mode == "missing" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				want = "no saved execution permission"
			} else {
				if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reason, err := n.Ready(context.Background(), id)
			if err != nil || !strings.Contains(reason, want) || len(client.reads) != 0 {
				t.Fatal(reason, err, client.reads)
			}
		})
	}
	for _, wait := range []string{"userInput", "approval"} {
		t.Run(wait, func(t *testing.T) {
			n, id, client, _ := boundCommunicationFixture(t)
			client.activity.CurrentState = "waiting"
			client.activity.WaitReason = wait
			reason, err := n.Ready(context.Background(), id)
			want := "Respond"
			if wait == "approval" {
				want = "Approve or deny"
			}
			if err != nil || !strings.Contains(reason, want) {
				t.Fatal(reason, err)
			}
		})
	}
}

func TestNativeReceiptLookupSurvivesStoppedOrArchivedRecipient(t *testing.T) {
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprint(archived), func(t *testing.T) {
			n, id, client, _ := boundCommunicationFixture(t)
			client.confirmed = true
			if err := os.Remove(filepath.Join(n.AuthorityDir, id.Slug+".json")); err != nil {
				t.Fatal(err)
			}
			if archived {
				dir := filepath.Join(n.Workspace, "work", id.Slug)
				manifest, err := os.ReadFile(filepath.Join(dir, "portal.yml"))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "portal.yml"), append(manifest, []byte("finalized_at: '2026-12-10T00:00:00Z'\n")...), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "state.md"), []byte("---\nlifecycle: archived\n---\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(n.Workspace, "archive"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(n.Workspace, "work", id.Slug), filepath.Join(n.Workspace, "archive", id.Slug)); err != nil {
					t.Fatal(err)
				}
			}
			original := Message{ID: strings.Repeat("a", 32), GrantID: strings.Repeat("b", 32), To: id, Envelope: "saved envelope", Options: &codex.TurnOptions{Model: "saved-model"}}
			receipt, found, err := n.Reconcile(context.Background(), original)
			if err != nil || !found || receipt.TurnID != "original-turn" || !reflect.DeepEqual(client.reconciles, []string{"current"}) || len(client.sends) != 0 {
				t.Fatal(receipt, found, err, client.reconciles)
			}
			if reason, _ := n.Ready(context.Background(), id); reason == "" {
				t.Fatal("passive receipt lookup granted execution")
			}
		})
	}
}
