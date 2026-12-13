package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type deliveryClaimFixture struct {
	server   *Server
	claim    snajpagentDeliveryClaim
	initial  string
	stopDir  string
	provider string
	issuance string
	admit    SnajpagentReceiptAdmit
}

func newDeliveryClaimFixture(t *testing.T, committed bool) deliveryClaimFixture {
	t.Helper()
	ready := newProtectedHistoryFixtureWithCommitment(t, false, false, committed)
	s, scope := ready.server, ready.audience.receipt
	ref := ready.audience.handle.Conversation
	receipt, raw, err := s.readSnajpagentCreationReceipt(ref.Session.Slug)
	if err != nil {
		t.Fatal(err)
	}
	stopDir, err := (stop.Store{Root: scope.UserStateRoot}).RetainedDirectory(ref)
	if err != nil {
		t.Fatal(err)
	}
	return deliveryClaimFixture{
		server: s, initial: ready.initialID, stopDir: stopDir,
		claim:    snajpagentDeliveryClaim{Recipient: ref, Owner: ready.host.owner, RequestID: strings.Repeat("d", 32)},
		provider: (primaryselection.Store{Root: scope.UserStateRoot}).RetainedDirectory(scope.Workspace),
		issuance: s.snajpagentInitialInputPath(receipt),
		admit: func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
			if selected != scope {
				return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
			}
			return SnajpagentReceiptAdmission{
				DeletionHistorySHA256: receipt.DeletionHistorySHA256, ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: planDigest(string(raw)),
			}, ctx.Err()
		},
	}
}

func (f deliveryClaimFixture) withClaim(ctx context.Context, claim snajpagentDeliveryClaim, admit SnajpagentReceiptAdmit, publish func(snajpagentDeliveryClaim) error) error {
	config := f.server.config
	_, err := os.Lstat(inputdelivery.ManagedPath(config.UserStateRoot, config.Workspace))
	create := errors.Is(err, os.ErrNotExist)
	if err != nil && !create {
		return err
	}
	return f.withManagedStore(ctx, create, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		return f.server.withSnajpagentDeliveryClaim(ctx, transition, snajpagentDeliveryStore{managed: store}, claim, admit, nil, publish)
	})
}

func (f deliveryClaimFixture) requireHeld(t *testing.T, claim snajpagentDeliveryClaim, admit SnajpagentReceiptAdmit, want error) {
	t.Helper()
	if err := f.withClaim(t.Context(), claim, admit, func(snajpagentDeliveryClaim) error {
		t.Error("held claim reached publication")
		return nil
	}); !errors.Is(err, want) {
		t.Fatalf("claim returned %v, want %v", err, want)
	}
}

func TestSnajpagentDeliveryClaimRequiresOriginalLead(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	publication := errors.New("fixture publication result")
	if err := f.withClaim(t.Context(), f.claim, f.admit, func(got snajpagentDeliveryClaim) error {
		if got != f.claim {
			t.Fatal("publication received a different recipient, owner or ID")
		}
		return publication
	}); !errors.Is(err, publication) {
		t.Fatalf("original claim returned %v", err)
	}
	collision := f.claim
	collision.RequestID = f.initial
	f.requireHeld(t, collision, f.admit, errSnajpagentDeliveryClaimCollision)
	for _, change := range []func(*snajpagentDeliveryClaim){
		func(c *snajpagentDeliveryClaim) { c.Owner.StartTicks++ },
		func(c *snajpagentDeliveryClaim) { c.Owner.InstanceID = strings.Repeat("e", 32) },
		func(c *snajpagentDeliveryClaim) { c.Recipient.Incarnation = strings.Repeat("f", 64) },
		func(c *snajpagentDeliveryClaim) { c.RequestID = "9c616a8a-57ab-4fe9-9b41-089b9be0fe7e" },
	} {
		changed := f.claim
		change(&changed)
		f.requireHeld(t, changed, f.admit, sessionlaunch.ErrHeld)
	}
	checks := 0
	f.requireHeld(t, f.claim, func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		checks++
		proof, err := f.admit(ctx, scope)
		if checks == 4 {
			proof.ExpectedReceiptSHA256 = planDigest("changed accepted receipt")
		}
		return proof, err
	}, sessionlaunch.ErrHeld)
	if checks != 4 {
		t.Fatalf("late authority checked %d times", checks)
	}
	raw, err := os.ReadFile(f.issuance)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte(f.initial), []byte(strings.Repeat("f", 32)), 1)
	if bytes.Equal(changed, raw) {
		t.Fatal("fixture did not contain the original native ID")
	}
	if err := os.WriteFile(f.issuance, changed, 0600); err != nil {
		t.Fatal(err)
	}
	f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
	if after, err := os.ReadFile(f.issuance); err != nil || !bytes.Equal(after, changed) {
		t.Fatal("held claim modified the conflicting issuance")
	}
}

