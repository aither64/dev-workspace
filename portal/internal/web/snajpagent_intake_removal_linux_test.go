//go:build linux

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"context"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
	"reflect"
)

func TestSnajpagentCompletedFullNewRemoval(t *testing.T) {
	testCompletedFullNewRemoval(t, false, []inputdelivery.ManagedIntakeMode{inputdelivery.ManagedIntakeSend, inputdelivery.ManagedIntakeSend})
}

func TestSnajpagentDurableComposerCompletedFullNewRemoval(t *testing.T) {
	testCompletedFullNewRemoval(t, true, []inputdelivery.ManagedIntakeMode{
		inputdelivery.ManagedIntakeSteer, inputdelivery.ManagedIntakeQueue, inputdelivery.ManagedIntakeSend,
	})
}

func testCompletedFullNewRemoval(t *testing.T, composer bool, modes []inputdelivery.ManagedIntakeMode) {
	t.Helper()
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%t", replace), func(t *testing.T) {
			f, receipt, original, roster, dest := fullNewLeadRetirementFixture(t)
			ctx := t.Context()
			ref := dest.Handle.Conversation
			var browserScope string
			if composer {
				installed := f.server.config.SnajpagentNew
				installed.DurableSendComposer = true
				installed.PairedWriter.AllowsDirectReadmission = true
				f.server.snajpagentHistory.services.protected.turns = true
				landing := f.mountedRequest(t, "/"+ref.Session.Slug+"/", "", nil)
				grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
				if landing.Code != http.StatusOK || grant == nil {
					t.Fatalf("retirement landing did not bind original scope: %d", landing.Code)
				}
				browserScope = grant.scope
			}
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation}
			var rows []inputdelivery.ManagedIntake
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				for i, mode := range modes {
					key.ID = fmt.Sprintf("dddddddd-0000-4000-8000-%012x", i+1)
					request := inputdelivery.ManagedIntakeRequest{Mode: mode, Message: directHTTPText, SelectionSHA256: planDigest("original offer")}
					if mode == inputdelivery.ManagedIntakeSteer {
						request.TurnID = strings.Repeat("a", 32)
					}
					row, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
					if err != nil {
						return err
					}
					rows = append(rows, row)
				}
				return nil
			})
			markerPath, marker, archive := removeFullNewLeadFixture(t, f, receipt, original, roster, dest, replace)
			held := func(name string) {
				t.Helper()
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					row, err := store.LoadIntake(ctx, rows[0].Key)
					if err != nil {
						return err
					}
					if settled, err := f.server.settleRetiredSnajpagentIntake(ctx, row); settled {
						t.Fatalf("%s settled the head: %v", name, err)
					}
					after, err := store.LoadIntake(ctx, row.Key)
					if err != nil || !reflect.DeepEqual(after, row) {
						return fmt.Errorf("%s changed the queued head: %v", name, err)
					}
					return nil
				})
			}
			writeLeadRemovalFixture(t, markerPath, marker)
			held("pending removal")
			marker["phase"] = "removed"
			writeLeadRemovalFixture(t, markerPath, marker)
			if replace {
				final := marker["snajpagent"].(SnajpagentArchiveRecord)
				crossed := final
				resume := *final.CompletedResume
				resume.Request.OperationID = planDigest("crossed completed continuation")
				crossed.CompletedResume = &resume
				marker["snajpagent"] = crossed
				writeLeadRemovalFixture(t, markerPath, marker)
				held("crossed completed continuation")
				marker["snajpagent"] = final
				writeLeadRemovalFixture(t, markerPath, marker)

				raw := readLeadRemovalFixture(t, archive)
				if err := os.WriteFile(archive, []byte("{}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				held("broken outgoing archive")
				if err := os.WriteFile(archive, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := session.RequireNoPendingRemoval(ref.Session.Workspace, ref.Session.Slug, f.audience.receipt.UserStateRoot); err != nil {
				t.Errorf("completed Full New marker was held: %v", err)
			}
			want := session.SnajpagentRemovalTarget{Session: ref.Session, LeadIncarnation: ref.Incarnation,
				ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256, DeletionEpoch: dest.DeletionEpoch,
				NativeSession: ref.NativeID, OwnerInstance: dest.OwnerInstance,
			}
			if exact, err := session.CompletedSnajpagentRemoval(f.audience.receipt.UserStateRoot, want); err != nil || exact == replace {
				t.Errorf("exact final owner matched replacement=%t: %t, %v", replace, exact, err)
			}
			if replace {
				removed, err := session.FindCompletedSnajpagentLeadRemoval(f.audience.receipt.UserStateRoot, want)
				if err != nil || removed == nil {
					t.Fatalf("no original removal source: %v", err)
				}
				crossed := dest
				crossed.OwnerInstance = strings.Repeat("f", 32)
				crossed.Handle.Generation = crossed.OwnerInstance
				if err := proveSnajpagentRemovedLeadOutgoing(ctx, f.audience.receipt, crossed, *removed, true); err == nil {
					t.Fatal("proved a crossed old writer")
				}
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				for _, original := range rows {
					row, err := store.LoadIntake(ctx, original.Key)
					if err != nil || !row.Head || row.State != inputdelivery.ManagedIntakeQueued {
						return fmt.Errorf("expected reopened original FIFO head: %v", err)
					}
					f.server.processSnajpagentDurableSend(ctx, store, row)
					got, err := store.LoadIntake(ctx, row.Key)
					if err != nil || got.State != inputdelivery.ManagedIntakeNotSent || got.Sequence != row.Sequence ||
						got.Attempt != 0 || got.Native != nil || got.Destination != row.Destination || !reflect.DeepEqual(got.Request, row.Request) {
						return fmt.Errorf("production worker left %s or changed original request/attempt: %v", got.State, err)
					}
				}
				if outstanding, err := store.HasAnyIntakeWork(ctx); err != nil || outstanding {
					return fmt.Errorf("retired lead inbox retained work: %t, %v", outstanding, err)
				}
				return nil
			})
			if composer {
				path := "/codex/conversations/" + ref.Session.Slug + "/deliveries"
				for _, suffix := range []string{"", "/" + rows[0].Key.ID} {
					w := f.mountedRequest(t, path+suffix, browserScope, nil)
					if w.Code < 400 || strings.Contains(w.Body.String(), rows[0].Key.ID) {
						t.Errorf("removed conversation exposed an inbox receipt: HTTP %d %s", w.Code, w.Body)
					}
				}
			}
			if f.connects.Load() != 0 {
				t.Fatal("retirement contacted native")
			}
		})
	}
}

