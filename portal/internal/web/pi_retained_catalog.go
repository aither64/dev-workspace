package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type piInitialStartReader interface {
	ReadInitialStart(context.Context, agentbackend.SessionRef, string) (piruntime.StartRequest, piruntime.RuntimeRef, error)
}

// Called only after the owning ready journal, intent and binding identity join.
// Original policy digests belong to the original catalog, not today's metadata.
func (s *Server) validatePiReadyCatalog(ctx context.Context, intent session.PiCreationIntent, journal session.PiCreationJournal) error {
	if s.config.PiCreation == nil {
		return piruntime.ErrUnavailable
	}
	if !intent.DirectSubscription() && s.config.PiCreation.matchesCatalog(intent) {
		return s.config.PiCreation.validateIntent(intent)
	}
	start, err := s.piReadyInitialStart(ctx, intent, journal)
	if err != nil {
		return err
	}
	if intent.DirectSubscription() && start.AppStorePath == s.config.PackageRoot && s.config.PiCreation.matchesCatalog(intent) {
		return s.config.PiCreation.validateIntent(intent)
	}
	return s.validatePiOriginalCatalog(intent, start)
}

// The original ready creation, rather than current execution, owns provenance.
// Team catalogs need this join even when provider catalogs happen to be equal.
func (s *Server) piReadyInitialStart(ctx context.Context, intent session.PiCreationIntent, journal session.PiCreationJournal) (piruntime.StartRequest, error) {
	reader, ok := s.config.PiCreation.Runtime.(piInitialStartReader)
	if !ok || journal.State != "ready" || journal.Native == nil || !reflect.DeepEqual(journal.PiCreationIntent, intent) {
		return piruntime.StartRequest{}, agentbackend.ErrBindingConflict
	}
	start, runtime, err := reader.ReadInitialStart(ctx, intent.SessionRef(), intent.RuntimeRequestID())
	if err != nil || start.Session != intent.SessionRef() || runtime.Session != intent.SessionRef() || start.RequestID != intent.RuntimeRequestID() || runtime.RequestID != intent.RuntimeRequestID() || start.ReplacesRequestID != "" || start.BindingRevision != 1 || start.DirectSubscription != intent.DirectSubscription() || start.SubscriptionAccountProof != intent.ProviderSelection.SubscriptionAccountProof || runtime.Generation != journal.NativeGeneration {
		return piruntime.StartRequest{}, agentbackend.ErrBindingConflict
	}
	return start, nil
}

// The original wire omits lead Access. Recover only that role from its exact
// creation catalog; the selected reader's role defaults grant no authority.
func (s *Server) piRetainedLeadRole(ctx context.Context, intent session.PiCreationIntent) (agentteams.Role, error) {
	unavailable := func() (agentteams.Role, error) { return agentteams.Role{}, piruntime.ErrUnavailable }
	if s.config.PiCreation == nil || s.installedTeams == nil || !s.installedTeams.Managed || s.installedTeams.Catalog == nil {
		return unavailable()
	}
	catalog := s.installedTeams.Catalog
	if catalog.CatalogDigest != intent.DirectTeam.CatalogDigest {
		journal, err := readPiCreationJournal(piJournalPath(intent.Workspace, intent.Slug))
		if err != nil {
			return agentteams.Role{}, err
		}
		start, err := s.piReadyInitialStart(ctx, intent, journal)
		if err != nil {
			return agentteams.Role{}, err
		}
		root := start.AppStorePath
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil || !filepath.IsAbs(root) || filepath.Clean(root) != root || resolved != root {
			return unavailable()
		}
		original, err := agentteams.LoadInstalled(root)
		if err != nil || !original.Managed || original.Catalog == nil {
			return unavailable()
		}
		catalog = original.Catalog
	}
	team, ok := catalog.Team(intent.DirectTeam.ID)
	role, exists := team.Roles["team_lead"]
	if !ok || !exists || !piTeamMatchesCatalog(intent, catalog) || (role.Access != "read_only" && role.Access != "workspace_write") {
		return unavailable()
	}
	return role, nil
}

