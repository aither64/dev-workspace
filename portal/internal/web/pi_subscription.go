package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func piRequestedSubscription(provider string, daybreak bool) string {
	if provider != "openai" {
		return ""
	}
	if daybreak {
		return "daybreak"
	}
	return "standard"
}

func loadPiInstalledCatalog(root string, direct bool) (piproviders.PackageConfiguration, error) {
	if direct {
		return piproviders.LoadInstalledDirect(root)
	}
	return piproviders.LoadInstalled(root)
}

func (p *piProviderComposition) gatewayPrimary() bool {
	if p == nil || len(p.configuration.Default.Chain) == 0 {
		return false
	}
	primary := p.configuration.Default.Chain[0]
	if primary.ProviderID != "codex-lb" {
		return false
	}
	return slices.ContainsFunc(p.configuration.Catalog.Providers, func(provider piproviders.Provider) bool {
		return provider.ID == primary.ProviderID && provider.NativeID == "openai" && provider.RuntimeConfigRef == "builtin"
	}) && slices.ContainsFunc(p.configuration.Catalog.Accounts, func(account piproviders.Account) bool {
		return account.Ref == primary.AccountRef && account.ProviderID == primary.ProviderID &&
			account.CredentialRef == piruntime.CanonicalCredentialRef && account.CredentialKey == "openai" && account.AuthKind == "api_key"
	})
}

func (p *PiCreationServices) preparationComposition(provider string) (*piProviderComposition, error) {
	switch provider {
	case "":
		if p.providers != nil {
			return p.providers, nil
		}
	case "codex-lb":
		if p.providers.gatewayPrimary() {
			return p.providers, nil
		}
	case "openai":
		if p.directProviders != nil && p.directProviderError == nil {
			return p.directProviders, nil
		}
		return nil, errors.New("Pi Codex subscription is unavailable in this workspace package.")
	}
	return nil, errors.New("Select an available Pi provider.")
}

func (p *PiCreationServices) validateIntent(intent session.PiCreationIntent) error {
	if intent.DirectSubscription() {
		composition, err := p.preparationComposition("openai")
		if err != nil {
			return err
		}
		return intent.Validate(composition.configuration.Catalog)
	}
	return intent.Validate(p.Catalog)
}

func (p *PiCreationServices) matchesCatalog(intent session.PiCreationIntent) bool {
	catalog := p.Catalog
	if intent.DirectSubscription() {
		composition, err := p.preparationComposition("openai")
		if err != nil {
			return false
		}
		catalog = composition.configuration.Catalog
	}
	return catalog.Digest == intent.ProviderSelection.CatalogDigest
}

func piDirectRuntimeAccounts(p *PiCreationServices) ([]piruntime.AccountBinding, error) {
	bindings := slices.Clone(p.AccountBindings)
	for _, direct := range p.directProviders.accounts {
		index := slices.IndexFunc(bindings, func(a piruntime.AccountBinding) bool { return a.Provider == direct.Provider })
		if index < 0 {
			bindings = append(bindings, direct)
		} else if bindings[index] != direct {
			return nil, errors.New("Pi Codex subscription conflicts with a configured native account.")
		}
	}
	if len(bindings) > 64 {
		return nil, piruntime.ErrUnavailable
	}
	slices.SortFunc(bindings, func(a, b piruntime.AccountBinding) int { return strings.Compare(a.Provider, b.Provider) })
	return bindings, nil
}

func validatePiPreparationChoice(input preparationInput, selection piproviders.Selection) error {
	if len(selection.Chain) == 0 {
		return piproviders.ErrInvalidPolicy
	}
	switch input.Provider {
	case "":
		if !input.Daybreak && selection.Subscription == "" {
			return nil
		}
	case "codex-lb":
		if !input.Daybreak && selection.Subscription == "" && selection.Chain[0].ProviderID == "codex-lb" {
			return nil
		}
	case "openai":
		if selection.Subscription == "standard" && len(selection.Chain) == 1 && selection.Chain[0].ProviderID == "openai" &&
			len(selection.FallbackOn) == 0 && selection.Budget == (piproviders.Budget{}) {
			return nil
		}
	}
	return piproviders.ErrInvalidPolicy
}

func (p *piProviderComposition) validateStartingTargets(provider string, preset teamruntime.Preset) error {
	if err := p.validatePrimary(preset.LeadModel, preset.LeadEffort); err != nil {
		return fmt.Errorf("Pi lead cannot use %s with %s reasoning: %w", preset.LeadModel, preset.LeadEffort, err)
	}
	if provider != "" {
		pairs := map[piruntime.SubscriptionRequirement]bool{{Model: preset.LeadModel, Thinking: preset.LeadEffort}: true}
		for _, member := range preset.Members {
			if err := p.validatePrimary(member.Model, member.Effort); err != nil {
				return fmt.Errorf("Pi %s cannot use %s with %s reasoning: %w", member.Address, member.Model, member.Effort, err)
			}
			pairs[piruntime.SubscriptionRequirement{Model: member.Model, Thinking: member.Effort}] = true
		}
		if provider == "openai" && len(pairs) > piruntime.MaxSubscriptionRequirements {
			return errors.New("The selected Pi team has too many distinct subscription model and effort choices.")
		}
	}
	return nil
}

