//go:build linux

package supervisor

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// TeamAuthority is local command composition. Member must re-open the exact
// immutable reservation and first-input intent using current read or write
// policy as appropriate to the wire operation. Neither worker JSON nor the
// uid of the control socket client supplies this authority.
type TeamAuthority struct {
	Tasks   *TaskTool
	Contact ContactAuthority
	Member  func(context.Context, Observation, WorkerWireRequest, WorkerRequest) (MemberLaunchAdmission, error)
	Report  MemberReport
	// ResumeReleasedLead opens the exact saved issue for a later recovered
	// supervisor. Other supervisors retain their existing Lead admission.
	ResumeReleasedLead func(context.Context, Observation, WorkerRequest) (MemberLaunchAdmission, error)
	IRC                func(context.Context, Observation, WorkerRequest) error
	GrantIRC           IRCGrant
	RoomIRC            IRCRoomAuthority
	// WatchIRC follows only this supervisor's active cohort and returns on
	// loss or uncertainty in its frozen external authority.
	WatchIRC func(context.Context, Observation, IRCWireRequest, func(func() error)) error
	// FenceLostIRC only retires the exact retained grant. Authority loss
	// has already shut down both local stream pairs before this callback.
	FenceLostIRC func(context.Context, Observation, IRCWireRequest) error
}

type MemberLaunchAdmission struct {
	LeadRef       WorkerRequestRef
	Lead          WorkerReceipt
	Instructions  string
	ContextSHA256 string
	// ReleasedRecoveryPredecessor is local admission data. It never enters
	// a staged worker or changes an Inspect or replay identity.
	ReleasedRecoveryPredecessor string
	Check                       func(context.Context) error
	Release                     func()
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
	if !request.managed() || request.HostToolSHA256 == "" && !request.IRCStartupPeer {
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
	if request.IRCStartupPeer {
		if proof.ContextSHA256 != request.HostContextSHA256 {
			return MemberLaunchAdmission{}, ErrIdentity
		}
	} else {
		_, digest, err := MemberReportTool(proof.Instructions)
		if err != nil || digest != request.HostToolSHA256 {
			return MemberLaunchAdmission{}, ErrIdentity
		}
	}
	if err := proof.Check(ctx); err != nil {
		return MemberLaunchAdmission{}, err
	}
	keep = true
	return proof, nil
}

type startedWriterChannels struct {
	tasks   *net.UnixConn
	context *net.UnixConn
	report  *net.UnixConn
	irc     *net.UnixConn
}

func (channels *startedWriterChannels) close() {
	closeWriterChannels(channels.context, channels.report, channels.irc, channels.tasks)
}

func (channels startedWriterChannels) prove(request WorkerRequest) bool {
	return (request.HostToolSHA256 == "" || writerChannelOpen(channels.report)) && (!request.IRCControl || writerChannelOpen(channels.irc))
}

func writerChannelOpen(conn *net.UnixConn) bool {
	if conn == nil {
		return false
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var open bool
	err = raw.Control(func(fd uintptr) {
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLRDHUP}}
		_, err := pollWriterFDs(poll, unix.Poll)
		open = err == nil && poll[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLRDHUP|unix.POLLNVAL) == 0
	})
	return err == nil && open
}

// An interrupted poll gives no readiness sample. Resample the same FDs
// without waiting. The caller keeps them borrowed until this returns.
func pollWriterFDs(fds []unix.PollFd, poll func([]unix.PollFd, int) (int, error)) (int, error) {
	const maxSamples = 3
	for range maxSamples - 1 {
		n, err := poll(fds, 0)
		if !errors.Is(err, unix.EINTR) {
			return n, err
		}
	}
	return poll(fds, 0)
}