func piTeamMatchesCatalog(intent session.PiCreationIntent, catalog *agentteams.Catalog) bool {
	if catalog == nil || intent.DirectTeam.CatalogDigest != catalog.CatalogDigest {
		return false
	}
	base, err := teamruntime.FindCatalogPreset(*catalog, intent.DirectTeam.ID)
	if err != nil {
		return false
	}
	if intent.DirectTeam.TeamDigest == base.TeamDigest {
		return true
	}
	projected, err := teamruntime.ProjectPiPreset(base)
	return err == nil && projected.TeamDigest == intent.DirectTeam.TeamDigest
}

// Identity and original Start ownership are established by each owning reader.
func (s *Server) validatePiOriginalCatalog(intent session.PiCreationIntent, start piruntime.StartRequest) error {
	if err := validatePiPackageRoot(start.AppStorePath); err != nil {
		return err
	}
	if start.DirectSubscription != intent.DirectSubscription() || start.SubscriptionAccountProof != intent.ProviderSelection.SubscriptionAccountProof {
		return agentbackend.ErrBindingConflict
	}
	original, err := loadPiInstalledCatalog(start.AppStorePath, intent.DirectSubscription())
	if err != nil {
		return err
	}
	if err := intent.Validate(original.Catalog); err != nil {
		return err
	}
	current, err := loadPiInstalledCatalog(s.config.PackageRoot, intent.DirectSubscription())
	if err != nil {
		return err
	}
	composition := s.config.PiCreation.providers
	if intent.DirectSubscription() {
		composition, err = s.config.PiCreation.preparationComposition("openai")
		if err != nil {
			return err
		}
	}
	if composition == nil || !reflect.DeepEqual(current.Catalog, composition.configuration.Catalog) || !piCatalogCapabilitiesCompatible(original, current) {
		return agentbackend.ErrBindingConflict
	}
	if intent.DirectSubscription() {
		if err := checkPiDirectPhysicalModels(start.AppStorePath, s.config.PackageRoot); err != nil {
			return err
		}
		return composition.validatePolicy(intent.ProviderSelection.Policy.Public())
	}
	a, err := piRetainedModels(start.AppStorePath)
	if err != nil {
		return err
	}
	b, err := piRetainedModels(s.config.PackageRoot)
	if err != nil {
		return err
	}
	if !piRetainedModelCapabilitiesCompatible(a, b) {
		return agentbackend.ErrBindingConflict
	}
	return composition.validatePolicy(intent.ProviderSelection.Policy.Public())
}

func checkPiDirectPhysicalModels(original, target string) error {
	originalFile, before, err := piruntime.LoadInstalledDirectModelConfiguration(original)
	if err != nil || originalFile == "" {
		return agentbackend.ErrBindingConflict
	}
	targetFile, after, err := piruntime.LoadInstalledDirectModelConfiguration(target)
	if err != nil || targetFile == "" {
		return agentbackend.ErrBindingConflict
	}
	for _, model := range before {
		if !slices.ContainsFunc(after, func(current piruntime.InstalledPhysicalModel) bool { return reflect.DeepEqual(model, current) }) {
			return agentbackend.ErrBindingConflict
		}
	}
	return nil
}

// PiDirectPackagePreflight checks one candidate in a single read-only inventory.
// Only successful comparisons are reused within that inventory.
type PiDirectPackagePreflight struct {
	Source, Target    string
	PairedCodexPolicy *PairedCodexPreparationPolicy
	current           *piproviders.PackageConfiguration
	sourceDigest      string
	originals         map[string]piproviders.PackageConfiguration
	targetProvider    *piProviderComposition
	teams             *agentteams.Installed
}

