package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/leadattach"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func TestSnajpagentAttachInvocationAndMarker(t *testing.T) {
	args := []string{"--workspace", "/fixture/workspace", "--workspace-name", "test",
		"--workspace-registry", "/fixture/registry.json", "--authority-dir", "/fixture/authority",
		"--user-state-root", "/fixture/state", "--package-root", "/fixture/app", "--host-profile", "/fixture/profile",
		"--transition-lock", "/fixture/transition.lock", "--expected-profile-identity", `[1,42,3,4,5,6,"/fixture/app"]`,
		"--slug", "2026-12-11-fixture", "--session-incarnation", strings.Repeat("a", 64)}
	if got, err := parseSnajpagentAttachOptions(args); err != nil || got.slug != args[19] || got.profile.inode != 42 || got.registry != args[5] {
		t.Fatalf("private invocation = %+v, %v", got, err)
	}
	for _, change := range []struct {
		index int
		value string
	}{
		{0, "--socket"}, {1, "/fixture/../workspace"}, {4, "--workspace"}, {5, "relative"},
		{16, "--transition-lock-fd"}, {17, `[1,42,3,4,5,6]`}, {19, "../fixture"}, {21, strings.Repeat("A", 64)},
	} {
		bad := slices.Clone(args)
		bad[change.index] = change.value
		if err := handleSnajpagentRuntime(append([]string{"attach-lead"}, bad...)); !errors.Is(err, leadattach.ErrHeld) {
			t.Fatalf("invalid attach field %d = %v", change.index, err)
		}
	}
	if err := handleSnajpagentRuntime(append([]string{"attach-lead"}, args[:len(args)-2]...)); !errors.Is(err, leadattach.ErrHeld) {
		t.Fatalf("missing attach field = %v", err)
	}
	if err := verifySnajpagentAttachMarker(t.TempDir()); !errors.Is(err, leadattach.ErrHeld) {
		t.Fatalf("missing terminal marker = %v", err)
	}
	for index, marker := range []string{
		`{"schema":1,"terminal_fd_contract":1}`,
		`{"schema":1,"terminal_fd_contract":2}`,
		`{"schema":1,"host_launcher_contract":1,"launch_request_schema":1,"supervisor_protocol":1}`,
		`{"schema":1,"terminal_fd_contract":1,"terminal_fd_contract":1}`,
		`{"schema":1,"terminal_fd_contract":null}`, `{"schema":1,"terminal_fd_contract":"1"}`,
	} {
		if got := validSnajpagentAttachMarker([]byte(marker)); got != (index == 0) {
			t.Fatalf("terminal marker %d = %t", index, got)
		}
	}
}

