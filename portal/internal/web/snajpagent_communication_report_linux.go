//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func (s *Server) reportServingReady() bool {
	installed := s.config.SnajpagentNew
	return installed != nil && installed.CheckReportServing != nil && installed.CheckReportServing() == nil
}

func (s *Server) reportCodexCheck(endpoint communication.EndpointRecord) func(context.Context) error {
	native := communication.Native{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot}
	return func(ctx context.Context) error {
		if ctx.Err() != nil || endpoint.Codex == nil || endpoint.Validate() != nil {
			return piruntime.ErrScope
		}
		current, err := communication.EndpointFor(s.config.Workspace, s.config.UserStateRoot, endpoint.Slug(), false)
		if err != nil || current.Codex == nil || *current.Codex != *endpoint.Codex {
			return piruntime.ErrScope
		}
		_, err = native.CurrentLeadThread(*current.Codex)
		return err
	}
}

func (s *Server) snajpagentReportAuthority(ctx context.Context, endpoint communication.EndpointRecord, op *SnajpagentTeamScope) (CommunicationLeadOrigin, error) {
	if endpoint.Snajpagent == nil || op.Custody.Spec.Worker.HostContextSHA256 == "" {
		return CommunicationLeadOrigin{}, piruntime.ErrScope
	}
	if err := verifySnajpagentCommunicationEndpoint(ctx, endpoint, op); err != nil {
		return CommunicationLeadOrigin{}, err
	}
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return CommunicationLeadOrigin{}, err
	}
	group, err := verifySnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return CommunicationLeadOrigin{}, err
	}
	owner := op.Custody.Owner
	return CommunicationLeadOrigin{PID: int(owner.PID), StartTicks: owner.StartTicks, BootID: owner.BootID, Cgroup: group}, op.Check(ctx)
}

func (s *Server) checkReportCandidate(ctx context.Context, endpoint communication.EndpointRecord) error {
	if !s.reportServingReady() {
		return piruntime.ErrUnavailable
	}
	if endpoint.Codex != nil {
		return s.reportCodexCheck(endpoint)(ctx)
	}
	op, err := (snajpagentCommunication{s}).open(ctx, endpoint, false)
	if err != nil {
		return err
	}
	_, err = s.snajpagentReportAuthority(ctx, endpoint, op)
	return errors.Join(err, op.Close(ctx))
}

func (s *Server) holdReportEndpoint(ctx context.Context, endpoint communication.EndpointRecord,
	transition *os.File, held map[string]*session.RuntimeLock,
) (func(context.Context) error, func(), CommunicationLeadOrigin, error) {
	if !s.reportServingReady() {
		return nil, nil, CommunicationLeadOrigin{}, piruntime.ErrUnavailable
	}
	if endpoint.Codex != nil {
		check := s.reportCodexCheck(endpoint)
		return check, func() {}, CommunicationLeadOrigin{}, check(ctx)
	}
	op, err := OpenSnajpagentTeamScopeBorrowed(ctx, s.snajpagentTeamConfig(endpoint.Slug()), transition, held[endpoint.Slug()])
	if err != nil {
		return nil, nil, CommunicationLeadOrigin{}, err
	}
	release := func() { _ = op.Close(context.WithoutCancel(ctx)) }
	origin, err := s.snajpagentReportAuthority(ctx, endpoint, op)
	if err != nil {
		release()
		return nil, nil, CommunicationLeadOrigin{}, err
	}
	owner := op.Custody.Owner
	client, verifyOwner, err := ownerlaunch.ConnectView(ctx, op.leadCaller().Identity.Directory,
		filepath.Join(op.config.PackageRoot, "bin", "snajpagent"), owner, origin.Cgroup)
	if err != nil {
		release()
		return nil, nil, CommunicationLeadOrigin{}, err
	}
	if err := client.Close(); err != nil {
		release()
		return nil, nil, CommunicationLeadOrigin{}, err
	}
	check := func(ctx context.Context) error {
		if !s.reportServingReady() {
			return piruntime.ErrUnavailable
		}
		return errors.Join(s.requireSnajpagentProviderAdmission(endpoint.Slug()),
			verifySnajpagentCommunicationEndpoint(ctx, endpoint, op), verifyOwner(ctx))
	}
	return check, release, origin, nil
}

func (s *Server) holdReportRequest(ctx context.Context, r *http.Request, caller, peer communication.EndpointRecord,
	request communication.Request, transition *os.File, held map[string]*session.RuntimeLock,
) (func(context.Context) error, func(), error) {
	managed, codex := caller, peer
	if peer.Snajpagent != nil {
		managed, codex = peer, caller
	}
	checkActor := func(context.Context, CommunicationLeadOrigin) error { return piruntime.ErrScope }
	if proof := communicationLeadPeer(r.Context()); proof != nil {
		if caller.Snajpagent == nil || request.Action == "allow" && !communication.ExplicitReportApproval(request.Approval) {
			return nil, nil, piruntime.ErrScope
		}
		checkActor = proof
	} else if request.Action == "allow" {
		checkActor = func(ctx context.Context, _ CommunicationLeadOrigin) error {
			return s.checkSnajpagentTeamOperator(ctx, r)
		}
	}
	checkCodex := s.reportCodexCheck(codex)
	if err := checkCodex(ctx); err != nil {
		return nil, nil, err
	}
	checkManaged, release, origin, err := s.holdReportEndpoint(ctx, managed, transition, held)
	if err != nil {
		return nil, nil, err
	}
	check := func(ctx context.Context) error {
		if err := s.checkCommunicationSource(r, caller, true); err != nil {
			return err
		}
		if values := r.Header.Values("X-Workspace-Codex-Caller"); len(values) == 1 && caller.Codex != nil {
			native := communication.Native{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot}
			if err := native.RequireCurrentCaller(*caller.Codex, values[0]); err != nil {
				return err
			}
		}
		return errors.Join(checkManaged(ctx), checkCodex(ctx), checkActor(ctx, origin))
	}
	if err := check(ctx); err != nil {
		release()
		return nil, nil, err
	}
	return check, release, nil
}