func fullNewLeadRetirementFixture(t *testing.T) (*protectedDirectHTTPFixture, snajpagentCreationReceipt, sessionlaunch.LeadCustody, teamruntime.SnajpagentRoster, inputdelivery.ManagedIntakeDestination) {
	t.Helper()
	return fullNewLeadRetirementFixtureWithTeam(t, 1)
}

func fullNewLeadRetirementFixtureWithTeam(t *testing.T, implementers int) (*protectedDirectHTTPFixture, snajpagentCreationReceipt, sessionlaunch.LeadCustody, teamruntime.SnajpagentRoster, inputdelivery.ManagedIntakeDestination) {
	t.Helper()
	app := "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	f, _ := retainedFullComposerFixtureForApp(t, app, implementers, false)
	s, ctx := f.server, t.Context()
	installed := s.config.SnajpagentNew
	installed.DurableSend, installed.CheckOperator = true, context.Context.Err
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	scope := f.audience.receipt
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	destination := inputdelivery.ManagedIntakeDestination{
		Handle: lead.audience.handle, ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256,
		OwnerInstance: lead.custody.Owner.InstanceID, BindingRevision: lead.originalBinding.Revision, DeletionEpoch: lead.audience.deletionEpoch,
		SettingsSHA256: planDigest("fixture settings"), PolicySHA256: planDigest("fixture policy"),
	}
	custody, receipt, original := lead.custody, lead.receipt, lead.originalBinding
	lead.release()
	transition := filepath.Join(scope.UserStateRoot, "transition.lock")
	if err := os.WriteFile(transition, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.config.TransitionLock = transition

	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	roster := teamruntime.NewSnajpagentRoster(original)
	room := teamruntime.SnajpagentIRCRoom{State: "enabled", Generation: planDigest("durable member room")[:32],
		Endpoint: snajpagentTeamIRCEndpoint(roster), SupervisorSHA256: inputdelivery.Digest(custody.Supervisor.WorkerHost()),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: "lead", WorkerSHA256: inputdelivery.Digest(custody.Worker),
			Session: custody.Owner.SessionID, Instance: custody.Owner.InstanceID}}}
	menu := installed.SelectionMenu
	addresses := []string{"lead"}
	for _, selected := range receipt.Request.Team.Preset.Members {
		addresses = append(addresses, selected.Address)
	}
	team := &SnajpagentTeamScope{Custody: custody}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		unlock, err := teams.LockOperation(ctx, scope.Slug)
		if err != nil {
			return err
		}
		defer unlock()
		admit := func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
			if ref != roster.Scope() || id != original.CreationReceiptID {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		prove := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
		indices := make(map[string]uint64)
		for i, selected := range receipt.Request.Team.Preset.Members {
			config := selectableProviderConfig(*menu)
			config.Primary.Model = providerconfig.Model{ID: selected.Model, Effort: selected.Effort}
			ini, err := prepareSnajpagentFullRoleConfig(config, selected.Address, receipt.Snajpagent, menu)
			if err != nil {
				return err
			}
			member := teamruntime.SnajpagentRosterMember{Selection: selected, Index: indices[selected.Role], AddID: receipt.Request.Team.AddIDs[i],
				Incarnation: planDigest(selected.Address), AddedAt: time.Now().UTC(), PriorRosterRevision: roster.Revision,
				PriorBindingRevision: roster.Revision + 3, GrantDigest: planDigest("grant"), CatalogDigest: receipt.Request.Team.Preset.CatalogDigest,
				PackageRoot: custody.Spec.Descriptor.AppStorePath, ExecutionAccess: "full_access", ConfigDigest: planDigest(string(ini)),
				HostContextSHA256: planDigest("startup context " + selected.Address)}
			_, digest, err := supervisor.TeamHostContext(selected.Instructions, addresses)
			if err != nil {
				return err
			}
			member.HostContextSHA256 = digest
			indices[selected.Role]++
			added := roster
			added.Revision++
			added.Members = append(append([]teamruntime.SnajpagentRosterMember(nil), roster.Members...), member)
			var prior *teamruntime.SnajpagentRoster
			if i != 0 {
				prior = &roster
			}
			if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, prior, added, admit, prove); err != nil {
				return err
			}
			worker := supervisor.WorkerRequestRef{RequestID: member.AddID, AddID: member.AddID,
				Member: selected.Address, MemberIncarnation: member.Incarnation, Digest: planDigest("worker " + selected.Address)}
			owner := custody.Owner
			owner.SessionID, owner.InstanceID, owner.PID = fmt.Sprintf("%032x", i+16), fmt.Sprintf("%032x", i+32), owner.PID+int32(i+1)
			proof := supervisor.WorkerReceipt{RequestID: worker.RequestID, State: supervisor.WorkerReady, Owner: owner}
			anchor := sessionview.StartupAnchor{Sequence: 1, End: 560, SHA256: planDigest(selected.Address), ContextSHA256: member.HostContextSHA256}
			startup, err := teamruntime.NewSnajpagentPeerStartup(team.leadCaller(), custody.Supervisor, member, worker)
			if err != nil {
				return err
			}
			save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
				t.Helper()
				if won, err := store.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
					return ctx.Err()
				}); err != nil || !won {
					t.Fatalf("retain peer startup: %v", err)
				}
			}
			save(nil, startup)
			issued := startup
			issued.WorkerIssued = true
			save(&startup, issued)
			observed, err := teamruntime.ObserveSnajpagentPeerStartup(issued, proof, anchor)
			if err != nil {
				return err
			}
			save(&issued, observed)
			published := observed
			published.ReadyPublished = true
			save(&observed, published)
			roster = added
			roster.Revision++
			roster.Members = append([]teamruntime.SnajpagentRosterMember(nil), added.Members...)
			member.Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: roster.Revision, BindingRevision: roster.Revision + 3,
				SessionID: owner.SessionID, InstanceID: owner.InstanceID, Startup: &anchor}
			roster.Members[i] = member
			if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, &added, roster, admit, prove); err != nil {
				return err
			}
			room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: selected.Address,
				WorkerSHA256: inputdelivery.Digest(worker), Session: owner.SessionID, Instance: owner.InstanceID})

		}
		room.RosterRevision = roster.Revision
		roster, err = teams.WriteSnajpagentIRCRoom(ctx, roster, room, context.Context.Err)
		return err
	})

	return f, receipt, custody, roster, destination
}