func piSubscriptionRequirements(intent session.PiCreationIntent) ([]piruntime.SubscriptionRequirement, error) {
	if !intent.DirectSubscription() || len(intent.ProviderSelection.Members) == 1 {
		return nil, nil
	}
	if err := intent.ValidateShape(); err != nil {
		return nil, err
	}
	requirements := []piruntime.SubscriptionRequirement{}
	for _, member := range intent.ProviderSelection.Members {
		pair := piruntime.SubscriptionRequirement{Model: member.Settings.Model, Thinking: member.Settings.Thinking}
		if !slices.Contains(requirements, pair) {
			requirements = append(requirements, pair)
		}
	}
	if len(requirements) > piruntime.MaxSubscriptionRequirements {
		return nil, piruntime.ErrScope
	}
	return requirements, nil
}

func (s *Server) readPiSubscriptionAccountProof() (string, error) {
	proof, err := piruntime.ReadSubscriptionAccountProof(s.config.PiCreation.AuthDirectory)
	if err != nil {
		return "", errors.New("Sign in to your Codex subscription in Pi for this workspace.")
	}
	return proof, nil
}

func (s *Server) requirePiIntentSubscriptionAccount(intent session.PiCreationIntent) error {
	return s.requirePiSubscriptionAccount(intent.DirectSubscription(), intent.ProviderSelection.SubscriptionAccountProof)
}

func (s *Server) requirePiSubscriptionAccount(direct bool, expected string) error {
	if !direct {
		return nil
	}
	if !piruntime.ValidSubscriptionAccountProof(expected) {
		return fmt.Errorf("The original Pi subscription account could not be verified: %w", piruntime.ErrHeld)
	}
	actual, err := s.readPiSubscriptionAccountProof()
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("Pi requires the Codex subscription account used to start this session: %w", piruntime.ErrHeld)
	}
	return nil
}

type piCreationProviderOption struct {
	ID               string          `json:"id"`
	Label            string          `json:"label"`
	Daybreak         bool            `json:"daybreak"`
	DefaultModel     string          `json:"defaultModel"`
	DefaultEffort    string          `json:"defaultEffort"`
	Models           []backend.Model `json:"models"`
	PiProviderDigest string          `json:"piProviderDigest"`
}

func (p *PiCreationServices) publicProviderOptions(legacy []piCreationModelOption) string {
	defaultProvider := ""
	if p.providers.gatewayPrimary() {
		defaultProvider = "codex-lb"
	} else if p.directProviders == nil || p.directProviderError != nil {
		return ""
	}
	options := struct {
		DefaultProvider string                     `json:"defaultProvider"`
		Providers       []piCreationProviderOption `json:"providers"`
	}{DefaultProvider: defaultProvider}
	for _, id := range []string{defaultProvider, "openai"} {
		composition, err := p.preparationComposition(id)
		if err != nil {
			continue
		}
		primary := composition.configuration.Default.Chain[0]
		option := piCreationProviderOption{ID: id, Daybreak: id == "openai", DefaultModel: primary.ModelID,
			DefaultEffort: primary.Thinking, PiProviderDigest: piPreparationProviderDigest(composition.preparationProvider())}
		public := composition.configuration.Catalog.Public()
		for _, provider := range public.Providers {
			if provider.ID == primary.ProviderID {
				option.Label = provider.Label
			}
		}
		models := legacy
		if id == "openai" {
			models = nil
			for _, model := range public.Models {
				if model.ProviderID != primary.ProviderID {
					continue
				}
				row := piCreationModelOption{Model: model.ID, Label: model.Label}
				for _, level := range model.ThinkingLevels {
					if composition.validatePrimary(model.ID, level) == nil {
						row.Thinking = append(row.Thinking, level)
					}
				}
				if len(row.Thinking) != 0 {
					models = append(models, row)
				}
			}
		}
		for _, model := range models {
			row := backend.Model{Model: model.Model, DisplayName: model.Label}
			for _, level := range model.Thinking {
				row.SupportedReasoningEfforts = append(row.SupportedReasoningEfforts, backend.ReasoningEffortOption{ReasoningEffort: level})
			}
			option.Models = append(option.Models, row)
		}
		if len(option.Models) != 0 {
			options.Providers = append(options.Providers, option)
		}
	}
	if len(options.Providers) == 0 {
		return ""
	}
	data, err := json.Marshal(options)
	if err != nil {
		return ""
	}
	return string(data)
}
