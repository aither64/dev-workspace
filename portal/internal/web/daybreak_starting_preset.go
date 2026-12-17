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
		model != "" && len(model) <= 128 && strings.TrimSpace(model) == model &&
		validateCreationSettingValue(model) == nil
}

func (s *Server) requireDaybreakStartingPreset(input preparationInput) error {
	if !validDaybreakPresetInput(input) {
		return errPreparationDaybreakPreset
	}
	model, err := teamruntime.LoadDaybreakStartingPreset(s.config.PackageRoot)
	if err != nil || model != input.DaybreakPreset {
		return errPreparationDaybreakPreset
	}
	if input.Backend == "" {
		catalog, state, err := s.providerState()
		if err != nil || input.Provider == "" && state.Active != "openai" {
			return errPreparationDaybreakPreset
		}
		subscription, err := catalog.Find("openai")
		if err != nil || subscription.Kind != "subscription" {
			return errPreparationDaybreakPreset
		}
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