func (s *workerServer) launchRequest(ctx context.Context, request WorkerRequest, proof MemberLaunchAdmission) (WorkerReceipt, startedWriterChannels, error) {
	var channels startedWriterChannels
	tasks := request.managed() && s.team != nil && s.team.Tasks != nil
	updatedLead := request.Member == "lead" && request.ManagedResume.UpdateOperationID != ""
	if request.HostToolSHA256 == "" && !request.IRCControl && !updatedLead && !tasks {
		receipt, err := s.launch(ctx, s.scope, request)
		return receipt, channels, err
	}
	checkAdmission := updatedLead || request.IRCControl && request.HostContextSHA256 == ""
	if s.team == nil ||
		request.HostContextSHA256 != "" && s.team.RoomIRC.Admit == nil ||
		checkAdmission && s.team.IRC == nil {
		return WorkerReceipt{}, channels, ErrIdentity
	}
	if checkAdmission {
		if err := s.team.IRC(ctx, s.scope.Host, request); err != nil {
			return WorkerReceipt{}, channels, err
		}
	}
	receipt, err := launchWorker(ctx, s.scopeForRequest(request), request, func(ctx context.Context, native ownerlaunch.Request) (ownerlaunch.Owner, error) {
		if checkAdmission && request.Action == WorkerResume {
			if err := s.team.IRC(ctx, s.scope.Host, request); err != nil {
				return ownerlaunch.Owner{}, err
			}
		}
		var createErr error
		if request.HostToolSHA256 != "" {
			channels.report, native.HostTool, createErr = prepareMemberReportTool(ctx, proof.Instructions, request.HostToolSHA256)
			if createErr != nil {
				return ownerlaunch.Owner{}, createErr
			}
			native.HostToolSHA256 = request.HostToolSHA256
		}
		if request.HostContextSHA256 != "" {
			channels.context, native.HostTool, createErr = newWriterChannel()
			if createErr != nil {
				return ownerlaunch.Owner{}, createErr
			}
			native.HostContextSHA256 = request.HostContextSHA256
			if createErr = writeWriterPacket(ctx, channels.context, []byte(request.HostContext)); createErr != nil {
				native.HostTool.Close()
				return ownerlaunch.Owner{}, createErr
			}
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
		if proof.ReleasedRecoveryPredecessor != "" {
			native.ReleasedRecoveryPredecessor = proof.ReleasedRecoveryPredecessor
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
		if tasks {
			channels.tasks, native.TaskTool, createErr = newWriterChannel()
			if createErr == nil {
				definition := s.team.Tasks.Definition
				native.TaskDigest = sumHex(definition)
				createErr = writeWriterPacket(ctx, channels.tasks, definition)
			}
			if createErr != nil {
				if native.TaskTool != nil {
					native.TaskTool.Close()
				}
				if native.HostTool != nil {
					native.HostTool.Close()
				}
				if native.IRCControl != nil {
					native.IRCControl.Close()
				}
				return ownerlaunch.Owner{}, createErr
			}
		}
		return ownerlaunch.Launch(ctx, native)
	}, ownerlaunch.VerifyDetached)
	return receipt, channels, err
}

func (s *workerServer) retainWriterChannels(ctx context.Context, witness workerOutcomeWitness,
	request WorkerRequest, channels *startedWriterChannels, require bool,
) (workerOutcomeWitness, error) {
	ref, receipt := witness.ref, witness.receipt
	if require && !channels.prove(request) {
		return witness, ErrWorkerHeld
	}
	if channels.report == nil && channels.irc == nil && channels.tasks == nil {
		return witness, nil
	}
	dotdir := filepath.Join(s.scope.InstanceDirectory, "members", ref.Member, "dotdir")
	if channels.tasks != nil {
		go s.serveTasks(channels.tasks, witness, dotdir)
		channels.tasks = nil
	}
	recheck := func(ctx context.Context) error {
		view, check, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, receipt.Owner, s.scope.Host.ControlGroup)
		if err != nil {
			return err
		}
		defer view.Close()
		return check(ctx)
	}
	if channels.irc != nil {
		version := byte(1)
		if request.HostContextSHA256 != "" {
			version = 2
		}
		var resumeRoomCut uint64
		var updateResume sessionview.UpdateResumeTarget
		if version == 2 && request.Action == WorkerResume && request.ManagedResume.RecoveryOperation == "" {
			cut := ownerlaunch.ResumeCutWatermark(request.ManagedResume.Cut)
			if cut.Sequence == 0 {
				return witness, ErrWorkerHeld
			}
			resumeRoomCut = cut.Sequence
			if request.ManagedResume.UpdateOperationID != "" {
				operation := request.ManagedResume.NativeUpdateOperationID()
				if operation == "" {
					return witness, ErrWorkerHeld
				}
				updateResume = sessionview.UpdateResumeTarget{
					Owner:       sessionview.Identity{SessionID: receipt.Owner.SessionID, InstanceID: receipt.Owner.InstanceID},
					OperationID: operation, Cut: cut,
				}
			}
		}
		writer, err := registerIRCWriterVersion(ctx, channels.irc, receipt.Owner, recheck, version)
		if err != nil {
			if require {
				return witness, ErrWorkerHeld
			}
		} else {
			writer.resumeRoomCut = resumeRoomCut
			writer.recoveryOperation = request.ManagedResume.RecoveryOperation
			writer.updateResume = updateResume
			writer.nativeTeamFallback = request.NativeTeamFallback
			writer.nativeDirect = request.NativeDirect
			writer.primaryDaybreak = request.PrimaryDaybreak
			s.ircWriters[ref.Member] = writer
			conn := writer.channel
			context.AfterFunc(s.teamContext, func() { _ = conn.Close() })
			if require {
				witness.channels.irc = conn
			}
			channels.irc = nil
		}
	}
	if channels.report != nil {
		report := s.team.Report
		conn := channels.report
		if require {
			witness.channels.report = conn
		}
		channels.report = nil
		go func() {
			_ = serveMemberReports(s.teamContext, conn, s.scope.Host, witness,
				func(ctx context.Context, host Observation, stage WorkerRequestRef, owner ownerlaunch.Owner, turn, id, message string) MemberReportResult {
					value, _ := s.memberOutcomes.Load(ref.Member)
					if value != witness || request.HostToolSHA256 == "" {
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
	if require && !witness.channels.prove(request) {
		witness.channels.close()
		delete(s.ircWriters, ref.Member)
		return witness, ErrWorkerHeld
	}
	return witness, nil
}