func TestSnajpagentRoomWatchTransitionFileIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transition.lock")
	exclusive, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive.Close()
	if err := unix.Flock(int(exclusive.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	observed, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer observed.Close()
	options := serveOptions{transitionLock: path}
	if !validSnajpagentColdTransitionFile(options, observed) || validSnajpagentColdTransition(options, observed) {
		t.Fatal("an exact but contended lock must prove only file identity")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if validSnajpagentColdTransitionFile(options, observed) {
		t.Fatal("the watch accepted the old descriptor after lock replacement")
	}
}

func TestSnajpagentAttachRequiresInheritedSharedDescription(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transition.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	fd := int(file.Fd())
	if hasSnajpagentAttachSharedLock(fd) {
		t.Fatal("an unlocked fd was accepted")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if hasSnajpagentAttachSharedLock(fd) {
		t.Fatal("an exclusive lock was accepted as shared")
	}
	if err := unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	other, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if hasSnajpagentAttachSharedLock(int(other.Fd())) {
		t.Fatal("another open description's shared lock was accepted")
	}
	if !hasSnajpagentAttachSharedLock(fd) {
		t.Fatal("shared description not accepted")
	}
	// Exec leaves the inherited lock recorded against the original OFD.
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSnajpagentAttachFDChild$")
	child.Env = append(os.Environ(), "SNAJPAGENT_ATTACH_TEST_FD=1")
	child.ExtraFiles = []*os.File{other, file}
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("fd4 after exec: %v, %s", err, output)
	}
}

func TestSnajpagentAttachFDChild(t *testing.T) {
	if os.Getenv("SNAJPAGENT_ATTACH_TEST_FD") != "1" {
		t.Skip("private FD4 fixture child")
	}
	if !hasSnajpagentAttachSharedLock(snajpagentAttachTransitionFD) || hasSnajpagentAttachSharedLock(3) {
		t.Fatal("exec must preserve only the original shared open description's lock")
	}
}

func TestSnajpagentAttachAdmissionAndHandoff(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("managed lead must run as nonroot")
	}
	for _, mode := range []string{"ready", "ready schema 2", "stale incarnation", "creating binding", "stale registry", "stale profile", "missing authority",
		"changed authority", "schema upgrade", "schema downgrade", "mixed declaration", "missing marker", "pending lifecycle", "wrong app", "wrong cwd",
		"cwd replaced by file", "wrong instance", "wrong UID", "wrong transition", "canceled before launcher"} {
		t.Run(mode, func(t *testing.T) {
			f := newSnajpagentAttachFixture(t, mode)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if mode == "canceled before launcher" {
				open := f.deps.openLead
				f.deps.openLead = func(ctx context.Context, scope portalweb.SnajpagentReceiptScope, binding session.BackendBinding, admit portalweb.SnajpagentReceiptAdmit, qualified bool) (sessionlaunch.LeadCustody, error) {
					custody, err := open(ctx, scope, binding, admit, qualified)
					cancel()
					return custody, err
				}
			}
			err := runSnajpagentAttach(ctx, f.options, f.executable, f.transition, f.streams, f.deps, nil)
			if mode == "ready" || mode == "ready schema 2" {
				if err != nil || f.calls != 1 {
					t.Fatalf("successful handoff calls=%d, err=%v", f.calls, err)
				}
			} else if !errors.Is(err, leadattach.ErrHeld) || f.calls != 0 {
				t.Fatalf("unauthorized handoff calls=%d, err=%v", f.calls, err)
			}
			if _, err := f.transition.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("transition descriptor retained: %v", err)
			}
			runtime, err := session.LockRuntimeExclusive(f.options.install.authorityDir, f.options.slug)
			if err != nil {
				t.Fatal(err)
			}
			_ = runtime.Close()
		})
	}
}

func TestSnajpagentAttachColdAdmissionPrecedesRetainedState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("managed lead must run as nonroot")
	}
	for _, deny := range []bool{false, true} {
		name := "admitted"
		if deny {
			name = "denied"
		}
		t.Run(name, func(t *testing.T) {
			f := newSnajpagentAttachFixture(t, "ready")
			load := f.deps.loadCold
			coldChecks := 0
			f.deps.loadCold = func(ctx context.Context, options serveOptions, ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
				services, cold, err := load(ctx, options, ordinary, paired)
				return services, func(ctx context.Context, transition *os.File) error {
					coldChecks++
					if ctx.Err() != nil || transition != f.transition || paired == nil || !hasSnajpagentAttachSharedLock(int(transition.Fd())) {
						t.Fatal("cold attach check lost its original admitted transition")
					}
					if err := cold(ctx, transition); err != nil {
						return err
					}
					if deny {
						return errors.New("cold pair unavailable")
					}
					return nil
				}, err
			}
			verify := f.deps.verifyMarker
			f.deps.verifyMarker = func(path string) error {
				if coldChecks != 1 {
					t.Fatal("terminal state was inspected before cold admission")
				}
				return verify(path)
			}
			err := runSnajpagentAttach(t.Context(), f.options, f.executable, f.transition, f.streams, f.deps, nil)
			if deny {
				if !errors.Is(err, leadattach.ErrHeld) || coldChecks != 1 || f.calls != 0 {
					t.Fatalf("denied cold attach = %v, checks %d, calls %d", err, coldChecks, f.calls)
				}
			} else if err != nil || coldChecks != 1 || f.calls != 1 {
				t.Fatalf("admitted cold attach = %v, checks %d, calls %d", err, coldChecks, f.calls)
			}
		})
	}
}

