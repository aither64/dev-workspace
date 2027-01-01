//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// Only the qualified pair treats a recovery roster as eligible for landing.
// The loader runs under the Team operation lock and returns nil only for a
// legacy pair. A capable failure holds the landing instead of falling back.
type snajpagentRoomLandingLoad func(context.Context, *teamruntime.Store, session.BackendBinding) (*teamruntime.SnajpagentRoster, error)

type snajpagentRoomLandingServices struct {
	load snajpagentRoomLandingLoad
	// Observe the exact roster admitted with the lead. Ready requires current
	// RUN, an opened latch, full Status and fresh signed access.
	read func(context.Context, *snajpagentHistoryLead, teamruntime.SnajpagentRoster) (*snajpagentRoomLanding, error)
}

type snajpagentRoomLanding struct {
	epoch                                 uint64
	generation, previousGeneration, phase string
	// Check the same observation at the response publication fence.
	check   func(context.Context) error
	release func()
}

func matchesSnajpagentRoomLanding(lead *snajpagentHistoryLead, roster teamruntime.SnajpagentRoster) bool {
	owner := lead.custody
	roster = roomOwnerRoster(roster)
	room := roster.RoomIRC
	if room == nil || !matchesSnajpagentFullLifecycleRoster(lead.receipt, roster) ||
		room.RosterRevision != roster.Revision || room.Endpoint != snajpagentTeamIRCEndpoint(roster) ||
		room.SupervisorSHA256 != inputdelivery.Digest(owner.Supervisor.WorkerHost()) ||
		len(room.Owners) < 2 || len(room.Owners) != len(roster.Members)+1 {
		return false
	}
	leadOwner := room.Owners[0]
	if leadOwner.Address != "lead" || leadOwner.Session != owner.Owner.SessionID ||
		leadOwner.Instance != owner.Owner.InstanceID || leadOwner.WorkerSHA256 != inputdelivery.Digest(owner.Worker) {
		return false
	}
	if lead.recovered && len(owner.Members) != len(roster.Members) {
		return false
	}
	for i, member := range roster.Members {
		peer := room.Owners[i+1]
		if peer.Address != member.Selection.Address || peer.Session != member.Ready.SessionID {
			return false
		}
		if lead.recovered {
			current := owner.Members[i]
			if current.Worker.Member != peer.Address || current.Worker.AddID != member.AddID ||
				current.Worker.MemberIncarnation != member.Incarnation || current.Ready.Owner.SessionID != peer.Session ||
				current.Ready.Owner.InstanceID != peer.Instance || inputdelivery.Digest(current.Worker) != peer.WorkerSHA256 {
				return false
			}
		} else if peer.Instance != member.Ready.InstanceID || !messageDigestPattern.MatchString(peer.WorkerSHA256) {
			return false
		}
	}
	return true
}

func (landing *snajpagentRoomLanding) valid(room *teamruntime.SnajpagentIRCRoom) bool {
	if room == nil || room.Recovery == nil || landing.check == nil ||
		landing.epoch != room.Recovery.Epoch || landing.generation != room.Generation ||
		landing.previousGeneration != room.Recovery.PreviousGeneration {
		return false
	}
	switch room.Recovery.Desired {
	case teamruntime.SnajpagentRoomWithdrawn:
		return (room.State == "closing" || room.State == "revoked") && landing.phase == "withdrawn"
	case teamruntime.SnajpagentRoomDesired:
		if room.State == "enabled" {
			return landing.phase == "joining" || landing.phase == "ready"
		}
		return (room.State == "closing" || room.State == "revoked") && landing.phase == room.State
	}
	return false
}