func TestSnajpagentDeliveryClaimRequiresManagedCommitment(t *testing.T) {
	f := newDeliveryClaimFixture(t, false)
	f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
}

func TestSnajpagentDeliveryClaimIgnoresUnrelatedCodexProviderFiles(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	config := f.server.config
	statePath, err := codexproviders.StatePath(config.UserStateRoot, config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
		t.Fatal(err)
	}
	writeCreationWriterJSON(t, statePath, codexproviders.State{
		Schema: 1, Workspace: config.WorkspaceName, Root: config.Workspace, Socket: config.CodexSocket, Active: "openai",
	})
	for _, variant := range []struct{ name, catalog string }{
		{name: "absent"},
		{name: "unavailable", catalog: `{"schema":0}`},
		{name: "available", catalog: `{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`},
	} {
		t.Run(variant.name, func(t *testing.T) {
			catalog := filepath.Join(t.TempDir(), "catalog.json")
			t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalog)
			watched := []string{statePath}
			if variant.catalog != "" {
				if err := os.WriteFile(catalog, []byte(variant.catalog), 0600); err != nil {
					t.Fatal(err)
				}
				watched = append(watched, catalog)
			}
			if variant.name == "available" {
				if _, _, err := f.server.providerState(); err != nil {
					t.Fatalf("ordinary Codex fixture cannot read its own state: %v", err)
				}
			}
			t.Run("admitted", func(t *testing.T) {
				requireNoRetainedReadyOpens(t, watched, func() {
					published := false
					err := f.withClaim(t.Context(), f.claim, f.admit, func(got snajpagentDeliveryClaim) error {
						published = got == f.claim
						return nil
					})
					if err != nil || !published {
						t.Errorf("unrelated Codex files held the original lead: %v", err)
					}
				})
			})
			t.Run("held", func(t *testing.T) {
				requireNoRetainedReadyOpens(t, watched, func() {
					checks := 0
					f.requireHeld(t, f.claim, func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
						checks++
						proof, err := f.admit(ctx, scope)
						if checks == 4 {
							proof.ExpectedReceiptSHA256 = planDigest("changed accepted receipt")
						}
						return proof, err
					}, sessionlaunch.ErrHeld)
					if checks != 4 {
						t.Errorf("unrelated Codex files preempted the late authority check at %d", checks)
					}
				})
			})
		})
	}
}

func TestSnajpagentDeliveryClaimHoldsChangedProfile(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	profile := f.server.config.HostProfile
	replacement := profile + ".replacement"
	if err := os.Symlink(t.TempDir(), replacement); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, profile); err != nil {
		t.Fatal(err)
	}
	f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
}

