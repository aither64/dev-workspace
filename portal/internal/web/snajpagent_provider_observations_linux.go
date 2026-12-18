package web

import (
	"context"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func snajpagentProviderObservations(ctx context.Context, installed *SnajpagentNewServices,
	menu providerconfig.LaunchMenu, originalEffort string, state sessionview.State, check func(context.Context) error,
) (*backend.WorkerProviderObservations, error) {
	if installed == nil || check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	gateway := menu.Profiles[0]
	readiness := "key_unavailable"
	if snajpagentGatewayKeyReadable(gateway.KeyFile) {
		readiness = "key_readable"
	}
	result := &backend.WorkerProviderObservations{
		Profiles: []backend.WorkerProviderProfileObservation{{ProviderID: gateway.HostProvider, State: readiness}},
	}
	if menu.Fallback != nil {
		fallback := menu.Fallback
		effort := fallback.Model.Effort
		if menu.FallbackOriginalEffort {
			if originalEffort == "" {
				return nil, sessionlaunch.ErrHeld
			}
			effort = originalEffort
		}
		result.Fallback = &backend.WorkerProviderFallbackObservation{
			ProviderID: menu.Profiles[1].HostProvider, Model: fallback.Model.ID,
			ReasoningEffort: effort, Daybreak: fallback.Daybreak,
		}
	}
	if len(menu.Profiles) == 2 && installed.CheckSubscriptionEnrollment != nil && state.AuthDirectory.Inode != 0 {
		value, err := snajpagentWriterEnrollment(ctx, installed, state, check)
		if err != nil {
			return nil, err
		}
		if value != "" {
			result.Profiles = append(result.Profiles, backend.WorkerProviderProfileObservation{
				ProviderID: menu.Profiles[1].HostProvider, State: string(value),
			})
		}
	}
	route := state.LastCompleted
	for _, profile := range menu.Profiles {
		if string(profile.Native) != route.Provider {
			continue
		}
		if slices.ContainsFunc(profile.Models, func(model providerconfig.LaunchModel) bool {
			return model.ID == route.Model && slices.Contains(model.Efforts, route.Effort)
		}) && (!route.Fallback || result.Fallback != nil && result.Fallback.ProviderID == profile.HostProvider &&
			result.Fallback.Model == route.Model && result.Fallback.ReasoningEffort == route.Effort) {
			result.LastCompleted = &backend.WorkerProviderCompletedRoute{
				ProviderID: profile.HostProvider, Model: route.Model, ReasoningEffort: route.Effort, Fallback: route.Fallback,
			}
		}
		break
	}
	status := state.FallbackDaybreak
	if result.Fallback != nil && result.Fallback.Daybreak && status.Status != "" &&
		(status.Status != "accepted" || result.LastCompleted != nil && route.Fallback &&
			route.Turn == status.Turn && route.Response == status.Response) {
		result.FallbackStatus = &backend.WorkerProviderFallbackStatus{Status: status.Status}
		if status.Program != "" {
			result.FallbackStatus.Program = &status.Program
		}
	}
	if check(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	return result, nil
}

func snajpagentWriterEnrollment(ctx context.Context, installed *SnajpagentNewServices, state sessionview.State,
	check func(context.Context) error,
) (EnrollmentState, error) {
	if installed == nil || installed.CheckSubscriptionEnrollment == nil || state.AuthDirectory.Inode == 0 {
		return "", nil
	}
	matches := func() bool {
		return ownerlaunch.MatchesManagedAuthDirectory(installed.AuthDirectory, state.AuthDirectory)
	}
	if check(ctx) != nil || !matches() {
		return "", sessionlaunch.ErrHeld
	}
	value, err := installed.CheckSubscriptionEnrollment(ctx)
	if check(ctx) != nil || !matches() {
		return "", sessionlaunch.ErrHeld
	}
	switch value {
	case EnrollmentValid, EnrollmentAbsent, EnrollmentExpired, EnrollmentRefreshDue, EnrollmentUnknown:
		if err == nil {
			return value, nil
		}
	}
	return "", nil
}