func removeFullNewLeadFixture(t *testing.T, f *protectedDirectHTTPFixture, receipt snajpagentCreationReceipt,
	original sessionlaunch.LeadCustody, roster teamruntime.SnajpagentRoster, destination inputdelivery.ManagedIntakeDestination, replace bool,
) (string, map[string]any, string) {
	t.Helper()
	ctx, s := t.Context(), f.server
	scope := s.snajpagentHistoryScope(roster.Slug)
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	original.Binding = binding
	var originalMembers []teamruntime.SnajpagentReadyMember
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		for _, member := range roster.Members {
			ready, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
			if err != nil {
				return err
			}
			originalMembers = append(originalMembers, ready)
		}
		return nil
	})

	final := fullNewLeadRemovalFixtureCut(t, original, originalMembers, roster, destination.ReceiptSHA256, planDigest("remove original"), nil)
	var completed sessionlaunch.ManagedResumeRecord
	var previousArchive string
	if replace {
		prior := fullNewLeadRemovalFixtureCut(t, original, originalMembers, roster, destination.ReceiptSHA256, planDigest("first archive"), nil)
		priorArchive, err := snajpagentArchiveDigest(prior)
		if err != nil {
			t.Fatal(err)
		}
		previous := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "archived-worktrees", scope.Workspace), scope.Slug, prior.OperationID)
		if err := os.MkdirAll(previous, 0700); err != nil {
			t.Fatal(err)
		}
		writeLeadRemovalFixture(t, filepath.Join(previous, "lifecycle.json"), map[string]any{
			"schema": 6, "workspace": scope.Workspace, "slug": scope.Slug, "operation_id": prior.OperationID,
			"phase": "archived", "mode": "archived", "proven_heads": map[string]string{}, "finalized_at": "2026-12-20T12:00:00Z",
			"retained_thread_id": nil, "target_tracking_sha256": planDigest("archive tracking"), "snajpagent": prior,
		})
		previousArchive = filepath.Join(previous, "lifecycle.json")
		cut, err := snajpagentManagedResumeCut(prior, original.Spec.Worker)
		if err != nil {
			t.Fatal(err)
		}
		request, err := newSnajpagentManagedResume(planDigest("replacement"), original, prior.Sample, cut)
		if err != nil {
			t.Fatal(err)
		}
		request.Archive = &sessionlaunch.ManagedResumeLink{ArchiveOperation: prior.OperationID, ArchiveSHA256: priorArchive}
		request.Cohort = &sessionlaunch.ManagedResumeCohort{BindingSHA256: inputdelivery.Digest(binding), RosterSHA256: prior.Cohort.RosterSHA256}
		successor := original
		successor.Spec = request.Spec
		successor.Owner.InstanceID, successor.Owner.PID = strings.Repeat("d", 32), original.Owner.PID+100
		successor.Host = compositionHostRequest(request.Spec.Descriptor)
		successor.Running.RequestRef = successor.Host
		successor.Running.InvocationID = strings.Repeat("e", 32)
		successor.Supervisor.Descriptor = request.Spec.Descriptor
		successor.Supervisor.InvocationID = successor.Running.InvocationID
		successor.Worker, err = supervisor.LeadStageRef(successor.Supervisor, request.Spec.Worker)
		if err != nil {
			t.Fatalf("replacement lead stage: %v", err)
		}
		completed = sessionlaunch.ManagedResumeRecord{Request: request, Phase: sessionlaunch.Ready, Host: &successor.Host,
			Running: &successor.Running, Supervisor: &successor.Supervisor, Worker: &successor.Worker, Owner: &successor.Owner}
		addresses := []string{"lead"}
		for _, member := range roster.Members {
			addresses = append(addresses, member.Selection.Address)
		}
		newMembers := append([]teamruntime.SnajpagentReadyMember(nil), originalMembers...)
		for i, old := range originalMembers {
			member := roster.Members[i]
			packet, digest, err := supervisor.TeamHostContext(member.Selection.Instructions, addresses)
			if err != nil {
				t.Fatal(err)
			}
			seal := prior.Cohort.Members[i]
			cut, err := snajpagentResumeJournalCut(seal.Sampled, seal.Receipt.Proof)
			if err != nil {
				t.Fatal(err)
			}
			worker := supervisor.WorkerRequest{ID: fmt.Sprintf("aaaa0000-0000-4000-8000-%012x", i+1), Member: old.WorkerRef.Member,
				Action: supervisor.WorkerResume, WorkingDirectory: original.Spec.Worker.WorkingDirectory, ConfigDigest: member.ConfigDigest,
				SessionID: old.Worker.Owner.SessionID, PreviousRequestID: old.WorkerRef.RequestID, AddID: member.AddID, MemberIncarnation: member.Incarnation,
				HostContext: packet, HostContextSHA256: digest, IRCStartupPeer: true, NativeTeamFallback: true, IRCControl: true,
				ManagedResume: supervisor.ManagedResumeProjection{Predecessor: seal.Worker, Owner: old.Worker.Owner, ReadySHA256: seal.ReadySHA256, Cut: cut}}
			request := sessionlaunch.ManagedResumeMemberSpec{Request: worker, Startup: old.Startup}
			completed.Request.Cohort.Members = append(completed.Request.Cohort.Members, request)
			ref, err := supervisor.MemberStageRef(successor.Supervisor, worker)
			if err != nil {
				t.Fatalf("replacement member stage: %v", err)
			}
			next := &newMembers[i]
			next.WorkerRef, next.Worker.RequestID, next.Worker.PreviousOwner = ref, worker.ID, old.Worker.Owner
			next.Worker.Owner.InstanceID, next.Worker.Owner.PID = fmt.Sprintf("%032x", 256+i), old.Worker.Owner.PID+100
			next.Caller.Owner.InstanceID, next.Caller.Identity.Generation = next.Worker.Owner.InstanceID, next.Worker.Owner.InstanceID
			completed.Members = append(completed.Members, sessionlaunch.ManagedResumeMemberProgress{Worker: ref, Ready: &next.Worker})
			successor.Members = append(successor.Members, sessionlaunch.ManagedResumeMemberCustody{Spec: request, Worker: ref, Ready: next.Worker})
		}
		final = fullNewLeadRemovalFixtureCut(t, successor, newMembers, roster, destination.ReceiptSHA256, planDigest("remove replacement"), &completed)
	}
	root := userstate.WorkspaceDirectory(scope.UserStateRoot, "removed", scope.Workspace)
	removed := filepath.Join(root, "record-"+scope.Slug+"-fixture")
	selectors := filepath.Join(removed, "snajpagent-selectors")
	if err := os.MkdirAll(selectors, 0700); err != nil {
		t.Fatal(err)
	}
	continuation := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "creation", scope.Slug+".json")
	if replace {
		state := readLeadRemovalFixture(t, continuation)
		if !bytes.HasPrefix(state, []byte(`{"schema":1,`)) || !bytes.HasSuffix(state, []byte("}\n")) {
			t.Fatal("original continuation is outside the canonical schema")
		}
		resume, err := json.Marshal(completed)
		if err != nil {
			t.Fatal(err)
		}
		// The continuation reader checks the canonical field order. Extend the
		// bytes emitted by the original controller with its final resume field.
		state = bytes.Replace(state[:len(state)-2], []byte(`{"schema":1,`), []byte(`{"schema":4,`), 1)
		state = append(state, []byte(`,"resume":`)...)
		state = append(state, resume...)
		state = append(state, '}', '\n')
		if err := os.WriteFile(continuation, state, 0600); err != nil {
			t.Fatal(err)
		}
	}
	roster.RoomIRC = final.Cohort.RoomIRC
	writeLeadRemovalFixture(t, filepath.Join(selectors, "binding.json"), binding)
	writeLeadRemovalFixture(t, filepath.Join(selectors, "roster.json"), roster)
	for name, source := range map[string]string{"continuation": continuation, "creation": s.creationPath(scope.Slug), "input": s.snajpagentInitialInputPath(receipt)} {
		if err := os.Rename(source, filepath.Join(selectors, name+".json")); err != nil {
			t.Fatal(err)
		}
	}
	// The current slug must never supply predecessor identity or continuity.
	writeLeadRemovalFixture(t, continuation, map[string]string{"different": "continuation"})
	replacementReceipt := receipt
	replacementReceipt.ReceiptID = planDigest("unrelated creation at the reused slug")
	if err := s.publishSnajpagentCreationReceipt(replacementReceipt); err != nil {
		t.Fatal(err)
	}
	tracking := filepath.Join(removed, "work")
	if err := os.Rename(filepath.Join(scope.Workspace, "work", scope.Slug), tracking); err != nil {
		t.Fatal(err)
	}
	var index unix.Stat_t
	if err := unix.Stat(tracking, &index); err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{"roster": inputdelivery.Digest(roster)}
	for _, name := range []string{"binding", "creation", "continuation", "input"} {
		digests[name] = planDigest(string(readLeadRemovalFixture(t, filepath.Join(selectors, name+".json"))))
	}
	marker := map[string]any{
		"schema": 3, "workspace": scope.Workspace, "slug": scope.Slug, "tracking": "work", "recovery": removed,
		"operation_id": final.OperationID, "state": "removed", "phase": "prepared", "removed_at": "2026-12-20T12:01:00Z",
		"snajpagent": final, "snajpagent_selectors": digests, "snajpagent_tracking": map[string]any{
			"device": index.Dev, "inode": index.Ino, "manifest_sha256": planDigest(string(readLeadRemovalFixture(t, filepath.Join(tracking, session.ManifestName)))),
		},
	}
	markerPath := filepath.Join(removed, "recovery.json")

	return markerPath, marker, previousArchive
}