func TestSnajpagentAttachPairedCLIRequiresInitialCommitment(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("managed lead must run as nonroot")
	}
	for _, mode := range []portalweb.GatewayTurnsMode{portalweb.GatewayTurnsRead, portalweb.GatewayTurnsWrite} {
		for _, committed := range []bool{false, true} {
			name := string(mode) + " without commitment"
			if committed {
				name = string(mode) + " with commitment"
			}
			t.Run(name, func(t *testing.T) {
				f := newSnajpagentAttachFixture(t, "ready")
				load := f.deps.loadCold
				coldChecks, authorityChecks := 0, 0
				f.deps.loadCold = func(ctx context.Context, options serveOptions, ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
					if options.snajpagentReadAudience != nil || ordinary == nil || paired == nil {
						t.Fatal("CLI attach acquired a Web audience or lost explicit registration")
					}
					services, _, err := load(ctx, options, ordinary, paired)
					if err != nil || services == nil || services.CheckAuthority == nil || services.CheckHistoryPair != nil {
						t.Fatalf("CLI fixture services = %+v, %v", services, err)
					}
					check := services.CheckAuthority
					services.GatewayTurns = mode
					services.CheckAuthority = func(ctx context.Context) error {
						authorityChecks++
						return check(ctx)
					}
					cold := func(ctx context.Context, transition *os.File) error {
						coldChecks++
						if transition != f.transition || !hasSnajpagentAttachSharedLock(int(transition.Fd())) {
							t.Fatal("paired CLI fixture lost the admitted transition")
						}
						return ctx.Err()
					}
					return services, cold, nil
				}
				open := f.deps.openLead
				f.deps.openLead = func(ctx context.Context, scope portalweb.SnajpagentReceiptScope, binding session.BackendBinding, admit portalweb.SnajpagentReceiptAdmit, qualified bool) (sessionlaunch.LeadCustody, error) {
					lead, err := open(ctx, scope, binding, admit, qualified)
					if err == nil && committed {
						lead.Spec.Worker.ManagedNewV1 = strings.Repeat("e", 64)
					}
					return lead, err
				}
				err := runSnajpagentAttach(t.Context(), f.options, f.executable, f.transition, f.streams, f.deps, nil)
				if committed {
					if err != nil || f.calls != 1 {
						t.Fatalf("paired CLI handoff calls=%d, err=%v", f.calls, err)
					}
				} else if !errors.Is(err, leadattach.ErrHeld) || f.calls != 0 {
					t.Fatalf("uncommitted paired CLI calls=%d, err=%v", f.calls, err)
				}
				if coldChecks != 1 || authorityChecks != 1 {
					t.Fatalf("paired CLI checks: cold=%d authority=%d", coldChecks, authorityChecks)
				}
				if _, err := f.transition.Stat(); !errors.Is(err, os.ErrClosed) {
					t.Fatalf("transition descriptor retained: %v", err)
				}
				runtime, err := session.LockRuntimeExclusive(f.options.install.authorityDir, f.options.slug)
				if err != nil {
					t.Fatal(err)
				}
				_ = runtime.Close()
			})
		}
	}
}

type attachCommandFixture struct {
	options    snajpagentAttachOptions
	executable string
	transition *os.File
	streams    leadattach.Stdio
	deps       snajpagentAttachDependencies
	calls      int
}

