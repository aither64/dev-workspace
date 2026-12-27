//go:build linux

package web

import (
	"context"
	"errors"
	"path/filepath"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func validTeamConfigure(r teamRequestBody) bool {
	return r.Address != "" && r.Address != "lead" && r.Model != "" && r.Effort != "" &&
		(r.MemberScope == "") == (r.SettingsRevision == "") && r.modelProvided && r.effortProvided && !r.settingsNull && r.IRC == nil && !r.ConfirmIRC &&
		r.Preset == "" && r.Role == "" && r.To == "" && r.From == "" && r.Message == "" && r.MessageID == ""
}

func teamWorkerProvider(worker supervisor.WorkerRequest) string {
	if worker.NativeDirect {
		return string(providerconfig.Subscription)
	}
	return string(providerconfig.Gateway)
}

func teamWorkerSelectable(app string, worker supervisor.WorkerRequest, member teamruntime.SnajpagentRosterMember) bool {
	if member.Ready == nil || member.Ready.Startup == nil || !worker.FixedPrimarySelection ||
		(!worker.NativeTeamFallback && !worker.NativeDirect) {
		return false
	}
	return peerSelectionSupported(app)
}

func peerSelectionSupported(app string) bool {
	ok, err := supervisor.ReadPeerSelectionMarker(app)
	return ok && err == nil
}

func (installed *SnajpagentNewServices) teamMenu(app string, receipt snajpagentCreationReceipt) *providerconfig.LaunchMenu {
	menu := installed.receiptMenu(receipt)
	if receipt.Request.Team == nil {
		return menu
	}
	rows, err := supervisor.ReadTeamModels(app)
	if err != nil {
		return nil
	}
	return rows.Menu(menu)
}

func teamWorkerModels(menu *providerconfig.LaunchMenu, provider string) []teamWorkerModel {
	if menu == nil || menu.Validate() != nil {
		return nil
	}
	var models []teamWorkerModel
	for _, profile := range menu.Profiles {
		if string(profile.Native) != provider {
			continue
		}
		for _, row := range profile.Models {
			efforts := row.Efforts
			if profile.Native == providerconfig.Subscription {
				// Direct dispatch also uses the gateway profile for private work.
				efforts = nil
				for _, gateway := range menu.Profiles[0].Models {
					if gateway.ID == row.ID {
						for _, effort := range row.Efforts {
							if slices.Contains(gateway.Efforts, effort) {
								efforts = append(efforts, effort)
							}
						}
					}
				}
			}
			if len(efforts) > 0 {
				models = append(models, teamWorkerModel{row.ID, efforts})
			}
		}
	}
	return models
}

func teamWorkerAllows(models []teamWorkerModel, model, effort string) bool {
	return slices.ContainsFunc(models, func(row teamWorkerModel) bool {
		return row.Model == model && slices.Contains(row.Efforts, effort)
	})
}

var (
	errTeamWorkerUnavailable = errors.New("Could not verify this worker’s settings. Refresh the team and try again.")
	errTeamWorkerUnconfirmed = errors.New("Change unconfirmed. Check the worker’s current settings before retrying.")
	errTeamWorkerBusy        = errors.New("The worker is busy. Try again when it’s idle.")
)

// Keep the roster and creation receipt as launch evidence. Only a verified
// live owner can describe the current pair after a selection.
func (s *Server) teamWorkerSettings(ctx context.Context, op *SnajpagentTeamScope) []teamWorkerSettings {
	members := op.Roster.Members
	worker := op.Custody.Spec.Worker
	provider := teamWorkerProvider(worker)
	settings := make([]teamWorkerSettings, len(members))
	live := false
	for i, m := range members {
		if teamWorkerSelectable(op.config.PackageRoot, worker, m) {
			live = true
			continue
		}
		settings[i] = teamWorkerSettings{Provider: provider, Model: m.Selection.Model, Effort: m.Selection.Effort}
	}
	if live {
		// Reuse Team's bounded parallel owner samples, without history reads.
		s.observeSnajpagentTeamActivity(ctx, op, len(members), func(i int) string {
			if members[i].Ready == nil {
				return ""
			}
			return members[i].Selection.Address
		}, func(i int, _ backend.ActivitySnapshot, _ ownerlaunch.Owner, state sessionview.State, ready *teamruntime.SnajpagentReadyMember) {
			if ready != nil && ready.Startup != nil && state.Startup == *ready.Startup && state.Provider == provider {
				settings[i] = teamWorkerSettings{Provider: provider, Model: state.Model, Effort: state.Effort}
			}
		})
	}
	return settings
}

func (s *Server) configureTeamWorker(ctx context.Context, op *SnajpagentTeamScope, r teamRequestBody, check func(context.Context) error) (teamWorkerSettings, error) {
	member, ok := op.member(r.Address)
	if !ok || member.Ready == nil {
		return teamWorkerSettings{}, errors.New("Choose a ready team member.")
	}
	if !teamWorkerSelectable(op.config.PackageRoot, op.Custody.Spec.Worker, member) {
		return teamWorkerSettings{}, errors.New("This worker needs a newer runtime to change models.")
	}

	var zero teamWorkerSettings
	retained, err := openAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admitReceipt)
	if err != nil {
		return zero, errTeamWorkerUnavailable
	}
	defer retained.directory.Close()
	receipt := retained.receipt
	if receipt.Request.Team == nil || !matchesSnajpagentFullLifecycleRoster(receipt, *op.Roster) ||
		!s.snajpagentNewTeamRouteAvailable(ctx, receipt.Snajpagent) {
		return zero, errTeamWorkerUnavailable
	}
	provider := teamWorkerProvider(op.Custody.Spec.Worker)
	models := teamWorkerModels(s.config.SnajpagentNew.teamMenu(op.config.PackageRoot, receipt), provider)
	if !teamWorkerAllows(models, r.Model, r.Effort) {
		return zero, errors.New("That model and reasoning effort are unavailable on this worker’s provider.")
	}
	proof, err := op.VerifyReadyMember(ctx, member.Selection.Address, s.config.SnajpagentNew.HostHelper)
	if err != nil || proof.Startup == nil || *proof.Startup != *member.Ready.Startup || check(ctx) != nil {
		return zero, errTeamWorkerUnavailable
	}
	client, peer, err := ownerlaunch.ConnectView(ctx, proof.Caller.Identity.Directory, filepath.Join(op.config.PackageRoot, "bin", "snajpagent"), proof.Worker.Owner, op.Custody.Supervisor.ControlGroup)
	if err != nil {
		return zero, errTeamWorkerUnavailable
	}
	defer client.Close()
	verify := func(ctx context.Context) error { return errors.Join(check(ctx), peer(ctx)) }
	state, err := client.NextState(ctx)
	if err != nil || state.Startup != *proof.Startup || state.Provider != provider || state.SettingsRevision == "" ||
		!teamWorkerAllows(models, state.Model, state.Effort) || verify(ctx) != nil {
		return zero, errTeamWorkerUnavailable
	}
	settings := teamWorkerSettings{Provider: provider, Model: state.Model, Effort: state.Effort, Revision: state.SettingsRevision}
	if r.SettingsRevision != "" && (state.SettingsRevision != r.SettingsRevision || r.MemberScope != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID)) {
		return zero, errors.New("The worker’s settings changed. Reopen settings and try again.")
	}
	if state.Active || state.ActiveTurnID != "" {
		return zero, errTeamWorkerBusy
	}
	if settings.Model == r.Model && settings.Effort == r.Effort {
		return settings, nil
	}
	id, err := snajpagentGoalRequestID()
	if err != nil {
		return zero, errTeamWorkerUnavailable
	}
	request := sessionview.SelectPrimaryRequest{Owner: client.Identity(), RequestID: id, ExpectedSettingsRevision: state.SettingsRevision,
		Target: sessionview.PrimarySettings{Provider: provider, Model: r.Model, Effort: r.Effort}}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		return zero, errTeamWorkerBusy
	}
	if verify(ctx) != nil {
		return zero, errTeamWorkerUnavailable
	}
	result, err := client.SelectPrimary(ctx, controller, request)
	if err == nil && result.Status == sessionview.Pending && verify(ctx) == nil {
		result, err = client.AwaitSelectPrimaryReceipt(ctx, request)
	}
	if err != nil || verify(ctx) != nil {
		return zero, errTeamWorkerUnconfirmed
	}
	if result.Status == sessionview.Rejected {
		return zero, errors.New("The worker declined the change. Check that it’s idle and refresh its settings.")
	}
	if result.Status != sessionview.Committed || result.Applied != request.Target {
		return zero, errTeamWorkerUnconfirmed
	}
	for state.Sequence < result.Boundary.Sequence {
		state, err = client.NextState(ctx)
		if err != nil {
			return zero, errTeamWorkerUnconfirmed
		}
	}
	if state.Startup != *proof.Startup || state.Provider != provider || state.Model != r.Model || state.Effort != r.Effort ||
		state.SettingsRevision != result.SettingsRevision || verify(ctx) != nil {
		return zero, errTeamWorkerUnconfirmed
	}
	settings.Model, settings.Effort, settings.Revision = state.Model, state.Effort, state.SettingsRevision
	return settings, nil
}
