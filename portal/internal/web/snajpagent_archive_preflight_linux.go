package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
)

// SnajpagentArchivePreflightOptions is the narrow command-owned archive cut.
// The caller keeps all three inherited lock descriptions and its explicit
// lifecycle authority live through return.
type SnajpagentArchivePreflightOptions struct {
	Config          Config
	Slug            string
	OperationID     string
	Transition      *os.File
	Creation        *os.File
	Runtime         *os.File
	GatewayProvider string
	DrainTarget     *sessionlifecycle.StopTarget
	Check           func(context.Context) error
}

// PreflightSnajpagentArchive samples the original owner without changing it.
// Once the caller supplies the exact durable prepared target, it may perform
// that target's single host drain. Lifecycle publication and cleanup remain the
// command owner's responsibility.
func PreflightSnajpagentArchive(ctx context.Context, options SnajpagentArchivePreflightOptions) (SnajpagentArchiveSample, error) {
	var zero SnajpagentArchiveSample
	config := options.Config
	installed := config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil ||
		options.Transition == nil || options.Creation == nil || options.Runtime == nil || ctx.Done() == nil {
		return zero, sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	if err != nil || teams.Managed {
		return zero, sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	server := &Server{config: config, installedTeams: &teams}
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		var zero SnajpagentReceiptAdmission
		if selected != scope || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		receipt, raw, err := server.readSnajpagentCreationReceipt(scope.Slug)
		if err != nil {
			return zero, sessionlaunch.ErrHeld
		}
		removed, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || removed != receipt.DeletionHistorySHA256 || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		digest := sha256.Sum256(raw)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: removed,
			ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: hex.EncodeToString(digest[:])}, nil
	}
	facts, err := ReadSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	archiveRequest := sessionlifecycle.ArchiveRequest{OperationID: options.OperationID, Mode: "archived", Creation: facts.Creation}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	target, err := (sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}).Target()
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	locks := snajpagentArchiveLocks{transition: options.Transition, creation: options.Creation, runtime: options.Runtime}
	confirm := func(ctx context.Context, request sessionlifecycle.ArchiveRequest, current sessionlifecycle.StopTarget,
		got snajpagentArchiveLocks,
	) error {
		if request != archiveRequest || current != target || got != locks {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	access := snajpagentArchiveAccess{locks: locks, target: target, confirm: confirm, read: admit,
		archiveLifetime: ctx, readLifetime: ctx}
	sample, err := server.preflightSnajpagentArchive(ctx, archiveRequest, access, snajpagentArchiveServices{
		host: host, hostRoot: installed.HostStateRoot, gateway: options.GatewayProvider,
		authDirectory: installed.AuthDirectory, storeVersion: 2,
	})
	if err != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	if options.DrainTarget != nil {
		current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
			Invocation: lead.Running.InvocationRef}
		if *options.DrainTarget != sample.Target {
			return zero, sessionlaunch.ErrHeld
		}
		proof, err := (sessionlifecycle.Controller{Host: host}).Stop(ctx, current, sample.Target)
		if err != nil || proof.Target() != sample.Target || check(ctx) != nil {
			return zero, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if err := proveSnajpagentArchiveStopped(ctx, sample, check); err != nil {
			return zero, err
		}
	}
	return sample, nil
}

// RecoverSnajpagentArchiveDrain proves an already stopped exact target after
// a lost host reply. The positive native preparation is supplied by the
// caller's durable record; this path never reconnects to the stopped owner or
// issues another native action.
func RecoverSnajpagentArchiveDrain(ctx context.Context, options SnajpagentArchivePreflightOptions,
	sample SnajpagentArchiveSample,
) error {
	config := options.Config
	installed := config.SnajpagentNew
	if options.Check == nil || installed == nil || installed.CheckAuthority == nil || options.DrainTarget == nil ||
		*options.DrainTarget != sample.Target || ctx.Done() == nil {
		return sessionlaunch.ErrHeld
	}
	teams, err := agentteams.LoadInstalled(config.PackageRoot)
	if err != nil || teams.Managed {
		return sessionlaunch.ErrHeld
	}
	host, err := hostcontroller.New(installed.HostStateRoot, installed.HostHelper)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	server := &Server{config: config, installedTeams: &teams}
	scope := SnajpagentReceiptScope{WorkspaceName: config.WorkspaceName, Workspace: config.Workspace,
		UserStateRoot: config.UserStateRoot, Slug: options.Slug}
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if options.Check(ctx) != nil || installed.CheckAuthority(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	admit := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		var zero SnajpagentReceiptAdmission
		if selected != scope || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		receipt, raw, err := server.readSnajpagentCreationReceipt(scope.Slug)
		if err != nil {
			return zero, sessionlaunch.ErrHeld
		}
		removed, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || removed != receipt.DeletionHistorySHA256 || check(ctx) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		digest := sha256.Sum256(raw)
		return SnajpagentReceiptAdmission{DeletionHistorySHA256: removed,
			ExpectedReceiptID: receipt.ReceiptID, ExpectedReceiptSHA256: hex.EncodeToString(digest[:])}, nil
	}
	facts, err := ReadSnajpagentReceipt(ctx, scope, admit)
	if err != nil || facts.Creation.Session != sample.Target.Session {
		return sessionlaunch.ErrHeld
	}
	binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, admit)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	current := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor,
		Invocation: lead.Running.InvocationRef}
	observed, err := (sessionlifecycle.Controller{Host: host}).Observe(ctx, current, sample.Target)
	if err != nil || observed.Outcome != hostcontroller.Stopped || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return proveSnajpagentArchiveStopped(ctx, sample, check)
}

func proveSnajpagentArchiveStopped(ctx context.Context, sample SnajpagentArchiveSample,
	check func(context.Context) error,
) error {
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, sample.Journal,
		func(ctx context.Context, supplied ownerlaunch.StoppedJournalSnapshot) error {
			if supplied != sample.Journal || check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return nil
		})
	if err != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	defer pin.Close()
	if err := pin.Recheck(ctx); err != nil || check(ctx) != nil {
		return errors.Join(err, sessionlaunch.ErrHeld)
	}
	return nil
}
