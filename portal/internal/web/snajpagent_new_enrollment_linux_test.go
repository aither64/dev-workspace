package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestInstalledNewJoinsOriginalEnrollment(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stage         sessionlaunch.Phase
		replace       bool
		badSubmit     bool
		duringControl bool
		recover       bool
		mixed         bool
	}{
		{name: "fresh and issued recovery", recover: true},
		{name: "retained lead", stage: sessionlaunch.LeadProved},
		{name: "retained worker after lost start reply", stage: sessionlaunch.WorkerIssued},
		{name: "replaced before cold sample", stage: sessionlaunch.LeadProved, replace: true},
		{name: "mismatch on dispatch client", stage: sessionlaunch.LeadProved, badSubmit: true},
		{name: "replacement before Submit", duringControl: true},
		{name: "mixed Full fresh and issued recovery", mixed: true, recover: true},
		{name: "mixed Full mismatch on dispatch client", mixed: true, stage: sessionlaunch.LeadProved, badSubmit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			fixture := newPairedNewFixtureWithProviderMode(t, 2, !tc.mixed, tc.mixed)
			s, receipt, runtime, spec := fixture.server, fixture.receipt, fixture.runtime, fixture.spec
			services := s.config.SnajpagentNew
			replaceDirectory := func() error {
				if err := os.Rename(services.AuthDirectory, services.AuthDirectory+"-old"); err != nil {
					return err
				}
				return os.Mkdir(services.AuthDirectory, 0700)
			}
			runtime.installedWeb = true
			dotdir := filepath.Join(spec.InstanceDirectory, "members/lead/dotdir")
			peer := &installedEnrollmentPeer{snajpagentCompositionPeer: fixture.peer, authDirectory: services.AuthDirectory}
			t.Cleanup(func() {
				if peer.opened != nil {
					peer.opened.Close()
				}
			})
			samples, opens, closes := 0, 0, 0
			services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				t.Fatal("worker used the state-only enrollment callback")
				return EnrollmentUnknown, nil
			}
			services.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
				opens++
				fd, err := os.Open(services.AuthDirectory)
				if err != nil {
					return nil, err
				}
				directory, err := fixtureEnrollmentIdentity(fd)
				if err != nil {
					fd.Close()
					return nil, err
				}
				return &SnajpagentEnrollmentPin{
					Directory: directory,
					Sample: func(ctx context.Context) (EnrollmentState, error) {
						samples++
						return EnrollmentValid, ctx.Err()
					},
					Recheck: func(ctx context.Context) error {
						held, err := fd.Stat()
						if err != nil {
							return err
						}
						current, err := os.Stat(services.AuthDirectory)
						if err != nil || !os.SameFile(held, current) {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					},
					Close: func() error { closes++; return fd.Close() },
				}, nil
			}
			if tc.stage != "" {
				ini, err := snajpagentAcceptedProvider(runtime.Provider, receipt, runtime.SelectionMenu)
				if err != nil {
					t.Fatal(err)
				}
				if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, ini, true, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				if tc.stage == sessionlaunch.WorkerIssued {
					peer.startError = errors.New("lost start reply")
				}
				progress, err := s.withSnajpagentCreationController(ctx, receipt, spec, peer, peer, func(ctx context.Context, controller *sessionlaunch.Controller) (sessionlaunch.Progress, error) {
					return controller.Continue(ctx, spec)
				})
				if progress.Phase != tc.stage || (err != nil) != (tc.stage == sessionlaunch.WorkerIssued) {
					t.Fatalf("stage original worker: phase=%s err=%v", progress.Phase, err)
				}
				runtime.provision = nil
				if tc.replace {
					if err := replaceDirectory(); err != nil {
						t.Fatal(err)
					}
				}
			}
			run := func(endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
				return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
					func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
						return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, dotdir, endpoint, endpoint, snajpagentTrackingLocks{}, locks.receiptSHA256, locks.transition)
					})
			}
			var peers []<-chan error
			passive := false
			endpoint := func(ctx context.Context, ref sessionlaunch.InitialInputRef, group string) (*sessionview.Client, func(context.Context) error, error) {
				if group == "" || peer.opened == nil || ref.Owner != peer.owner {
					return nil, nil, errors.New("fixture endpoint lacks original worker custody")
				}
				directory, err := fixtureEnrollmentIdentity(peer.opened)
				if err != nil {
					return nil, nil, err
				}
				observation := tc.stage != "" && len(peers) == 0
				lookup := passive || len(peers) > 0 && tc.stage == "" || len(peers) > 1
				if tc.badSubmit && !observation {
					directory.Inode++
				}
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := qualifiedEnrollmentState(w, fixture, directory); err != nil {
						return err
					}
					id := receipt.Request.InitialInput.OperationID
					if lookup {
						if err := w.exchange(initialInputFrame{"type": "receipt", "id": id}, fixture.nativeResult("committed")); err != nil {
							return err
						}
						return w.closed()
					}
					if observation || tc.badSubmit {
						return w.closed()
					}
					if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
						return err
					}
					if err := w.expect(initialInputFrame{"type": "commit", "generation": 7}); err != nil {
						return err
					}
					if tc.duringControl {
						if err := replaceDirectory(); err != nil {
							return err
						}
					}
					if err := w.reply(initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
						return err
					}
					if tc.duringControl {
						return w.closed()
					}
					if err := w.expect(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": fixture.prepared.Wire}); err != nil {
						return err
					}
					issue, err := s.readSnajpagentInitialInput(receipt)
					if err != nil || issue.Observation.OperationID != id || issue.Owner != peer.owner {
						return errors.New("Submit was not preceded by the original issuance")
					}
					if tc.recover {
						return w.reply(fixture.nativeResult("pending"))
					}
					return w.reply(fixture.nativeResult("committed"))
				})
				peers = append(peers, done)
				return dialSnajpagentInputFixture(ctx, socket, ref)
			}
			progress, err := run(endpoint)
			for _, done := range peers {
				awaitInitialInputPeer(t, done)
			}
			if peer.started != 1 || peer.workersStarted != 1 || opens != 1 || closes != 1 {
				t.Fatalf("launches=%d/%d pin=%d/%d", peer.started, peer.workersStarted, opens, closes)
			}
			if tc.replace || tc.badSubmit {
				if !errors.Is(err, sessionlaunch.ErrHeld) || tc.replace && (fixture.renders != 0 || len(peers) != 1) {
					t.Fatalf("unproved attempt: phase=%s err=%v renders=%d peers=%d", progress.Phase, err, fixture.renders, len(peers))
				}
				fixture.noIssuance(t)
				return
			}
			if tc.duringControl {
				issue, readErr := s.readSnajpagentInitialInput(receipt)
				if !errors.Is(err, sessionlaunch.ErrHeld) || readErr != nil || issue.Owner != peer.owner || len(peers) != 1 {
					t.Fatalf("replacement after issuance: phase=%s err=%v read=%v peers=%d", progress.Phase, err, readErr, len(peers))
				}
				return
			}
			if samples < 2 {
				t.Fatalf("launch and issue shared one sample: %d", samples)
			}
			if tc.recover {
				if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
					t.Fatalf("uncertain Submit: phase=%s err=%v", progress.Phase, err)
				}
				services.SelectionMenu, services.GatewayTurns = nil, GatewayTurnsRead
				services.CheckNativeTeamFallback = nil
				runtime.SelectionMenu, spec.Worker.AllowPrimarySelection = nil, false
				runtime.gatewayTurns = GatewayTurnsRead
				runtime.Render = nil
				passive = true
				before := samples
				progress, err = run(endpoint)
				awaitInitialInputPeer(t, peers[len(peers)-1])
				if opens != 1 || samples != before || peer.workersStarted != 1 {
					t.Fatal("passive recovery ran an enrollment probe or launched a worker")
				}
			}
			if err != nil || progress.Phase != sessionlaunch.Ready {
				t.Fatalf("proved original worker: phase=%s err=%v", progress.Phase, err)
			}
		})
	}
}

