//go:build linux

package supervisor

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// TeamAuthority is local command composition. Member must re-open the exact
// immutable reservation and first-input intent using current read or write
// policy as appropriate to the wire operation. Neither worker JSON nor the
// uid of the control socket client supplies this authority.
type TeamAuthority struct {
	Member   func(context.Context, Observation, WorkerWireRequest, WorkerRequest) (MemberLaunchAdmission, error)
	Report   MemberReport
	IRC      func(context.Context, Observation, WorkerRequest) error
	GrantIRC IRCGrant
	// WatchIRC follows only this supervisor's active cohort and returns on
	// loss or uncertainty in its frozen external authority.
	WatchIRC func(context.Context, Observation, IRCWireRequest, func(func() error)) error
	// FenceLostIRC only retires the exact retained grant. Authority loss
	// has already shut down both local stream pairs before this callback.
	FenceLostIRC func(context.Context, Observation, IRCWireRequest) error
}

type MemberLaunchAdmission struct {
	LeadRef      WorkerRequestRef
	Lead         WorkerReceipt
	Instructions string
	Check        func(context.Context) error
	Release      func()
}

func (s *workerServer) bindTeam(ctx context.Context, team TeamAuthority) {
	if team.Member != nil && team.Report != nil {
		s.team, s.teamContext = &team, ctx
		s.ircWriters = make(map[string]*ircWriter)
	}
}

func (s *workerServer) checkMember(ctx context.Context, wire WorkerWireRequest, request WorkerRequest) (MemberLaunchAdmission, error) {
	if s.team == nil {
		return MemberLaunchAdmission{}, errors.Join(s.admitMember(ctx, s.scope.Host, wire, request), ctx.Err())
	}
	if request.HostToolSHA256 == "" || request.ManagedNewV1 == "" {
		return MemberLaunchAdmission{}, ErrIdentity
	}
	proof, err := s.team.Member(ctx, s.scope.Host, wire, request)
	if err != nil {
		return MemberLaunchAdmission{}, err
	}
	keep := false
	defer func() {
		if !keep && proof.Release != nil {
			proof.Release()
		}
	}()
	lead := s.managedReady.Load()
	if lead == nil || lead.ref != proof.LeadRef || lead.receipt != proof.Lead || lead.receipt.State != WorkerReady ||
		proof.Check == nil || proof.Release == nil {
		return MemberLaunchAdmission{}, ErrIdentity
	}
	_, digest, err := MemberReportTool(proof.Instructions)
	if err != nil || digest != request.HostToolSHA256 {
		return MemberLaunchAdmission{}, ErrIdentity
	}
	if err := proof.Check(ctx); err != nil {
		return MemberLaunchAdmission{}, err
	}
	keep = true
	return proof, nil
}

type startedWriterChannels struct {
	report *net.UnixConn
	irc    *net.UnixConn
}

func (channels *startedWriterChannels) close() { closeWriterChannels(channels.report, channels.irc) }

func (s *workerServer) launchRequest(ctx context.Context, request WorkerRequest, proof MemberLaunchAdmission) (WorkerReceipt, startedWriterChannels, error) {
	var channels startedWriterChannels
	if request.HostToolSHA256 == "" && !request.IRCControl {
		receipt, err := s.launch(ctx, s.scope, request)
		return receipt, channels, err
	}
	if s.team == nil || request.IRCControl && s.team.IRC == nil {
		return WorkerReceipt{}, channels, ErrIdentity
	}
	if request.IRCControl {
		if err := s.team.IRC(ctx, s.scope.Host, request); err != nil {
			return WorkerReceipt{}, channels, err
		}
	}
	receipt, err := launchWorker(ctx, s.scope, request, func(ctx context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		var createErr error
		if request.HostToolSHA256 != "" {
			channels.report, native.HostTool, createErr = prepareMemberReportTool(ctx, proof.Instructions, request.HostToolSHA256)
			if createErr != nil {
				return ownerlaunch.Owner{}, createErr
			}
			native.HostToolSHA256 = request.HostToolSHA256
		}
		if request.IRCControl {
			channels.irc, native.IRCControl, createErr = newWriterChannel()
			if createErr != nil {
				if native.HostTool != nil {
					native.HostTool.Close()
				}
				return ownerlaunch.Owner{}, createErr
			}
		}
		if proof.Check != nil {
			if err := proof.Check(ctx); err != nil {
				if native.HostTool != nil {
					native.HostTool.Close()
				}
				if native.IRCControl != nil {
					native.IRCControl.Close()
				}
				return ownerlaunch.Owner{}, err
			}
		}
		return ownerlaunch.Launch(ctx, native)
	}, ownerlaunch.VerifyDetached)
	return receipt, channels, err
}

func (s *workerServer) retainWriterChannels(ctx context.Context, ref WorkerRequestRef, request WorkerRequest, receipt WorkerReceipt, channels *startedWriterChannels) {
	if channels.report == nil && channels.irc == nil {
		return
	}
	dotdir := filepath.Join(s.scope.InstanceDirectory, "members", ref.Member, "dotdir")
	recheck := func(ctx context.Context) error {
		view, check, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, receipt.Owner, s.scope.Host.ControlGroup)
		if err != nil {
			return err
		}
		defer view.Close()
		return check(ctx)
	}
	if channels.irc != nil {
		writer, err := registerIRCWriter(ctx, channels.irc, receipt.Owner, recheck)
		if err == nil {
			s.ircWriters[ref.Member] = writer
			conn := writer.channel
			context.AfterFunc(s.teamContext, func() { _ = conn.Close() })
			channels.irc = nil
		}
	}
	if channels.report != nil {
		report := s.team.Report
		conn := channels.report
		channels.report = nil
		go func() {
			_ = serveMemberReports(s.teamContext, conn, s.scope.Host, workerOutcomeWitness{ref: ref, receipt: receipt},
				func(ctx context.Context, host Observation, stage WorkerRequestRef, owner ownerlaunch.Owner, turn, id, message string) MemberReportResult {
					value, _ := s.memberOutcomes.Load(ref.Member)
					if value != (workerOutcomeWitness{ref: ref, receipt: receipt}) || request.HostToolSHA256 == "" {
						return MemberReportRejected
					}
					view, check, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, owner, host.ControlGroup)
					if err != nil {
						return MemberReportRejected
					}
					state, stateErr := view.NextState(ctx)
					peerErr := check(ctx)
					view.Close()
					if stateErr != nil || peerErr != nil || !state.Active || state.ActiveTurnID != turn {
						return MemberReportRejected
					}
					return report(ctx, host, stage, owner, turn, id, message)
				})
		}()
	}
}
