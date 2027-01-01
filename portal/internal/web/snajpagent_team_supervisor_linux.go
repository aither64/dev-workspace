//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// VerifyReadyMember obtains the exact current supervisor/member witness.
// The caller retains its separately admitted Team scope through use.
func (op *SnajpagentTeamScope) VerifyReadyMember(ctx context.Context, address, helper string) (teamruntime.SnajpagentReadyMember, error) {
	proof, _, err := op.verifyReadyMember(ctx, address, helper)
	return proof, err
}

type snajpagentReadyMemberObserver interface {
	ExchangeMember(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerOperation, supervisor.WorkerRequestRef, ...ownerlaunch.Owner) (supervisor.WorkerWireReply, error)
}

func (op *SnajpagentTeamScope) verifyReadyMember(ctx context.Context, address, helper string) (teamruntime.SnajpagentReadyMember, hostcontroller.HostObservation, error) {
	var zero teamruntime.SnajpagentReadyMember
	var noHost hostcontroller.HostObservation
	proof, err := op.currentReadyMember(ctx, address)
	if err != nil {
		return zero, noHost, err
	}
	host, err := hostcontroller.New(op.config.HostStateRoot, helper)
	if err != nil {
		return zero, noHost, err
	}
	fresh, observed, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return zero, noHost, err
	}
	proof, err = op.inspectReadyMember(ctx, host, fresh, observed, proof)
	if err != nil {
		return proof, noHost, err
	}
	return proof, fresh, nil
}

type snajpagentReadyHistoryHost interface {
	snajpagentHistoryHost
	snajpagentReadyMemberObserver
}

func (runtime *snajpagentHistoryRuntime) verifyHistoryMember(ctx context.Context, op *SnajpagentTeamScope, address string,
	selected *snajpagentReleasedHistoryWriter,
) (teamruntime.SnajpagentReadyMember, error) {
	var zero teamruntime.SnajpagentReadyMember
	proof, err := op.currentReadyMemberWithRelease(ctx, address, selected)
	if err != nil {
		return zero, err
	}
	host, ok := runtime.services.protected.host.(snajpagentReadyHistoryHost)
	if !ok {
		return zero, teamruntime.ErrSnajpagentTeamHeld
	}
	fresh, err := inspectSnajpagentHistoryHost(ctx, host, op.Custody)
	if err != nil {
		return zero, err
	}
	if err := runtime.inspectHistoryMember(ctx, op, host, fresh, proof); err != nil {
		return zero, err
	}
	return proof, op.Check(ctx)
}

func (runtime *snajpagentHistoryRuntime) inspectHistoryMember(ctx context.Context, op *SnajpagentTeamScope,
	host snajpagentReadyHistoryHost, fresh hostcontroller.HostObservation, proof teamruntime.SnajpagentReadyMember,
) error {
	release, err := runtime.memberReady.acquire(ctx, op.Custody.Supervisor, false)
	if err != nil {
		return err
	}
	defer release()
	observed, _, err := observeSnajpagentRunningOwner(ctx, host, op.Custody, fresh)
	if err != nil {
		return err
	}
	return op.exchangeReadyMember(ctx, host, fresh, observed, proof)
}

func (op *SnajpagentTeamScope) currentReadyMember(ctx context.Context, address string) (teamruntime.SnajpagentReadyMember, error) {
	return op.currentReadyMemberWithRelease(ctx, address, nil)
}

func (op *SnajpagentTeamScope) currentReadyMemberWithRelease(ctx context.Context, address string,
	selected *snajpagentReleasedHistoryWriter,
) (teamruntime.SnajpagentReadyMember, error) {
	member, exists := op.member(address)
	memberApp := op.config.PackageRoot
	if _, adopted := op.Custody.AdoptedUpdate(); adopted {
		memberApp = op.Custody.OriginalApp()
	}
	if !exists || len(op.recovery.Recovery) == 0 && member.PackageRoot != memberApp {
		return teamruntime.SnajpagentReadyMember{}, teamruntime.ErrSnajpagentTeamHeld
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return teamruntime.SnajpagentReadyMember{}, err
	}
	if len(op.recovery.Recovery) != 0 {
		return op.currentRecoveredStartup(ctx, store, member, selected)
	}
	return teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody)
}

