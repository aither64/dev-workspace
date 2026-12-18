//go:build linux

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/google/uuid"
)

type snajpagentForkCapture struct {
	cohort  *snajpagentForkCohort
	rows    map[string][]ownerlaunch.ForkRoleRow
	goals   ownerlaunch.ForkGoals
	goalRev uint64
	check   func(context.Context) error
}

func (s *Server) newSnajpagentWholeForkReceipt(ctx context.Context, lead *snajpagentHistoryLead, op *SnajpagentTeamScope,
	capture snajpagentForkCapture, form snajpagentForkForm, destinationApp string,
) (snajpagentCreationReceipt, providerconfig.Config, error) {
	var zero snajpagentCreationReceipt
	scope := lead.audience.receipt
	slug, err := creationDestination(form.Name, form.CreationDate)
	if err != nil || slug == scope.Slug || lead.receipt.Request.Sensitive && !form.Sensitive || len(capture.cohort.seats) == 0 {
		return zero, providerconfig.Config{}, sessionlaunch.ErrConflict
	}
	request := lead.receipt.Request
	leadState := capture.cohort.seats[0].state
	if leadState.ServiceTier != "" || !qualifiedSnajpagentWholeForkMode(destinationApp, lead.receipt.Snajpagent) {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	selection := lead.selection
	if snajpagentCanSelectPrimary(lead.custody.Spec.Worker) || lead.custody.Spec.Worker.FixedPrimarySelection {
		if err := s.bindSnajpagentDeliverySelection(ctx, lead); err != nil {
			return zero, providerconfig.Config{}, err
		}
		selection, err = observedSnajpagentSelection(lead, leadState)
		if err != nil {
			return zero, providerconfig.Config{}, err
		}
	} else if selection.Provider != leadState.Provider || selection.Model != leadState.Model || selection.Effort != leadState.Effort {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	if op.Roster != nil && (form.Provider != "" || form.Model != "" || form.Effort != "") {
		return zero, providerconfig.Config{}, sessionlaunch.ErrConflict
	}
	request.HostProvider, request.Profile = selection.HostProvider, providerconfig.ProfileID(selection.Provider)
	request.Model, request.Effort = selection.Model, selection.Effort
	if form.Provider != "" {
		request.HostProvider = form.Provider
	}
	if form.Model != "" {
		request.Model = form.Model
	}
	if form.Effort != "" {
		request.Effort = form.Effort
	}
	request.Kind, request.Slug, request.Sensitive = "fork", slug, form.Sensitive
	request.PreparationID, request.PreparationDigest, request.InitialInput = "", "", snajpagentInitialInput{}
	if form.BrowserNotificationsEnabled != nil {
		request.BrowserNotificationsEnabled = form.BrowserNotificationsEnabled
	}
	if lead.custody.Spec.Worker.GoalPolicyV1 {
		if err := s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, leadState); err != nil {
			return zero, providerconfig.Config{}, err
		}
		request.AutomaticGoal = leadState.GoalPolicy.Enabled
	}
	if form.AutomaticGoals != nil {
		request.AutomaticGoal = *form.AutomaticGoals
	}
	if err := s.freezeSnajpagentForkTeam(&request, op, capture.cohort, selection.Provider); err != nil {
		return zero, providerconfig.Config{}, err
	}
	config, err := s.installedSnajpagentSelection(request)
	if err != nil || config.Primary.Profile != providerconfig.ProfileID(selection.Provider) {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	epoch, err := session.CompletedRemovalHistory(scope.Workspace, slug, scope.UserStateRoot)
	if err != nil {
		return zero, providerconfig.Config{}, err
	}
	var random [112]byte
	if _, err := rand.Read(random[:]); err != nil {
		return zero, providerconfig.Config{}, err
	}
	var native [3]string
	for i := range native {
		id, err := uuid.NewRandom()
		if err != nil {
			return zero, providerconfig.Config{}, err
		}
		native[i] = id.String()
	}
	identity := lead.receipt.Snajpagent
	identity.SessionIncarnation, identity.LeadIncarnation = hex.EncodeToString(random[32:64]), hex.EncodeToString(random[64:96])
	identity.HostInstanceID, identity.HostRequestID, identity.WorkerRequestID = native[0], native[1], native[2]
	identity.GoalPolicyV1 = s.snajpagentGoalLaunchQualified()
	if lead.custody.Spec.Worker.GoalPolicyV1 && !identity.GoalPolicyV1 {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	ini, err := prepareSnajpagentLeadConfig(config, identity, s.config.SnajpagentNew.providerMenu(identity))
	if err != nil {
		return zero, providerconfig.Config{}, err
	}
	identity.ConfigDigest = planDigest(string(ini))
	fork := &snajpagentWholeForkRequest{
		SourceSlug: scope.Slug, SourceReceiptID: lead.receipt.ReceiptID, SourceReceiptSHA256: lead.audience.receiptSHA256,
		SourceDeletionHistorySHA256: lead.audience.deletionEpoch, SourceSessionIncarnation: lead.binding.SessionIncarnation,
		SourceBindingRevision: lead.binding.Revision, SourceBindingSHA256: inputdelivery.Digest(lead.binding),
		SourceApp: lead.custody.Spec.Descriptor.AppStorePath, SourceSensitive: lead.audience.sensitive, DestinationApp: destinationApp,
	}
	if op.Roster != nil {
		fork.SourceRosterSHA256 = inputdelivery.Digest(*op.Roster)
	}
	addresses := []string{"lead"}
	if request.Team != nil {
		addresses = request.Team.addresses()
	}
	seats := make(map[string]snajpagentForkSeat, len(capture.cohort.seats))
	for _, seat := range capture.cohort.seats {
		seats[seat.ref.Member] = seat
	}
	operation := hex.EncodeToString(random[96:112])
	for _, address := range addresses {
		seat, ok := seats[address]
		rows, present := capture.rows[address]
		if !ok || !present {
			return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
		}
		child, err := uuid.NewRandom()
		if err != nil {
			return zero, providerconfig.Config{}, err
		}
		seed := ownerlaunch.ForkRoleSeed{Address: address, Child: hex.EncodeToString(child[:]), Source: seat.ref.NativeID,
			Watermark: ownerlaunch.ForkWatermark{Sequence: seat.state.Sequence, End: seat.state.End, SHA256: seat.state.SHA256},
			Operation: operation, Rows: rows}
		worker := seat.member.WorkerRef
		if address == "lead" {
			seed.Goals, seed.GoalSetRevision = capture.goals, capture.goalRev
			worker = lead.custody.Worker
		}
		ref, err := seed.Ref()
		if err != nil {
			return zero, providerconfig.Config{}, err
		}
		fork.Roles = append(fork.Roles, snajpagentWholeForkRole{SourceOwner: seat.owner, SourceIncarnation: seat.ref.Incarnation,
			SourceWorkerSHA256: inputdelivery.Digest(worker), SourceSettingsSHA256: inputdelivery.Digest(seat.state),
			SourceInitialSequence: seat.initial.Sequence, SourceInitialRequest: seat.initial.RequestID, SourceStartup: seat.startup,
			Ref: ref, Seed: seed})
	}
	request.WholeFork = fork
	receipt := snajpagentCreationReceipt{Schema: snajpagentWholeForkReceiptSchema, WorkspaceName: scope.WorkspaceName,
		Workspace: scope.Workspace, ReceiptID: hex.EncodeToString(random[:32]), DeletionHistorySHA256: epoch,
		AcceptedAt: time.Now().UTC().Format(time.RFC3339Nano), Request: request, Snajpagent: identity}
	if _, err := receipt.encode(); err != nil {
		return zero, providerconfig.Config{}, err
	}
	spec := newSnajpagentLaunchSpec(receipt, snajpagentNewRuntime{AppStorePath: destinationApp})
	if !spec.Worker.ValidForkRole() {
		return zero, providerconfig.Config{}, sessionlaunch.ErrHeld
	}
	return receipt, config, nil
}

func (s *Server) freezeSnajpagentForkTeam(request *snajpagentNewRequest, op *SnajpagentTeamScope,
	cohort *snajpagentForkCohort, provider string,
) error {
	if op.Roster == nil && request.Team == nil {
		return nil
	}
	if op.Roster == nil || request.Team == nil || len(op.Roster.Members)+1 != len(cohort.seats) {
		return sessionlaunch.ErrHeld
	}
	preset := request.Team.Preset
	preset.LeadModel, preset.LeadEffort = request.Model, request.Effort
	preset.Members, preset.Roles = nil, []string{"lead"}
	seats := make(map[string]snajpagentForkSeat, len(cohort.seats))
	for _, seat := range cohort.seats {
		seats[seat.ref.Member] = seat
	}
	for _, row := range op.Roster.Members {
		member := row.Selection
		seat, ok := seats[member.Address]
		if !ok || seat.state.Provider != provider || seat.state.ServiceTier != "" {
			return sessionlaunch.ErrHeld
		}
		member.Model, member.Effort = seat.state.Model, seat.state.Effort
		preset.Roles = append(preset.Roles, member.Address)
		preset.Members = append(preset.Members, member)
	}
	team, err := freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		return err
	}
	request.Team = team
	return nil
}
