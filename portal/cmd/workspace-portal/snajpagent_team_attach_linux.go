//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/leadattach"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func runSnajpagentTeamAttach(ctx context.Context, args snajpagentAttachOptions, app string, binding session.BackendBinding, transition *os.File, runtime *session.RuntimeLock,
	checkInvocation func(context.Context) error, services *portalweb.SnajpagentNewServices,
	streams leadattach.Stdio, interrupts <-chan os.Signal, releaseOriginal func() error,
) error {
	install := args.install
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || authority.HostHelper != services.HostHelper || binding.SessionIncarnation != args.incarnation ||
		binding.State != "ready" || authority.WorkspaceRoot != install.workspace || authority.WorkspaceName != install.workspaceName {
		return leadattach.ErrHeld
	}
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil || paths.Registry != args.registry || paths.UserStateRoot != install.userStateRoot ||
		paths.AuthorityDir != install.authorityDir || paths.HostProfile != install.hostProfile {
		return leadattach.ErrHeld
	}
	policy, err := agentteams.LoadInstalled(app)
	if err != nil || !policy.Managed || !policy.Catalog.FullExecutionAccess() {
		return leadattach.ErrHeld
	}
	check := func(ctx context.Context, transition *os.File, _ bool) error {
		if !validSnajpagentColdTransition(install, transition) || checkInvocation(ctx) != nil ||
			maintenance.RequireAdmission(paths.UserStateRoot, paths.HostProfile, install.workspace) != nil ||
			services.CheckAuthority(ctx) != nil {
			return leadattach.ErrHeld
		}
		return paths.check(ctx, install.packageRoot, authority, "")
	}
	scope := portalweb.SnajpagentReceiptScope{WorkspaceName: install.workspaceName, Workspace: install.workspace,
		UserStateRoot: install.userStateRoot, Slug: args.slug}
	op, err := portalweb.OpenSnajpagentTeamScopeBorrowed(ctx, portalweb.SnajpagentTeamConfig{Scope: scope, PackageRoot: app,
		HostStateRoot: services.HostStateRoot, AuthorityDir: install.authorityDir, Catalog: policy.Catalog, Check: check,
		CheckReleasedRecovery: services.CheckReleasedRecovery, CheckRecoveryCommandPackage: services.CheckRecoveryCommandPackage,
		RecoveryWriterBoundaries: services.RecoveryWriterBoundaries},
		transition, runtime)
	if err != nil {
		return err
	}
	open := true
	defer func() {
		if open {
			_ = op.Close(ctx)
		}
	}()
	lead := op.Custody
	if op.Roster == nil || !reflect.DeepEqual(lead.Binding, binding) || op.VerifyWholeForkAttach(ctx) != nil {
		return leadattach.ErrHeld
	}
	owner, dotdir := lead.Owner, filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir")
	if args.member != "" && args.member != "lead" {
		member, err := op.VerifyReadyMember(ctx, args.member, services.HostHelper)
		if err != nil {
			return err
		}
		owner, dotdir = member.Worker.Owner, member.Caller.Identity.Directory
	} else {
		host, err := hostcontroller.New(services.HostStateRoot, services.HostHelper)
		if err != nil {
			return err
		}
		fresh, err := host.Inspect(ctx, lead.Host)
		if err != nil || fresh.Outcome != hostcontroller.Running || fresh.InvocationRef != lead.Running.InvocationRef {
			return leadattach.ErrHeld
		}
		ready, err := host.ObserveReady(ctx, lead.Spec.Descriptor, fresh, filepath.Join(lead.Spec.InstanceDirectory, "control.sock"), lead.Spec.WorkspaceUID)
		if err != nil || ready != lead.Supervisor {
			return leadattach.ErrHeld
		}
		reply, err := host.ExchangeWorker(ctx, fresh, ready, lead.Spec.WorkspaceUID, supervisor.WorkerWireInspect, lead.Worker)
		if err != nil || !sessionlaunch.MatchesLeadWorkerInspect(lead, ready, reply) {
			return leadattach.ErrHeld
		}
	}
	return leadattach.RunTerminal(ctx, dotdir, filepath.Join(app, "bin", "snajpagent"),
		owner, lead.Supervisor.ControlGroup, op.Check, func() error {
			open = false
			return errors.Join(op.Close(ctx), releaseOriginal())
		}, streams, interrupts)
}