// The caller obtains the exact Running observation within the current cohort
// pass. Inspect still authenticates the supervisor and verifies this worker.
func (op *SnajpagentTeamScope) verifyReadyMemberObserved(ctx context.Context, address string, host snajpagentReadyMemberObserver,
	fresh hostcontroller.HostObservation, observed supervisor.Observation,
) (teamruntime.SnajpagentReadyMember, error) {
	if observed != op.Custody.Supervisor || fresh.Outcome != hostcontroller.Running || fresh.RequestRef != op.Custody.Host ||
		fresh.InvocationRef != op.Custody.Running.InvocationRef || fresh.MainPID <= 0 || fresh.MainPID != op.Custody.Running.MainPID {
		return teamruntime.SnajpagentReadyMember{}, teamruntime.ErrSnajpagentTeamHeld
	}
	proof, err := op.currentReadyMember(ctx, address)
	if err != nil {
		return teamruntime.SnajpagentReadyMember{}, err
	}
	return op.inspectReadyMember(ctx, host, fresh, observed, proof)
}

func (op *SnajpagentTeamScope) inspectReadyMember(ctx context.Context, host snajpagentReadyMemberObserver,
	fresh hostcontroller.HostObservation, observed supervisor.Observation, proof teamruntime.SnajpagentReadyMember,
) (teamruntime.SnajpagentReadyMember, error) {
	if err := op.exchangeReadyMember(ctx, host, fresh, observed, proof); err != nil {
		return teamruntime.SnajpagentReadyMember{}, err
	}
	return proof, op.Check(ctx)
}

