//go:build linux

package web

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// Existing supervisors verify only the original preset and cannot attach a
// new writer to a running room. Never reserve a slot they cannot start.
func canGrowRoom(lead supervisor.WorkerRequest, app string, receipt snajpagentCreationReceipt, roster *teamruntime.SnajpagentRoster) bool {
	if receipt.Request.Kind != "new" || receipt.Request.Team == nil || receipt.Request.WholeFork != nil ||
		roster == nil || roster.RoomIRC == nil || roster.RoomIRC.State != "enabled" ||
		!lead.FixedPrimarySelection || !(lead.NativeTeamFallback || lead.NativeDirect) {
		return false
	}
	if lead.Action == supervisor.WorkerResume && !lead.ManagedResume.IsZero() && lead.ManagedResume.RecoveryOperation == "" {
		ok, err := supervisor.ReadResumedTeamAdditionMarker(app)
		return ok && err == nil
	}
	if lead.Action != supervisor.WorkerStart || !lead.ManagedResume.IsZero() {
		return false
	}
	ok, err := supervisor.ReadTeamAdditionMarker(app)
	return ok && err == nil
}

// Keep the launch receipt and its original host context immutable. The
// ordered Add/Ready log is authoritative for subsequent members.
func (team *snajpagentNewTeam) withRoster(r *teamruntime.SnajpagentRoster) (*snajpagentNewTeam, error) {
	if team == nil || r == nil || len(team.AddIDs) == 0 || len(team.Preset.Members) != len(team.AddIDs) || len(r.Members) < len(team.AddIDs) {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	next := *team
	for i, m := range r.Members {
		if i < len(team.AddIDs) {
			if m.Selection != team.Preset.Members[i] || m.AddID != team.AddIDs[i] {
				return nil, teamruntime.ErrSnajpagentTeamHeld
			}
			continue
		}
		if r.RoomIRC == nil || m.CatalogDigest != team.Preset.CatalogDigest || m.PriorRosterRevision != 2*uint64(i) ||
			m.ExecutionAccess != "full_access" || !snajpagentFullIRCAddress.MatchString(m.Selection.Address) || m.HostContextSHA256 == "" ||
			m.PackageRoot != r.Members[0].PackageRoot || m.PriorBindingRevision != m.PriorRosterRevision+3 {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		grant := inputdelivery.Digest([]any{"snajpagent-irc-peer-v2", r.Scope(), r.RootCreationID, m.AddID, m.Selection, m.PriorRosterRevision, m.PriorBindingRevision, m.CatalogDigest, m.PackageRoot, m.HostContextSHA256})
		if m.GrantDigest != grant || m.Incarnation != inputdelivery.Digest([]string{"snajpagent-member-v1", grant}) {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		if i == len(team.AddIDs) {
			next.Preset.Members = slices.Clone(team.Preset.Members)
			next.AddIDs = slices.Clone(team.AddIDs)
		}
		next.Preset.Members = append(next.Preset.Members, m.Selection)
		next.AddIDs = append(next.AddIDs, m.AddID)
	}
	return &next, nil
}

func (s *Server) fullTeamAddition(op *SnajpagentTeamScope, receipt snajpagentCreationReceipt, request teamRequestBody) (teamruntime.MemberSpec, error) {
	var zero teamruntime.MemberSpec
	if !canGrowRoom(op.Custody.Spec.Worker, op.config.PackageRoot, receipt, op.Roster) ||
		!validSnajpagentAdd(request) || op.config.Catalog == nil || receipt.Request.Team.Preset.CatalogDigest != op.config.Catalog.CatalogDigest {
		return zero, teamruntime.ErrSnajpagentTeamPolicy
	}
	team, err := receipt.Request.Team.withRoster(op.Roster)
	if err != nil {
		return zero, err
	}
	resolved, err := teamruntime.ResolveRole(op.config.Catalog, team.Preset.ID, request.Role, true)
	if err != nil || resolved.Instructions == "" {
		return zero, teamruntime.ErrSnajpagentTeamPolicy
	}
	spec := teamruntime.MemberSpec{Role: request.Role, Model: resolved.Model, Effort: resolved.Effort, Behavior: resolved.Behavior, Purpose: resolved.Purpose, Access: resolved.Access, Instructions: resolved.Instructions}
	if request.modelProvided {
		spec.Model, spec.Effort = request.Model, request.Effort
	}
	menu := s.config.SnajpagentNew.teamMenu(op.config.PackageRoot, receipt)
	if !teamWorkerAllows(teamWorkerModels(menu, teamWorkerProvider(op.Custody.Spec.Worker)), spec.Model, spec.Effort) {
		return zero, teamruntime.ErrSnajpagentTeamPolicy
	}
	var index uint64
	for i, m := range op.Roster.Members {
		if m.AddID == request.MessageID {
			spec.Address = m.Selection.Address
			if i < len(receipt.Request.Team.AddIDs) || m.Selection != spec {
				return zero, teamruntime.ErrSnajpagentTeamConflict
			}
			return spec, nil
		}
		if m.Ready == nil {
			return zero, teamruntime.ErrSnajpagentTeamHeld
		}
		if m.Selection.Role == spec.Role {
			index = max(index, m.Index+1)
		}
	}
	// The preset describes the initial seats. The catalog reserves the
	// capacity of the largest supported Full team for later additions.
	spec.Address = spec.Role + strconv.FormatUint(index, 10)
	if len(op.Roster.Members) >= sessionlaunch.MaxRoomPeers || !snajpagentFullIRCAddress.MatchString(spec.Address) {
		return zero, teamruntime.ErrSnajpagentTeamPolicy
	}
	return spec, nil
}

func validSnajpagentAdd(r teamRequestBody) bool {
	return r.Action == "add" && r.Preset == "" && r.Address == "" && r.To == "" && r.Message == "" &&
		(r.From == "" || r.From == "lead") && !r.settingsNull && len(r.MessageID) == 36 && queueClientMessageIDPattern.MatchString(r.MessageID) &&
		r.modelProvided == r.effortProvided && r.IRC == nil && !r.ConfirmIRC && r.MemberScope == "" && r.SettingsRevision == ""
}

// Only the UUID that reserved a seat may resume it. A different Add must
// have observed a running room at exactly the revision it is extending.
type roomAddition struct {
	request          teamRequestBody
	observedRevision uint64
}

func (a roomAddition) admits(r *teamruntime.SnajpagentRoster) bool {
	for _, m := range r.Members {
		if m.AddID == a.request.MessageID {
			return true
		}
	}
	return a.observedRevision != 0 && a.observedRevision == r.Revision
}

func (s *Server) addRoomPeer(ctx context.Context, op *SnajpagentTeamScope, r teamRequestBody) error {
	config := op.config
	receipt, _, err := readSnajpagentLifecycleReceipt(config.Scope)
	if err != nil || receipt.ReceiptID != op.Custody.Spec.ReceiptID {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	member, err := s.fullTeamAddition(op, receipt, r)
	if err != nil {
		return err
	}
	if err = errors.Join(op.Check(ctx), op.Close(ctx)); err != nil {
		return err
	}
	addition := roomAddition{request: r}
	if !addition.admits(op.Roster) {
		if err := exchangeSnajpagentIRCRoom(ctx, config, s.config.SnajpagentNew.HostHelper, op.Custody, *op.Roster.RoomIRC, true); err != nil {
			return err
		}
		addition.observedRevision = op.Roster.Revision
	}
	if err = s.startRoomPeer(ctx, config, member, r.MessageID, &addition); err != nil {
		return err
	}
	current, err := OpenSnajpagentTeamScope(ctx, config, true, true, "", nil)
	if err != nil {
		return err
	}
	defer current.Close(ctx)
	peer, ok := current.member(member.Address)
	if !ok || peer.Ready == nil || peer.AddID != r.MessageID || peer.Selection != member || current.Roster.RoomIRC == nil ||
		current.Custody.Supervisor != op.Custody.Supervisor || current.Check(ctx) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	room, lead := *current.Roster.RoomIRC, current.Custody
	if err = current.Close(ctx); err != nil {
		return err
	}
	host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	fresh, ready, _, err := observeSnajpagentHistoryOwner(ctx, host, lead)
	if err != nil {
		return err
	}
	reply, err := host.ExchangeIRC(ctx, fresh, ready, lead.Spec.WorkspaceUID, supervisor.IRCWireRequest{Version: 2, Operation: supervisor.IRCRoomAttach, Host: ready.WorkerHost(), Member: member.Address, Generation: room.Generation})
	if err != nil || reply.Outcome != "attached" {
		return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	return exchangeObservedSnajpagentIRCRoom(ctx, host, lead, fresh, ready, room, true)
}