func newSnajpagentAttachFixture(t *testing.T, mode string) *attachCommandFixture {
	t.Helper()
	root := t.TempDir()
	workspace, app, authority, state := filepath.Join(root, "workspace"), filepath.Join(root, "app"), filepath.Join(root, "authority"), filepath.Join(root, "state")
	slug, incarnation := "2026-12-11-fixture", strings.Repeat("a", 64)
	instanceID := "9c025678-071a-4a2d-b6f4-ecef3021b520"
	stateRoot := filepath.Join(root, "host-state")
	instance := filepath.Join(stateRoot, "instances", instanceID)
	cwd := filepath.Join(workspace, "work", slug)
	bindings := filepath.Join(state, "session-backends", fmt.Sprintf("%x", sha256.Sum256([]byte(workspace))))
	for _, path := range []string{cwd, authority, bindings, instance, filepath.Join(app, "bin")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON := func(path string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		write(path, data)
	}
	executable := filepath.Join(app, "bin/workspace-portal")
	write(executable, nil)
	profile := filepath.Join(root, "profile")
	if err := os.Symlink(app, profile); err != nil {
		t.Fatal(err)
	}
	identity, err := readCommunicationProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(root, "registry.json")
	writeRegistry := func(name string) {
		writeJSON(registry, workspaceRegistry{Schema: 1, Workspaces: []workspaceBinding{{Name: name, Root: workspace, Hostname: "fixture.example.test"}}})
	}
	writeRegistry("fixture")
	path := filepath.Join(root, "transition.lock")
	lockedPath := path
	if mode == "wrong transition" {
		write(path, nil)
		lockedPath += ".other"
	}
	transition, err := os.OpenFile(lockedPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transition.Close() })
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	binding := session.BackendBinding{Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: workspace, Slug: slug,
		SessionIncarnation: incarnation, CreationReceiptID: strings.Repeat("b", 64), Revision: 3, State: "ready",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: strings.Repeat("c", 64), State: "ready", NativeID: strings.Repeat("d", 32)}}}
	if mode == "creating binding" {
		binding.Revision, binding.State = 2, "creating"
	}
	writeJSON(filepath.Join(bindings, slug+".json"), binding)
	f := &attachCommandFixture{
		options: snajpagentAttachOptions{install: serveOptions{workspace: workspace, workspaceName: "fixture", authorityDir: authority,
			userStateRoot: state, packageRoot: app, hostProfile: profile, transitionLock: path},
			registry: registry, slug: slug, incarnation: incarnation, profile: identity},
		executable: executable, transition: transition, streams: leadattach.Stdio{In: os.Stdin, Out: os.Stdout, Err: os.Stderr},
	}
	if mode == "stale incarnation" {
		f.options.incarnation = strings.Repeat("e", 64)
	}
	if mode == "pending lifecycle" {
		dir := filepath.Join(workspace, "worktrees", ".locks")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, slug+".archive.json"), []byte("{}"))
	}
	declaration := snajpagentNewAuthority{
		Schema: 1, WorkspaceName: "fixture", WorkspaceRoot: workspace, OwnerUID: os.Geteuid(),
		OwnerHome: root, StateRoot: stateRoot, GatewayProvider: "unused-test-gateway",
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
	}
	switch mode {
	case "ready schema 2", "schema downgrade":
		declaration.Schema, declaration.GatewayTextV1 = 2, true
	case "mixed declaration":
		declaration.GatewayTextV1 = true
	}
	f.deps = snajpagentAttachDependencies{
		loadCold: func(ctx context.Context, got serveOptions, ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
			if got.workspace != workspace || got.packageRoot != app || ordinary == nil || paired == nil {
				t.Fatal("installed authority was used for a different scope")
			}
			dependencies := snajpagentColdDependencies{
				load: func() (snajpagentNewAuthority, error) {
					if mode == "missing authority" {
						return snajpagentNewAuthority{}, os.ErrNotExist
					}
					return decodeFixtureSnajpagentAuthority(t, declaration)
				},
				verifyPackage: func(serveOptions, snajpagentNewAuthority) error { return nil },
				verifyPair: func(serveOptions, snajpagentNewAuthority) (string, error) {
					return filepath.Join(app, "bin", "snajpagent"), nil
				},
				checkAbsent: portalweb.CheckSnajpagentManagedDeliveryAbsent,
			}
			return prepareSnajpagentCold(ctx, got, ordinary, paired, dependencies)
		},
		verifyMarker: func(path string) error {
			if path != app {
				t.Fatal("terminal marker came from a different app")
			}
			if mode == "missing marker" {
				return verifySnajpagentAttachMarker(app)
			}
			return nil
		},
		openLead: func(ctx context.Context, scope portalweb.SnajpagentReceiptScope, got session.BackendBinding, admit portalweb.SnajpagentReceiptAdmit, qualified bool) (sessionlaunch.LeadCustody, error) {
			switch mode {
			case "changed authority":
				declaration.GatewayProvider = "changed-test-gateway"
			case "schema upgrade":
				declaration.Schema, declaration.GatewayTextV1 = 2, true
			case "schema downgrade":
				declaration.Schema, declaration.GatewayTextV1 = 1, false
			}
			if mode == "stale registry" {
				writeRegistry("different")
			}
			if mode == "stale profile" {
				replacement := profile + ".replacement"
				if err := os.Symlink(app, replacement); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, profile); err != nil {
					t.Fatal(err)
				}
			}
			proof, err := admit(ctx, scope)
			if err != nil {
				return sessionlaunch.LeadCustody{}, err
			}
			if proof.ExpectedReceiptID != binding.CreationReceiptID ||
				proof.DeletionHistorySHA256 != fmt.Sprintf("%x", sha256.Sum256(nil)) || got.SessionIncarnation != incarnation {
				t.Fatal("wrong admission proof")
			}
			spec := sessionlaunch.Spec{Descriptor: supervisor.Descriptor{AppStorePath: app, InstanceID: instanceID},
				InstanceDirectory: instance, WorkspaceUID: uint32(os.Geteuid()), Worker: supervisor.WorkerRequest{WorkingDirectory: cwd}}
			switch mode {
			case "wrong app":
				spec.Descriptor.AppStorePath += ".other"
			case "wrong cwd":
				spec.Worker.WorkingDirectory += ".other"
			case "cwd replaced by file":
				if err := os.Remove(cwd); err != nil {
					t.Fatal(err)
				}
				write(cwd, nil)
			case "wrong instance":
				spec.InstanceDirectory += ".other"
			case "wrong UID":
				spec.WorkspaceUID++
			}
			return sessionlaunch.LeadCustody{Spec: spec, Binding: got, Phase: sessionlaunch.InputProved}, nil
		},
		run: func(_ context.Context, lead sessionlaunch.LeadCustody, host *hostcontroller.Controller, runtime *session.RuntimeLock, held *os.File, streams leadattach.Stdio, _ <-chan os.Signal) error {
			f.calls++
			defer held.Close()
			defer runtime.Close()
			if host == nil || held != transition || streams != f.streams || lead.Spec.InstanceDirectory != instance {
				t.Fatal("handoff changed the admitted scope, descriptor or stdio")
			}
			if forbidden, err := session.LockRuntimeExclusive(authority, slug); err == nil {
				_ = forbidden.Close()
				t.Fatal("runtime shared lock missing at handoff")
			}
			if !hasSnajpagentAttachSharedLock(int(held.Fd())) {
				t.Fatal("transition shared lock missing at handoff")
			}
			return nil
		},
	}
	return f
}