func TestSnajpagentDeliveryClaimHoldsRetainedCustody(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	for _, directory := range []string{f.stopDir, f.provider} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.withClaim(t.Context(), f.claim, f.admit, func(got snajpagentDeliveryClaim) error {
		if got != f.claim {
			t.Fatal("empty custody changed the accepted claim")
		}
		return nil
	}); err != nil {
		t.Fatalf("verified empty custody: %v", err)
	}
	for _, kind := range []string{"completed-stop", "unknown-stop", "orphan-stop", "provider-one", "provider-many"} {
		t.Run(kind, func(t *testing.T) {
			var paths []string
			switch kind {
			case "completed-stop", "unknown-stop":
				paths = []string{writeDeliveryClaimStop(t, f, kind == "completed-stop")}
			case "orphan-stop":
				path := filepath.Join(f.stopDir, ".interrupted")
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				paths = []string{path}
			default:
				count := 1
				if kind == "provider-many" {
					count = 40
				}
				for i := 0; i < count; i++ {
					path := filepath.Join(f.provider, fmt.Sprintf("selection-%d.json", i))
					if err := os.WriteFile(path, []byte("unknown provider evidence"), 0600); err != nil {
						t.Fatal(err)
					}
					paths = append(paths, path)
				}
			}
			requireNoRetainedReadyOpens(t, paths, func() {
				f.requireHeld(t, f.claim, f.admit, sessionlaunch.ErrHeld)
			})
			for _, path := range paths {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func writeDeliveryClaimStop(t *testing.T, f deliveryClaimFixture, completed bool) string {
	t.Helper()
	claim := f.claim
	native := sessionview.Identity{SessionID: claim.Owner.SessionID, InstanceID: claim.Owner.InstanceID}
	bound := stop.Bound{Sequence: 4, End: 128, SHA256: planDigest("stop fixture")}
	intent := stop.Intent{
		Schema: 1,
		Target: stop.Target{Execution: agentbackend.ExecutionHandle{Conversation: claim.Recipient, Generation: native.InstanceID},
			OriginalRoot: native.SessionID, BindingRevision: 3, Owner: claim.Owner},
		OperationID: strings.Repeat("a", 32), PauseID: strings.Repeat("b", 32), CancelID: strings.Repeat("c", 32),
		Initial: bound, Goals: sessionview.ActiveGoals{Owner: native}, Cancel: stop.CancelStage{Stage: stop.Unissued},
	}
	request := sessionview.GoalPauseRequest{Owner: native, RequestID: intent.PauseID}
	if completed {
		intent.Pause = stop.PauseStage{Stage: stop.Resolved, Receipt: sessionview.GoalPauseReceipt{Request: request, Status: sessionview.Noop, Watermark: bound}}
		intent.FinalIdle = bound
	} else {
		intent.Pause = stop.PauseStage{Stage: stop.Issued, Problem: stop.ReceiptUnknown, Receipt: sessionview.GoalPauseReceipt{Request: request, Status: sessionview.Unknown}}
	}
	ref := claim.Recipient
	path := filepath.Join(f.stopDir, planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".json")
	data, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := (stop.Store{Root: f.server.config.UserStateRoot}).Load(ref)
	if err != nil || loaded != intent {
		t.Fatalf("invalid retained Stop fixture: %v", err)
	}
	return path
}

func TestSnajpagentDeliveryClaimRefusesUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	foreign := t.TempDir()
	parent := filepath.Join(root, "private")
	destination := filepath.Join(parent, "missing")
	if !emptySnajpagentClaimDirectory(root, destination) {
		t.Fatal("absence under the admitted root was held")
	}
	if err := os.Symlink(foreign, parent); err != nil {
		t.Fatal(err)
	}
	if emptySnajpagentClaimDirectory(root, destination) {
		t.Fatal("absence through a symlink was accepted")
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if emptySnajpagentClaimDirectory(root, destination) {
		t.Fatal("absence below a non-private namespace was accepted")
	}
}

type deliveryClaimLockFixture struct {
	Root, Workspace, Slug, Authority, Transition, Key string
	Hold, ProbeProvider                               bool
}

func (f deliveryClaimFixture) lockFixture(hold bool) deliveryClaimLockFixture {
	config, ref := f.server.config, f.claim.Recipient
	return deliveryClaimLockFixture{Root: config.UserStateRoot, Workspace: config.Workspace, Slug: ref.Session.Slug,
		Authority: config.AuthorityDir, Transition: config.TransitionLock, Key: ref.Session.Incarnation + "/" + ref.Incarnation, Hold: hold}
}

func (f deliveryClaimLockFixture) command(t *testing.T) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestSnajpagentDeliveryClaimLockProcess$")
	cmd.Env = append(os.Environ(), "SNAJP_DELIVERY_CLAIM_LOCK_FIXTURE="+string(data))
	return cmd
}

func TestSnajpagentDeliveryClaimLocksAcrossProcesses(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	if err := f.withClaim(t.Context(), f.claim, f.admit, func(snajpagentDeliveryClaim) error {
		if output, err := f.lockFixture(false).command(t).CombinedOutput(); err != nil {
			t.Fatalf("cross-process lock probe: %v\n%s", err, output)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentDeliveryClaimRechecksAfterContention(t *testing.T) {
	for _, fault := range []string{"expired authority", "late Stop custody"} {
		t.Run(fault, func(t *testing.T) {
			f := newDeliveryClaimFixture(t, true)
			lock := f.lockFixture(true)
			cmd := lock.command(t)
			gate, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				gate.Close()
				if cmd.ProcessState == nil {
					_ = cmd.Wait()
				}
			}()
			line := bufio.NewScanner(out)
			if !line.Scan() || line.Text() != "locked" {
				var details []string
				for line.Scan() {
					details = append(details, line.Text())
				}
				t.Fatalf("disposable process did not hold the conversation: %v, %v", details, line.Err())
			}
			path := filepath.Join(userstate.WorkspaceDirectory(lock.Root, "codex-teams", lock.Workspace),
				lock.Slug+".conversation-"+planDigest(lock.Key)+".lock")
			watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(watch)
			if _, err := unix.InotifyAddWatch(watch, path, unix.IN_OPEN); err != nil {
				t.Fatal(err)
			}
			var expired atomic.Bool
			var admissions, publications atomic.Int32
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- f.withClaim(ctx, f.claim, func(ctx context.Context, scope SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
					admissions.Add(1)
					if expired.Load() {
						return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
					}
					return f.admit(ctx, scope)
				}, func(snajpagentDeliveryClaim) error {
					publications.Add(1)
					return nil
				})
			}()
			poll := []unix.PollFd{{Fd: int32(watch), Events: unix.POLLIN}}
			if n, err := unix.Poll(poll, 2000); err != nil || n != 1 || admissions.Load() != 0 {
				t.Fatalf("admission did not wait for the conversation: %d %v admissions=%d", n, err, admissions.Load())
			}
			if fault == "expired authority" {
				expired.Store(true)
			} else {
				if err := os.MkdirAll(f.stopDir, 0700); err != nil {
					t.Fatal(err)
				}
				writeDeliveryClaimStop(t, f, false)
			}
			if err := gate.Close(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, sessionlaunch.ErrHeld) || publications.Load() != 0 {
				t.Fatalf("late contention returned %v with %d publications", err, publications.Load())
			}
		})
	}
}

func TestSnajpagentDeliveryClaimLockProcess(t *testing.T) {
	data := os.Getenv("SNAJP_DELIVERY_CLAIM_LOCK_FIXTURE")
	if data == "" {
		t.Skip("subprocess fixture")
	}
	var f deliveryClaimLockFixture
	if err := json.Unmarshal([]byte(data), &f); err != nil {
		t.Fatal(err)
	}
	store, err := teamruntime.NewStore(f.Root, f.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	transition, err := os.Open(f.Transition)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if f.ProbeProvider {
		provider := "fixture"
		other := backend.Identity{BackendID: "snajpagent", ScopeKey: "other",
			Directory: filepath.Join(f.Workspace, "work", "2026-12-11-other-primary")}
		c := primaryselection.Client{
			Store: primaryselection.Store{Root: f.Root},
			Admit: func(ctx context.Context, id backend.Identity, access primaryselection.Access) (primaryselection.Admission, error) {
				if id != other || access != primaryselection.Change {
					t.Fatal("provider probe changed the second destination")
				}
				err := unix.Flock(int(transition.Fd()), unix.LOCK_EX|unix.LOCK_NB)
				return primaryselection.Admission{}, err
			},
		}
		_, err := c.ChangeWorkerProvider(t.Context(), other, backend.WorkerProviderChange{
			OperationID: "12111111-1111-4111-8111-111111111111", ExpectedRevision: "fixture", ProviderID: &provider,
		})
		if !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("second-slug provider Change entered the transition: %v", err)
		}
		return
	}
	if f.Hold {
		if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		runtime, err := session.LockExistingRuntimeSharedContext(t.Context(), f.Authority, f.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		team, err := store.LockOperationShared(t.Context(), f.Slug)
		if err != nil {
			t.Fatal(err)
		}
		defer team()
		release, err := store.LockConversation(t.Context(), f.Slug, f.Key)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		fmt.Println("locked")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("borrowed transition not held: %v", err)
	}
	if lock, err := session.LockRuntimeExclusive(f.Authority, f.Slug); !errors.Is(err, unix.EWOULDBLOCK) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("runtime exclusion not held: %v", err)
	}
	if release, err := store.TryLockOperation(f.Slug); !errors.Is(err, unix.EWOULDBLOCK) {
		if release != nil {
			release()
		}
		t.Fatalf("Team exclusion not held: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if release, err := store.LockConversation(ctx, f.Slug, f.Key); !errors.Is(err, context.DeadlineExceeded) {
		if release != nil {
			release()
		}
		t.Fatalf("same stable recipient was unlocked: %v", err)
	}
	sessionID, _, _ := strings.Cut(f.Key, "/")
	other, err := store.LockConversation(t.Context(), f.Slug, sessionID+"/"+planDigest("different recipient"))
	if err != nil {
		t.Fatalf("other recipient was held: %v", err)
	}
	other()
}

func (f deliveryClaimFixture) withManagedStore(ctx context.Context, create bool,
	run func(*os.File, *inputdelivery.ManagedStore) error,
) error {
	return f.withManagedStoreTransition(ctx, unix.LOCK_SH, create, run)
}

func (f deliveryClaimFixture) withManagedStoreTransition(ctx context.Context, mode int, create bool,
	run func(*os.File, *inputdelivery.ManagedStore) error,
) (err error) {
	transition, release, err := f.server.acquireTransitionContext(ctx, mode)
	if err != nil {
		return err
	}
	defer release()
	if transition == nil {
		return sessionlaunch.ErrHeld
	}
	// The lifetime of this fixture's store stays inside the caller's actual
	// transition flock, including close. Its Gate borrows that flock.
	gate := func(ctx context.Context, run func() error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return run()
	}
	open := inputdelivery.OpenManaged
	if create {
		open = inputdelivery.CreateManaged
	}
	config := f.server.config
	store, err := open(ctx, config.UserStateRoot, config.Workspace, gate)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close(context.WithoutCancel(ctx))) }()
	return run(transition, store)
}

func (f deliveryClaimFixture) withProvisionedManagedStore(ctx context.Context, mode int, create bool, probes *int,
	run func(*os.File, snajpagentDeliveryStore) error,
) (err error) {
	transition, release, err := f.server.acquireTransitionContext(ctx, mode)
	if err != nil {
		return err
	}
	defer release()
	if transition == nil {
		return sessionlaunch.ErrHeld
	}
	gate := func(_ context.Context, run func() error) error {
		if probes != nil {
			*probes++
		}
		return run()
	}
	config := f.server.config
	scope := inputdelivery.ManagedProvisionScope{
		WorkspaceName: config.WorkspaceName, Workspace: config.Workspace, StoreVersion: 2,
	}
	var store *inputdelivery.ManagedStore
	if create {
		store, err = inputdelivery.ProvisionManaged(ctx, config.UserStateRoot, scope, gate,
			func(ctx context.Context, got inputdelivery.ManagedProvisionScope) error {
				if got != scope {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
	} else {
		store, err = inputdelivery.OpenProvisionedManaged(ctx, config.UserStateRoot, scope, gate)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close(context.WithoutCancel(ctx))) }()
	return run(transition, snajpagentDeliveryStore{managed: store, scope: scope})
}

func seedSnajpagentSelection(t *testing.T, ctx context.Context, store *inputdelivery.ManagedStore,
	ref agentbackend.ConversationRef, owner ownerlaunch.Owner, operationID, requestID string, terminal bool,
) {
	t.Helper()
	value := inputdelivery.ManagedSelectionRecord{
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedSelection, Session: ref.Session,
			Member: "lead", Conversation: ref.Incarnation, ExternalID: operationID},
		Claim:  inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: requestID},
		Issued: []byte("fixture canonical selection issue"),
	}
	validate := func(got inputdelivery.ManagedSelectionRecord) error {
		want := value
		want.Proof = got.Proof
		if !reflect.DeepEqual(got, want) {
			return inputdelivery.ErrInvalid
		}
		return nil
	}
	if won, err := store.ReserveSelection(ctx, value, validate); err != nil || !won {
		t.Fatalf("seed selection reserve = %t, %v", won, err)
	}
	if terminal {
		if won, err := store.FinishSelection(ctx, value, []byte("fixture terminal selection proof"), validate); err != nil || !won {
			t.Fatalf("seed selection finish = %t, %v", won, err)
		}
	}
}

func managedLeadReservation(claim snajpagentDeliveryClaim) inputdelivery.ManagedAttempt {
	ref := claim.Recipient
	const wire = "One direct delivery to the original lead."
	const attempt = "11111111-1111-4111-8111-111111111111"
	return inputdelivery.ManagedAttempt{
		Schema: 1,
		Key: inputdelivery.ManagedKey{
			Kind: inputdelivery.ManagedDirect, Session: ref.Session, Member: ref.Member,
			Conversation: ref.Incarnation, ExternalID: attempt,
		},
		Intent: inputdelivery.ManagedIntent{
			Mode: inputdelivery.ManagedDirect, Caller: ref.Member, Target: ref.Incarnation,
			Incarnation: ref.Incarnation, BindingRevision: 3, Selection: planDigest("fixture selection"),
			Operation: attempt, Wire: wire, TextSHA256: inputdelivery.ManagedTextSHA256(wire), ControllerGeneration: 1,
			Frontier: inputdelivery.ManagedFrontier{Sequence: 4, End: 128, SHA256: planDigest("fixture frontier")},
			Detail:   json.RawMessage(`{"schema":1}`),
		},
		Claim: &inputdelivery.ManagedClaim{SessionID: claim.Owner.SessionID, InstanceID: claim.Owner.InstanceID, RequestID: claim.RequestID},
	}
}

// Admission compares the frozen destination and intent in memory. All runtime
// and directory checks have already happened outside the SQLite transaction.
func managedLeadAdmission(proved snajpagentDeliveryClaim, frozen inputdelivery.ManagedAttempt) inputdelivery.ManagedAdmission {
	tuple := inputdelivery.ManagedClaim{SessionID: proved.Owner.SessionID, InstanceID: proved.Owner.InstanceID, RequestID: proved.RequestID}
	return func(ctx context.Context, candidate inputdelivery.ManagedAttempt) error {
		if candidate.Claim == nil || *candidate.Claim != tuple || !reflect.DeepEqual(candidate, frozen) ||
			candidate.Key.Session != proved.Recipient.Session || candidate.Key.Member != proved.Recipient.Member ||
			candidate.Key.Conversation != proved.Recipient.Incarnation || candidate.Intent.Incarnation != proved.Recipient.Incarnation {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
}

func (f deliveryClaimFixture) issueManagedLead(ctx context.Context, transition *os.File, store *inputdelivery.ManagedStore,
	reservation inputdelivery.ManagedAttempt, afterIssue func() error,
) error {
	return f.server.withSnajpagentDeliveryClaim(ctx, transition, snajpagentDeliveryStore{managed: store}, f.claim, f.admit, nil, func(proved snajpagentDeliveryClaim) error {
		won, err := store.CAS(ctx, nil, reservation, managedLeadAdmission(proved, reservation))
		if err != nil || !won {
			return err
		}
		issued := reservation
		issued.InputIssued = true
		won, err = store.CAS(ctx, &reservation, issued, managedLeadAdmission(proved, issued))
		if err != nil {
			return err
		}
		if !won {
			return errors.New("reservation winner did not issue")
		}
		return afterIssue()
	})
}

func TestSnajpagentDeliveryClaimManagedStoreHolds(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	ctx := t.Context()
	err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		for _, name := range []string{"original-new-ID", "changed-owner", "changed-frozen-claim", "changed-frozen-intent", "withdrawn-authority", "busy-destination", "retired-claim"} {
			t.Run(name, func(t *testing.T) {
				claim, admit := f.claim, f.admit
				switch name {
				case "original-new-ID":
					claim.RequestID = f.initial
				case "changed-owner":
					claim.Owner.StartTicks++
				case "withdrawn-authority":
					admit = func(context.Context, SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
						return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
					}
				}
				frozen := managedLeadReservation(claim)
				next := frozen
				want := sessionlaunch.ErrHeld
				wantPublication := false
				attemptCtx := ctx
				switch name {
				case "original-new-ID":
					want = errSnajpagentDeliveryClaimCollision
				case "changed-frozen-claim":
					changed := *frozen.Claim
					changed.RequestID = strings.Repeat("e", 32)
					next.Claim = &changed
					wantPublication = true
				case "changed-frozen-intent":
					next.Intent.BindingRevision++
					wantPublication = true
				case "busy-destination":
					locks := f.lockFixture(false)
					targets, err := teamruntime.NewStore(locks.Root, locks.Workspace)
					if err != nil {
						t.Fatal(err)
					}
					release, err := targets.LockConversation(ctx, locks.Slug, locks.Key)
					if err != nil {
						t.Fatal(err)
					}
					defer release()
					var cancel context.CancelFunc
					attemptCtx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
					defer cancel()
					want = context.DeadlineExceeded
				case "retired-claim":
					// Seed a previously retired record for this tuple. This only
					// models a retained claim. Lifecycle retirement is separate.
					won, err := store.CAS(ctx, nil, frozen, managedLeadAdmission(claim, frozen))
					if err != nil || !won {
						t.Fatalf("seed retained claim: %t, %v", won, err)
					}
					retired := frozen
					retired.Retired = true
					won, err = store.CAS(ctx, &frozen, retired, managedLeadAdmission(claim, retired))
					if err != nil || !won {
						t.Fatalf("seed retirement: %t, %v", won, err)
					}
					next.Key.ExternalID = "22222222-2222-4222-8222-222222222222"
					next.Intent.Operation = next.Key.ExternalID
					frozen = next
					want = errSnajpagentDeliveryClaimCollision
				}
				if _, err := store.Load(ctx, next.Key); !errors.Is(err, inputdelivery.ErrNotFound) {
					t.Fatalf("logical key was not fresh: %v", err)
				}
				published := false
				err := f.server.withSnajpagentDeliveryClaim(attemptCtx, transition, snajpagentDeliveryStore{managed: store}, claim, admit, nil, func(proved snajpagentDeliveryClaim) error {
					published = true
					won, err := store.CAS(ctx, nil, next, managedLeadAdmission(proved, frozen))
					if won {
						t.Error("held attempt won publication")
					}
					return err
				})
				if !errors.Is(err, want) || published != wantPublication {
					t.Fatalf("hold = %v, reached store = %t, want %v / %t", err, published, want, wantPublication)
				}
				if _, err := store.Load(ctx, next.Key); !errors.Is(err, inputdelivery.ErrNotFound) {
					t.Fatalf("held attempt left a row: %v", err)
				}
				retained, err := store.Claimed(ctx, *next.Claim)
				if name == "retired-claim" {
					if err != nil || !retained.Retired || retained.Key == next.Key || retained.InputIssued {
						t.Fatalf("retired claim changed: %+v, %v", retained, err)
					}
				} else if !errors.Is(err, inputdelivery.ErrNotFound) {
					t.Fatalf("held attempt left a tuple: %v", err)
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentDeliveryClaimManagedStoreRace(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	reservation := managedLeadReservation(f.claim)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := f.withManagedStore(ctx, true, func(*os.File, *inputdelivery.ManagedStore) error { return nil }); err != nil {
		t.Fatal(err)
	}
	ready, result := make(chan struct{}, 2), make(chan error, 2)
	compete := make(chan struct{})
	var effects atomic.Int32
	for range 2 {
		go func() {
			result <- f.withManagedStore(ctx, false, func(transition *os.File, store *inputdelivery.ManagedStore) error {
				if _, err := store.Load(ctx, reservation.Key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("logical key was not fresh: %v", err)
				}
				ready <- struct{}{}
				select {
				case <-compete:
				case <-ctx.Done():
					return ctx.Err()
				}
				return f.issueManagedLead(ctx, transition, store, reservation, func() error {
					effects.Add(1)
					return nil
				})
			})
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case err := <-result:
			t.Fatalf("contender did not reach the barrier: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(compete)
	winners, collisions := 0, 0
	for range 2 {
		switch err := <-result; {
		case err == nil:
			winners++
		case errors.Is(err, errSnajpagentDeliveryClaimCollision):
			collisions++
		default:
			t.Errorf("unexpected contender result: %v", err)
		}
	}
	if winners != 1 || collisions != 1 || effects.Load() != 1 {
		t.Fatalf("winners = %d, early collisions = %d, subsequent effects = %d, want one each", winners, collisions, effects.Load())
	}
	if err := f.withManagedStore(ctx, false, func(_ *os.File, store *inputdelivery.ManagedStore) error {
		expected := reservation
		expected.InputIssued = true
		got, err := store.Claimed(ctx, *reservation.Claim)
		if err != nil || !reflect.DeepEqual(expected, got) {
			return fmt.Errorf("only the original issued attempt must retain the tuple: %+v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentDeliveryClaimManagedStoreColdLostAcknowledgement(t *testing.T) {
	f := newDeliveryClaimFixture(t, true)
	reservation := managedLeadReservation(f.claim)
	ctx := t.Context()
	lost := errors.New("fixture discarded the successful issue acknowledgement")
	err := f.withManagedStore(ctx, true, func(transition *os.File, store *inputdelivery.ManagedStore) error {
		if _, err := store.Load(ctx, reservation.Key); !errors.Is(err, inputdelivery.ErrNotFound) {
			return fmt.Errorf("logical key was not fresh: %v", err)
		}
		return f.issueManagedLead(ctx, transition, store, reservation, func() error {
			// Probe the actual flocks from another process after SQLite has
			// committed and before the caller can act on its return value.
			if output, err := f.lockFixture(false).command(t).CombinedOutput(); err != nil {
				return fmt.Errorf("publication lost its exclusions: %w\n%s", err, output)
			}
			// Lose the acknowledgement before the fixture sends anything.
			return lost
		})
	})
	if !errors.Is(err, lost) {
		t.Fatalf("publication did not reach lost acknowledgement: %v", err)
	}
	err = f.withManagedStore(ctx, false, func(_ *os.File, store *inputdelivery.ManagedStore) error {
		issued := reservation
		issued.InputIssued = true
		retained, err := store.Load(ctx, reservation.Key)
		if err != nil || !reflect.DeepEqual(issued, retained) {
			return fmt.Errorf("original issued key after cold open: %+v, %v", retained, err)
		}
		won, err := store.CAS(ctx, &reservation, issued, func(context.Context, inputdelivery.ManagedAttempt) error {
			t.Error("stale issue reached admission after cold open")
			return sessionlaunch.ErrHeld
		})
		if won || err != nil {
			return fmt.Errorf("stale issue obtained effect rights after cold open: %t, %v", won, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