func fixtureEnrollmentIdentity(fd *os.File) (sessionview.ManagedAuthDirectory, error) {
	var stat unix.Stat_t
	err := unix.Fstat(int(fd.Fd()), &stat)
	return sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino}, err
}

func qualifiedEnrollmentState(w *initialInputWirePeer, fixture *pairedNewFixture, directory sessionview.ManagedAuthDirectory) error {
	return qualifiedEnrollmentStateWithPolicy(w, fixture, directory, nil)
}

func qualifiedEnrollmentStateWithPolicy(w *initialInputWirePeer, fixture *pairedNewFixture, directory sessionview.ManagedAuthDirectory, policy initialInputFrame) error {
	owner := fixture.peer.owner
	features := []string{"observe", "control", "submit", "receipts", sessionview.GoalPauseCapability}
	request := fixture.receipt.Request
	state := initialInputFrame{
		"seq": 1, "end": 64, "sha256": strings.Repeat("a", 64), "schema": 4,
		"active": false, "active_turn_id": nil, "provider": string(request.Profile),
		"model": request.Model, "effort": request.Effort, "service_tier": "", "active_goal_count": 0, "goal_set_revision": 0,
		"managed_auth_directory_v1": initialInputFrame{"dev": fmt.Sprint(directory.Device), "ino": fmt.Sprint(directory.Inode)},
	}
	if policy != nil {
		features = append(features, "detach", sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability)
		state[sessionview.GoalPolicyMarker] = policy
	} else if fixture.receipt.Snajpagent.NativeTeamFallback {
		state["managed_new_off_v1"] = 1
	} else {
		features = append(features, sessionview.GoalReadCapability, sessionview.GoalMutateCapability,
			sessionview.GoalPolicyCapability, sessionview.SelectPrimaryCapability)
		state["settings_revision"] = strings.Repeat("b", 64)
		state[sessionview.GoalPolicyMarker] = initialInputFrame{"selectable": true, "policy_generation": 0, "enabled": false, "phase": "active"}
	}
	if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
		"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
	}); err != nil {
		return err
	}
	return w.reply(initialInputFrame{"type": "state", "state": state})
}