func fullNewLeadRemovalFixtureCut(t *testing.T, lead sessionlaunch.LeadCustody, members []teamruntime.SnajpagentReadyMember,
	roster teamruntime.SnajpagentRoster, receiptSHA, operation string, completed *sessionlaunch.ManagedResumeRecord,
) SnajpagentArchiveRecord {
	t.Helper()
	originSeq, originID, err := lead.Origin()
	if err != nil {
		t.Fatal(err)
	}
	worker := func(ref supervisor.WorkerRequestRef) supervisor.ManagedResumePredecessor {
		return supervisor.ManagedResumePredecessor{Host: lead.Supervisor, Worker: ref, EnvironmentDigest: planDigest("fixture environment")}
	}
	stopped := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, index uint64, seq, end uint64, sha string) ownerlaunch.StoppedJournalSnapshot {
		return ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Dotdir:     filepath.Join(lead.Spec.InstanceDirectory, "members", ref.Member, "dotdir"),
			Executable: filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), Owner: owner,
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: index}, Journal: ownerlaunch.JournalFileID{Device: 1, Inode: index + 1},
			Sequence: seq, End: end, SHA256: sha,
		}, Lock: ownerlaunch.JournalFileID{Device: 1, Inode: index + 2}}
	}
	prepared := func(journal ownerlaunch.StoppedJournalSnapshot, index int, sequence uint64, origin string, anchor sessionview.StartupAnchor) sessionview.PrepareShutdownReceipt {
		request := sessionview.PrepareShutdownRequest{Owner: sessionview.Identity{SessionID: journal.Owner.SessionID, InstanceID: journal.Owner.InstanceID},
			RequestID: fmt.Sprintf("%032x", 1000+index), Generation: 7, Watermark: archiveShutdownWatermark(journal)}
		return sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared, Scoped: true,
			Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, DirectCovered: true, InitialSequence: sequence,
				InitialRequestID: origin, Startup: anchor, AuthRevision: strings.Repeat("a", 32) + ".1.2.3.4"}}
	}
	cut := stopped(lead.Worker, lead.Owner, 1, originSeq+1, 8192, planDigest("lead journal"))
	reply := prepared(cut, 0, originSeq, originID, sessionview.StartupAnchor{})
	target := sessionlifecycle.StopTarget{Session: roster.Scope(), BindingRevision: lead.Binding.Revision,
		BindingDigest: inputdelivery.Digest(lead.Binding), Invocation: lead.Running.InvocationRef}
	room := *roster.RoomIRC
	room.State = "revoked"
	room.SupervisorSHA256 = inputdelivery.Digest(lead.Supervisor.WorkerHost())
	room.Owners = nil
	addOwner := func(ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) {
		room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref),
			Session: owner.SessionID, Instance: owner.InstanceID})
	}
	addOwner(lead.Worker, lead.Owner)
	cohort := &SnajpagentArchiveCohort{NativeTeamFallback: true, AttemptsSHA256: planDigest("attempts"), RoomIRC: &room}
	for i, member := range members {
		addOwner(member.WorkerRef, member.Worker.Owner)
		anchor := *member.Startup
		cut := stopped(member.WorkerRef, member.Worker.Owner, uint64(i+1)*3+1, anchor.Sequence, anchor.End, anchor.SHA256)
		reply := prepared(cut, i+1, 0, "", anchor)
		cohort.Members = append(cohort.Members, SnajpagentArchiveMemberSeal{ReadySHA256: inputdelivery.Digest(member), Startup: anchor,
			Worker: worker(member.WorkerRef), Sampled: cut, Request: reply.Request, Receipt: &reply})
	}
	roster.RoomIRC = &room
	cohort.RosterSHA256 = inputdelivery.Digest(roster)
	record := SnajpagentArchiveRecord{Schema: 4, Phase: "drained", OperationID: operation, Request: reply.Request, Receipt: &reply,
		Drained: &target, Cohort: cohort, CompletedResume: completed,
		Sample: SnajpagentArchiveSample{Target: target, Owner: lead.Owner, LeadIncarnation: lead.Spec.LeadIncarnation,
			ReadySHA256: inputdelivery.Digest(lead), InitialSequence: originSeq, InitialRequestID: originID, ReceiptID: lead.Spec.ReceiptID,
			ReceiptSHA256: receiptSHA, ControlGroup: lead.Running.ControlGroup, Socket: filepath.Join(lead.Spec.InstanceDirectory, "control.sock"),
			Journal: cut, Worker: worker(lead.Worker)}}
	if completed != nil {
		record.Schema = 5
	}
	if !record.Valid(operation, roster.Workspace, roster.Slug) {
		t.Fatalf("invalid stopped cohort fixture: replacement=%t cohort=%t lead_scope=%t worker=%t", completed != nil, cohort.valid(record), reply.ScopedFor(record.Request), record.Sample.Worker.Valid())
	}
	return record
}

func readLeadRemovalFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeLeadRemovalFixture(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