func (op *SnajpagentTeamScope) exchangeReadyMember(ctx context.Context, host snajpagentReadyMemberObserver,
	fresh hostcontroller.HostObservation, observed supervisor.Observation, proof teamruntime.SnajpagentReadyMember,
) error {
	var previous []ownerlaunch.Owner
	if proof.Worker.PreviousOwner != (ownerlaunch.Owner{}) {
		previous = append(previous, proof.Worker.PreviousOwner)
	}
	reply, err := host.ExchangeMember(ctx, fresh, observed, op.Custody.Spec.WorkspaceUID, supervisor.WorkerWireInspect, proof.WorkerRef, previous...)
	if err != nil || reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil || *reply.Receipt != proof.Worker {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return nil
}

// SnajpagentSupervisorTeam uses the same admitted receipt and Team store as
// the portal. The original supervisor separately matches the lead and member
// Ready witnesses and kernel-authenticated writers.
func SnajpagentSupervisorTeam(config SnajpagentTeamConfig, helper string) *supervisor.TeamAuthority {
	open := func(ctx context.Context, host supervisor.Observation, write bool) (*SnajpagentTeamScope, error) {
		if host.Descriptor.Workspace != config.Scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot {
			return nil, teamruntime.ErrSnajpagentTeamPolicy
		}
		scoped := config
		scoped.Scope.Slug = host.Descriptor.Slug
		op, err := OpenSnajpagentTeamScope(ctx, scoped, write, false, "", nil)
		if err != nil {
			return nil, err
		}
		if op.Custody.Supervisor != host {
			_ = op.Close(ctx)
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		return op, nil
	}
	return &supervisor.TeamAuthority{
		RoomIRC:            snajpagentRoomAuthority(config, helper),
		ResumeReleasedLead: snajpagentReleasedColdLeadAdmission(config),
		Contact:            SnajpagentSupervisorContact(config),
		WatchIRC: func(ctx context.Context, host supervisor.Observation, request supervisor.IRCWireRequest, arm func(func() error)) error {
			teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
			if err != nil {
				return err
			}
			check := func(ctx context.Context) error {
				path := filepath.Join(config.Scope.UserStateRoot, "transition.lock")
				lock, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if err != nil {
					return err
				}
				defer lock.Close()
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
					return err
				}
				if err := config.Check(ctx, lock, true); err != nil {
					return err
				}
				roster, err := teams.LoadSnajpagent(host.Descriptor.Slug)
				if err != nil || roster.IRC == nil || roster.IRC.State != "enabled" ||
					roster.IRC.Generation != request.Generation || roster.IRC.Member != request.Member ||
					roster.SessionIncarnation != host.Descriptor.Incarnation {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				return ctx.Err()
			}
			if len(config.IRCWatchPaths) == 0 {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			slug := host.Descriptor.Slug
			workspace := config.Scope.Workspace
			digest := sha256.Sum256([]byte(workspace))
			locks := filepath.Join(workspace, "worktrees", ".locks")
			paths := append(config.ircWatchPathNames(),
				filepath.Join(config.Scope.UserStateRoot, "session-backends", hex.EncodeToString(digest[:]), slug+".json"),
				filepath.Join(userstate.WorkspaceDirectory(config.Scope.UserStateRoot, "codex-teams", workspace), slug+".json"),
				filepath.Join(config.AuthorityDir, slug+".lock"), filepath.Join(locks, slug+".archive.json"),
				filepath.Join(locks, slug+".removal.json"), filepath.Join(locks, slug+".revive.json"))
			watch, err := watchIRCAuthority(paths)
			if err != nil {
				return err
			}
			defer watch.close()
			if err := check(ctx); err != nil {
				return err
			}
			if err := watch.drain(); err != nil {
				return err
			}
			arm(watch.drain)
			return watch.wait(ctx, check)
		},
		FenceLostIRC: func(ctx context.Context, host supervisor.Observation, request supervisor.IRCWireRequest) error {
			if config.Scope.Workspace != host.Descriptor.Workspace || config.PackageRoot != host.Descriptor.AppStorePath {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			teams, err := teamruntime.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
			if err != nil {
				return err
			}
			unlock, err := teams.LockOperation(ctx, host.Descriptor.Slug)
			if err != nil {
				return err
			}
			defer unlock()
			current, err := teams.LoadSnajpagent(host.Descriptor.Slug)
			if err != nil || current.SessionIncarnation != host.Descriptor.Incarnation || current.IRC == nil ||
				current.IRC.Generation != request.Generation || current.IRC.Member != request.Member {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			grant := *current.IRC
			if grant.State != "enabled" {
				return nil
			}
			grant.State = "closing"
			_, err = teams.WriteSnajpagentIRCGrant(ctx, current, grant, func(ctx context.Context) error { return ctx.Err() })
			return err
		},
		IRC: func(ctx context.Context, host supervisor.Observation, request supervisor.WorkerRequest) error {
			if host.Descriptor.Workspace != config.Scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot ||
				request.ManagedNewV1 == "" || !request.Fork.IsZero() ||
				config.OrdinaryUpdateSource != "" && (request.Action != supervisor.WorkerResume || request.ManagedResume.RecoveryOperation != "") {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			path := filepath.Join(config.Scope.UserStateRoot, "transition.lock")
			lock, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				return err
			}
			defer lock.Close()
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
				return err
			}
			if request.Action == supervisor.WorkerResume {
				scope := config.Scope
				scope.Slug = host.Descriptor.Slug
				updateID, _, err := readSnajpagentUpdatePending(scope)
				if err != nil {
					return err
				}
				if updateID != "" {
					_, err := admitSnajpagentTransferWorker(ctx, config, lock, host, request, nil, updateID)
					return err
				}
				if request.Member != "lead" {
					_, err := admitSnajpagentCohortResume(ctx, config, lock, host, request, nil)
					return err
				}
				return checkSnajpagentLeadResumeIRC(ctx, config, lock, host, request)
			}
			if request.Action != supervisor.WorkerStart {
				return teamruntime.ErrSnajpagentTeamPolicy
			}
			if request.NativeDirect && (config.CheckDirectProviderMenu == nil || config.CheckDirectProviderMenu(ctx) != nil) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return config.Check(ctx, lock, true)
		},
		GrantIRC: func(ctx context.Context, host supervisor.Observation, wire supervisor.IRCWireRequest,
			cohort supervisor.IRCCohort, issue func(string) error,
		) (resultErr error) {
			if wire.Operation == "irc-release" {
				progress, raw, err := session.ReadManagedDrainProgress(config.Scope.Workspace, host.Descriptor.Slug)
				if err != nil {
					return err
				}
				if progress != nil {
					return admitSnajpagentLifecycleIRCRelease(ctx, config, host, wire, cohort, progress, raw, issue)
				}
			}
			// A persisted closing grant may always fence the exact retained
			// pair. Fresh activation also needs current write authority.
			op, err := open(ctx, host, wire.Operation == "irc-activate")
			if err != nil {
				return err
			}
			defer func() { resultErr = errors.Join(resultErr, op.Close(ctx)) }()
			if op.Roster == nil || op.Roster.IRC == nil || !op.Custody.Spec.Worker.IRCControl ||
				wire.Operation == "irc-activate" && !snajpagentFixedIRCWorker(op.Custody.Spec.Worker) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			grant := op.Roster.IRC
			member, exists := op.member(wire.Member)
			if !exists || wire.Member != grant.Member || wire.Generation != grant.Generation ||
				(wire.Operation == "irc-activate" && grant.State != "enabled") ||
				(wire.Operation == "irc-release" && grant.State != "closing") {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			store, err := op.Delivery(ctx)
			if err != nil {
				return err
			}
			current, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody)
			lead := op.Custody
			leadProof := supervisor.WorkerReceipt{RequestID: lead.Worker.RequestID, State: supervisor.WorkerReady,
				Owner: lead.Owner, PreviousOwner: lead.Spec.Worker.ManagedResume.Owner}
			if err != nil || !matchesSnajpagentIRCGrant(*grant, lead, current) || cohort.LeadRef != lead.Worker || cohort.Lead != leadProof ||
				cohort.MemberRef != current.WorkerRef || cohort.Member != current.Worker {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			if err := op.Check(ctx); err != nil {
				return err
			}
			return issue(grant.Endpoint)
		},
		Member: func(ctx context.Context, host supervisor.Observation, wire supervisor.WorkerWireRequest, stage supervisor.WorkerRequest) (proof supervisor.MemberLaunchAdmission, resultErr error) {
			if config.OrdinaryUpdateSource != "" &&
				(stage.Action != supervisor.WorkerResume && !(stage.Action == supervisor.WorkerStart && stage.IRCStartupPeer) || stage.ManagedResume.RecoveryOperation != "") {
				return proof, teamruntime.ErrSnajpagentTeamHeld
			}
			if stage.ManagedResume.RecoveryOperation != "" {
				scoped := config
				scoped.Scope.Slug = host.Descriptor.Slug
				return admitSnajpagentRecoveryWorker(ctx, scoped, host, wire, stage)
			}
			if stage.Action == supervisor.WorkerResume {
				scope := config.Scope
				scope.Slug = host.Descriptor.Slug
				updateID, _, err := readSnajpagentUpdatePending(scope)
				if err != nil {
					return proof, err
				}
				if progress, err := session.PendingLifecycleProgress(config.Scope.Workspace, host.Descriptor.Slug); err != nil {
					return proof, err
				} else if cold := progress == nil && updateID == "" && !stage.ManagedResume.IsZero() && stage.ManagedResume.Owner.BootID != host.BootID; progress != nil || cold || updateID != "" {
					path := filepath.Join(config.Scope.UserStateRoot, "transition.lock")
					lock, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
					if err != nil {
						return proof, err
					}
					if err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
						lock.Close()
						return proof, err
					}
					if cold && wire.Operation == supervisor.WorkerWireInspect {
						// The stage retains its predecessor boot after publication.
						// Keep runtime SH until the ordinary Team scope takes over.
						runtime, err := session.TryLockExistingRuntimeShared(config.AuthorityDir, host.Descriptor.Slug)
						if err == nil {
							defer lock.Close()
							defer runtime.Close()
							cold = false
						} else if !errors.Is(err, unix.EWOULDBLOCK) {
							lock.Close()
							return proof, err
						}
					}
					if progress != nil || cold || updateID != "" {
						if cold || updateID != "" {
							proof, err = admitSnajpagentTransferWorker(ctx, config, lock, host, stage, &wire, updateID)
						} else {
							proof, err = admitSnajpagentCohortResume(ctx, config, lock, host, stage, &wire)
						}
						if err != nil {
							lock.Close()
							return proof, err
						}
						release := proof.Release
						proof.Release = func() { release(); _ = lock.Close() }
						return proof, nil
					}
				}
			}
			var op *SnajpagentTeamScope
			var err error
			if stage.IRCStartupPeer && stage.Action == supervisor.WorkerStart {
				if host.Descriptor.Workspace != config.Scope.Workspace || host.Descriptor.AppStorePath != config.PackageRoot {
					return proof, teamruntime.ErrSnajpagentTeamPolicy
				}
				scoped := config
				scoped.Scope.Slug = host.Descriptor.Slug
				op, err = openSnajpagentTeamScope(ctx, scoped, wire.Operation == supervisor.WorkerWireStart, false,
					wire.Worker.AddID, nil, wire.Worker.Member)
			} else {
				op, err = open(ctx, host, wire.Operation == supervisor.WorkerWireStart)
			}
			if err != nil {
				return proof, err
			}
			defer func() {
				if resultErr != nil {
					resultErr = errors.Join(resultErr, op.Close(ctx))
				}
			}()
			member, ok := op.member(wire.Worker.Member)
			if !ok || member.CatalogDigest != op.config.Catalog.CatalogDigest {
				return proof, teamruntime.ErrSnajpagentTeamHeld
			}
			store, err := op.Delivery(ctx)
			if err != nil {
				return proof, err
			}
			if stage.Action == supervisor.WorkerResume {
				if wire.Operation != supervisor.WorkerWireInspect || op.Custody.Supervisor != host {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				var current teamruntime.SnajpagentReadyMember
				if len(op.recovery.Recovery) != 0 {
					current, err = op.currentRecoveredStartup(ctx, store, member, nil)
				} else {
					current, err = teamruntime.CurrentSnajpagentReadyMember(ctx, store, op.leadCaller().Session, member, op.Custody)
				}
				if err != nil || current.WorkerRef != wire.Worker || current.Worker.PreviousOwner != stage.ManagedResume.Owner {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				proof = supervisor.MemberLaunchAdmission{LeadRef: op.Custody.Worker,
					Lead: supervisor.WorkerReceipt{RequestID: op.Custody.Worker.RequestID, State: supervisor.WorkerReady,
						Owner: op.Custody.Owner, PreviousOwner: op.Custody.Spec.Worker.ManagedResume.Owner},
					Instructions: member.Selection.Instructions, ContextSHA256: member.HostContextSHA256, Check: op.Check, Release: func() { _ = op.Close(ctx) }}
				// The Inspect handler checks this scope after matching the lead and stage.
				return proof, nil
			}
			if stage.Name != op.config.Scope.Slug+"/"+member.Selection.Address || wire.Worker.RequestID != member.AddID {
				return proof, teamruntime.ErrSnajpagentTeamHeld
			}
			if stage.IRCStartupPeer {
				if op.partialPeerAdd {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				receipt, _, receiptErr := readSnajpagentLifecycleReceipt(op.config.Scope)
				if receiptErr != nil || receipt.ReceiptID != op.Custody.Spec.ReceiptID || receipt.Request.Team == nil ||
					!receipt.Snajpagent.matchesProvider(stage) || !receipt.Snajpagent.matchesProvider(op.Custody.Spec.Worker) {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				team := receipt.Request.Team
				if op.Roster.RoomIRC != nil {
					team, err = team.withRoster(op.Roster)
					if err != nil {
						return proof, err
					}
				}
				selected, addID, found := team.member(member.Selection.Address)
				packet, hash, contextErr := receipt.Request.Team.memberContext(member.Selection.Instructions)
				if !found || selected != member.Selection || addID != member.AddID || contextErr != nil ||
					packet != stage.HostContext || hash != stage.HostContextSHA256 {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				if fork := receipt.Request.WholeFork; fork != nil {
					role := fork.role(member.Selection.Address)
					if role == nil || stage.ForkRole != role.Ref || fork.Roles[0].Ref != op.Custody.Spec.Worker.ForkRole ||
						fork.DestinationApp != host.Descriptor.AppStorePath {
						return proof, teamruntime.ErrSnajpagentTeamHeld
					}
				} else if !stage.ForkRole.IsZero() {
					return proof, teamruntime.ErrSnajpagentTeamHeld
				}
				proof, err = teamruntime.VerifySnajpagentPeerStage(ctx, store, op.Custody, member, host, wire, stage)
				proof.RoomAddition = op.Roster.RoomIRC != nil && member.Ready == nil && stage.ForkRole.IsZero()
			} else {
				proof, err = teamruntime.VerifySnajpagentMemberStage(ctx, store, op.Custody, member, host, wire, stage)
			}
			check := op.Check
			if stage.NativeDirect && wire.Operation == supervisor.WorkerWireStart {
				check = func(ctx context.Context) error {
					if op.config.CheckDirectProviderMenu == nil || op.config.CheckDirectProviderMenu(ctx) != nil {
						return teamruntime.ErrSnajpagentTeamHeld
					}
					return op.Check(ctx)
				}
			}
			proof.Check, proof.Release = check, func() { _ = op.Close(ctx) }
			if err == nil && wire.Operation == supervisor.WorkerWireInspect {
				return proof, nil
			}
			return proof, errors.Join(err, check(ctx))
		},
		Report: func(ctx context.Context, host supervisor.Observation, worker supervisor.WorkerRequestRef, owner ownerlaunch.Owner, turn, id, message string) supervisor.MemberReportResult {
			op, err := open(ctx, host, true)
			if err != nil {
				return supervisor.MemberReportUnknown
			}
			outcome := op.deliverMemberReport(ctx, helper, host, worker, owner, turn, id, message)
			if err := op.Close(ctx); err != nil {
				return supervisor.MemberReportUnknown
			}
			return outcome
		},
	}
}

func (op *SnajpagentTeamScope) deliverMemberReport(ctx context.Context, helper string, observed supervisor.Observation,
	worker supervisor.WorkerRequestRef, owner ownerlaunch.Owner, turn, id, message string,
) supervisor.MemberReportResult {
	member, exists := op.member(worker.Member)
	if !exists || member.CatalogDigest != op.config.Catalog.CatalogDigest {
		return supervisor.MemberReportRejected
	}
	store, err := op.Delivery(ctx)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	lead := op.leadCaller()
	proof, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, lead.Session, member, op.Custody)
	if err != nil || proof.WorkerRef != worker || proof.Worker.Owner != owner {
		return supervisor.MemberReportUnknown
	}
	caller, assignmentID := proof.Caller, member.Ready.MessageID
	runtime, err := hostcontroller.New(op.config.HostStateRoot, helper)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	fresh, current, _, err := observeSnajpagentHistoryOwner(ctx, runtime, op.Custody)
	if err != nil || current != observed {
		return supervisor.MemberReportUnknown
	}
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	memberView, memberPeer, err := ownerlaunch.ConnectView(ctx, caller.Identity.Directory, executable, owner, fresh.ControlGroup)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	defer memberView.Close()
	state, err := memberView.NextState(ctx)
	if err != nil || !state.Active || state.ActiveTurnID != turn {
		return supervisor.MemberReportRejected
	}
	leadView, leadPeer, err := ownerlaunch.ConnectView(ctx, lead.Identity.Directory, executable, op.Custody.Owner, fresh.ControlGroup)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	defer leadView.Close()
	leadState, err := leadView.NextState(ctx)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	release, err := op.teams.LockConversation(ctx, lead.Session.Slug, lead.Session.Incarnation+"/"+lead.Incarnation)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	defer release()
	check := func(ctx context.Context) error { return errors.Join(op.Check(ctx), memberPeer(ctx), leadPeer(ctx)) }
	admission := snajpagentTeamAdmission{report: teamruntime.SnajpagentTeamReportAdmission{
		SnajpagentTeamLease: teamruntime.SnajpagentTeamLease{Check: check, Release: func() {}},
		Member:              caller, Lead: lead, LeadOwner: op.Custody.Owner, LeadDotdir: lead.Identity.Directory,
		LeadExecutable: executable, LeadCgroup: fresh.ControlGroup, TurnID: leadState.ActiveTurnID,
	}}
	if proof.Worker.PreviousOwner != (ownerlaunch.Owner{}) {
		controller := snajpagentContinuityReadController(op.config.Scope)
		leadContinuity, err := controller.ReadWriterContinuity(ctx, op.Custody, nil)
		if err != nil {
			return supervisor.MemberReportUnknown
		}
		memberContinuity, err := readSnajpagentMemberContinuityWith(ctx, &controller, op.config.Scope, op.Custody,
			*op.Roster, store, worker.Member, nil)
		if err != nil || len(memberContinuity.Intervals) == 0 {
			return supervisor.MemberReportUnknown
		}
		originalHost := memberContinuity.Intervals[0].Supervisor
		for _, issuer := range leadContinuity.Intervals {
			if issuer.Supervisor == originalHost && issuer.Outgoing != nil {
				admission.report.Predecessors = &teamruntime.SnajpagentReportPredecessors{Lead: issuer.Owner, Member: memberContinuity.Intervals[0].Owner}
				break
			}
		}
		if admission.report.Predecessors == nil {
			return supervisor.MemberReportUnknown
		}
		admission.report.Historical = func(ctx context.Context, leadOwner ownerlaunch.Owner, memberOwner sessionview.Identity, sequence uint64) (*teamruntime.SnajpagentReportPredecessors, error) {
			leadIssuer, leadOK := leadContinuity.Issuer(leadOwner)
			memberIssuer, memberOK := memberContinuity.ClaimedBy(memberOwner.SessionID, memberOwner.InstanceID)
			if !leadOK || !memberOK || leadIssuer.Outgoing == nil || memberIssuer.Outgoing == nil ||
				leadIssuer.Supervisor != memberIssuer.Supervisor || sequence != 0 && !leadIssuer.Contains(sequence, 0) {
				return nil, teamruntime.ErrSnajpagentTeamHeld
			}
			return &teamruntime.SnajpagentReportPredecessors{Lead: leadOwner, Member: memberIssuer.Owner}, check(ctx)
		}
	}

	durable := func(ctx context.Context, attempt inputdelivery.ManagedAttempt) error {
		if attempt.Key.Kind != inputdelivery.ManagedReport || attempt.Key.Session != lead.Session ||
			attempt.Key.Member != member.Selection.Address || attempt.Key.ExternalID != id {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		return ctx.Err()
	}
	delivery, err := teamruntime.NewSnajpagentTeamDelivery(store, admission, nil, durable)
	if err != nil {
		return supervisor.MemberReportUnknown
	}
	result, err := delivery.Report(ctx, caller, teamruntime.SnajpagentTeamReport{MessageID: id, AssignmentID: assignmentID, Text: message})
	return teamruntime.ReportResultForHost(result, err)
}
