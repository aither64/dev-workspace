package web

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func probeSnajpagentClaimsExclusive(s *Server) error {
	path := inputdelivery.ManagedPath(s.config.UserStateRoot, s.config.Workspace)
	directory, err := openCreationDirectory(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return unix.Flock(int(directory.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func TestSnajpagentWriterClaimsDirectoryLease(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
		s := f.server
		check, release, err := s.lockSnajpagentWriterClaims(ctx, store, unix.LOCK_SH)
		if err != nil {
			return err
		}
		defer release()
		wait, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := s.lockSnajpagentWriterClaims(wait, store, unix.LOCK_EX); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("canceled writer claim lease: %v", err)
		}
		if err := store.managed.Close(ctx); err != nil {
			return err
		}
		if err := check(); err != nil {
			return fmt.Errorf("checked store close revoked the directory lease: %w", err)
		}
		if err := probeSnajpagentClaimsExclusive(s); !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("closed store dropped the directory lease: %v", err)
		}
		path := filepath.Dir(inputdelivery.ManagedPath(s.config.UserStateRoot, s.config.Workspace))
		if err := os.Rename(path, path+".moved"); err != nil {
			return err
		}
		if err := os.Mkdir(path, 0700); err != nil {
			return err
		}
		if err := check(); !errors.Is(err, sessionlaunch.ErrHeld) {
			return fmt.Errorf("replaced directory retained authority: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s := f.server
	path := filepath.Dir(inputdelivery.ManagedPath(s.config.UserStateRoot, s.config.Workspace))
	former, err := openCreationDirectory(path + ".moved")
	if err != nil {
		t.Fatal(err)
	}
	defer former.Close()
	if err := unix.Flock(int(former.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("the replaced inode retained a lease: %v", err)
	}
}

func TestSnajpagentWriterClaimsAcquisitionLifetime(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, nil, func(_ *os.File, store snajpagentDeliveryStore) error {
		s := f.server
		held, cancelHeld := context.WithCancel(ctx)
		defer cancelHeld()
		wait, cancelWait := context.WithCancel(held)
		defer cancelWait()
		check, release, err := s.lockSnajpagentWriterClaimsWithWait(held, wait, store, unix.LOCK_EX)
		if err != nil {
			return err
		}
		defer release()
		cancelWait()
		if err := check(); err != nil {
			return fmt.Errorf("acquisition cancellation affected the held lease: %w", err)
		}
		if err := probeSnajpagentClaimsExclusive(s); !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("acquisition cancellation released exclusion: %v", err)
		}
		directory := filepath.Dir(inputdelivery.ManagedPath(s.config.UserStateRoot, s.config.Workspace))
		if err := os.Chmod(directory, 0750); err != nil {
			return err
		}
		modeErr := check()
		if err := os.Chmod(directory, 0700); err != nil {
			return err
		}
		if !errors.Is(modeErr, sessionlaunch.ErrHeld) {
			return fmt.Errorf("held lease skipped the directory mode check: %v", modeErr)
		}
		cancelHeld()
		if err := check(); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("held lease ignored request cancellation: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := probeSnajpagentClaimsExclusive(f.server); err != nil {
		t.Fatalf("release leaked the writer slot: %v", err)
	}
}

func (f deliveryClaimFixture) reciprocalLead(ctx context.Context) (sessionlaunch.LeadCustody, error) {
	config, ref := f.server.config, f.claim.Recipient
	scope := SnajpagentReceiptScope{
		WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, UserStateRoot: config.UserStateRoot, Slug: ref.Session.Slug,
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	return OpenSnajpagentReadyLead(ctx, scope, binding, f.admit)
}

func (f deliveryClaimFixture) reciprocalStopTarget() stop.Target {
	return stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: f.claim.Recipient, Generation: f.claim.Owner.InstanceID},
		OriginalRoot: f.claim.Owner.SessionID, BindingRevision: 3, Owner: f.claim.Owner}
}

func (f deliveryClaimFixture) reciprocalStopLock(ctx context.Context, ref agentbackend.ConversationRef) (func(), error) {
	config := f.server.config
	expected := f.claim.Recipient
	expected.NativeID = ""
	if ref != expected {
		return nil, stop.ErrConflict
	}
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, config.AuthorityDir, ref.Session.Slug)
	if err != nil {
		return nil, err
	}
	teams, err := teamruntime.NewStore(config.UserStateRoot, config.Workspace)
	if err != nil {
		runtime.Close()
		return nil, err
	}
	team, err := teams.LockOperationShared(ctx, ref.Session.Slug)
	if err != nil {
		runtime.Close()
		return nil, err
	}
	destination, err := teams.LockConversation(ctx, ref.Session.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
	if err != nil {
		team()
		runtime.Close()
		return nil, err
	}
	return func() {
		destination()
		team()
		runtime.Close()
	}, nil
}

func TestSnajpagentReciprocalNewClaim(t *testing.T) {
	for _, mode := range []string{"exact-miss", "changed-receipt", "changed-spec", "changed-package",
		"changed-owner", "changed-binding", "ready-binding", "already-proved", "missing-commitment", "changed-commitment",
		"changed-issuance", "canceled", "paired-canceled", "paired-refused", "orphan-stop", "provider-one", "provider-many", "unavailable-directory",
		"missing-store", "closed-store", "live-collision", "retired-collision", "other-instance", "one-row", "many-rows",
		"v2-exact-miss", "v2-pending-other-slug", "v2-terminal-claim", "v2-terminal-many", "v2-mixed-file", "v2-wrong-scope"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, prepared, receipt, spec := snajpagentCompositionFixture(t)
			spec.Descriptor.AppStorePath = s.config.PackageRoot
			spec.WorkspaceUID = uint32(os.Geteuid())
			initial := receipt.Request.InitialInput
			spec.Worker.ManagedNewV1 = planDigest(initial.OperationID + initial.WireSHA256)
			if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
				t.Fatal(err)
			}
			peer := newSnajpagentCompositionPeer()
			progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
			if err != nil || progress.Phase != sessionlaunch.LeadProved || progress.Binding.Revision != 2 || progress.Binding.State != "creating" {
				t.Fatalf("original retained lead was not proved: %v", err)
			}
			ref := snajpagentRetainedInitialInputRef(progress, receipt)
			issuance := snajpagentInitialInputIssuance{Schema: 1, ReceiptID: receipt.ReceiptID, Owner: ref.Owner, Wire: prepared.Wire,
				Observation: compositionInputObservation(ref, initial).Observation}
			issuancePath := s.snajpagentInitialInputPath(receipt)
			if !issuance.matches(receipt, progress.Binding, ref) {
				t.Fatal("fixture did not derive the original prospective issuance")
			}
			transition, release, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			creation, err := session.LockCreation(s.config.AuthorityDir, receipt.Request.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer creation.Close()
			runtime, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, receipt.Request.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Close()

			root, workspace := s.config.UserStateRoot, s.config.Workspace
			path := inputdelivery.ManagedPath(root, workspace)
			var store *inputdelivery.ManagedStore
			guard := snajpagentDeliveryStore{}
			probes := 0
			if mode != "missing-store" {
				gate := func(ctx context.Context, run func() error) error {
					probes++
					if err := ctx.Err(); err != nil {
						return err
					}
					return run()
				}
				if strings.HasPrefix(mode, "v2-") {
					scope := inputdelivery.ManagedProvisionScope{
						WorkspaceName: s.config.WorkspaceName, Workspace: workspace, StoreVersion: 2,
					}
					store, err = inputdelivery.ProvisionManaged(ctx, root, scope, gate,
						func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
							if got != scope {
								return sessionlaunch.ErrHeld
							}
							return ctx.Err()
						})
					guard = snajpagentDeliveryStore{managed: store, scope: scope}
				} else {
					store, err = inputdelivery.CreateManaged(ctx, root, workspace, gate)
					guard = snajpagentDeliveryStore{managed: store}
				}
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := store.Close(t.Context()); err != nil {
						t.Error(err)
					}
				}()
			}

			want, wantProbes := error(sessionlaunch.ErrHeld), 0
			var watched []string
			switch mode {
			case "exact-miss":
				want, wantProbes = nil, 1
			case "v2-exact-miss":
				want, wantProbes = nil, 2
			case "v2-pending-other-slug":
				other := ref.Conversation
				other.Session.Slug = "2026-12-11-other-primary"
				seedSnajpagentSelection(t, ctx, store, other, ref.Owner,
					"21111111-1111-4111-8111-111111111111", strings.Repeat("8", 32), false)
				want, wantProbes = errSnajpagentDeliveryClaimCollision, 1
			case "v2-terminal-claim":
				seedSnajpagentSelection(t, ctx, store, ref.Conversation, ref.Owner,
					"31111111-1111-4111-8111-111111111111", ref.OperationID, true)
				want, wantProbes = errSnajpagentDeliveryClaimCollision, 2
			case "v2-terminal-many":
				for i := 0; i < 40; i++ {
					seedSnajpagentSelection(t, ctx, store, ref.Conversation, ref.Owner,
						fmt.Sprintf("41111111-1111-4111-8111-%012x", i+1), fmt.Sprintf("%032x", i+100), true)
				}
				want, wantProbes = nil, 2
			case "v2-mixed-file":
				if err := os.MkdirAll((primaryselection.Store{Root: root}).RetainedDirectory(workspace), 0700); err != nil {
					t.Fatal(err)
				}
				entry := filepath.Join((primaryselection.Store{Root: root}).RetainedDirectory(workspace), "legacy.json")
				if err := os.WriteFile(entry, nil, 0600); err != nil {
					t.Fatal(err)
				}
				watched = append(watched, entry)
			case "v2-wrong-scope":
				guard.scope.WorkspaceName = "wrong-workspace"
			case "changed-receipt":
				receipt.ReceiptID = strings.Repeat("d", 64)
			case "changed-spec":
				spec.Worker.ConfigDigest = planDigest("different staged config")
			case "changed-package":
				spec.Descriptor.AppStorePath = t.TempDir()
			case "changed-owner":
				progress.Lead.StartTicks++
			case "changed-binding":
				progress.Binding.Conversations[0].NativeID = strings.Repeat("d", 32)
			case "ready-binding":
				progress.Binding.State, progress.Binding.Revision = "ready", 3
				progress.Binding.Conversations[0].State = "ready"
			case "already-proved":
				progress.Input = sessionview.Receipt{RequestID: initial.OperationID, Status: sessionview.Committed, Sequence: 9, Event: "input_received"}
			case "missing-commitment":
				spec.Worker.ManagedNewV1 = ""
			case "changed-commitment":
				spec.Worker.ManagedNewV1 = planDigest(initial.OperationID + planDigest("different wire"))
			case "changed-issuance":
				issuance.Observation.OperationID = strings.Repeat("e", 32)
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "paired-canceled", "paired-refused":
				spec.Descriptor.AppStorePath = t.TempDir()
				check := func(context.Context) error { return sessionlaunch.ErrHeld }
				if mode == "paired-canceled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					check = func(context.Context) error {
						cancel()
						return sessionlaunch.ErrHeld
					}
					want = context.Canceled
				}
				s.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{
					PackageRoot: spec.Descriptor.AppStorePath, Check: check,
				}}
			case "orphan-stop", "provider-one", "provider-many", "unavailable-directory":
				dir := (primaryselection.Store{Root: root}).RetainedDirectory(workspace)
				count := 1
				if mode == "orphan-stop" {
					dir, err = (stop.Store{Root: root}).RetainedDirectory(ref.Conversation)
					if err != nil {
						t.Fatal(err)
					}
				} else if mode == "provider-many" {
					count = 40
				}
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "unavailable-directory" {
					if err := os.Chmod(dir, 0755); err != nil {
						t.Fatal(err)
					}
					break
				}
				for i := 0; i < count; i++ {
					entry := filepath.Join(dir, fmt.Sprintf(".intent-%d", i))
					if err := os.WriteFile(entry, nil, 0600); err != nil {
						t.Fatal(err)
					}
					watched = append(watched, entry)
				}
			case "closed-store":
				if err := store.Close(ctx); err != nil {
					t.Fatal(err)
				}
				want = sql.ErrConnDone
			case "live-collision", "retired-collision", "other-instance", "one-row", "many-rows":
				want, wantProbes = nil, 1
				count := 1
				if mode == "many-rows" {
					count = 80
				}
				for i := 0; i < count; i++ {
					claim := snajpagentDeliveryClaim{Recipient: ref.Conversation, Owner: ref.Owner, RequestID: ref.OperationID}
					switch mode {
					case "other-instance":
						claim.Owner.InstanceID = strings.Repeat("e", 32)
					case "one-row", "many-rows":
						claim.RequestID = fmt.Sprintf("%032x", i+1)
					default:
						want = errSnajpagentDeliveryClaimCollision
					}
					row := managedLeadReservation(claim)
					row.Key.ExternalID = fmt.Sprintf("11111111-1111-4111-8111-%012x", i+1)
					row.Intent.Operation = row.Key.ExternalID
					if won, err := store.CAS(ctx, nil, row, managedLeadAdmission(claim, row)); err != nil || !won {
						t.Fatalf("seed managed claim: %t, %v", won, err)
					}
					if mode == "retired-collision" {
						retired := row
						retired.Retired = true
						if won, err := store.CAS(ctx, &row, retired, managedLeadAdmission(claim, retired)); err != nil || !won {
							t.Fatalf("seed retired claim: %t, %v", won, err)
						}
					}
				}
			}

			readStore := func(name string) []byte {
				data, err := os.ReadFile(name)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return data
			}
			db, wal := readStore(path), readStore(path+"-wal")
			before := probes
			check := func() {
				if err := s.preflightSnajpagentNew(ctx, transition, guard, receipt, spec, progress, issuance); !errors.Is(err, want) {
					t.Errorf("fresh New preflight = %v, want %v", err, want)
				}
			}
			if len(watched) == 0 {
				check()
			} else {
				requireNoRetainedReadyOpens(t, watched, check)
			}
			if probes-before != wantProbes {
				t.Fatalf("store probes = %d, want %d", probes-before, wantProbes)
			}
			if !bytes.Equal(db, readStore(path)) || !bytes.Equal(wal, readStore(path+"-wal")) {
				t.Fatal("New preflight modified the store")
			}
			if _, err := os.Lstat(issuancePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("New preflight published an issuance: %v", err)
			}
			if mode == "missing-store" {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("New preflight created the missing store: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentReciprocalStopClaim(t *testing.T) {
	for _, name := range []string{"missing-store", "closed-store", "exact-miss", "pause-New", "cancel-New", "pause-row", "cancel-retired-row",
		"other-instance", "changed-owner", "changed-root", "changed-binding", "changed-compound", "orphan-stop", "completed-stop",
		"provider-one", "provider-many"} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryClaimFixture(t, true)
			ctx := t.Context()
			target := f.reciprocalStopTarget()
			pauseID, cancelID := f.claim.RequestID, strings.Repeat("e", 32)
			var want error
			var watched []string
			run := func(transition *os.File, store *inputdelivery.ManagedStore) error {
				release, err := f.reciprocalStopLock(ctx, agentbackend.ConversationRef{
					Session: f.claim.Recipient.Session, Backend: f.claim.Recipient.Backend, Member: "lead", Incarnation: f.claim.Recipient.Incarnation,
				})
				if err != nil {
					return err
				}
				defer release()
				switch name {
				case "pause-New", "cancel-New":
					want = errSnajpagentDeliveryClaimCollision
					if name == "pause-New" {
						pauseID = f.initial
					} else {
						cancelID = f.initial
					}
				case "pause-row", "cancel-retired-row", "other-instance":
					claim := f.claim
					if name == "cancel-retired-row" {
						claim.RequestID = cancelID
					}
					if name == "other-instance" {
						claim.Owner.InstanceID = strings.Repeat("3", 32)
					} else {
						want = errSnajpagentDeliveryClaimCollision
					}
					reservation := managedLeadReservation(claim)
					won, err := store.CAS(ctx, nil, reservation, managedLeadAdmission(claim, reservation))
					if err != nil || !won {
						return fmt.Errorf("seed claim: %t, %v", won, err)
					}
					if name == "cancel-retired-row" {
						retired := reservation
						retired.Retired = true
						won, err = store.CAS(ctx, &reservation, retired, managedLeadAdmission(claim, retired))
						if err != nil || !won {
							return fmt.Errorf("seed retirement: %t, %v", won, err)
						}
					}
				case "changed-owner":
					target.Owner.StartTicks++
					want = sessionlaunch.ErrHeld
				case "changed-root":
					target.OriginalRoot = strings.Repeat("5", 32)
					want = sessionlaunch.ErrHeld
				case "changed-binding":
					target.BindingRevision++
					want = sessionlaunch.ErrHeld
				case "changed-compound":
					raw, err := os.ReadFile(f.issuance)
					if err != nil {
						return err
					}
					changed := bytes.Replace(raw, []byte(f.initial), []byte(pauseID), 1)
					if bytes.Equal(raw, changed) {
						return errors.New("fixture has no original input")
					}
					if err := os.WriteFile(f.issuance, changed, 0600); err != nil {
						return err
					}
					want = sessionlaunch.ErrHeld
				case "orphan-stop", "completed-stop":
					if err := os.MkdirAll(f.stopDir, 0700); err != nil {
						return err
					}
					if name == "completed-stop" {
						watched = append(watched, writeDeliveryClaimStop(t, f, true))
					} else {
						path := filepath.Join(f.stopDir, ".interrupted")
						if err := os.WriteFile(path, nil, 0600); err != nil {
							return err
						}
						watched = append(watched, path)
					}
					want = sessionlaunch.ErrHeld
				case "provider-one", "provider-many":
					if err := os.MkdirAll(f.provider, 0700); err != nil {
						return err
					}
					count := 1
					if name == "provider-many" {
						count = 40
					}
					for n := range count {
						path := filepath.Join(f.provider, fmt.Sprintf("selection-%d", n))
						if err := os.WriteFile(path, nil, 0600); err != nil {
							return err
						}
						watched = append(watched, path)
					}
					want = sessionlaunch.ErrHeld
				case "missing-store":
					want = sessionlaunch.ErrHeld
				case "closed-store":
					if err := store.Close(ctx); err != nil {
						return err
					}
					want = sql.ErrConnDone
				}
				claim := func() {
					lead, err := f.reciprocalLead(ctx)
					if err == nil {
						err = f.server.preflightSnajpagentStop(ctx, transition, snajpagentDeliveryStore{managed: store}, lead, target, pauseID, cancelID)
					}
					if !errors.Is(err, want) {
						t.Errorf("fresh preflight = %v, want %v", err, want)
					}
				}
				if len(watched) == 0 {
					claim()
				} else {
					requireNoRetainedReadyOpens(t, watched, claim)
				}
				return nil
			}
			if name == "missing-store" {
				transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				if err := run(transition, nil); err != nil {
					t.Fatal(err)
				}
				path := inputdelivery.ManagedPath(f.server.config.UserStateRoot, f.server.config.Workspace)
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("preflight created its missing store: %v", err)
				}
			} else if err := f.withManagedStore(ctx, true, run); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentReciprocalV2StopClaims(t *testing.T) {
	for _, name := range []string{"clear-one", "clear-many", "pending-other-slug", "pause-selection", "cancel-selection", "pause-retired"} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryClaimFixture(t, true)
			ctx := t.Context()
			probes := 0
			err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, &probes,
				func(transition *os.File, guarded snajpagentDeliveryStore) error {
					release, err := f.reciprocalStopLock(ctx, agentbackend.ConversationRef{
						Session: f.claim.Recipient.Session, Backend: f.claim.Recipient.Backend,
						Member: "lead", Incarnation: f.claim.Recipient.Incarnation,
					})
					if err != nil {
						return err
					}
					defer release()
					lead, err := f.reciprocalLead(ctx)
					if err != nil {
						return err
					}
					target := f.reciprocalStopTarget()
					pauseID, cancelID := strings.Repeat("4", 32), strings.Repeat("5", 32)
					want, wantProbes := error(nil), 3
					switch name {
					case "clear-many":
						for i := 0; i < 40; i++ {
							seedSnajpagentSelection(t, ctx, guarded.managed, f.claim.Recipient, f.claim.Owner,
								fmt.Sprintf("51111111-1111-4111-8111-%012x", i+1), fmt.Sprintf("%032x", i+100), true)
						}
					case "pending-other-slug":
						other := f.claim.Recipient
						other.Session.Slug = "2026-12-11-other-primary"
						seedSnajpagentSelection(t, ctx, guarded.managed, other, f.claim.Owner,
							"61111111-1111-4111-8111-111111111111", strings.Repeat("c", 32), false)
						want, wantProbes = errSnajpagentDeliveryClaimCollision, 1
					case "pause-selection", "cancel-selection":
						requestID := pauseID
						if name == "cancel-selection" {
							requestID = cancelID
						}
						seedSnajpagentSelection(t, ctx, guarded.managed, f.claim.Recipient, f.claim.Owner,
							"71111111-1111-4111-8111-111111111111", requestID, true)
						want = errSnajpagentDeliveryClaimCollision
						if name == "pause-selection" {
							wantProbes = 2
						}
					case "pause-retired":
						claim := f.claim
						claim.RequestID = pauseID
						row := managedLeadReservation(claim)
						if won, err := guarded.managed.CAS(ctx, nil, row, managedLeadAdmission(claim, row)); err != nil || !won {
							return fmt.Errorf("reserve Stop collision: %t, %v", won, err)
						}
						retired := row
						retired.Retired = true
						if won, err := guarded.managed.CAS(ctx, &row, retired, managedLeadAdmission(claim, retired)); err != nil || !won {
							return fmt.Errorf("retire Stop collision: %t, %v", won, err)
						}
						want, wantProbes = errSnajpagentDeliveryClaimCollision, 2
					}
					before := probes
					err = f.server.preflightSnajpagentStop(ctx, transition, guarded, lead, target, pauseID, cancelID)
					if !errors.Is(err, want) || probes-before != wantProbes {
						return fmt.Errorf("v2 Stop %s = %v probes=%d, want %v/%d", name, err, probes-before, want, wantProbes)
					}
					return nil
				})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentForkWriterClaimsExcludeOriginalOperation(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	probes := 0
	err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, &probes,
		func(transition *os.File, store snajpagentDeliveryStore) error {
			target := f.reciprocalStopTarget()
			ref := target.Execution.Conversation
			ref.NativeID = ""
			release, err := f.reciprocalStopLock(ctx, ref)
			if err != nil {
				return err
			}
			defer release()
			lead, err := f.reciprocalLead(ctx)
			if err != nil {
				return err
			}
			newInput := lead.Input
			seed := snajpagentForkFixture().Request.Fork.Seed
			seed.Child = lead.Owner.SessionID
			commitment, err := seed.SHA256()
			if err != nil {
				return err
			}
			lead.Phase, lead.Input = sessionlaunch.ForkProved, sessionview.Receipt{}
			lead.Spec.InitialOperationID, lead.Spec.Worker.Fork, lead.Spec.Worker.ManagedNewV1 = seed.Operation, seed, commitment
			pause, cancel := strings.Repeat("6", 32), strings.Repeat("7", 32)
			for _, ids := range [][2]string{{seed.Operation, cancel}, {pause, seed.Operation}} {
				before := probes
				got := f.server.preflightSnajpagentStop(ctx, transition, store, lead, target, ids[0], ids[1])
				if !errors.Is(got, errSnajpagentDeliveryClaimCollision) || probes != before {
					return fmt.Errorf("Fork operation reached Stop claims: %v, %d probes", got, probes-before)
				}
			}
			before := probes
			if err := f.server.preflightSnajpagentStop(ctx, transition, store, lead, target, pause, cancel); err != nil || probes-before != 3 {
				return fmt.Errorf("Fork Stop did not preserve both claim probes: %v, %d probes", err, probes-before)
			}
			lead.Input = newInput
			before = probes
			if err := f.server.preflightSnajpagentStop(ctx, transition, store, lead, target, pause, cancel); !errors.Is(err, sessionlaunch.ErrHeld) || probes != before {
				return fmt.Errorf("Fork with stray New input reached Stop claims: %v, %d probes", err, probes-before)
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentReciprocalRejectsUnboundManagedStore(t *testing.T) {
	for _, name := range []string{"v2-labeled-empty", "v2-labeled-zero", "v2-labeled-one", "foreign-workspace", "foreign-root"} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryClaimFixture(t, true)
			ctx := t.Context()
			probes := 0
			err := f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, &probes,
				func(transition *os.File, expected snajpagentDeliveryStore) (err error) {
					release, err := f.reciprocalStopLock(ctx, agentbackend.ConversationRef{
						Session: f.claim.Recipient.Session, Backend: f.claim.Recipient.Backend,
						Member: "lead", Incarnation: f.claim.Recipient.Incarnation,
					})
					if err != nil {
						return err
					}
					defer release()
					lead, err := f.reciprocalLead(ctx)
					if err != nil {
						return err
					}
					seedSnajpagentSelection(t, ctx, expected.managed, f.claim.Recipient, f.claim.Owner,
						"91111111-1111-4111-8111-111111111111", strings.Repeat("9", 32), false)

					guarded := expected
					foreignProbes := 0
					var foreign *inputdelivery.ManagedStore
					switch name {
					case "v2-labeled-empty":
						guarded.scope = inputdelivery.ManagedProvisionScope{}
					case "v2-labeled-zero":
						guarded.scope.StoreVersion = 0
					case "v2-labeled-one":
						guarded.scope.StoreVersion = 1
					case "foreign-workspace", "foreign-root":
						root := f.server.config.UserStateRoot
						scope := expected.scope
						if name == "foreign-workspace" {
							scope.WorkspaceName = "foreign-workspace"
							scope.Workspace = filepath.Join(f.server.config.Workspace, "foreign-workspace")
						} else {
							root = t.TempDir()
						}
						if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(root, scope.Workspace)), 0o700); err != nil {
							return err
						}
						gate := func(_ context.Context, run func() error) error {
							foreignProbes++
							return run()
						}
						foreign, err = inputdelivery.ProvisionManaged(ctx, root, scope, gate,
							func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
								if got != scope {
									return sessionlaunch.ErrHeld
								}
								return ctx.Err()
							})
						if err != nil {
							return err
						}
						defer func() { err = errors.Join(err, foreign.Close(context.WithoutCancel(ctx))) }()
						guarded.managed = foreign
						// The supplied label falsely describes this handle as the
						// server's expected workspace and root.
						guarded.scope = expected.scope
					}

					before, foreignBefore := probes, foreignProbes
					target := f.reciprocalStopTarget()
					err = f.server.preflightSnajpagentStop(ctx, transition, guarded, lead, target,
						strings.Repeat("4", 32), strings.Repeat("5", 32))
					if !errors.Is(err, sessionlaunch.ErrHeld) {
						return fmt.Errorf("unbound %s store admitted fresh Stop: %v", name, err)
					}
					if probes != before || foreignProbes != foreignBefore {
						return fmt.Errorf("unbound %s store reached SQL: expected=%d foreign=%d",
							name, probes-before, foreignProbes-foreignBefore)
					}
					stopDir, err := (stop.Store{Root: f.server.config.UserStateRoot}).RetainedDirectory(target.Execution.Conversation)
					if err != nil {
						return err
					}
					if _, err := os.Lstat(stopDir); !errors.Is(err, os.ErrNotExist) {
						return fmt.Errorf("unbound %s store published Stop state: %v", name, err)
					}
					return nil
				})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnajpagentReciprocalRejectsMislabeledV1Store(t *testing.T) {
	for _, name := range []string{"provisioned-v1-as-v2", "raw-v1-as-provisioned", "wrong-provisioned-name"} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryClaimFixture(t, true)
			ctx := t.Context()
			transition, release, err := f.server.acquireTransitionContext(ctx, unix.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			locked, err := f.reciprocalStopLock(ctx, agentbackend.ConversationRef{
				Session: f.claim.Recipient.Session, Backend: f.claim.Recipient.Backend,
				Member: "lead", Incarnation: f.claim.Recipient.Incarnation,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer locked()
			lead, err := f.reciprocalLead(ctx)
			if err != nil {
				t.Fatal(err)
			}

			probes := 0
			gate := func(_ context.Context, run func() error) error {
				probes++
				return run()
			}
			config := f.server.config
			expected := inputdelivery.ManagedProvisionScope{
				WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: 1,
			}
			actual := expected
			var store *inputdelivery.ManagedStore
			switch name {
			case "provisioned-v1-as-v2":
				store, err = inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, actual, gate,
					func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
						if got != actual {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					})
				expected.StoreVersion = 2
			case "raw-v1-as-provisioned":
				if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedPath(config.UserStateRoot, config.Workspace)), 0o700); err != nil {
					t.Fatal(err)
				}
				store, err = inputdelivery.CreateManaged(ctx, config.UserStateRoot, config.Workspace, gate)
			case "wrong-provisioned-name":
				actual.WorkspaceName = "wrong-workspace-name"
				actual.StoreVersion, expected.StoreVersion = 2, 2
				store, err = inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, actual, gate,
					func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
						if got != actual {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					})
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := store.Close(context.WithoutCancel(ctx)); err != nil {
					t.Error(err)
				}
			}()

			before := probes
			target := f.reciprocalStopTarget()
			err = f.server.preflightSnajpagentStop(ctx, transition,
				snajpagentDeliveryStore{managed: store, scope: expected}, lead, target,
				strings.Repeat("4", 32), strings.Repeat("5", 32))
			if !errors.Is(err, sessionlaunch.ErrHeld) || probes != before {
				t.Fatalf("mislabeled %s store = %v probes=%d", name, err, probes-before)
			}
			stopDir, err := (stop.Store{Root: config.UserStateRoot}).RetainedDirectory(target.Execution.Conversation)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(stopDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("mislabeled %s store published Stop state: %v", name, err)
			}
		})
	}
}