func TestSnajpagentAttachPreservesFrontendStatus(t *testing.T) {
	if got := snajpagentAttachResult(nil); got != nil {
		t.Fatal(got)
	}
	for _, example := range []struct {
		command string
		code    snajpagentAttachExit
	}{{"exit 37", 37}, {"kill -TERM $$", 143}} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		original := exec.CommandContext(ctx, "sh", "-c", example.command).Run()
		cancel()
		var exit snajpagentAttachExit
		if !errors.As(snajpagentAttachResult(original), &exit) || exit != example.code {
			t.Fatalf("frontend status = %v, want %d", original, example.code)
		}
		// A failed pre-handoff helper can also return an exec.ExitError.
		if mapped := snajpagentAttachResult(errors.Join(leadattach.ErrHeld, original)); !errors.Is(mapped, leadattach.ErrHeld) || errors.As(mapped, &exit) {
			t.Fatalf("admission failure mapped as a frontend exit: %v", mapped)
		}
	}
}

func TestSnajpagentAttachInterruptSurvivesAdmissionCancellation(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			signals := make(chan os.Signal, 1)
			admission, pending, stop := snajpagentAttachInterrupt(signals)
			defer stop()
			signals <- sig
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			select {
			case <-admission.Done():
			case <-ctx.Done():
				t.Fatal("interrupt did not cancel admission")
			}
			select {
			case got := <-pending:
				if got != sig {
					t.Fatalf("pending signal = %v, want %v", got, sig)
				}
			default:
				t.Fatal("admission discarded the signal before handoff")
			}
		})
	}
}