// The selector supplies checkPair only for an explicitly qualified viewer,
// writer and reader combination. A nil selector keeps the strict legacy path.
func newSnajpagentRoomLandingServices(
	checkPair func(context.Context, session.BackendBinding) (bool, error),
	prove func(context.Context, *snajpagentHistoryLead, teamruntime.SnajpagentIRCRoom, supervisor.IRCWireRequest) (
		supervisor.IRCWireReply, func(context.Context) error, func(), error),
) *snajpagentRoomLandingServices {
	if checkPair == nil || prove == nil {
		return nil
	}
	return &snajpagentRoomLandingServices{
		load: func(ctx context.Context, store *teamruntime.Store, binding session.BackendBinding) (*teamruntime.SnajpagentRoster, error) {
			selected, err := checkPair(ctx, binding)
			if err != nil || !selected {
				return nil, err
			}
			roster, err := store.LoadSnajpagentRoomRecovery(binding.Slug)
			if err != nil {
				return nil, err
			}
			if roster.RoomIRC == nil || roster.RoomIRC.Recovery == nil {
				return nil, teamruntime.ErrSnajpagentTeamHeld
			}
			return &roster, nil
		},
		read: func(ctx context.Context, lead *snajpagentHistoryLead, roster teamruntime.SnajpagentRoster) (*snajpagentRoomLanding, error) {
			var checkRead func(context.Context) error
			var release func()
			proofCtx, cancel := context.WithTimeout(ctx, snajpagentTeamReadTimeout)
			defer cancel()
			epoch, err := admittedSnajpagentRoomLandingEpoch(ctx, roster, lead.custody.Supervisor,
				func(_ context.Context, request supervisor.IRCWireRequest) (supervisor.IRCWireReply, error) {
					reply, check, closeProof, err := prove(proofCtx, lead, *roster.RoomIRC, request)
					release = closeProof
					if err != nil || check == nil || proofCtx.Err() != nil {
						return supervisor.IRCWireReply{}, teamruntime.ErrSnajpagentTeamHeld
					}
					checkRead = check
					return reply, nil
				})
			if err != nil || epoch.Phase != "ready" {
				if release != nil {
					release()
				}
				release = nil
				if err != nil {
					return nil, err
				}
				checkRead = nil
			}
			return &snajpagentRoomLanding{
				epoch: epoch.Epoch, generation: epoch.Generation,
				previousGeneration: epoch.PreviousGeneration, phase: epoch.Phase, release: release,
				check: func(ctx context.Context) error {
					selected, err := checkPair(ctx, lead.binding)
					if err != nil || !selected {
						return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
					}
					if checkRead != nil {
						return checkRead(ctx)
					}
					return ctx.Err()
				},
			}, nil
		},
	}
}