func (p *PiDirectPackagePreflight) checkOrigin(origin string) error {
	if p == nil || origin == "" {
		return nil
	}
	if p.current == nil {
		version, err := piruntime.ReadInitialProviderSelectionVersion(p.Target)
		if err != nil || version != 2 {
			return agentbackend.ErrBindingConflict
		}
		target, err := piproviders.LoadInstalledDirect(p.Target)
		if err != nil {
			return agentbackend.ErrBindingConflict
		}
		composition, err := newPiProviderComposition(target, "")
		if err != nil {
			return err
		}
		p.current, p.originals = &target, make(map[string]piproviders.PackageConfiguration)
		p.targetProvider = composition
	}
	if _, checked := p.originals[origin]; checked {
		return nil
	}
	original, err := piproviders.LoadInstalledDirect(origin)
	if err != nil || !piCatalogCapabilitiesCompatible(original, *p.current) {
		return agentbackend.ErrBindingConflict
	}
	if err := checkPiDirectPhysicalModels(origin, p.Target); err != nil {
		return err
	}
	if origin == p.Source {
		p.sourceDigest = original.Catalog.Digest
	}
	p.originals[origin] = original
	return nil
}

// CheckRuntime preserves the original policy and the current package's
// capabilities. A terminal capture can outlive the journal during removal.
func (p *PiDirectPackagePreflight) CheckRuntime(runtime piruntime.RetainedRuntimeState, terminal *session.PiLifecycleCapture) error {
	if p == nil || runtime.DirectOriginPackage == "" {
		return nil
	}
	if err := p.checkOrigin(runtime.DirectOriginPackage); err != nil {
		return err
	}
	if runtime.AppStorePath == "" {
		return agentbackend.ErrBindingConflict
	}
	if err := p.checkOrigin(runtime.AppStorePath); err != nil {
		return err
	}
	origin := runtime.DirectOriginalStart
	if terminal != nil {
		if terminal.Ref() != origin.Session || terminal.Runtime != runtime.Runtime {
			return agentbackend.ErrBindingConflict
		}
		for _, member := range terminal.Members {
			initial, effective := member.Slot.InitialSettings, member.Settings
			if initial.Subscription != "" && p.targetProvider.validatePrimary(initial.Model, initial.Thinking) != nil ||
				effective != nil && effective.Subscription != "" && p.targetProvider.validatePrimary(effective.Model, effective.Thinking) != nil {
				return agentbackend.ErrBindingConflict
			}
		}
	}
	journal, err := readPiCreationJournal(piJournalPath(origin.Session.Workspace, origin.Session.Slug))
	if err == nil && journal.SessionRef() == origin.Session {
		if journal.RuntimeRequestID() != origin.RequestID || !journal.DirectSubscription() ||
			journal.NativeCreateStarted && journal.NativeGeneration != origin.Generation {
			return agentbackend.ErrBindingConflict
		}
		if journal.Validate(p.originals[runtime.DirectOriginPackage].Catalog) != nil {
			return agentbackend.ErrBindingConflict
		}
		composition := *p.targetProvider
		composition.workspace = origin.Session.Workspace
		return composition.validatePolicy(journal.ProviderSelection.Policy.Public())
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) || terminal == nil {
		return agentbackend.ErrBindingConflict
	}
	return nil
}

func (p *PiDirectPackagePreflight) checkPreparation(snapshot *preparationSnapshot) error {
	if snapshot.Pi == nil || p.Source == "" {
		return agentbackend.ErrBindingConflict
	}
	if err := p.checkOrigin(p.Source); err != nil {
		return err
	}
	if snapshot.Pi.CatalogDigest != p.sourceDigest {
		return agentbackend.ErrBindingConflict
	}
	if p.teams == nil {
		teams, err := agentteams.LoadInstalled(p.Target)
		if err != nil {
			return err
		}
		p.teams = &teams
	}
	// Provider policy excludes the private account proof, which stays in the
	// retained snapshot.
	frozen := *snapshot
	provider := *snapshot.Pi
	provider.SubscriptionAccountProof = ""
	frozen.Pi = &provider
	if err := p.targetProvider.validateFrozenPreparation(&frozen); err != nil {
		return err
	}
	server := Server{config: Config{PackageRoot: p.Target}, installedTeams: p.teams}
	return server.validatePiPreparationPreset(snapshot)
}

