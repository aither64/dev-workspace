package web

import (
	"context"
	"errors"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

var errPreparationDaybreakPreset = errors.New("The Daybreak preset is unavailable for this selection. Check the provider and team settings.")

func validDaybreakPresetInput(input preparationInput) bool {
	model := input.DaybreakPreset
	inheritedCodex := input.Backend == "" && input.Provider == ""
	return input.Daybreak && (input.Provider == "openai" || inheritedCodex) &&
		(!teamruntime.IsBluePreset(model) || input.Backend == "" || input.Backend == snajpagentNewBackend && teamruntime.ValidDirectPreset(model)) &&
		model != "" && len(model) <= 128 && strings.TrimSpace(model) == model &&
		validateCreationSettingValue(model) == nil
}

func (s *Server) codexDaybreakStartingPolicy() (teamruntime.DaybreakStartingPolicy, error) {
	root := s.config.CodexDaybreakPolicyRoot
	if root == "" {
		root = s.config.PackageRoot
	}
	return teamruntime.LoadDaybreakStartingPolicy(root)
}

// A paired Start helper runs from the selected primary. Its immutable
// policy owns direct selection. Older primaries inherit the original runtime.
func (s *Server) directDaybreakStartingPolicy() (teamruntime.DaybreakStartingPolicy, error) {
	if installed := s.config.SnajpagentNew; installed != nil && installed.PairedWriter != nil {
		policy, err := teamruntime.LoadDaybreakStartingPolicy(installed.PairedWriter.PackageRoot)
		if err != nil || policy.Schema == 3 {
			return policy, err
		}
	}
	return teamruntime.LoadDaybreakStartingPolicy(s.config.PackageRoot)
}

func (s *Server) requireDaybreakStartingPreset(input preparationInput) error {
	if !validDaybreakPresetInput(input) {
		return errPreparationDaybreakPreset
	}
	var selected string
	if input.Backend == "" {
		if policy, err := s.codexDaybreakStartingPolicy(); err == nil && policy.OffersBlue() {
			selected = policy.CodexPolicy
		}
		catalog, state, err := s.providerState()
		if err != nil || input.Provider == "" && state.Active != "openai" {
			return errPreparationDaybreakPreset
		}
		subscription, err := catalog.Find("openai")
		if err != nil || subscription.Kind != "subscription" {
			return errPreparationDaybreakPreset
		}
	}
	if selected == "" {
		policy, err := teamruntime.LoadDaybreakStartingPolicy(s.config.PackageRoot)
		selected = policy.Model
		if input.Backend == snajpagentNewBackend {
			policy, err = s.directDaybreakStartingPolicy()
			selected = policy.DirectPreset()
		}
		if err != nil {
			return errPreparationDaybreakPreset
		}
	}
	if selected != input.DaybreakPreset {
		return errPreparationDaybreakPreset
	}
	return nil
}

// A marked preparation owns the subscription requirement until creation is
// settled. The submitted provider and both durable creation formats remain
// inherited; the CLI independently checks this requirement under admission.
func (s *Server) inheritedDaybreakStartingProvider(ctx context.Context, receipt creationReceipt) (string, error) {
	request := receipt.Request
	if request.Kind != "new" || !request.Daybreak || request.Provider != "" {
		return "", nil
	}
	record, err := s.readCreationReservation(ctx, request.Slug, nil, nil)
	if err != nil || record == nil {
		return "", err
	}
	if record.Schema != 1 || !preparationReceiptMatches(*record, receipt) {
		return "", creationIdentityHeld
	}
	if record.Snapshot.Input.DaybreakPreset != "" {
		return "openai", nil
	}
	return "", nil
}