// The lead already holds ordinary transition, runtime and Team reads. Select
// the private epoch only after completed retained custody passed the verifier.
func (s *Server) openSnajpagentRecoveredRoomLanding(ctx context.Context, lead *snajpagentHistoryLead) (*snajpagentRoomLandingServices, error) {
	installed := s.config.SnajpagentNew
	if !lead.recovered || !lead.teamHeld || lead.team == nil || installed == nil || installed.OpenRecoveryHistory == nil ||
		installed.OpenRecoveryIntervalReader == nil || installed.RecoveryWriterBoundaries == nil || installed.RecoveredAttachCLI == "" {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	scope := lead.audience.receipt
	load := newSnajpagentRoomLandingServices(func(ctx context.Context, binding session.BackendBinding) (bool, error) {
		if !reflect.DeepEqual(lead.binding, binding) {
			return false, teamruntime.ErrSnajpagentTeamHeld
		}
		return CheckSnajpagentRoomRecoveryPackage(ctx, lead.custody.Spec.Descriptor.AppStorePath, func(ctx context.Context) error {
			current, err := lead.reopen(ctx, scope)
			if err != nil || !reflect.DeepEqual(current, lead.custody) {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			app := current.Spec.Descriptor.AppStorePath
			if reader, err := installed.OpenRecoveryIntervalReader(ctx, app, filepath.Join(app, "bin", "snajpagent")); err != nil || reader == "" {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return ctx.Err()
		})
	}, s.proveSnajpagentRoomLanding)
	store, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return nil, err
	}
	lead.roomRoster, err = load.load(ctx, store, lead.binding)
	if err != nil || lead.roomRoster == nil {
		return nil, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	return load, nil
}

// Use the existing full status exchange and exact passive Room read. The
// landing already holds transition, runtime and Team reads. It neither enters
// a Team mutation nor obtains an input controller.
func (s *Server) proveSnajpagentRoomLanding(ctx context.Context, lead *snajpagentHistoryLead,
	room teamruntime.SnajpagentIRCRoom, request supervisor.IRCWireRequest,
) (_ supervisor.IRCWireReply, _ func(context.Context) error, _ func(), result error) {
	var zero supervisor.IRCWireReply
	custody := lead.custody
	host, err := hostcontroller.New(s.snajpagentHistory.services.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return zero, nil, nil, err
	}
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, custody)
	if err != nil {
		return zero, nil, nil, err
	}
	reply, err := host.ExchangeIRC(ctx, fresh, ready, custody.Spec.WorkspaceUID, request)
	if err != nil || reply.Request != request || reply.Outcome != "running" {
		return zero, nil, nil, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	pin, client, peer, err := ownerlaunch.ConnectRoomHistory(ctx, dotdir, executable, custody.Owner, fresh.ControlGroup)
	if err != nil {
		return zero, nil, nil, err
	}
	defer client.Close()
	defer func() {
		if result != nil {
			pin.Close()
		}
	}()
	if !client.SupportsPrivateIRC() {
		return zero, nil, nil, teamruntime.ErrSnajpagentTeamHeld
	}
	routes, err := snajpagentLiveIRCRoutes(ctx, client, room.Endpoint, custody.Spec.Worker)
	if err != nil {
		return zero, nil, nil, err
	}
	var selected sessionview.IRCObservation
	for _, route := range routes {
		if isSnajpagentRoomOperatorRoute(route, room.Endpoint) {
			if selected != (sessionview.IRCObservation{}) {
				return zero, nil, nil, teamruntime.ErrSnajpagentTeamHeld
			}
			selected = route
		}
	}
	if selected == (sessionview.IRCObservation{}) {
		return zero, nil, nil, teamruntime.ErrSnajpagentTeamHeld
	}
	state := pin.State
	cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	page, err := client.ReadIRC(ctx, selected, cut, 0)
	if err != nil || page.StreamReset {
		return zero, nil, nil, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	if err := peer(ctx); err != nil {
		return zero, nil, nil, err
	}
	return reply, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, snajpagentTeamReadTimeout)
		defer cancel()
		return pin.RecheckRoomPrefix(ctx, selected)
	}, pin.Close, nil
}

func (landing *snajpagentRoomLanding) setPage(data *pageData) {
	data.RoomLanding = &snajpagentRoomLandingAttributes{
		Epoch: landing.epoch, Generation: landing.generation,
		PreviousGeneration: landing.previousGeneration, Phase: landing.phase,
	}
	if landing.phase == "ready" {
		data.TeamIRCGeneration = landing.generation
		data.TeamIRCLookupGeneration = landing.generation
	}
	data.TeamIRCClosing = landing.phase == "closing"
}

// Compare independently admitted landings without carrying forward any Room
// transport capability. Only Room state and epoch-derived data are omitted.
func snajpagentRoomLandingContinuity(audience snajpagentHistoryAudience, data *pageData,
	binding session.BackendBinding, roster teamruntime.SnajpagentRoster,
) string {
	room := roster.RoomIRC
	roster.RoomIRC = nil
	normalized := *data
	normalized.TeamIRCGeneration = ""
	normalized.protectedTeamContinuity = inputdelivery.Digest([]any{
		roster, room.Endpoint, room.RosterRevision, room.SupervisorSHA256, room.Owners,
	})
	return inputdelivery.Digest([]any{
		"snajpagent-room-landing-continuity-v1",
		snajpagentLandingContinuity(audience, &normalized), binding,
		data.ConversationScope, data.TeamView, data.TeamExecutionAccess,
		data.ProtectedSendLookupRenewal, data.ProtectedDeliverySelection, data.ProtectedGoalObjectiveAuto,
		data.ForkInheritsSettings, data.ProtectedAttachWorkspace, data.ProtectedAttachCLI,
		data.LifecycleTargetID, data.PendingLifecycle, data.BaseURL,
	})
}
