//go:build linux

package web

import (
	"context"
	"errors"
	"os"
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
	key := memberSettingsKey(op.config.Scope.Slug, r.Address)
	lock := s.snajpagentHistory.settingsLock(key)
	lock.Lock()
	defer lock.Unlock()
	return s.applyMemberChange(ctx, op, r, check, nil)
}

func (s *Server) applyMemberChange(ctx context.Context, op *SnajpagentTeamScope, r teamRequestBody, check func(context.Context) error, retry *memberChange) (teamWorkerSettings, error) {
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
	return s.selectMemberSettings(ctx, op, member, r, retry, state, client, verify)
}

type memberSelectionClient interface {
	Identity() sessionview.Identity
	AcquireController(context.Context) (sessionview.Controller, error)
	NextState(context.Context) (sessionview.State, error)
	SelectPrimary(context.Context, sessionview.Controller, sessionview.SelectPrimaryRequest) (sessionview.SelectPrimaryReceipt, error)
	AwaitSelectPrimaryReceipt(context.Context, sessionview.SelectPrimaryRequest) (sessionview.SelectPrimaryReceipt, error)
	LookupSelectPrimaryReceipt(context.Context, sessionview.SelectPrimaryRequest) (sessionview.SelectPrimaryReceipt, error)
}

func (s *Server) selectMemberSettings(ctx context.Context, op *SnajpagentTeamScope, member teamruntime.SnajpagentRosterMember, r teamRequestBody, retry *memberChange, state sessionview.State, client memberSelectionClient, verify func(context.Context) error) (teamWorkerSettings, error) {
	var zero teamWorkerSettings
	provider := state.Provider
	settings := memberSettings(state)
	if r.MemberScope != "" && r.MemberScope != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
		return zero, errMemberChanged
	}
	revisionMatches := r.SettingsRevision == "" || r.SettingsRevision == settings.Revision || r.SettingsRevision == state.SettingsRevision
	key := memberSettingsKey(op.Roster.Slug, r.Address)
	if retry == nil {
		var existing memberChange
		if err := s.loadThreadRecord(memberSettingsWait, key, &existing); err == nil {
			if existing.matches(op, member) && existing.Unconfirmed {
				// A deliberate Save after observing the uncertain result supersedes
				// it. An old dialog or replay of the previous POST cannot do so.
				revisionMatches = r.SettingsRevision == existing.reviewRevision(settings)
				if !revisionMatches {
					return zero, errTeamWorkerUnconfirmed
				}
			} else if existing.matches(op, member) {
				if existing.Target.Model != r.Model || existing.Target.Effort != r.Effort {
					return zero, errors.New("A settings change is already pending for this worker.")
				}
				settings.Pending = &existing.Target
				return settings, nil
			}
			if os.Remove(s.threadRecordPath(memberSettingsWait, key)) != nil {
				return zero, errTeamWorkerUnavailable
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return zero, errTeamWorkerUnavailable
		}
	}
	wait := func(idle bool) (teamWorkerSettings, error) {
		if r.MemberScope == "" {
			return zero, errTeamWorkerBusy
		}
		pending := newMemberChange(op, member, settings, r)
		pending.WaitIdle = idle
		if retry != nil {
			pending.ID = retry.ID
		}
		if verify(ctx) != nil || s.saveThreadRecord(memberSettingsWait, key, pending) != nil {
			return zero, errTeamWorkerUnavailable
		}
		if retry == nil {
			s.watchMemberSettings(pending)
		}
		settings.Pending = &pending.Target
		return settings, nil
	}
	if retry != nil && retry.Attempt != nil {
		result, err := client.LookupSelectPrimaryReceipt(ctx, *retry.Attempt)
		if err != nil || result.Request != *retry.Attempt || verify(ctx) != nil {
			return zero, errTeamWorkerUnavailable
		}
		if result.Status == sessionview.Pending {
			return zero, errTeamWorkerUnavailable
		}
		if result.Status == sessionview.Committed && result.Applied == retry.Attempt.Target {
			return settings, nil
		}
		if result.Status == sessionview.Rejected && !revisionMatches {
			return zero, errMemberChanged
		}
		if result.Status == sessionview.Rejected && retryableMemberRefusal(result.Detail) {
			return wait(result.Detail != "stale primary settings observation")
		}
		return zero, errTeamWorkerUnconfirmed
	}
	if !revisionMatches {
		return zero, errMemberChanged
	}
	if retry != nil && retry.WaitIdle && (state.Active || state.ActiveTurnID != "") {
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
	if errors.Is(err, sessionview.ErrControllerBusy) {
		return wait(false)
	}
	if err != nil {
		return zero, errTeamWorkerUnavailable
	}
	if verify(ctx) != nil {
		return zero, errTeamWorkerUnavailable
	}
	if retry != nil {
		retry.Attempt = &request
		if s.saveThreadRecord(memberSettingsWait, key, retry) != nil {
			return zero, errTeamWorkerUnavailable
		}
	}
	result, err := client.SelectPrimary(ctx, controller, request)
	if err == nil && result.Status == sessionview.Pending && verify(ctx) == nil {
		result, err = client.AwaitSelectPrimaryReceipt(ctx, request)
	}
	if err != nil || verify(ctx) != nil {
		// The watcher will look up the saved attempt on the same owner.
		if retry != nil {
			return zero, errTeamWorkerUnavailable
		}
		return zero, errTeamWorkerUnconfirmed
	}
	if result.Status == sessionview.Rejected {
		if retryableMemberRefusal(result.Detail) {
			return wait(result.Detail != "stale primary settings observation")
		}
		return zero, errors.New("The worker declined the settings change.")
	}
	if result.Status != sessionview.Committed || result.Applied != request.Target {
		return zero, errTeamWorkerUnconfirmed
	}
	// A verified commit finishes a background change. Its next activity
	// sample supplies the display, even if the viewer stops right now.
	if retry != nil {
		return retry.Target, nil
	}
	for state.Sequence < result.Boundary.Sequence {
		state, err = client.NextState(ctx)
		if err != nil {
			return zero, errTeamWorkerUnconfirmed
		}
	}
	if state.Startup != *member.Ready.Startup || state.Provider != provider || state.Model != r.Model || state.Effort != r.Effort ||
		(state.Sequence == result.Boundary.Sequence && state.SettingsRevision != result.SettingsRevision) || verify(ctx) != nil {
		return zero, errTeamWorkerUnconfirmed
	}
	return memberSettings(state), nil
}
