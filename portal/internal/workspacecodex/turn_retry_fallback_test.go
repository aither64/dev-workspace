package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

func fallbackWireSource(t *testing.T, effort, targetProvider string) (*retrySettingsWire, turnretry.State) {
	t.Helper()
	ctx := context.Background()
	w := newRetrySettingsWire(t, false, "default")
	if _, err := w.client.QueueWithPolicy(ctx, w.thread, "managed fallback task", "fallback-managed-client", w.policy); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.turn, w.status, w.loaded, w.failureCode = "fallback-source", "failed", "systemError", "cyberPolicy"
	w.effort = effort
	w.queue = nil
	w.items = retrySettingsInput(w.turn, "fallback-managed-client", "managed fallback task")
	w.writeRollout(w.turn)
	w.mu.Unlock()
	tx, err := w.client.RetryStore().Lock(ctx, w.scope)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	tx.State.Boundary, err = session.ObservationIdentity(w.scope.Workspace, w.scope.Slug, w.cwd, w.scope.Root)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.client.RetryBackend().Prove(ctx, w.scope, &tx.State, w.turn); err != nil {
		t.Fatal(err)
	}
	w.client.PackageRoot = t.TempDir()
	directory := filepath.Join(w.client.PackageRoot, "share/dev-workspace")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	body := `{"schema":1,"rules":[{"id":"fixture-blue","backend":"codex","from":{"providers":["fixture"]},"on":["cyber_policy"],"target":{"provider":"` + targetProvider + `","model":"gpt-daybreak-blue-latest"},"continue":true}]}`
	if err := os.WriteFile(filepath.Join(directory, "provider-fallback.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := w.client.ProviderFallbackConfig()
	if err != nil {
		t.Fatal(err)
	}
	proof := tx.State.Proof(w.turn)
	selection := config.Match(providerfallback.FailureEvent{Backend: "codex", Provider: proof.Provider, Model: proof.Options.Model, ReasoningEffort: proof.Options.ReasoningEffort, Category: providerfallback.CyberPolicy}, 0)
	if selection == nil {
		t.Fatal("fixture did not match")
	}
	key := codexproviders.BindingKey{Workspace: w.scope.Workspace, Slug: w.scope.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: w.scope.Root, Member: "lead", OriginalThreadID: w.thread}
	if err := tx.State.PrepareFallback(turnretry.FallbackPlan{Key: key, Selection: *selection}, turnretry.Observation{Turn: w.turn, Status: "failed", Code: w.failureCode}, time.Now(), turnretry.Decision{Revision: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Capacity: true, Cybersecurity: true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	return w, tx.State
}

func TestFallbackSourceAdmissionOrdersStopAndDurableIntent(t *testing.T) {
	w, source := fallbackWireSource(t, "xhigh", "openai")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Setenv("DEV_WORKSPACE_NAME", "fixture-workspace")
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("fixture-only"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "fixture", Providers: []codexproviders.Provider{{ID: "openai", Label: "Subscription", Kind: "subscription"}, {ID: "fixture", Label: "Fixture", Kind: "codex-lb", BaseURL: "http://127.0.0.1:1/v1", TokenFile: token}}}
	data, _ := json.Marshal(catalog)
	catalogPath := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalogPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
	catalog, err := codexproviders.ReadCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	f := source.Fallback
	guard := source.FallbackGuard()
	key := f.Key
	state := codexproviders.State{Schema: 4, Workspace: "fixture-workspace", Root: w.scope.Workspace, Socket: w.scope.Socket, Active: "fixture", BindingRevision: 1, Bindings: map[string]codexproviders.SessionBinding{w.scope.Slug: {RootThreadID: w.scope.Root, Incarnation: key.Incarnation, Revision: 1, Conversations: map[string]codexproviders.ConversationBinding{w.scope.Thread: {Member: "lead", ThreadID: w.scope.Thread, Provider: "fixture"}}}}, Workers: map[string]codexproviders.WorkerSelection{}}
	state.Operation = &codexproviders.Operation{ID: f.ID, Target: "openai", CatalogDigest: catalog.Digest, Phase: "applying", Stage: "preparing", Strategy: "fork-v2", Session: w.scope.Slug, Sessions: []string{w.scope.Slug}, Roots: map[string]string{w.scope.Slug: w.scope.Root}, Blockers: []string{}, Worker: &key, Automatic: &guard, Model: f.Selection.Target.Model, ReasoningEffort: "xhigh", SourceModel: f.SourceProof.Options.Model, SourceReasoningEffort: "xhigh"}
	path, err := codexproviders.StatePath(w.client.RecoveryRoot, "fixture-workspace")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	policyScope := turnretry.PolicyScope{Workspace: w.scope.Workspace, Slug: w.scope.Slug, Root: w.scope.Root, Incarnation: source.Boundary}
	_, err = (turnretry.PolicyStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}).Update(ctx, policyScope, true, func(p *turnretry.Policy) error {
		p.Revision = f.SessionPolicyRevision
		p.Threads = []turnretry.ThreadPolicy{{Thread: w.scope.Thread, Suppressed: []turnretry.Suppression{}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	current := codexproviders.CurrentBinding{Key: key, Provider: "fixture", Socket: w.scope.Socket, Eligible: true}
	entered, release, done, stopped := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		done <- w.client.WithProviderFallbackSource(ctx, current, w.thread, guard, func() error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("first-intent guard failed", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() {
		tx, err := w.client.RetryStore().Lock(ctx, w.scope)
		if err != nil {
			stopped <- err
			return
		}
		turnretry.Stop(&tx.State)
		err = tx.Save()
		tx.Close()
		stopped <- err
	}()
	select {
	case err := <-stopped:
		t.Fatal("Stop overtook durable first intent", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	saved, err := w.client.RetryStore().Load(w.scope)
	if err != nil || !saved.Cancelled || saved.ValidateFallbackRecovery(guard) != nil {
		t.Fatal("Stop/recovery identity lost", err)
	}
	called := false
	if err := w.client.WithProviderFallbackSource(ctx, current, w.thread, guard, func() error { called = true; return nil }); err == nil || called {
		t.Fatal("saved Stop allowed another intent")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.starts != 0 || w.settings != 0 {
		t.Fatal("first-intent guard performed native effects")
	}
}

func TestFallbackSourceNativeProofFences(t *testing.T) {
	for _, change := range []string{"", "settings", "effort", "provider", "common", "policy", "newer", "cold", "active", "intermediate", "context-missing", "context-conflict", "permission"} {
		t.Run(change, func(t *testing.T) {
			w, source := fallbackWireSource(t, "xhigh", "openai")
			ctx := context.Background()
			w.mu.Lock()
			switch change {
			case "settings":
				w.model = "new-model"
			case "effort":
				w.effort = "low"
			case "provider":
				w.provider = "changed"
			case "common":
				w.client.retryCommonInstructions = "different"
			case "policy":
				w.policy.DeveloperInstructions = "different"
			case "newer":
				w.turn = "newer"
			case "cold":
				w.loaded = "notLoaded"
			case "active":
				w.loaded = "active"
			case "intermediate":
				w.status = "inProgress"
			case "context-missing":
				os.WriteFile(w.rollout, []byte(""), 0600)
			case "context-conflict":
				w.model = "conflicting"
				w.writeRollout(w.turn)
				w.model = "old-model"
			}
			starts, settings, resumes := w.starts, w.settings, w.resumes
			w.mu.Unlock()
			if change == "permission" {
				if err := (session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}).Set(ctx, w.scope.Slug, w.scope.Root, w.scope.Socket, false, true); err != nil {
					t.Fatal(err)
				}
			}
			err := w.client.checkProviderFallbackSource(ctx, source)
			if change == "" && err != nil || change != "" && err == nil {
				t.Fatalf("source %q result %v", change, err)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.starts != starts || w.settings != settings || w.resumes != resumes {
				t.Fatal("proof performed native effects")
			}
		})
	}
}

func fallbackWirePublication(t *testing.T, w *retrySettingsWire, source turnretry.State) (codexproviders.ResolvedBinding, codexproviders.ResolvedBinding, turnretry.PolicyScope) {
	t.Helper()
	policyScope := turnretry.PolicyScope{Workspace: w.scope.Workspace, Slug: w.scope.Slug, Root: w.scope.Root, Incarnation: source.Boundary}
	_, err := (turnretry.PolicyStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}).Update(context.Background(), policyScope, true, func(p *turnretry.Policy) error {
		p.Revision, p.Capacity, p.Cybersecurity = source.Fallback.SessionPolicyRevision, true, true
		p.Threads = []turnretry.ThreadPolicy{{Thread: w.scope.Thread, Suppressed: []turnretry.Suppression{}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	original := codexproviders.ResolvedBinding{Key: source.Fallback.Key, ThreadID: w.scope.Thread, Provider: source.Fallback.SourceProof.Provider, Socket: w.scope.Socket}
	child := codexproviders.ResolvedBinding{Key: original.Key, ThreadID: "fork-child", Provider: source.Fallback.Selection.Target.Provider, Revision: 8, Socket: w.scope.Socket}
	return original, child, policyScope
}

func TestFallbackCommittedPublicationOrdersStopAndAcknowledgement(t *testing.T) {
	w, source := fallbackWireSource(t, "xhigh", "openai")
	original, child, _ := fallbackWirePublication(t, w, source)
	// Publication needs only the already-proved tuples and local authority.
	// Closing the native client makes an accidental RPC fail this positive case.
	w.client.Client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
	entered, release := make(chan struct{}), make(chan struct{})
	done, stopped := make(chan error, 1), make(chan error, 1)
	calls := 0
	lost := errors.New("synthetic lost publication acknowledgement")
	go func() {
		done <- w.client.WithProviderFallbackCommittedPublication(ctx, original, child, source.FallbackGuard(), func() error {
			calls++
			if err := store.ProjectCodexWorkerBindings(ctx, w.scope.Slug, w.scope.Root, w.scope.Socket, source.Fallback.SourceProof.SocketIdentity, []session.CodexBindingChange{{Source: original, Destination: child}}, true); err != nil {
				return err
			}
			close(entered)
			select {
			case <-release:
				return lost
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("publication refused", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	record, err := store.Load(w.scope.Slug)
	if err != nil || record.Active(original.ThreadID, record.SocketIdentity) || !record.Active(child.ThreadID, source.Fallback.SourceProof.SocketIdentity) {
		t.Fatal("product projection did not transfer current source grant", record, err)
	}
	go func() {
		tx, err := w.client.RetryStore().Lock(ctx, w.scope)
		if err != nil {
			stopped <- err
			return
		}
		turnretry.Stop(&tx.State)
		err = tx.Save()
		tx.Close()
		stopped <- err
	}()
	select {
	case err := <-stopped:
		t.Fatal("Stop overtook publication acknowledgement", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-done; !errors.Is(err, lost) || calls != 1 {
		t.Fatal("publication error retried or lost", calls, err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if err := w.client.WithProviderFallbackCommittedPublication(ctx, original, child, source.FallbackGuard(), func() error { calls++; return nil }); err == nil || calls != 1 {
		t.Fatal("saved Stop allowed another publication", calls, err)
	}
	saved, err := w.client.RetryStore().Load(w.scope)
	if err != nil || !saved.Cancelled || saved.ValidateFallbackRecovery(source.FallbackGuard()) != nil {
		t.Fatal("publication changed Stop or recovery identity", err)
	}
	// Route-only replay may retain a published child; it cannot clear Stop.
	if err := store.ProjectCodexWorkerBindings(ctx, w.scope.Slug, w.scope.Root, w.scope.Socket, source.Fallback.SourceProof.SocketIdentity, []session.CodexBindingChange{{Source: original, Destination: child}}, false); err != nil {
		t.Fatal(err)
	}
	record, err = store.Load(w.scope.Slug)
	if err != nil || !record.Active(child.ThreadID, source.Fallback.SourceProof.SocketIdentity) {
		t.Fatal("lost acknowledgement discarded the existing grant", record, err)
	}
}

func TestFallbackCommittedPublicationFences(t *testing.T) {
	for _, change := range []string{"", "separate-revisions", "source-thread", "source-provider", "worker", "destination-worker", "destination-provider", "same-thread", "socket", "socket-epoch", "guard", "stop", "epoch", "binding", "common", "config", "boundary", "policy-revision", "preference", "suppressed", "released"} {
		t.Run(change, func(t *testing.T) {
			w, source := fallbackWireSource(t, "high", "openai")
			original, child, policyScope := fallbackWirePublication(t, w, source)
			w.client.Client.Close()
			ctx := context.Background()
			guard := source.FallbackGuard()
			switch change {
			case "source-thread":
				original.ThreadID = "other"
			case "source-provider":
				original.Provider = "other"
			case "worker":
				original.Key.Member, child.Key.Member = "other", "other"
			case "destination-worker":
				child.Key.Member = "other"
			case "destination-provider":
				child.Provider = "other"
			case "same-thread":
				child.ThreadID = original.ThreadID
			case "socket":
				child.Socket = "/other/socket"
			case "socket-epoch":
				if err := os.Rename(w.scope.Socket, w.scope.Socket+".previous"); err != nil {
					t.Fatal(err)
				}
				replacement, err := net.Listen("unix", w.scope.Socket)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { replacement.Close() })
			case "guard":
				guard.RetryEpoch++
			case "common":
				w.client.retryCommonInstructions = "changed"
			case "config":
				path := filepath.Join(w.client.PackageRoot, "share/dev-workspace/provider-fallback.json")
				data, err := os.ReadFile(path)
				if err != nil || os.WriteFile(path, []byte(strings.Replace(string(data), `"continue":true`, `"continue":false`, 1)), 0600) != nil {
					t.Fatal("cannot change fixture policy", err)
				}
			case "boundary":
				if err := os.Rename(w.cwd, w.cwd+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(w.cwd, 0700); err != nil {
					t.Fatal(err)
				}
			case "policy-revision", "preference", "suppressed":
				_, err := (turnretry.PolicyStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}).Update(ctx, policyScope, false, func(p *turnretry.Policy) error {
					if change == "policy-revision" {
						p.Revision = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
					} else if change == "preference" {
						p.Cybersecurity = false
					} else {
						p.Thread(w.scope.Thread).Suppressed = []turnretry.Suppression{{Chain: source.Chain}}
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			case "stop", "epoch", "binding", "released", "separate-revisions":
				tx, err := w.client.RetryStore().Lock(ctx, w.scope)
				if err != nil {
					t.Fatal(err)
				}
				if change == "stop" {
					turnretry.Stop(&tx.State)
				} else if change == "epoch" {
					if err := tx.State.InvalidateSettings(source.Fallback.Failure.Turn); err != nil {
						tx.Close()
						t.Fatal(err)
					}
				} else if change == "binding" {
					tx.State.Binding, tx.State.ManagedTurn = nil, nil
				} else if change == "separate-revisions" {
					// An unbound source has per-session revision zero even
					// when unrelated selections advanced the global CAS.
					tx.State.Fallback.Revision = 9
					child.Revision = 10
				} else {
					destination := w.scope
					destination.Thread = child.ThreadID
					if err := tx.State.ReleaseFallback(destination, strings.Repeat("b", 64)); err != nil {
						t.Fatal(err)
					}
				}
				err = tx.Save()
				tx.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			err := w.client.WithProviderFallbackCommittedPublication(ctx, original, child, guard, func() error { calls++; return nil })
			allowed := change == "" || change == "separate-revisions"
			if allowed && (err != nil || calls != 1) || !allowed && (err == nil || calls != 0) {
				t.Fatalf("publication %q calls=%d error=%v", change, calls, err)
			}
		})
	}
}

func TestFallbackDestinationReferenceHistoryAndFreshEffort(t *testing.T) {
	for _, target := range []string{"fixture", "openai"} {
		for _, effort := range []string{"low", "high", "xhigh"} {
			for _, hold := range []string{"", "source-context-missing", "source-context-conflict", "target-effort", "target-provider", "newer", "cold", "queue", "prompt", "goal", "permission-revoked", "permission-epoch"} {
				t.Run(target+"/"+effort+"/"+hold, func(t *testing.T) {
					w, source := fallbackWireSource(t, effort, target)
					ctx := context.Background()
					original, current, _ := fallbackWirePublication(t, w, source)
					w.mu.Lock()
					w.historicalThread, w.historicalRollout, w.historicalModel, w.historicalEffort = w.thread, w.rollout, w.model, w.effort
					w.thread, w.rollout, w.model, w.provider = "fork-child", filepath.Join(t.TempDir(), "child.jsonl"), "gpt-daybreak-blue-latest", target
					// A referenced child has no inherited local turn_context.
					local, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": w.thread, "cwd": w.cwd}})
					if err := os.WriteFile(w.rollout, append(local, '\n'), 0600); err != nil {
						t.Fatal(err)
					}
					switch hold {
					case "source-context-missing":
						os.WriteFile(w.historicalRollout, nil, 0600)
					case "source-context-conflict":
						data, _ := os.ReadFile(w.historicalRollout)
						os.WriteFile(w.historicalRollout, []byte(strings.Replace(string(data), `"old-model"`, `"conflicting"`, 1)), 0600)
					case "target-effort":
						w.effort = "medium"
					case "target-provider":
						w.provider = "other"
					case "newer":
						w.turn = "newer"
					case "cold":
						w.loaded = "notLoaded"
					case "queue":
						w.queue = []codex.QueueEntry{{ID: "new-input", ClientUserMessageID: "new-input", Text: "new independent input"}}
					case "prompt":
						w.pendingQuestion = true
					case "goal":
						w.goalActive = true
					}
					starts, settings, resumes := w.starts, w.settings, w.resumes
					w.mu.Unlock()
					recovery := session.RecoveryStore{Root: w.client.RecoveryRoot, Workspace: w.scope.Workspace}
					if hold == "permission-revoked" || hold == "permission-epoch" {
						if err := recovery.Update(ctx, w.scope.Slug, func(r *session.Recovery) error {
							if hold == "permission-revoked" {
								r.ActiveThreads = []string{}
							} else {
								r.SocketIdentity = "old-epoch"
							}
							return nil
						}); err != nil {
							t.Fatal(err)
						}
					}
					if err := w.client.WithProviderFallbackCommittedPublication(ctx, original, current, source.FallbackGuard(), func() error {
						return recovery.ProjectCodexWorkerBindings(ctx, w.scope.Slug, w.scope.Root, w.scope.Socket, source.Fallback.SourceProof.SocketIdentity, []session.CodexBindingChange{{Source: original, Destination: current}}, true)
					}); err != nil {
						t.Fatal(err)
					}
					record, err := recovery.Load(w.scope.Slug)
					if err != nil || slices.Contains(record.ActiveThreads, original.ThreadID) || (hold == "permission-revoked" || hold == "permission-epoch") && slices.Contains(record.ActiveThreads, current.ThreadID) {
						t.Fatal("product projection reconstructed missing permission", record, err)
					}
					destination := w.scope
					destination.Thread = "fork-child"
					binding, proof, err := w.client.freshFallbackDestination(ctx, source, destination, current, strings.Repeat("b", 64), w.policy)
					if hold == "" {
						if err != nil || proof.Origin != "provider-fallback" || proof.Options.Model != "gpt-daybreak-blue-latest" || proof.Options.ReasoningEffort != effort || proof.Provider != target || binding.Policy.DeveloperInstructions != source.Fallback.SourceProof.Options.ThreadPolicy.DeveloperInstructions {
							t.Fatalf("fresh destination proof %+v %v", proof, err)
						}
					} else if err == nil {
						t.Fatal("unsafe destination admitted", hold)
					}
					w.mu.Lock()
					defer w.mu.Unlock()
					if w.starts != starts || w.settings != settings || w.resumes != resumes {
						t.Fatal("destination proof loaded or mutated native work")
					}
				})
			}
		}
	}
}
