package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/leadattach"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const snajpagentAttachTransitionFD = 4

var snajpagentAttachIncarnation = regexp.MustCompile(`^[0-9a-f]{64}$`)
var snajpagentAttachMember = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}[0-9]+$`)

type snajpagentAttachOptions struct {
	install                     serveOptions
	registry, slug, incarnation string
	member                      string
	profile                     communicationProfileIdentity
}

func parseSnajpagentAttachOptions(args []string) (snajpagentAttachOptions, error) {
	var o snajpagentAttachOptions
	var token string
	fields := map[string]*string{
		"--workspace": &o.install.workspace, "--workspace-name": &o.install.workspaceName,
		"--workspace-registry": &o.registry, "--authority-dir": &o.install.authorityDir,
		"--user-state-root": &o.install.userStateRoot, "--package-root": &o.install.packageRoot,
		"--host-profile": &o.install.hostProfile, "--transition-lock": &o.install.transitionLock,
		"--expected-profile-identity": &token, "--slug": &o.slug, "--session-incarnation": &o.incarnation,
	}
	invalid := fmt.Errorf("%w: invalid private attach invocation", leadattach.ErrHeld)
	if len(args) == 2*len(fields)+2 {
		fields["--member"] = &o.member
	}
	if len(args) != 2*len(fields) {
		return o, invalid
	}
	for i := 0; i < len(args); i += 2 {
		field := fields[args[i]]
		if field == nil || *field != "" || args[i+1] == "" {
			return o, invalid
		}
		*field = args[i+1]
	}
	for _, path := range []string{o.install.workspace, o.registry, o.install.authorityDir, o.install.userStateRoot,
		o.install.packageRoot, o.install.hostProfile, o.install.transitionLock} {
		if len(path) > 4096 || path == "/" || !canonicalAbsolutePath(path) ||
			!utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return o, invalid
		}
	}
	if !workspaceNamePattern.MatchString(o.install.workspaceName) || len(o.slug) > 256 || !session.ValidSlug(o.slug) ||
		!snajpagentAttachIncarnation.MatchString(o.incarnation) ||
		(o.member != "" && o.member != "lead" && !snajpagentAttachMember.MatchString(o.member)) {
		return o, invalid
	}
	profile, err := decodeCommunicationProfileIdentity(token)
	if err != nil {
		return o, invalid
	}
	o.profile = profile
	return o, nil
}

type snajpagentAttachDependencies struct {
	loadCold     func(context.Context, serveOptions, workspaceRegistrationReader, workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error)
	verifyMarker func(string) error
	openLead     func(context.Context, portalweb.SnajpagentReceiptScope, session.BackendBinding, portalweb.SnajpagentReceiptAdmit, bool) (sessionlaunch.LeadCustody, error)
	run          func(context.Context, sessionlaunch.LeadCustody, *hostcontroller.Controller, *session.RuntimeLock, *os.File, leadattach.Stdio, <-chan os.Signal) error
}

func handleSnajpagentAttach(args []string) error {
	options, err := parseSnajpagentAttachOptions(args)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("%w: installed entry unavailable", leadattach.ErrHeld)
	}
	if _, err := unix.FcntlInt(snajpagentAttachTransitionFD, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return fmt.Errorf("%w: inherited transition lock unavailable", leadattach.ErrHeld)
	}
	transition := os.NewFile(snajpagentAttachTransitionFD, "managed-attach-transition")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	ctx, interrupt, cancel := snajpagentAttachInterrupt(signals)
	defer cancel()
	return runSnajpagentAttach(ctx, options, executable, transition, leadattach.Stdio{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}, snajpagentAttachDependencies{
		loadCold: loadAttachSnajpagentNewCold, verifyMarker: verifySnajpagentAttachMarker,
		openLead: portalweb.OpenSnajpagentAttachLead, run: leadattach.Run,
	}, interrupt)
}

func snajpagentAttachInterrupt(signals <-chan os.Signal) (context.Context, <-chan os.Signal, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	interrupt := make(chan os.Signal, 1)
	go func() {
		select {
		case sig := <-signals:
			// Preserve the signal across Start, which is not interruptible.
			interrupt <- sig
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, interrupt, cancel
}

// runSnajpagentAttach owns the transition descriptor until it transfers both
// admission locks to the launcher. The timeout covers admission, not the TTY.
func runSnajpagentAttach(ctx context.Context, o snajpagentAttachOptions, executable string, transition *os.File, streams leadattach.Stdio, deps snajpagentAttachDependencies, interrupt <-chan os.Signal) error {
	defer func() {
		if transition != nil {
			_ = transition.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	install := o.install
	install.pairedCommand = true
	install.registrationMarker = o.registry
	invocation := communicationAdmission{
		options: communicationAdmissionOptions{packageRoot: install.packageRoot, profile: install.hostProfile, lockPath: install.transitionLock},
		fd:      int(transition.Fd()), profile: o.profile, executable: executable,
	}
	selection, err := selectSnajpagentLifecycleCommand(install, executable)
	if err != nil {
		return leadattach.ErrHeld
	}
	if selection != nil {
		// The separate selection above admits the real executable. Reuse
		// the original invocation proof for A's profile and transition FD.
		invocation.executable = filepath.Join(install.packageRoot, "bin", "workspace-portal")
	}
	if err := verifySnajpagentAttachInvocation(&invocation); err != nil {
		return err
	}
	runtime, err := session.LockRuntimeSharedContext(ctx, install.authorityDir, o.slug)
	if err != nil {
		return fmt.Errorf("%w: lock runtime session: %w", leadattach.ErrHeld, err)
	}
	defer func() {
		if runtime != nil {
			_ = runtime.Close()
		}
	}()

	registration := workspaceRegistrationCheck(o.registry)
	checkInvocation := func(ctx context.Context) error {
		if err := verifySnajpagentAttachInvocation(&invocation); err != nil {
			return err
		}
		if selection != nil && selection.check() != nil {
			return leadattach.ErrHeld
		}
		if err := registration(ctx, install.workspaceName, install.workspace); err != nil {
			return fmt.Errorf("%w: current workspace registration unavailable", leadattach.ErrHeld)
		}
		return nil
	}
	if err := checkInvocation(ctx); err != nil {
		return err
	}
	if deps.loadCold == nil {
		return fmt.Errorf("%w: installed managed cold admission unavailable", leadattach.ErrHeld)
	}
	services, cold, err := deps.loadCold(ctx, install, registration, registration)
	if cold == nil || cold(ctx, transition) != nil {
		return fmt.Errorf("%w: installed managed cold admission unavailable", leadattach.ErrHeld)
	}
	if err != nil || services == nil || services.CheckAuthority == nil {
		return fmt.Errorf("%w: installed managed authority unavailable", leadattach.ErrHeld)
	}
	app := install.packageRoot
	if selection != nil {
		authority, err := loadInstalledSnajpagentNewAuthority()
		if err != nil {
			return leadattach.ErrHeld
		}
		app, err = resolveSnajpagentLifecyclePackage(ctx, selection, install, authority, o.slug,
			portalweb.SnajpagentLifecyclePackageRoute{}, checkInvocation, services)
		if err != nil {
			return leadattach.ErrHeld
		}
	}
	if err := deps.verifyMarker(app); err != nil {
		return err
	}
	host, err := hostcontroller.New(services.HostStateRoot, services.HostHelper)
	if err != nil {
		return fmt.Errorf("%w: installed host controller unavailable", leadattach.ErrHeld)
	}
	store := session.BackendBindingStore{Root: install.userStateRoot, Workspace: install.workspace}
	binding, err := store.LoadRetained(o.slug)
	if err != nil || binding.Backend != "snajpagent" || binding.State != "ready" ||
		binding.SessionIncarnation != o.incarnation {
		return fmt.Errorf("%w: ready lead binding unavailable", leadattach.ErrHeld)
	}
	teams, err := teamruntime.NewStore(install.userStateRoot, install.workspace)
	if err != nil {
		return leadattach.ErrHeld
	}
	unlockTeam, err := teams.LockOperationShared(ctx, o.slug)
	if err != nil {
		return leadattach.ErrHeld
	}
	_, rosterErr := teams.LoadSnajpagent(o.slug)
	unlockTeam()
	// Add cannot turn a proved absence into a roster while this runtime SH
	// remains held. A present roster, including a partial r3 Add, must pass
	// the full Team reader even for an omitted member.
	if rosterErr == nil {
		if !services.ManagedSessionV1 {
			return leadattach.ErrHeld
		}
		return snajpagentAttachResult(runSnajpagentTeamAttach(ctx, o, app, binding, transition, runtime, checkInvocation, services,
			streams, interrupt, func() error {
				closed := errors.Join(runtime.Close(), transition.Close())
				runtime, transition = nil, nil
				return closed
			}))
	}
	if !errors.Is(rosterErr, os.ErrNotExist) || o.member != "" && o.member != "lead" ||
		binding.Revision != 3 || len(binding.Conversations) != 1 || binding.Conversations[0].Address != "lead" {
		return fmt.Errorf("%w: ready lead binding unavailable", leadattach.ErrHeld)
	}
	scope := portalweb.SnajpagentReceiptScope{WorkspaceName: install.workspaceName, Workspace: install.workspace, UserStateRoot: install.userStateRoot, Slug: o.slug}
	lead, err := deps.openLead(ctx, scope, binding, func(ctx context.Context, expected portalweb.SnajpagentReceiptScope) (portalweb.SnajpagentReceiptAdmission, error) {
		var proof portalweb.SnajpagentReceiptAdmission
		if expected != scope {
			return proof, leadattach.ErrHeld
		}
		if err := checkInvocation(ctx); err != nil {
			return proof, err
		}
		if err := services.CheckAuthority(ctx); err != nil {
			return proof, fmt.Errorf("%w: installed managed authority changed", leadattach.ErrHeld)
		}
		if operation, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || operation != "" ||
			session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return proof, fmt.Errorf("%w: pending session lifecycle or removal", leadattach.ErrHeld)
		}
		digest, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil {
			return proof, fmt.Errorf("%w: session removal history unavailable", leadattach.ErrHeld)
		}
		return portalweb.SnajpagentReceiptAdmission{DeletionHistorySHA256: digest, ExpectedReceiptID: binding.CreationReceiptID}, nil
	}, services.ManagedSessionV1)
	if err != nil {
		return fmt.Errorf("%w: original ready lead custody unavailable: %w", leadattach.ErrHeld, err)
	}
	spec := lead.Spec
	if spec.Descriptor.AppStorePath != app || spec.WorkspaceUID != uint32(os.Geteuid()) || spec.WorkspaceUID == 0 ||
		spec.InstanceDirectory != filepath.Join(services.HostStateRoot, "instances", spec.Descriptor.InstanceID) ||
		spec.Worker.WorkingDirectory != filepath.Join(install.workspace, "work", o.slug) {
		return fmt.Errorf("%w: retained lead differs from installed scope", leadattach.ErrHeld)
	}
	for _, path := range []string{spec.InstanceDirectory, spec.Worker.WorkingDirectory} {
		if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
			return fmt.Errorf("%w: retained lead path changed", leadattach.ErrHeld)
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			return fmt.Errorf("%w: retained lead path is not a directory", leadattach.ErrHeld)
		}
	}
	if !services.ManagedSessionV1 && (lead.Phase == sessionlaunch.ForkProved || !spec.Worker.ManagedResume.IsZero()) {
		return leadattach.ErrHeld
	}
	if services.GatewayTurns != "" && spec.Worker.ManagedNewV1 == "" {
		return fmt.Errorf("%w: paired lead lacks its initial input commitment", leadattach.ErrHeld)
	}
	if err := checkInvocation(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", leadattach.ErrHeld, err)
	}
	ownedTransition, ownedRuntime := transition, runtime
	transition, runtime = nil, nil
	return snajpagentAttachResult(deps.run(ctx, lead, host, ownedRuntime, ownedTransition, streams, interrupt))
}

func verifySnajpagentAttachInvocation(invocation *communicationAdmission) error {
	if err := invocation.recheckParentInvocation(); err != nil || !hasSnajpagentAttachSharedLock(invocation.fd) {
		return fmt.Errorf("%w: inherited transition lock or selected package changed", leadattach.ErrHeld)
	}
	return nil
}

func hasSnajpagentAttachSharedLock(fd int) bool {
	// fdinfo reports the locks attached to this open file description, even
	// across exec. An exclusive probe could also see another process's lock.
	file, err := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return false
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, 4096))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 9 && fields[0] == "lock:" && fields[2] == "FLOCK" &&
			fields[3] == "ADVISORY" && fields[4] == "READ" && fields[7] == "0" && fields[8] == "EOF" {
			return true
		}
	}
	return false
}

func verifySnajpagentAttachMarker(packageRoot string) error {
	data, err := readSnajpagentAuthorityFile(filepath.Join(packageRoot, "share/dev-workspace/snajpagent-terminal-attach.json"), 0)
	if err != nil || !validSnajpagentAttachMarker(data) {
		return fmt.Errorf("%w: installed terminal FD contract unavailable", leadattach.ErrHeld)
	}
	return nil
}

func validSnajpagentAttachMarker(data []byte) bool {
	var marker struct {
		Schema   int `json:"schema"`
		Terminal int `json:"terminal_fd_contract"`
	}
	return decodeSnajpagentInstalledObject(data, &marker, "schema", "terminal_fd_contract") == nil &&
		marker.Schema == 1 && marker.Terminal == 1
}

func snajpagentAttachResult(err error) error {
	var child *exec.ExitError
	if err == nil || errors.Is(err, leadattach.ErrHeld) || !errors.As(err, &child) {
		return err
	}
	status := child.Sys().(syscall.WaitStatus)
	if status.Signaled() {
		return snajpagentAttachExit(128 + status.Signal())
	}
	return snajpagentAttachExit(status.ExitStatus())
}