func piCatalogCapabilitiesCompatible(a, b piproviders.PackageConfiguration) bool {
	if a.Catalog.Schema != b.Catalog.Schema || !reflect.DeepEqual(a.Catalog.Providers, b.Catalog.Providers) || !reflect.DeepEqual(a.Catalog.Accounts, b.Catalog.Accounts) || !reflect.DeepEqual(a.Default, b.Default) {
		return false
	}
	for _, route := range a.Catalog.Routes {
		if !slices.ContainsFunc(b.Catalog.Routes, func(current piproviders.RouteGate) bool { return reflect.DeepEqual(route, current) }) {
			return false
		}
	}
	for _, original := range a.Catalog.Models {
		index := slices.IndexFunc(b.Catalog.Models, func(current piproviders.Model) bool {
			return current.ID == original.ID && current.ProviderID == original.ProviderID
		})
		if index < 0 {
			return false
		}
		current := b.Catalog.Models[index]
		for _, input := range original.Inputs {
			if !slices.Contains(current.Inputs, input) {
				return false
			}
		}
		for _, level := range original.ThinkingLevels {
			if !slices.Contains(current.ThinkingLevels, level) {
				return false
			}
		}
		// Compare owned copies without changing either catalog or its digest.
		original.Inputs, current.Inputs = nil, nil
		original.ThinkingLevels, current.ThinkingLevels = nil, nil
		original.EvidenceRef, current.EvidenceRef = "", ""
		if !reflect.DeepEqual(original, current) {
			return false
		}
	}
	return true
}

// Both inputs have already passed the owning strict installed reader. Compare
// existing native semantics, allowing additional physical models and exact overrides.
func piRetainedModelCapabilitiesCompatible(a, b []byte) bool {
	decode := func(data []byte) (map[string]json.RawMessage, []piruntime.InstalledPhysicalModel, error) {
		var config struct {
			Providers map[string]map[string]json.RawMessage `json:"providers"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			return nil, nil, err
		}
		provider := config.Providers["openai"]
		var models []piruntime.InstalledPhysicalModel
		if raw, ok := provider["models"]; ok {
			if err := json.Unmarshal(raw, &models); err != nil {
				return nil, nil, err
			}
		}
		delete(provider, "models")
		return provider, models, nil
	}
	x, old, err := decode(a)
	if err != nil {
		return false
	}
	y, added, err := decode(b)
	if err != nil || len(x) != len(y) {
		return false
	}
	for key, raw := range x {
		var left, right any
		if json.Unmarshal(raw, &left) != nil || json.Unmarshal(y[key], &right) != nil {
			return false
		}
		if key == "modelOverrides" {
			// The strict reader validated both maps. Preserve every old override;
			// only new exact model keys can be added inside the existing property.
			oldOverrides, oldOK := left.(map[string]any)
			newOverrides, newOK := right.(map[string]any)
			if !oldOK || !newOK {
				return false
			}
			for id, value := range oldOverrides {
				if !reflect.DeepEqual(value, newOverrides[id]) {
					return false
				}
			}
		} else if !reflect.DeepEqual(left, right) {
			return false
		}
	}
	for _, model := range old {
		if !slices.ContainsFunc(added, func(current piruntime.InstalledPhysicalModel) bool { return reflect.DeepEqual(model, current) }) {
			return false
		}
	}
	return true
}

func piRetainedModels(root string) ([]byte, error) {
	config, err := piruntime.LoadInstalledModelConfiguration(root)
	if err != nil || config.Path == "" {
		return nil, piruntime.ErrScope
	}
	// Match the installed model loader's regular-file and bounded-read rules.
	f, err := os.Open(config.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return nil, piruntime.ErrScope
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(data) > 64<<10 {
		return nil, piruntime.ErrScope
	}
	return data, nil
}