func TestSnajpagentReciprocalStopAndDirectPublication(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		for _, stopFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("v2=%t/stop-first=%t", v2, stopFirst), func(t *testing.T) {
				f := newDeliveryClaimFixture(t, true)
				ctx := t.Context()
				target := f.reciprocalStopTarget()
				run := func(transition *os.File, guarded snajpagentDeliveryStore) error {
					store := guarded.managed
					firstLocked, secondStarted := make(chan struct{}), make(chan struct{})
					share := func() {
						close(firstLocked)
						<-secondStarted
					}
					control := 0
					coordinator := stop.Coordinator{
						Store: stop.Store{Root: f.server.config.UserStateRoot},
						Lock:  f.reciprocalStopLock,
						Admit: func(ctx context.Context, got stop.Target) error {
							if got != target {
								return stop.ErrConflict
							}
							return f.server.requireRegisteredWorkspace(ctx, transition)
						},
						Preflight: func(ctx context.Context, got stop.Target, pauseID, cancelID string) error {
							if stopFirst {
								probe := f.lockFixture(false)
								probe.ProbeProvider = true
								if output, err := probe.command(t).CombinedOutput(); err != nil {
									return fmt.Errorf("second-slug provider probe: %w\n%s", err, output)
								}
								share()
							}
							lead, err := f.reciprocalLead(ctx)
							if err != nil {
								return err
							}
							return f.server.preflightSnajpagentStop(ctx, transition, guarded, lead, got, pauseID, cancelID)
						},
						Observe: func(context.Context, stop.Target) (sessionview.State, error) {
							return sessionview.State{Sequence: 4, End: 128, SHA256: planDigest("stop observation"),
								ActiveGoals: sessionview.ActiveGoals{Owner: sessionview.Identity{
									SessionID: target.Owner.SessionID, InstanceID: target.Owner.InstanceID,
								}}}, nil
						},
						Acquire: func(context.Context, stop.Target) (stop.Lease, error) {
							control++
							return nil, stop.ErrHeld
						},
						LookupPause: func(context.Context, stop.Target, sessionview.GoalPauseRequest) (sessionview.GoalPauseReceipt, error) {
							return sessionview.GoalPauseReceipt{}, stop.ErrHeld
						},
						LookupCancel: func(context.Context, stop.Target, sessionview.TurnRequest) (sessionview.TurnReceipt, error) {
							return sessionview.TurnReceipt{}, stop.ErrHeld
						},
						VerifyChain: func(context.Context, stop.Target, stop.Bound, stop.Bound) error { return nil },
						ReadTerminal: func(context.Context, stop.Target, string, stop.Bound) (stop.Terminal, error) {
							return stop.Terminal{}, stop.ErrHeld
						},
					}
					reservation := managedLeadReservation(f.claim)
					runDirect := func() error {
						if _, err := store.Load(ctx, reservation.Key); !errors.Is(err, inputdelivery.ErrNotFound) {
							return fmt.Errorf("direct attempt is not fresh: %v", err)
						}
						return f.server.withSnajpagentDeliveryClaim(ctx, transition, guarded, f.claim, f.admit, nil, func(proved snajpagentDeliveryClaim) error {
							if !stopFirst {
								share()
							}
							won, err := store.CAS(ctx, nil, reservation, managedLeadAdmission(proved, reservation))
							if err == nil && !won {
								return errors.New("fresh direct reservation did not publish")
							}
							return err
						})
					}
					stopResult := make(chan error, 1)
					directResult := make(chan error, 1)
					runStop := func() {
						_, err := coordinator.Stop(ctx, target)
						stopResult <- err
					}
					if stopFirst {
						go runStop()
						select {
						case <-firstLocked:
						case err := <-stopResult:
							return fmt.Errorf("Stop did not reach preflight: %v", err)
						}
						go func() { close(secondStarted); directResult <- runDirect() }()
					} else {
						go func() { directResult <- runDirect() }()
						select {
						case <-firstLocked:
						case err := <-directResult:
							return fmt.Errorf("direct did not reach publication: %v", err)
						}
						go func() { close(secondStarted); runStop() }()
					}
					stopErr, directErr := <-stopResult, <-directResult
					if !errors.Is(stopErr, stop.ErrHeld) || control != 1 {
						return fmt.Errorf("Stop failed to retain its hold at the fixture controller: %v, controls %d", stopErr, control)
					}
					saved, err := coordinator.Store.Load(target.Execution.Conversation)
					if err != nil || saved.Target != target || saved.PauseID == saved.CancelID {
						return fmt.Errorf("original Stop intent: %+v, %v", saved, err)
					}
					_, found := store.Load(ctx, reservation.Key)
					if stopFirst {
						if !errors.Is(directErr, sessionlaunch.ErrHeld) || !errors.Is(found, inputdelivery.ErrNotFound) {
							return fmt.Errorf("direct escaped the retained Stop fence: %v, %v", directErr, found)
						}
					} else if directErr != nil || found != nil {
						return fmt.Errorf("the disjoint direct tuple was not retained: %v, %v", directErr, found)
					}
					return nil
				}
				var err error
				if v2 {
					err = f.withProvisionedManagedStore(ctx, unix.LOCK_SH, true, nil, run)
				} else {
					err = f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
						return run(transition, snajpagentDeliveryStore{managed: store})
					})
				}
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestSnajpagentReciprocalProviderClaim(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	err := f.withManagedStoreTransition(ctx, unix.LOCK_EX, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		ref := f.claim.Recipient
		runtime, err := session.LockRuntimeExclusiveContext(ctx, f.server.config.AuthorityDir, ref.Session.Slug)
		if err != nil {
			return err
		}
		defer runtime.Close()

		claim := f.claim
		claim.RequestID = strings.Repeat("b", 32)
		reservation := managedLeadReservation(claim)
		won, err := store.CAS(ctx, nil, reservation, managedLeadAdmission(claim, reservation))
		if err != nil || !won {
			return fmt.Errorf("seed managed claim: %t, %v", won, err)
		}
		lead, err := f.reciprocalLead(ctx)
		if err != nil {
			return err
		}
		receipt, raw, err := f.server.readSnajpagentCreationReceipt(ref.Session.Slug)
		if err != nil {
			return err
		}
		scope := primaryselection.Scope{
			Session: ref.Session, ReceiptID: receipt.ReceiptID, ReceiptSHA256: planDigest(string(raw)), DeletionEpoch: receipt.DeletionHistorySHA256,
			LeadIncarnation: ref.Incarnation, NativeSessionID: ref.NativeID, BindingRevision: 3,
		}
		origin := primaryselection.Origin{
			Package: lead.Spec.Descriptor.AppStorePath, Invocation: lead.Running.InvocationRef, MainPID: lead.Running.MainPID,
			Supervisor: lead.Supervisor.WorkerHost(), Worker: lead.Worker, Owner: lead.Owner,
		}
		check := func(scope primaryselection.Scope, origin primaryselection.Origin, id string, want error) {
			t.Helper()
			if err := f.server.preflightSnajpagentProvider(ctx, transition, snajpagentDeliveryStore{managed: store}, lead, scope, origin, id); !errors.Is(err, want) {
				t.Fatalf("provider writer claim = %v, want %v", err, want)
			}
		}
		check(scope, origin, f.claim.RequestID, nil)
		check(scope, origin, f.initial, errSnajpagentDeliveryClaimCollision)
		check(scope, origin, claim.RequestID, errSnajpagentDeliveryClaimCollision)
		foreign := origin
		foreign.Owner.StartTicks++
		check(scope, foreign, f.claim.RequestID, sessionlaunch.ErrHeld)
		foreignScope := scope
		foreignScope.ReceiptID = strings.Repeat("b", 64)
		check(foreignScope, origin, f.claim.RequestID, sessionlaunch.ErrHeld)

		probe := f.lockFixture(false)
		probe.ProbeProvider = true
		if output, err := probe.command(t).CombinedOutput(); err != nil {
			return fmt.Errorf("second-slug provider probe: %w\n%s", err, output)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentReciprocalV2ProviderClaim(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	probes := 0
	err := f.withProvisionedManagedStore(ctx, unix.LOCK_EX, true, &probes,
		func(transition *os.File, guarded snajpagentDeliveryStore) error {
			ref := f.claim.Recipient
			runtime, err := session.LockRuntimeExclusiveContext(ctx, f.server.config.AuthorityDir, ref.Session.Slug)
			if err != nil {
				return err
			}
			defer runtime.Close()
			lead, err := f.reciprocalLead(ctx)
			if err != nil {
				return err
			}
			receipt, raw, err := f.server.readSnajpagentCreationReceipt(ref.Session.Slug)
			if err != nil {
				return err
			}
			scope := primaryselection.Scope{
				Session: ref.Session, ReceiptID: receipt.ReceiptID, ReceiptSHA256: planDigest(string(raw)),
				DeletionEpoch: receipt.DeletionHistorySHA256, LeadIncarnation: ref.Incarnation,
				NativeSessionID: ref.NativeID, BindingRevision: 3,
			}
			origin := primaryselection.Origin{
				Package: lead.Spec.Descriptor.AppStorePath, Invocation: lead.Running.InvocationRef, MainPID: lead.Running.MainPID,
				Supervisor: lead.Supervisor.WorkerHost(), Worker: lead.Worker, Owner: lead.Owner,
			}
			preflight := func(ctx context.Context, selected primaryselection.Scope, got primaryselection.Origin, id string,
				store *inputdelivery.ManagedStore,
			) error {
				return f.server.preflightSnajpagentProvider(ctx, transition,
					snajpagentDeliveryStore{managed: store, scope: guarded.scope}, lead, selected, got, id)
			}
			check := func(id string, want error, wantProbes int) error {
				before := probes
				err := preflight(ctx, scope, origin, id, guarded.managed)
				if !errors.Is(err, want) || probes-before != wantProbes {
					return fmt.Errorf("v2 Change preflight = %v probes=%d, want %v/%d", err, probes-before, want, wantProbes)
				}
				return nil
			}
			if err := check(f.claim.RequestID, nil, 2); err != nil {
				return err
			}
			if err := preflight(ctx, scope, origin, f.claim.RequestID, nil); !errors.Is(err, sessionlaunch.ErrHeld) {
				return fmt.Errorf("v2 Change preflight accepted a nil borrowed store: %v", err)
			}
			seedSnajpagentSelection(t, ctx, guarded.managed, ref, f.claim.Owner,
				"81111111-1111-4111-8111-111111111111", strings.Repeat("9", 32), false)
			if err := check(f.claim.RequestID, errSnajpagentDeliveryClaimCollision, 1); err != nil {
				return err
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
}
