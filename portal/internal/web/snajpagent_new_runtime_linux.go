package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

var snajpagentAppStorePath = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+$`)

type snajpagentNewHost interface {
	sessionlaunch.Host
	sessionlaunch.Worker
}

// snajpagentNewRuntime belongs to the trusted internal candidate. The renderer
// reads the original authorized attachment claim; it must never accept new
// content for this receipt. PackageRoot verifies actual Nix GC registration
// and may arrange registration only when register is true.
type snajpagentNewRuntime struct {
	AppStorePath  string
	HostStateRoot string
	HostHelper    string
	Provider      providerconfig.Config
	Render        func(context.Context, snajpagentCreationReceipt) (string, error)
	PackageRoot   func(ctx context.Context, root, app string, register bool) error

	// In-process fixture substitutes. The normal candidate uses the installed
	// helper and verifies the native process and socket from the retained owner.
	host        snajpagentNewHost
	verifyOwner func(context.Context, string, string, ownerlaunch.Owner) error

	// The operation worker carries the grant returned by first acceptance.
	// A continuation reopened after process loss supplies no grant.
	provision *snajpagentProvisionGrant
	// Private operation policy proof. Other internal fixture callers retain
	// their existing contract.
	managedPolicy func(context.Context, snajpagentCreationReceipt) error
}

func (s *Server) runSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) (sessionlaunch.Progress, error) {
	return s.continueSnajpagentNew(ctx, receipt, runtime, false)
}

// runTrackedSnajpagentNew is the internal accepted New workflow that owns
// tracking preparation and ready publication around the same launch controller.
func (s *Server) runTrackedSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) (sessionlaunch.Progress, error) {
	return s.continueSnajpagentNew(ctx, receipt, runtime, true)
}

func (s *Server) continueSnajpagentNew(ctx context.Context, receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime, track bool) (sessionlaunch.Progress, error) {
	var zero sessionlaunch.Progress
	if err := receipt.validate(s.config.WorkspaceName, s.config.Workspace, receipt.Request.Slug); err != nil {
		return zero, err
	}
	if !s.config.EnableInternalSnajpagentCreation {
		return zero, sessionlaunch.ErrHeld
	}
	if installed := s.config.SnajpagentNew; installed != nil {
		runtime.AppStorePath = s.config.PackageRoot
		runtime.HostStateRoot = installed.HostStateRoot
		runtime.HostHelper = installed.HostHelper
	}
	if runtime.AppStorePath != s.config.PackageRoot || runtime.HostStateRoot == "/" ||
		!filepath.IsAbs(runtime.HostStateRoot) || filepath.Clean(runtime.HostStateRoot) != runtime.HostStateRoot {
		return zero, sessionlaunch.ErrConflict
	}

	host, verify := runtime.host, runtime.verifyOwner
	if host == nil {
		if !snajpagentAppStorePath.MatchString(runtime.AppStorePath) {
			return zero, sessionlaunch.ErrConflict
		}
		controller, err := hostcontroller.New(runtime.HostStateRoot, runtime.HostHelper)
		if err != nil {
			return zero, err
		}
		host = controller
	}
	if verify == nil {
		verify = ownerlaunch.VerifyDetached
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	if installed := s.config.SnajpagentNew; installed != nil {
		runtime.PackageRoot = newSnajpagentRootVerifier(installed.NixStore, installed.HostStateRoot, spec.PackageRoot, spec.Descriptor.AppStorePath)
	}
	member := filepath.Join(spec.InstanceDirectory, "members", "lead")
	dotdir := filepath.Join(member, "dotdir")
	executable := filepath.Join(runtime.AppStorePath, "bin", "snajpagent")
	endpoint := func(ctx context.Context, ref sessionlaunch.InitialInputRef) (string, error) {
		if err := verify(ctx, dotdir, executable, ref.Owner); err != nil {
			return "", fmt.Errorf("%w: original native owner unavailable: %w", sessionlaunch.ErrHeld, err)
		}
		return filepath.Join(dotdir, "sessions", ref.Owner.SessionID, "view.sock"), nil
	}

	return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, host, host, func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
		if runtime.managedPolicy != nil {
			admit := controller.Admit
			controller.Admit = func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
				if err := admit(ctx, ref, id); err != nil {
					return err
				}
				return runtime.managedPolicy(ctx, receipt)
			}
		}
		receiptSHA := locks.receiptSHA256
		if !track {
			locks = snajpagentTrackingLocks{}
		}
		return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, dotdir, endpoint, locks, receiptSHA)
	})
}

func newSnajpagentLaunchSpec(receipt snajpagentCreationReceipt, runtime snajpagentNewRuntime) sessionlaunch.Spec {
	request, ids := receipt.Request, receipt.Snajpagent
	instance := filepath.Join(runtime.HostStateRoot, "instances", ids.HostInstanceID)
	return sessionlaunch.Spec{
		Descriptor: supervisor.Descriptor{
			Schema: 1, Workspace: receipt.Workspace, Slug: request.Slug, Incarnation: ids.SessionIncarnation,
			BindingRevision: 1, InstanceID: ids.HostInstanceID, RequestID: ids.HostRequestID, AppStorePath: runtime.AppStorePath,
		},
		Worker: supervisor.WorkerRequest{
			ID: ids.WorkerRequestID, Member: "lead", Action: supervisor.WorkerStart,
			WorkingDirectory: filepath.Join(receipt.Workspace, "work", request.Slug), Name: request.Slug, ConfigDigest: ids.ConfigDigest,
		},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation, InitialOperationID: request.InitialInput.OperationID,
		InstanceDirectory: instance, PackageRoot: filepath.Join(instance, "requests", ids.HostRequestID, "package-root"),
		WorkspaceUID: uint32(os.Geteuid()),
	}
}

func (s *Server) runSnajpagentNewLocked(ctx context.Context, controller *sessionlaunch.Controller, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, runtime snajpagentNewRuntime, dotdir string, endpoint snajpagentInitialInputEndpoint, locks snajpagentTrackingLocks, receiptSHA string) (sessionlaunch.Progress, error) {
	if profile, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || profile != runtime.AppStorePath {
		return sessionlaunch.Progress{}, sessionlaunch.ErrHeld
	}
	progress, err := controller.Inspect(spec)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return progress, err
	}
	if missing {
		// The continuation precedes binding reservation. A binding without
		// its matching continuation cannot authorize a fresh provision.
		_, err := controller.Bindings.LoadRetained(receipt.Request.Slug)
		if !errors.Is(err, agentbackend.ErrNotBound) {
			return progress, sessionlaunch.ErrConflict
		}
	}
	issuance, err := s.readSnajpagentInitialInput(receipt)
	if err == nil {
		ref := snajpagentRetainedInitialInputRef(progress, receipt)
		if !issuance.matches(receipt, progress.Binding, ref) {
			return progress, sessionlaunch.ErrHeld
		}
		if progress.Phase == sessionlaunch.Ready {
			return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, nil, locks)
		}
		if err := verifySnajpagentNewRoot(ctx, runtime, spec, false); err != nil {
			return progress, err
		}
		if locks.transition != nil {
			if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
				return progress, err
			}
		}
		progress, err = reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, issuance, endpoint)
		return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, err, locks)
	}
	if !errors.Is(err, os.ErrNotExist) || progress.Phase == sessionlaunch.InputProved || progress.Phase == sessionlaunch.Ready {
		return progress, sessionlaunch.ErrHeld
	}

	if runtime.Render == nil || runtime.PackageRoot == nil {
		return progress, sessionlaunch.ErrHeld
	}
	wire, err := runtime.Render(ctx, receipt)
	if err != nil {
		return progress, err
	}
	input := receipt.Request.InitialInput
	if !validCreationRequestText(wire, session.MaxMessageBytes) || planDigest(wire) != input.WireSHA256 {
		return progress, sessionlaunch.ErrConflict
	}
	if s.config.SnajpagentNew != nil {
		runtime.Provider, err = s.authorizeInstalledSnajpagentProvider(ctx, receipt)
		if err != nil {
			return progress, err
		}
	}
	config, err := snajpagentAcceptedProvider(runtime.Provider, receipt)
	if err != nil {
		return progress, err
	}
	ref := agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: receipt.Snajpagent.SessionIncarnation}
	admit := func() error { return controller.Admit(ctx, ref, receipt.ReceiptID) }
	if err := admit(); err != nil {
		return progress, err
	}
	create := missing && runtime.provision.claim(s, receiptSHA)
	if !create {
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, false, nil); err != nil {
			return progress, fmt.Errorf("%w: retained runtime provisioning unproved: %w", sessionlaunch.ErrHeld, err)
		}
	}
	if locks.transition != nil {
		if err := s.writeSnajpagentTracking(ctx, receipt, "prepare", locks); err != nil {
			return progress, err
		}
	}
	if err := checkSnajpagentNewPaths(spec); err != nil {
		return progress, err
	}
	if create {
		if err := admit(); err != nil {
			return progress, err
		}
		if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, config, true, admit); err != nil {
			return progress, err
		}
	}
	progress, err = controller.Continue(ctx, spec)
	if err != nil {
		return progress, err
	}
	if err := s.dispatchSnajpagentInitialInputLocked(ctx, controller, receipt, progress, wire, endpoint); err != nil {
		return progress, err
	}
	issuance, err = s.readSnajpagentInitialInput(receipt)
	if err != nil {
		return progress, fmt.Errorf("%w: initial input issuance unavailable: %w", sessionlaunch.ErrHeld, err)
	}
	progress, err = reconcileSnajpagentInitialInputLocked(ctx, controller, receipt, spec, progress, issuance, endpoint)
	return s.finishSnajpagentNewTracking(ctx, controller, receipt, spec, progress, err, locks)
}

func snajpagentAcceptedProvider(config providerconfig.Config, receipt snajpagentCreationReceipt) ([]byte, error) {
	request := receipt.Request
	if config.Primary != (providerconfig.Selection{Profile: request.Profile, Model: providerconfig.Model{ID: request.Model, Effort: request.Effort}}) {
		return nil, sessionlaunch.ErrConflict
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		return nil, err
	}
	if planDigest(string(prepared.INI)) != receipt.Snajpagent.ConfigDigest {
		return nil, sessionlaunch.ErrConflict
	}
	return prepared.INI, nil
}

func checkSnajpagentNewPaths(spec sessionlaunch.Spec) error {
	// Callers prepare the existing workspace destination through the tracking
	// workflow. This step only creates the separate private runtime layout.
	for _, path := range []string{spec.Descriptor.AppStorePath, spec.Worker.WorkingDirectory} {
		if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
			return sessionlaunch.ErrHeld
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return sessionlaunch.ErrHeld
		}
	}
	return nil
}

func provisionSnajpagentNew(ctx context.Context, runtime snajpagentNewRuntime, spec sessionlaunch.Spec, dotdir string, config []byte, create bool, admit func() error) error {
	instance := spec.InstanceDirectory
	request := filepath.Dir(spec.PackageRoot)
	member := filepath.Dir(dotdir)
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(runtime.HostStateRoot)); err != nil || resolved != filepath.Dir(runtime.HostStateRoot) {
		return sessionlaunch.ErrHeld
	}
	for _, directory := range []string{
		runtime.HostStateRoot, filepath.Dir(instance), instance,
		filepath.Join(instance, "tmp"), filepath.Join(instance, "var-tmp"), filepath.Dir(request), request,
		filepath.Dir(member), member, dotdir, filepath.Join(member, "requests"),
	} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if create {
			if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		if err := privatePreparationDirectory(directory); err != nil {
			return err
		}
		if create {
			if err := syncPreparationDirectory(filepath.Dir(directory)); err != nil {
				return err
			}
		}
	}

	configPath := filepath.Join(member, "config.ini")
	err := verifySnajpagentNewConfig(configPath, config)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := admit(); err != nil {
			return err
		}
		if err := publishSnajpagentPrivateFile(configPath, config); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		err = verifySnajpagentNewConfig(configPath, config)
	}
	if err != nil {
		return err
	}
	if create {
		if err := syncPreparationDirectory(member); err != nil {
			return err
		}
		if err := admit(); err != nil {
			return err
		}
	}
	return verifySnajpagentNewRoot(ctx, runtime, spec, create)
}

func verifySnajpagentNewRoot(ctx context.Context, runtime snajpagentNewRuntime, spec sessionlaunch.Spec, register bool) error {
	if runtime.PackageRoot == nil {
		return sessionlaunch.ErrHeld
	}
	root, app := spec.PackageRoot, spec.Descriptor.AppStorePath
	if target, err := os.Readlink(root); !(register && errors.Is(err, os.ErrNotExist)) && (err != nil || target != app) {
		return sessionlaunch.ErrConflict
	}
	if err := runtime.PackageRoot(ctx, root, app, register); err != nil {
		return fmt.Errorf("%w: application GC-root proof: %w", sessionlaunch.ErrHeld, err)
	}
	if target, err := os.Readlink(root); err != nil || target != app {
		return sessionlaunch.ErrConflict
	}
	return nil
}

func verifySnajpagentNewConfig(path string, expected []byte) error {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || info.Size() != int64(len(expected)) {
		return sessionlaunch.ErrConflict
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(expected))+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(data, expected) {
		return sessionlaunch.ErrConflict
	}
	return nil
}