func TestFullNewGoalControlAllowsExactPassiveObservation(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint("stale=", stale), func(t *testing.T) {
			f := newPairedNewFixtureWithGoals(t, 2, false, true, true)
			s, receipt, spec := f.server, f.receipt, f.spec
			dotdir := filepath.Join(spec.InstanceDirectory, "members/lead/dotdir")
			auth, err := os.Open(s.config.SnajpagentNew.AuthDirectory)
			if err != nil {
				t.Fatal(err)
			}
			defer auth.Close()
			directory, err := fixtureEnrollmentIdentity(auth)
			if err != nil {
				t.Fatal(err)
			}
			s.config.SnajpagentNew.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
				return &SnajpagentEnrollmentPin{
					Directory: directory,
					Sample:    func(ctx context.Context) (EnrollmentState, error) { return EnrollmentValid, ctx.Err() },
					Recheck:   func(ctx context.Context) error { return ctx.Err() },
					Close:     func() error { return nil },
				}, nil
			}

			var attached atomic.Bool
			var step atomic.Int32
			policy := func(index int32) initialInputFrame {
				phases := []string{"active", "held", "installed", "active"}
				generation := 0
				if index != 0 {
					generation = 1
				}
				return initialInputFrame{"selectable": false, "policy_generation": generation, "enabled": index != 0, "phase": phases[index]}
			}
			exchange := func(w *initialInputWirePeer) error {
				return qualifiedEnrollmentStateWithPolicy(w, f, directory, policy(step.Load()))
			}
			acquire := func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
					return err
				}
				return w.exchange(initialInputFrame{"type": "commit", "generation": 7},
					initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": false})
			}
			var peers []<-chan error
			start := func(ctx context.Context, ref sessionlaunch.InitialInputRef, group string, run func(*initialInputWirePeer) error) (*sessionview.Client, func(context.Context) error, error) {
				if group == "" || ref.Owner != f.peer.owner {
					return nil, nil, sessionlaunch.ErrConflict
				}
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := exchange(w); err != nil {
						return err
					}
					return run(w)
				})
				peers = append(peers, done)
				return dialSnajpagentInputFixture(ctx, socket, ref)
			}
			detachedChecks, passiveChecks := 0, 0
			detached := func(ctx context.Context, ref sessionlaunch.InitialInputRef, group string) (*sessionview.Client, func(context.Context) error, error) {
				if attached.Load() {
					return nil, nil, errors.New("owner STATUS reports an attached controller")
				}
				detachedChecks++
				index := detachedChecks
				return start(ctx, ref, group, func(w *initialInputWirePeer) error {
					switch index {
					case 1, 2:
						return w.closed()
					case 3:
						// This controller retains the relay attachment until explicit detach.
						if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
							return err
						}
						if err := w.expect(initialInputFrame{"type": "commit", "generation": 7}); err != nil {
							return err
						}
						attached.Store(true)
						if err := w.reply(initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": false}); err != nil {
							return err
						}
						for i, action := range []string{"hold", "install", "activate"} {
							frame, err := w.read()
							if err != nil || frame["action"] != action || frame["type"] != "goal_policy" || frame["generation"] != float64(7) {
								return fmt.Errorf("unexpected goal frame at %s: %v", action, err)
							}
							id := frame["id"]
							if stale {
								return w.reply(initialInputFrame{"type": "error", "id": id, "message": "stale controller generation"})
							}
							delete(frame, "type")
							delete(frame, "id")
							delete(frame, "generation")
							phase := int32(i + 1)
							step.Store(phase)
							if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "committed", "operation": "goal_policy",
								"expected": frame, "draft_cleared": 0, "seq": 0, "event": "", "goal_set_revision": 0,
								"watermark":                  initialInputFrame{"seq": 1, "end": 64, "sha256": strings.Repeat("a", 64)},
								sessionview.GoalPolicyMarker: policy(phase)}); err != nil {
								return err
							}
						}
						if err := w.expect(initialInputFrame{"type": "detach", "generation": 7}); err != nil {
							return err
						}
						attached.Store(false)
						return w.reply(initialInputFrame{"type": "detached"})
					case 4:
						if err := acquire(w); err != nil {
							return err
						}
						id := receipt.Request.InitialInput.OperationID
						issue, err := s.readSnajpagentInitialInput(receipt)
						if err != nil || issue.Observation.OperationID != id || issue.Owner != f.peer.owner {
							return errors.New("Submit missing the exact original issuance")
						}
						return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": f.prepared.Wire}, f.nativeResult("committed"))
					case 5:
						return w.exchange(initialInputFrame{"type": "receipt", "id": receipt.Request.InitialInput.OperationID}, f.nativeResult("committed"))
					default:
						return errors.New("unexpected detached access")
					}
				})
			}
			passive := func(ctx context.Context, ref sessionlaunch.InitialInputRef, group string) (*sessionview.Client, func(context.Context) error, error) {
				if !attached.Load() {
					return nil, nil, errors.New("passive read arrived outside the goal controller lease")
				}
				passiveChecks++
				return start(ctx, ref, group, func(w *initialInputWirePeer) error { return w.closed() })
			}
			progress, err := s.withSnajpagentCreationControllerLocks(t.Context(), receipt, spec, f.peer, f.peer,
				func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
					return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, f.runtime, dotdir, detached, passive,
						snajpagentTrackingLocks{}, locks.receiptSHA256, locks.transition)
				})
			if stale {
				if !errors.Is(err, userstate.ErrGoalPolicyPending) || progress.Phase != sessionlaunch.LeadProved || passiveChecks != 0 {
					t.Fatalf("stale control reached further work: phase=%s passive=%d err=%v", progress.Phase, passiveChecks, err)
				}
				f.noIssuance(t)
			} else if err != nil || progress.Phase != sessionlaunch.Ready || detachedChecks != 5 || passiveChecks != 3 || attached.Load() {
				t.Fatalf("Full first input: phase=%s detached=%d passive=%d attached=%t err=%v",
					progress.Phase, detachedChecks, passiveChecks, attached.Load(), err)
			}
			for _, done := range peers {
				awaitInitialInputPeer(t, done)
			}
		})
	}
}
