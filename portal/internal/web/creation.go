package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

type acceptedForkOwner struct {
	receipt                            creationReceipt
	catalog                            codexproviders.Catalog
	state                              codexproviders.State
	provider, stage, incarnation, root string
}

// Exact-owner status writes do not depend on today's source. This proof alone
// grants no execution, validation, upload binding or completion.
func (s *Server) acceptedForkOperation(receipt creationReceipt) (acceptedForkOwner, error) {
	var owner acceptedForkOwner
	if receipt.Request.Kind != "fork" || receipt.Request.SourceFork == nil || receipt.Request.SourceFork.Validate() != nil ||
		receipt.Workspace != s.config.Workspace || !session.ValidSlug(receipt.Request.Slug) || !session.ValidSlug(receipt.Request.Source) {
		return owner, errors.New("accepted fork purpose is unavailable")
	}
	var raw map[string]json.RawMessage
	if err := readCreationJSON(s.creationPath(receipt.Request.Slug), &raw); err != nil {
		return owner, err
	}
	if err := validateCreationReceiptShape(raw); err != nil {
		return owner, err
	}
	var durable creationReceipt
	if err := readCreationJSON(s.creationPath(receipt.Request.Slug), &durable); err != nil {
		return owner, err
	}
	if durable.Schema != receipt.Schema || durable.Schema != 1 || durable.Workspace != receipt.Workspace ||
		durable.ReceiptID != receipt.ReceiptID || durable.Attempt != receipt.Attempt ||
		durable.DeletionHistorySHA256 != receipt.DeletionHistorySHA256 || durable.StartedAt != receipt.StartedAt ||
		!sameCreationRequest(durable.Request, receipt.Request) ||
		durable.Validated && (!receipt.Validated || durable.Model != receipt.Model || durable.Effort != receipt.Effort || durable.Goal != receipt.Goal) {
		return owner, errors.New("accepted fork receipt identity changed")
	}
	identity, err := readHostProfileIdentity(s.config.HostProfile)
	selected, selectErr := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil || selectErr != nil || identity != s.hostProfile || s.config.PackageRoot == "" || selected != s.config.PackageRoot {
		return owner, errors.New("accepted fork package generation changed")
	}
	data, err := os.ReadFile(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"))
	var contract map[string]json.RawMessage
	if err != nil || session.DecodePiCreationJSON(data, &contract, 64<<10) != nil ||
		!supportsProviderContract(contract, 3) {
		return owner, errors.New("accepted fork consumers are unavailable")
	}
	owner.catalog, err = codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return owner, err
	}
	owner.state, err = codexproviders.ReadBindingState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, owner.catalog)
	if err == nil && owner.state.Schema >= 3 && !supportsProviderContract(contract, owner.state.Schema) {
		return owner, errors.New("accepted fork binding consumers are unavailable")
	}
	if err != nil {
		return owner, err
	}
	owner.receipt = durable
	binding, ok := owner.state.Bindings[receipt.Request.Source]
	if !ok || binding.RootThreadID != receipt.Request.SourceThreadID || binding.Incarnation != receipt.Request.SourceFork.Incarnation {
		return owner, errors.New("accepted fork original source binding changed")
	}
	path := filepath.Join(s.config.Workspace, "worktrees", ".locks", receipt.Request.Slug+".fork.json")
	info, statErr := os.Lstat(path)
	if statErr == nil {
		if !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return owner, errors.New("accepted fork journal exceeds bounds")
		}
		var journal struct {
			Schema          int                     `json:"schema"`
			Slug            string                  `json:"slug"`
			Source          string                  `json:"source_slug"`
			SourceThread    string                  `json:"source_thread_id"`
			State           string                  `json:"state"`
			Incarnation     string                  `json:"tmux_identity"`
			Model           *string                 `json:"model"`
			Effort          *string                 `json:"effort"`
			RequestedModel  *string                 `json:"requested_model"`
			RequestedEffort *string                 `json:"requested_effort"`
			Provider        string                  `json:"provider,omitempty"`
			Sensitive       bool                    `json:"sensitive,omitempty"`
			Capture         *teamruntime.SourceFork `json:"source_fork"`
			Root            map[string]string       `json:"root_fork"`
		}
		var fields map[string]json.RawMessage
		if err := readCreationJSON(path, &fields); err != nil {
			return owner, err
		}
		for _, key := range []string{"schema", "slug", "source_slug", "source_thread_id", "state", "tmux_identity", "model", "effort", "requested_model", "requested_effort", "source_fork", "root_fork"} {
			if _, ok := fields[key]; !ok {
				return owner, errors.New("accepted fork journal is incomplete")
			}
		}
		if err := readCreationJSON(path, &journal); err != nil {
			return owner, err
		}
		value := func(v *string) string {
			if v == nil {
				return ""
			}
			return *v
		}
		if !durable.Validated || journal.Slug != receipt.Request.Slug || journal.Source != receipt.Request.Source || journal.SourceThread != receipt.Request.SourceThreadID ||
			journal.State != "creating" || !messageDigestPattern.MatchString(journal.Incarnation) || !reflect.DeepEqual(journal.Capture, receipt.Request.SourceFork) ||
			value(journal.Model) != durable.Model || value(journal.Effort) != durable.Effort ||
			value(journal.RequestedModel) != receipt.Request.Model || value(journal.RequestedEffort) != receipt.Request.Effort ||
			journal.Provider != receipt.Request.Provider || journal.Sensitive != receipt.Request.Sensitive ||
			journal.Provider == "" && journal.Schema != 1 || journal.Provider != "" && journal.Schema != 2 {
			return owner, errors.New("accepted fork journal identity changed")
		}
		owner.stage, owner.incarnation, owner.root = journal.Root["state"], journal.Incarnation, journal.Root["threadId"]
		if (owner.stage == "intent" || owner.stage == "not-attempted") && (len(journal.Root) != 1 || owner.root != "") ||
			owner.stage == "known" && (len(journal.Root) != 2 || owner.root == "" || owner.root == receipt.Request.SourceFork.ThreadID || len(owner.root) > 512 || strings.ContainsAny(owner.root, "\x00\t\r\n ")) ||
			owner.stage != "known" && owner.stage != "intent" && owner.stage != "not-attempted" {
			return owner, errors.New("accepted fork journal progress changed")
		}
		bound, err := s.readCreationBinding(durable)
		if err != nil || !bound {
			return owner, errors.New("accepted fork journal lacks its exact receipt binding")
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return owner, statErr
	}
	selection, explicit := owner.state.Sessions[receipt.Request.Slug]
	if owner.stage == "" && s.proveCreation(durable) == nil {
		var completed creationEvidence
		if err := readCreationJSON(s.creationEvidencePath(durable), &completed); err != nil {
			return owner, err
		}
		owner.stage, owner.root = "complete", completed.ThreadID
		if explicit && selection.RootThreadID == owner.root {
			owner.incarnation = selection.CreationID
		}
	}
	if owner.state.BlocksSession(receipt.Request.Source, receipt.Request.SourceThreadID) || owner.state.BlocksSession(receipt.Request.Slug, owner.root) {
		return owner, errors.New("accepted fork provider scope is fenced")
	}
	owner.provider = receipt.Request.Provider
	if owner.provider == "" {
		if explicit {
			return owner, errors.New("accepted inherited fork selection changed")
		}
		owner.provider = owner.state.Active
	} else if explicit {
		if owner.incarnation == "" || selection.CreationID != owner.incarnation || selection.Provider != owner.provider ||
			selection.RootThreadID != "" && selection.RootThreadID != owner.root {
			return owner, errors.New("accepted explicit fork selection changed")
		}
	} else if owner.stage != "" {
		return owner, errors.New("accepted explicit fork selection is missing")
	}
	if _, err := owner.catalog.Find(owner.provider); err != nil {
		return owner, err
	}
	return owner, nil
}

func (s *Server) admitAcceptedForkExecution(ctx context.Context, receipt creationReceipt) (acceptedForkOwner, error) {
	owner, err := s.acceptedForkOperation(receipt)
	if err != nil {
		return owner, err
	}
	if owner.stage == "intent" {
		return owner, errors.New("root fork outcome is unknown; no discovery or replay is permitted")
	}
	if owner.stage == "known" || owner.stage == "complete" {
		return owner, nil
	}
	if owner.stage == "" && s.proveCreation(owner.receipt) == nil {
		owner.stage = "complete"
		return owner, nil
	}
	if owner.stage == "" {
		for _, root := range []string{"work", "archive", "worktrees"} {
			if _, err := os.Lstat(filepath.Join(s.config.Workspace, root, receipt.Request.Slug)); !errors.Is(err, os.ErrNotExist) {
				return owner, errors.New("accepted fork destination is no longer fresh")
			}
		}
	}
	source, identity, capture, err := s.creationForkSource(ctx, receipt.Request.Source)
	if err != nil {
		return owner, err
	}
	if source.Codex.ThreadID != receipt.Request.SourceThreadID || identity != receipt.Request.SourceIdentity || !reflect.DeepEqual(capture, receipt.Request.SourceFork) {
		return owner, errors.New("accepted native fork source changed")
	}
	return owner, nil
}

// Match dev-session read_goal's Ruby String#strip boundary exactly. Captured
// plan text keeps its original bytes; only the derived CLI goal is normalized.
func planCreationGoal(source, plan string) string {
	return normalizedCreationGoal("Implement the following approved plan from session " + source + ".\n\n" + plan)
}

func normalizedCreationGoal(goal string) string {
	return strings.Trim(goal, " \t\n\v\f\r\x00")
}

func creationGoalDigest(goal string) string {
	// Deployed receipts may retain boundary whitespace already stripped by the
	// CLI. Compare their canonical goal without rewriting the accepted snapshot.
	return planDigest(normalizedCreationGoal(goal))
}

// Keep acceptance independent of App Server, tmux, Git and cluster discovery.
func (s *Server) withCreationMutation(w http.ResponseWriter, r *http.Request, mutate func(*os.File)) {
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
	defer cancel()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		message := "Workspace runtime is temporarily unavailable. Retry shortly."
		if errors.Is(err, context.DeadlineExceeded) {
			message = "Workspace settings are being updated. Retry shortly."
		}
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": message})
		return
	}
	defer unlock()
	var scopes []string
	if parts, ok := sessionAPIPath(r.URL); ok && len(parts) == 2 && parts[1] == "fork" {
		scopes = []string{parts[0]}
	}
	// These two mixed-backend routes finish provider admission after resolving
	// the backend. Retained managed reads never inherit a Codex provider gate.
	if r.URL.Path == "/sessions" || looksLikePreparationPath(r.URL) {
		if err := s.requireCurrentHostProfileIdentity(); err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		mutate(transition)
		return
	}
	var admissionErr error
	if parts, ok := sessionAPIPath(r.URL); ok && len(parts) == 3 && parts[1] == "creation" && parts[2] == "retry" {
		s.operationMu.Lock()
		receipt := s.creations[parts[0]]
		s.operationMu.Unlock()
		if receipt.Request.SourceFork != nil {
			_, admissionErr = s.acceptedForkOperation(receipt)
		} else {
			admissionErr = s.requireCurrentHostProfileFor(scopes...)
		}
	} else {
		admissionErr = s.requireCurrentHostProfileFor(scopes...)
	}
	if admissionErr != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": admissionErr.Error()})
		return
	}
	mutate(transition)
}

func creationDestination(name, date string) (string, error) {
	if !session.ValidSlug(name) || len(name) > 48 {
		return "", errors.New("session name is invalid")
	}
	parsed, err := time.Parse(time.DateOnly, date)
	if err != nil || parsed.Format(time.DateOnly) != date {
		return "", errors.New("session creation date is invalid")
	}
	return date + "-" + name, nil
}

func validateCreationSettings(model, effort string) error {
	for _, value := range []string{model, effort} {
		if err := validateCreationSettingValue(value); err != nil {
			return err
		}
	}
	if model == "" && effort != "" {
		return errors.New("select a Codex model before choosing a reasoning effort")
	}
	return nil
}

// Submitted managed lead overrides are independently optional. The resolver
// combines them with the selected lead, while resolved settings still require
// a model before an effort through validateCreationSettings above.
func validateCreationSettingValue(value string) error {
	if len(value) > session.MaxAgentTeamPersistedScalarBytes || strings.ContainsAny(value, "\x00\r\n") {
		return errors.New("Codex model settings are invalid")
	}
	return nil
}

// resolveManagedCreation is the browser's one policy-bearing acceptance gate.
// It runs before a creation receipt, root thread, worktree, or retained state
// exists. The rendered catalog is only a hint; this function resolves the
// submitted selection from the installed catalog and current launch evidence.
func (s *Server) resolveManagedCreation(_ context.Context, request creationRequest, input agentteams.CreationSelectionInput) (creationRequest, error) {
	if !input.Team.Present && !input.CatalogDigest.Present {
		return request, nil
	}
	if !input.Team.Present || !input.CatalogDigest.Present || input.Team.Value == "" || input.CatalogDigest.Value == "" {
		return creationRequest{}, errors.New("select a starting team and reload the form")
	}
	if input.Model.Present != input.ReasoningEffort.Present {
		return creationRequest{}, errors.New("select a Codex model and reasoning effort together")
	}
	if s.installedTeams == nil || !s.installedTeams.Managed || s.installedTeams.Catalog == nil {
		return creationRequest{}, errors.New("direct team selection is unavailable in this workspace package")
	}
	preset, err := teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, input.Team.Value)
	if err != nil {
		return creationRequest{}, errors.New("selected starting team is unavailable")
	}
	if input.CatalogDigest.Value != preset.CatalogDigest {
		return creationRequest{}, errors.New("catalog digest is stale; reload the form")
	}
	if input.Model.Present {
		if s.config.Codex == nil {
			return creationRequest{}, errors.New("Codex model catalog is unavailable")
		}
		models, err := s.modelsForSession(context.Background(), "", request.Provider)
		if err != nil {
			return creationRequest{}, fmt.Errorf("load Codex models: %w", err)
		}
		settings, err := workspacecodex.ResolveNewThreadSettings(models, codex.ThreadSettings{
			Model: input.Model.Value, ReasoningEffort: input.ReasoningEffort.Value,
		})
		if err != nil {
			return creationRequest{}, err
		}
		preset.LeadModel, preset.LeadEffort = settings.Model, settings.ReasoningEffort
	}
	if err := validDirectTeamPreset(preset); err != nil {
		return creationRequest{}, fmt.Errorf("resolve direct team preset: %w", err)
	}
	if err := preset.ValidateCreationSize(); err != nil {
		return creationRequest{}, err
	}
	request.Team, request.CatalogDigest = preset.ID, preset.CatalogDigest
	request.directTeam = &preset
	return request, nil
}

func validDirectTeamPreset(preset teamruntime.Preset) error {
	if !validManagedCreationTeam(preset.ID) || preset.Name == "" || len(preset.Name) > 256 ||
		preset.Description == "" || len(preset.Description) > 4096 ||
		!utf8.ValidString(preset.Name) || !utf8.ValidString(preset.Description) ||
		strings.ContainsAny(preset.Name+preset.Description, "\x00\r\n") ||
		!messageDigestPattern.MatchString(preset.CatalogDigest) ||
		!messageDigestPattern.MatchString(preset.TeamDigest) ||
		validateCreationSettingValue(preset.LeadModel) != nil || validateCreationSettingValue(preset.LeadEffort) != nil ||
		preset.LeadModel == "" || preset.LeadEffort == "" || len(preset.Roles) > 64 || len(preset.Members) > 64 {
		return errors.New("direct team preset is malformed")
	}
	withInstructions := preset.LeadInstructions != ""
	if withInstructions && !validDirectInstructions(preset.LeadInstructions) {
		return errors.New("direct team preset has invalid lead instructions")
	}
	addresses := make(map[string]struct{}, len(preset.Members))
	expectedRoles := make([]string, 0, len(preset.Members)+1)
	expectedRoles = append(expectedRoles, "lead")
	indices := make(map[string]int)
	for _, member := range preset.Members {
		if !validDirectMemberRole(member.Role) || member.Role == "lead" ||
			member.Address != fmt.Sprintf("%s%d", member.Role, indices[member.Role]) || member.Model == "" || member.Effort == "" ||
			!validDirectMemberPolicy(member.Role, member.Behavior, member.Access, member.Purpose, member.Instructions, withInstructions) ||
			validateCreationSettingValue(member.Model) != nil || validateCreationSettingValue(member.Effort) != nil {
			return errors.New("direct team preset has an invalid member")
		}
		indices[member.Role]++
		if _, duplicate := addresses[member.Address]; duplicate {
			return errors.New("direct team preset has duplicate member addresses")
		}
		addresses[member.Address] = struct{}{}
		expectedRoles = append(expectedRoles, member.Address)
	}
	if len(preset.Roles) != len(expectedRoles) {
		return errors.New("direct team preset has an invalid role summary")
	}
	for index, role := range expectedRoles {
		if preset.Roles[index] != role {
			return errors.New("direct team preset has an invalid role summary")
		}
	}
	return nil
}

func validDirectMemberRole(role string) bool {
	if len(role) == 0 || len(role) > 32 || role[0] < 'a' || role[0] > 'z' {
		return false
	}
	for _, character := range role[1:] {
		if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9') {
			return false
		}
	}
	return true
}

func validDirectInstructions(value string) bool {
	return value != "" && len(value) <= 4096 && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

func validDirectMemberPolicy(role, behavior, access, purpose, instructions string, withInstructions bool) bool {
	if withInstructions {
		if !validDirectInstructions(instructions) {
			return false
		}
		switch behavior {
		case "designer":
			return purpose == "design" && (access == "read_only" || access == "workspace_write")
		case "implementer":
			return purpose == "implementation" && access == "workspace_write"
		case "reviewer":
			return purpose == "review" && access == "read_only"
		case "general":
			return purpose == "general" && (access == "read_only" || access == "workspace_write")
		default:
			return false
		}
	}
	if purpose != "" || instructions != "" {
		return false
	}
	switch role {
	case "architect":
		return behavior == "designer" && access == "read_only"
	case "implementer":
		return behavior == "implementer" && access == "workspace_write"
	case "reviewer":
		return behavior == "reviewer" && access == "read_only"
	default:
		return false
	}
}

func requireLiveUnixSocket(path string) error {
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return err
	}
	return connection.Close()
}

func (s *Server) creationSource(slug string) (*session.Summary, string, error) {
	if receipt, ok := s.currentCreation(slug); ok && receipt.blocksSession() {
		return nil, "", errors.New("source session initialization has not finished")
	}
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, slug)
	if err != nil {
		return nil, "", err
	}
	defer lock.Close()
	source, err := session.Find(s.config.Workspace, slug)
	if err != nil {
		// A missing manifest means the immutable session selected at acceptance
		// no longer exists. Do not generalize this to other ENOENT values below:
		// runtime-authority files can disappear briefly during a healthy restart.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "", fmt.Errorf("%w: source session no longer exists", errSourceIdentityChanged)
		}
		return nil, "", err
	}
	owner, err := session.PendingLifecycle(s.config.Workspace, slug)
	if err != nil {
		return nil, "", err
	}
	if owner != "" {
		return nil, "", errors.New("source session is not ready for browser changes")
	}
	if source.Archived || session.RequireRetainedReady(source, s.config.CodexSocket) != nil {
		return nil, "", fmt.Errorf("%w: source session is not ready for browser changes", errSourceIdentityChanged)
	}
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, slug, s.config.Workspace)
	if err != nil {
		return nil, "", err
	}
	if authority.State != "ready" || authority.CodexThreadID != source.Codex.ThreadID || authority.CodexSocketPath != s.config.CodexSocket {
		return nil, "", fmt.Errorf("%w: source session runtime identity changed", errSourceIdentityChanged)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.requireOrdinaryRetainedMutation(ctx, source); err != nil {
		return nil, "", err
	}
	// Creation receipts and the CLI source proof retain their existing hash;
	// lifecycle target versioning does not migrate that separate contract.
	identity, err := legacyLifecycleTargetIdentity(source)
	return source, identity, err
}

// Readiness runs through its existing owner before source team exclusion.
// Revalidate the original source/identity under runtime -> team ownership, then
// release both before acquiring any destination acceptance lock.
func (s *Server) creationForkSource(ctx context.Context, slug string) (*session.Summary, string, *teamruntime.SourceFork, error) {
	source, identity, err := s.creationSource(slug)
	if err != nil {
		return nil, "", nil, err
	}
	if source.Codex.BindingSchema < 3 {
		return source, identity, nil, nil
	}
	runtime, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		return nil, "", nil, err
	}
	defer runtime.Close()
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return nil, "", nil, err
	}
	release, err := store.LockOperation(ctx, slug)
	if err != nil {
		return nil, "", nil, err
	}
	defer release()
	current, err := session.Find(s.config.Workspace, slug)
	if err != nil || current.Codex != source.Codex || current.Root != source.Root {
		return nil, "", nil, errors.New("fork source changed before capture")
	}
	after, err := legacyLifecycleTargetIdentity(current)
	if err != nil || after != identity {
		return nil, "", nil, errors.New("fork source tracking identity changed")
	}
	capture, err := store.CaptureSourceFork(slug, current.Codex.ThreadID)
	if err != nil {
		return nil, "", nil, err
	}
	return current, identity, capture, nil
}

func (s *Server) acceptCreation(request creationRequest) (creationReceipt, error) {
	if request.Source != "" {
		source, err := session.Find(s.config.Workspace, request.Source)
		if err != nil {
			return creationReceipt{}, err
		}
		request.Sensitive = request.Sensitive || source.Sensitive
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	return s.installCreationLocked(request, "", "", false)
}

// Call with operationMu and, for preparations, both destination locks held.
func (s *Server) installCreationLocked(request creationRequest, receiptID, expectedEpoch string, destinationLocked bool) (creationReceipt, error) {
	if request.AutomaticGoals != nil && (request.Backend == "pi" || !s.codexAutomaticGoalsSupported()) {
		return creationReceipt{}, errors.New("automatic goal preparation is unavailable")
	}
	if request.Backend == "pi" {
		if request.Kind == "fork" {
			return s.installPiForkLocked(request)
		}
		return s.installPiCreationLocked(request, receiptID, expectedEpoch, destinationLocked)
	}
	if !destinationLocked {
		if receiptID == "" {
			if observed, ok, _ := s.observeOrdinaryCreation(request, nil, nil); ok {
				return observed, nil
			}
		}
		if err := s.reclaimCreationCapacity(request.Slug); err != nil {
			return creationReceipt{}, err
		}
		receipt, err := s.withCreationDestination(request.Slug, func() (creationReceipt, error) {
			return s.installOrdinaryCreationLocked(request, receiptID, expectedEpoch, nil)
		})
		if receiptID == "" && errors.Is(err, unix.EWOULDBLOCK) {
			if observed, ok, observeErr := s.observeOrdinaryCreation(request, nil, nil); ok || observeErr != nil {
				return observed, observeErr
			}
		}
		return receipt, err
	}
	return s.installOrdinaryCreationLocked(request, receiptID, expectedEpoch, nil)
}

func (s *Server) withCreationDestination(slug string, run func() (creationReceipt, error)) (creationReceipt, error) {
	creation, err := session.LockCreation(s.config.AuthorityDir, slug)
	if err != nil {
		return creationReceipt{}, err
	}
	defer creation.Close()
	runtime, err := session.LockRuntimeExclusive(s.config.AuthorityDir, slug)
	if err != nil {
		return creationReceipt{}, err
	}
	defer runtime.Close()
	return run()
}

func (s *Server) reclaimCreationCapacity(slug string) error {
	slot, err := s.readCreationSlot(slug)
	if err != nil || slot.present() {
		return err // Exact receipt observation must work even at capacity.
	}
	// Reclaim only a locally retained, exact receipt under the existing
	// destination guards. The locked publisher always rechecks disk capacity.
	return s.retireReadyCreations(1)
}

func (s *Server) admitOrdinaryCreation(_ context.Context, slug string) error {
	return s.requireCurrentHostProfileFor(slug)
}

// The files are authoritative. Cached records only identify a preparation
// already carried by this caller. The reader reopens and checks that owner.
func (s *Server) expectedCreationPreparation(slug, receiptID string) *sessionPreparation {
	if receiptID == "" {
		return nil
	}
	for _, record := range s.preparations {
		if record.Slug == slug && record.ReceiptID == receiptID && record.State != "terminal" {
			return &record
		}
	}
	return nil
}

func ordinaryCreationReplay(request creationRequest, previous creationReceipt) bool {
	return previous.Schema != 2 && previous.Schema <= 3 && sameCreationRequest(previous.Request, request) &&
		(previous.Schema != 3 || (request.directTeam != nil && previous.DirectTeam != nil &&
			reflect.DeepEqual(*previous.DirectTeam, *request.directTeam) &&
			previous.Model == request.directTeam.LeadModel && previous.Effort == request.directTeam.LeadEffort))
}

// Accepted observations have their own narrow admission. A CLI start or
// fork journal can prevent fresh allocation without hiding its exact receipt.
func (s *Server) creationReceiptAdmission(receipt creationReceipt) error {
	slug := receipt.Request.Slug
	if err := session.RequireNoPendingRemoval(s.config.Workspace, slug, s.config.UserStateRoot); err != nil {
		return err
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil || epoch != receipt.DeletionHistorySHA256 {
		return creationIdentityHeld
	}
	if receipt.Request.SourceFork != nil {
		_, err := s.acceptedForkOperation(receipt)
		return err
	}
	return s.requireCurrentHostProfileFor(slug)
}

func (s *Server) observeOrdinaryCreation(request creationRequest, expected *sessionPreparation, readWire func(creationReceipt) (string, error)) (creationReceipt, bool, error) {
	if request.Backend == "codex" {
		request.Backend = ""
	}
	previous, err := s.readConfirmedCreation(request.Slug)
	if err != nil || previous == nil || previous.Schema > 3 {
		return creationReceipt{}, false, err
	}
	if err := s.requireCodexSessionBackend(request.Slug); err != nil {
		return creationReceipt{}, false, err
	}
	if err := s.creationReceiptAdmission(*previous); err != nil {
		return creationReceipt{}, false, err
	}
	reservation, err := s.readCreationReservation(s.operationContext, request.Slug, expected, nil)
	if err != nil {
		return creationReceipt{}, false, err
	}
	if expected == nil && reservation != nil || expected != nil &&
		(reservation == nil || !sameCreationReservation(*reservation, *expected) || !preparationReceiptMatches(*expected, *previous)) {
		return creationReceipt{}, false, creationIdentityHeld
	}
	if readWire != nil {
		request.Goal, err = readWire(*previous)
		if err != nil {
			return creationReceipt{}, false, err
		}
	}
	if !ordinaryCreationReplay(request, *previous) {
		return creationReceipt{}, false, creationIdentityHeld
	}
	if err := s.requireCreationReceiptVersion(*previous); err != nil {
		return creationReceipt{}, false, err
	}
	if err := s.creationReceiptAdmission(*previous); err != nil {
		return creationReceipt{}, false, err
	}
	return s.projectStoppedCreation(*previous), true, nil
}

func (s *Server) projectStoppedCreation(receipt creationReceipt) creationReceipt {
	if message := s.creationStopped[receipt.Request.Slug]; message != "" && receipt.State == "running" &&
		preparationDigest(s.creations[receipt.Request.Slug]) == preparationDigest(receipt) {
		receipt.State = "paused"
		receipt.Phase = "Unable to save initialization status. Retry to check the result."
		receipt.Error = message
	}
	return receipt
}

// prepare supplies the existing direct upload wire. For replay it is
// observational. It is called only after occupancy and under destination locks.
func (s *Server) installOrdinaryCreationLocked(request creationRequest, receiptID, expectedEpoch string, prepare func(*creationReceipt) (string, error)) (creationReceipt, error) {
	if request.Backend == "codex" {
		request.Backend = ""
	}
	if request.Backend != "" || s.closing {
		return creationReceipt{}, creationAdmissionHeld
	}
	if err := s.requireCodexSessionBackend(request.Slug); err != nil {
		return creationReceipt{}, err
	}
	ctx := s.operationContext
	expected := s.expectedCreationPreparation(request.Slug, receiptID)
	// Authorized retirement may clear only an exact locally owned, deleted
	// receipt. Otherwise an exact replay is observational even mid-CLI.
	if receiptID == "" && s.requireCreationWriter() == nil {
		if err := s.admitOrdinaryCreation(ctx, request.Slug); err == nil {
			slot, err := s.readCreationSlot(request.Slug)
			if err != nil {
				return creationReceipt{}, err
			}
			if prior := slot.ordinary; prior != nil && prior.Schema <= 3 {
				if err := s.retireAbsentCreationLocked(*prior); err != nil {
					return creationReceipt{}, err
				}
			}
		}
	}
	var readWire func(creationReceipt) (string, error)
	if prepare != nil {
		readWire = func(previous creationReceipt) (string, error) { return prepare(&previous) }
	}
	if observed, ok, err := s.observeOrdinaryCreation(request, expected, readWire); ok || err != nil {
		return observed, err
	}
	if err := s.requireCreationWriter(); err != nil {
		return creationReceipt{}, err
	}
	occupancy, err := s.readCreationOccupancy(ctx, request.Slug, expected, s.admitOrdinaryCreation)
	if err != nil {
		return creationReceipt{}, err
	}
	if occupancy.OrdinaryReceipt != nil {
		return creationReceipt{}, creationIdentityHeld
	}
	if occupancy.State == creationOccupied {
		if occupancy.Reserved || occupancy.ManagedReceipt != nil {
			return creationReceipt{}, errors.New("session name belongs to an accepted request")
		}
		return creationReceipt{}, errPreparationOccupied
	}
	history := occupancy.Epoch
	if receiptID != "" {
		if occupancy.State != creationSameReservation || history != expectedEpoch {
			return creationReceipt{}, errors.New("session reservation identity changed")
		}
	} else {
		id := make([]byte, 32)
		if _, err := rand.Read(id); err != nil {
			return creationReceipt{}, err
		}
		receiptID = hex.EncodeToString(id)
	}
	if err := s.withCreationMetadata(s.requireCreationCapacityLocked); err != nil {
		return creationReceipt{}, err
	}
	if prepare != nil {
		request.Goal, err = prepare(nil)
		if err != nil {
			return creationReceipt{}, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	schema := 1
	if request.directTeam != nil {
		if request.Kind == "fork" ||
			request.Team != request.directTeam.ID || request.CatalogDigest != request.directTeam.CatalogDigest {
			return creationReceipt{}, errors.New("direct team preset is incomplete")
		}
		if err := validDirectTeamPreset(*request.directTeam); err != nil {
			return creationReceipt{}, err
		}
		schema = 3
	}
	receipt := creationReceipt{Schema: schema, Workspace: s.config.Workspace, Request: request, ReceiptID: receiptID,
		DeletionHistorySHA256: history, Attempt: 1, State: "running", Phase: "Checking session settings…", StartedAt: now, UpdatedAt: now}
	if schema == 3 {
		preset := *request.directTeam
		receipt.DirectTeam = &preset
		receipt.Model, receipt.Effort = preset.LeadModel, preset.LeadEffort
	}
	if err := s.publishCreation(receipt); err != nil {
		return creationReceipt{}, err
	}
	s.creations[request.Slug] = receipt
	if prepare == nil {
		s.launchCreationLocked(receipt)
	}
	return receipt, nil
}

// Direct form publication defers launch until its upload retention has
// completed under the admission locks; preparation claims are already bound.
func (s *Server) launchCreationLocked(receipt creationReceipt) {
	s.operationWG.Add(1)
	go func() {
		s.operationMu.Lock()
		s.operationMu.Unlock()
		s.runCreation(receipt)
	}()
}

func sameCreationRequest(left, right creationRequest) bool {
	if (left.BrowserNotificationsEnabled == nil || *left.BrowserNotificationsEnabled) != (right.BrowserNotificationsEnabled == nil || *right.BrowserNotificationsEnabled) {
		return false
	}
	left.BrowserNotificationsEnabled, right.BrowserNotificationsEnabled = nil, nil
	if (left.AutomaticGoals == nil) != (right.AutomaticGoals == nil) {
		return false
	}
	if left.AutomaticGoals != nil && *left.AutomaticGoals != *right.AutomaticGoals {
		return false
	}
	left.AutomaticGoals, right.AutomaticGoals = nil, nil
	left.directTeam = nil
	right.directTeam = nil
	left.piForkSource, right.piForkSource = nil, nil
	// This server-owned marker fixes semantics at initial acceptance; a retry
	// after an upgrade must still recover the original receipt and its policy.
	left.DestinationSettings, right.DestinationSettings = false, false
	left.teamSubmitted, left.digestSubmitted, left.modelSubmitted, left.effortSubmitted = false, false, false, false
	right.teamSubmitted, right.digestSubmitted, right.modelSubmitted, right.effortSubmitted = false, false, false, false
	if !reflect.DeepEqual(left.SourceFork, right.SourceFork) {
		return false
	}
	left.SourceFork, right.SourceFork = nil, nil
	return left == right
}

const creationConflictMessage = "This session was created separately. The earlier creation request could not use this name."
const creationArchivedMessage = "This session was archived. The earlier creation request cannot be retried."

// Source snapshot failures require the user to review the plan again before
// retrying. Transport and model lookup failures leave the accepted request
// unchanged so it can be retried.
var errStaleSourcePlan = errors.New("source plan selection is stale")

// errSourceIdentityChanged marks durable source provenance which contradicts
// an accepted plan. It is deliberately separate from temporary runtime and
// App Server failures.
var errSourceIdentityChanged = errors.New("source session identity changed")

func (receipt creationReceipt) blocksSession() bool {
	return receipt.State != "ready" && receipt.State != "conflict" && receipt.State != "cancelled"
}

func (s *Server) canonicalCreationConflict(receipt creationReceipt) string {
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, receipt.Request.Slug)
	if err != nil {
		return ""
	}
	defer lock.Close()
	pending, err := s.creationJournalPresent(receipt.Request.Slug, false)
	if err != nil || pending {
		return ""
	}
	summary, err := session.Find(s.config.Workspace, receipt.Request.Slug)
	if err != nil || summary.Codex.ThreadID == "" || summary.Creation.State != "ready" ||
		(summary.Creation.GoalSHA256 != "" && !summary.Creation.InitialGoalSent) {
		return ""
	}
	if summary.Archived {
		return creationArchivedMessage
	}
	// A cancelled managed plan is deliberately unvalidated: it proved only that
	// it never reached a destination effect. If a later direct CLI start has
	// created the canonical destination at the same slug, reconcile that fact
	// rather than leaving the obsolete terminal receipt visible forever.
	if receipt.State == "cancelled" {
		return creationConflictMessage
	}
	bound, err := s.readCreationBinding(receipt)
	if err != nil {
		return ""
	}
	if !bound {
		return creationConflictMessage
	}
	// A binding can precede every destination journal. The preceding package
	// ignores that private binding, so its independently completed session may
	// occupy the name after rollback. Preserve ambiguous matching state for CLI
	// recovery; reconcile only canonical state that contradicts this request.
	if receipt.Request.Kind == "fork" {
		// A successful receipt-bound fork publishes evidence before removing
		// its journal. Binding alone cannot resume an existing destination.
		if _, err := os.Lstat(s.creationEvidencePath(receipt)); errors.Is(err, os.ErrNotExist) {
			return creationConflictMessage
		}
		if summary.Sensitive != receipt.Request.Sensitive {
			return creationConflictMessage
		}
		if summary.ForkedFrom != receipt.Request.Source || summary.Creation.GoalSHA256 != "" {
			return creationConflictMessage
		}
		return ""
	}
	if summary.Creation.GoalSHA256 != creationGoalDigest(receipt.Goal) || summary.ForkedFrom != "" {
		return creationConflictMessage
	}
	var journal map[string]any
	path := filepath.Join(s.config.Workspace, "worktrees", ".locks", receipt.Request.Slug+".creation.json")
	if readCreationJSON(path, &journal) == nil && journal["schema"] == float64(1) &&
		journal["slug"] == receipt.Request.Slug && journal["state"] == "ready" &&
		(journal["model"] != receipt.Model || journal["effort"] != receipt.Effort) {
		return creationConflictMessage
	}
	return ""
}

func (s *Server) currentCreation(slug string) (creationReceipt, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, unlock, lockErr := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if lockErr == nil {
		defer unlock()
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	slugReceipt, ok := s.creations[slug]
	if lockErr != nil {
		if ok && !s.foreignCreations[slug] && !s.creationUnconfirmed[slug] {
			return s.projectStoppedCreation(slugReceipt), true
		}
		return creationReceipt{}, false
	}
	readPassive := func() (creationReceipt, bool) {
		receipt, err := s.readConfirmedCreation(slug)
		if err != nil || receipt == nil || s.creationReceiptAdmission(*receipt) != nil {
			return creationReceipt{}, false
		}
		return *receipt, true
	}
	if !ok || s.closing || s.foreignCreations[slug] || s.requireCreationWriter() != nil {
		return readPassive()
	}
	var admissionErr error
	if slugReceipt.Request.SourceFork != nil {
		_, admissionErr = s.acceptedForkOperation(slugReceipt)
	} else {
		admissionErr = s.requireCurrentHostProfile()
	}
	if s.creationUnconfirmed[slug] {
		receipt, err := s.readConfirmedCreation(slug)
		if err != nil || receipt == nil || preparationDigest(*receipt) != preparationDigest(slugReceipt) {
			return creationReceipt{}, false
		}
		delete(s.creationUnconfirmed, slug)
	}
	if admissionErr != nil {
		return s.projectStoppedCreation(slugReceipt), true
	}
	if s.requireCreationReceiptVersion(slugReceipt) != nil {
		if s.creationStopped[slug] != "" {
			return s.projectStoppedCreation(slugReceipt), true
		}
		return readPassive()
	}
	if err := s.retireAbsentCreation(slug); err != nil {
		s.config.Logger.Printf("retire absent creation %s: %v", slug, err)
	}
	receipt, ok := s.creations[slug]
	if !ok {
		return creationReceipt{}, false
	}
	receipt = s.projectStoppedCreation(receipt)
	if receipt.State == "running" || receipt.State == "ready" || receipt.State == "conflict" {
		return receipt, ok
	}
	if receipt.State == "cancelled" {
		if message := s.canonicalCreationConflict(receipt); message != "" {
			receipt.State = "conflict"
			receipt.Phase = message
			receipt.Error = "Choose another name to start the earlier request."
		} else {
			return receipt, true
		}
	} else if s.proveCreation(receipt) == nil {
		receipt.State = "ready"
		receipt.Phase = "Session is ready."
		receipt.Error = ""
	} else if message := s.canonicalCreationConflict(receipt); message != "" {
		receipt.State = "conflict"
		receipt.Phase = message
		receipt.Error = "Choose another name to start the earlier request."
	} else {
		return receipt, true
	}
	// Reconciliation uses the original exact version, including after
	// an uncertain progress publication.
	if s.requireCreationReceiptVersion(s.creations[slug]) != nil {
		return creationReceipt{}, false
	}
	if receipt.State == "ready" {
		if err := s.proveCreation(receipt); err != nil {
			return s.creations[slug], true
		}
		if err := s.bindCreationUploads(ctx, receipt); err != nil {
			return s.creations[slug], true
		}
	}
	receipt.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.replaceCreation(receipt); err != nil {
		s.config.Logger.Printf("reconcile creation %s: %v", slug, err)
		if errors.Is(err, errCreationPersistenceUnconfirmed) {
			return creationReceipt{}, false
		}
		return s.projectStoppedCreation(s.creations[slug]), true
	}
	delete(s.creationStopped, slug)
	s.creations[slug] = receipt
	return receipt, true
}

func (s *Server) creationPage(w http.ResponseWriter, r *http.Request, slug string) bool {
	receipt, ok := s.currentCreation(slug)
	if !ok || (!receipt.blocksSession() && receipt.State != "cancelled") {
		return false
	}
	s.render(w, "creation", pageData{InitialRequest: receipt.status().InitialRequest, Session: &session.Summary{Manifest: session.Manifest{Slug: slug}}})
	return true
}

func (s *Server) creationAPI(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if parts[1] != "creation" {
		return false
	}
	if len(parts) == 2 && r.Method == http.MethodGet {
		receipt, ok := s.currentCreation(parts[0])
		if !ok {
			http.NotFound(w, r)
		} else {
			s.writeJSON(w, http.StatusOK, receipt.status())
		}
		return true
	}
	if len(parts) == 3 && parts[2] == "retry" && r.Method == http.MethodPost {
		s.withCreationMutation(w, r, func(*os.File) { s.retryCreation(w, r, parts[0]) })
		return true
	}
	http.NotFound(w, r)
	return true
}

func (s *Server) retryCreation(w http.ResponseWriter, r *http.Request, slug string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
		Attempt   int    `json:"attempt"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	unlockUploads, err := s.lockCreationUploads(r.Context())
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	defer unlockUploads()
	receipt, status, err := s.retryCreationReceipt(r.Context(), slug, body.ReceiptID, body.Attempt)
	if err != nil {
		s.writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, status, receipt.status())
}

// Both callers retain upload coordination before entering the receipt retry.
func (s *Server) retryCreationReceipt(ctx context.Context, slug, receiptID string, attempt int) (creationReceipt, int, error) {
	receipt, ok := s.currentCreation(slug)
	if !ok {
		return creationReceipt{}, http.StatusNotFound, errors.New("session creation was not found")
	}
	if receipt.Request.SourceFork != nil {
		if _, err := s.acceptedForkOperation(receipt); err != nil {
			return creationReceipt{}, http.StatusConflict, err
		}
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.foreignCreations[slug] || s.requireCreationWriter() != nil {
		return creationReceipt{}, http.StatusConflict, creationAdmissionHeld
	}
	current := s.projectStoppedCreation(s.creations[slug])
	if receiptID != current.ReceiptID || attempt != current.Attempt || receipt.ReceiptID != current.ReceiptID {
		return creationReceipt{}, http.StatusConflict, errors.New("Creation status changed. Reload before retrying.")
	}
	if current.State == "conflict" || current.State == "cancelled" {
		return current, http.StatusConflict, nil
	}
	if err := s.confirmDirectCreationRetryUploads(ctx, current); err != nil {
		return creationReceipt{}, http.StatusConflict, err
	}
	if err := s.requireCreationReceiptVersion(s.creations[slug]); err != nil {
		return creationReceipt{}, http.StatusConflict, err
	}
	if current.State == "running" || current.State == "ready" {
		return current, http.StatusAccepted, nil
	}
	if s.closing {
		return creationReceipt{}, http.StatusServiceUnavailable, errors.New("Portal is stopping. Retry shortly.")
	}
	current.Attempt++
	current.State = "running"
	current.Error = ""
	current.Phase = "Checking recorded request…"
	current.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.replaceCreation(current); err != nil {
		return creationReceipt{}, http.StatusInternalServerError, err
	}
	delete(s.creationStopped, slug)
	s.creations[slug] = current
	retry := current
	retry.explicitRetry = true
	s.launchCreationLocked(retry)
	return current, http.StatusAccepted, nil
}

// A receipt alone is never evidence that a CLI operation completed. The CLI
// writes this exact receipt-bound evidence under its existing creation lock,
// before deleting a fork journal or returning successful start metadata.
type creationEvidence struct {
	Daybreak               bool                    `json:"daybreak,omitempty"`
	Schema                 int                     `json:"schema"`
	Workspace              string                  `json:"workspace"`
	Slug                   string                  `json:"slug"`
	ReceiptID              string                  `json:"receiptId"`
	ThreadID               string                  `json:"threadId"`
	SourceThreadID         string                  `json:"sourceThreadId"`
	SourceFork             *teamruntime.SourceFork `json:"source_fork,omitempty"`
	GoalSHA256             string                  `json:"goalSha256"`
	Model                  string                  `json:"model"`
	Effort                 string                  `json:"effort"`
	TrackingDevice         uint64                  `json:"trackingDevice"`
	TrackingInode          uint64                  `json:"trackingInode"`
	AgentTeamBindingDigest string                  `json:"agentTeamBindingDigest,omitempty"`
	CatalogDigest          string                  `json:"catalogDigest,omitempty"`
	TeamDigest             string                  `json:"teamDigest,omitempty"`
	Team                   string                  `json:"team,omitempty"`
	CreationIdentity       string                  `json:"creationIdentity,omitempty"`
	RemovalEpoch           string                  `json:"removalEpoch,omitempty"`
}

func (s *Server) readCreationProof(receipt creationReceipt) (creationEvidence, error) {
	var proof creationEvidence
	if err := readCreationJSON(s.creationEvidencePath(receipt), &proof); err != nil {
		return proof, err
	}
	if proof.Schema != receipt.Schema || (proof.Schema != 1 && proof.Schema != 2 && proof.Schema != 3) || proof.Workspace != s.config.Workspace || proof.Slug != receipt.Request.Slug ||
		proof.ReceiptID != receipt.ReceiptID || proof.ThreadID == "" || proof.SourceThreadID != receipt.Request.SourceThreadID || !reflect.DeepEqual(proof.SourceFork, receipt.Request.SourceFork) ||
		proof.Daybreak != receipt.Request.Daybreak || proof.Model != receipt.Model || proof.Effort != receipt.Effort || !receipt.Validated {
		return proof, errors.New("creation completion evidence does not match the recorded request")
	}
	if receipt.Request.Kind != "fork" && proof.GoalSHA256 != creationGoalDigest(receipt.Goal) {
		return proof, errors.New("creation completion goal changed")
	}
	return proof, nil
}

func (s *Server) proveCreation(receipt creationReceipt) error {
	if receipt.Schema == 4 || receipt.Schema == 5 {
		return s.provePiCreation(receipt)
	}
	if receipt.Schema < 1 || receipt.Schema > 3 {
		return errors.New("complete Pi creation validation is unavailable")
	}
	if err := s.requireCodexSessionBackend(receipt.Request.Slug); err != nil {
		return err
	}
	proof, err := s.readCreationProof(receipt)
	if err != nil {
		return err
	}
	summary, err := session.Find(s.config.Workspace, receipt.Request.Slug)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err := unix.Lstat(filepath.Join(s.config.Workspace, summary.Root, summary.Slug), &stat); err != nil {
		return err
	}
	if summary.Sensitive != receipt.Request.Sensitive || stat.Dev != proof.TrackingDevice || stat.Ino != proof.TrackingInode ||
		summary.Codex.ThreadID != proof.ThreadID || summary.Creation.State != "ready" ||
		(summary.Creation.GoalSHA256 != "" && !summary.Creation.InitialGoalSent) {
		return errors.New("completed session identity changed")
	}
	if receipt.Request.Kind != "fork" && summary.Creation.GoalSHA256 != proof.GoalSHA256 {
		return errors.New("completed session goal does not match the recorded request")
	}
	if receipt.Request.Kind == "fork" && summary.ForkedFrom != receipt.Request.Source {
		return errors.New("fork source changed")
	}
	pending, err := s.creationJournalPresent(receipt.Request.Slug, false)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("creation completion is recorded; retry to finish its journal")
	}
	if receipt.Schema == 2 {
		return errors.New("virtual team creation cannot resume after the direct-team cutover")
	}
	if receipt.Schema == 3 {
		if receipt.DirectTeam == nil || proof.CatalogDigest != receipt.DirectTeam.CatalogDigest ||
			proof.TeamDigest != receipt.DirectTeam.TeamDigest || proof.Team != receipt.DirectTeam.ID {
			return errors.New("direct team creation completion evidence does not match the recorded request")
		}
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return err
		}
		roster, err := store.Load(receipt.Request.Slug, proof.ThreadID)
		if err != nil {
			return fmt.Errorf("load direct team roster: %w", err)
		}
		if err := rosterMatchesDirectTeam(*roster, *receipt.DirectTeam, receipt.Request.Daybreak); err != nil {
			return err
		}
	}

	return nil
}

func rosterMatchesDirectTeam(roster teamruntime.Roster, preset teamruntime.Preset, daybreak bool) error {
	if roster.PresetID != preset.ID || roster.CatalogDigest != preset.CatalogDigest || roster.TeamDigest != preset.TeamDigest ||
		roster.LeadModel != preset.LeadModel || roster.LeadEffort != preset.LeadEffort ||
		roster.LeadInstructions != preset.LeadInstructions || len(roster.Members) != len(preset.Members) {
		return errors.New("direct team roster does not match the creation snapshot")
	}
	members := make(map[string]teamruntime.Member, len(roster.Members))
	for _, member := range roster.Members {
		members[member.Address] = member
	}
	for _, expected := range preset.Members {
		member, ok := members[expected.Address]
		if !ok || member.InitialDaybreak != daybreak || member.Role != expected.Role || member.Model != expected.Model || member.Effort != expected.Effort ||
			member.Behavior != expected.Behavior || member.Access != expected.Access ||
			member.Purpose != expected.Purpose || member.Instructions != expected.Instructions ||
			member.Thread == "" || member.State != "ready" {
			return errors.New("direct team roster does not prove all configured member threads")
		}
	}
	return nil
}

func (s *Server) updateCreation(receipt creationReceipt) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	if receipt.Request.SourceFork != nil {
		owner, err := s.acceptedForkOperation(receipt)
		if err != nil {
			return err
		}
		if receipt.Validated && !owner.receipt.Validated {
			if err := s.validateAcceptedForkModelSettings(ctx, receipt, codex.ThreadSettings{Model: receipt.Model, ReasoningEffort: receipt.Effort}, true); err != nil {
				return err
			}
		}
		if receipt.State == "ready" {
			if err := s.proveCreation(receipt); err != nil {
				return err
			}
		}
		if !receipt.Validated {
			receipt.Model, receipt.Effort, receipt.Goal = owner.receipt.Model, owner.receipt.Effort, owner.receipt.Goal
		}
	} else if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	current := s.creations[receipt.Request.Slug]
	if current.ReceiptID != receipt.ReceiptID || current.Attempt != receipt.Attempt {
		return errors.New("creation attempt changed")
	}
	receipt.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.replaceCreation(receipt); err != nil {
		return err
	}
	delete(s.creationStopped, receipt.Request.Slug)
	s.creations[receipt.Request.Slug] = receipt
	return s.compactPreparationsLocked(s.operationContext, receipt)
}

func creationPhase(event creationprogress.Event) string {
	labels := map[string]string{
		"prepare": "Preparing session", "conversation": "Initializing conversation",
		"recovery_loaded": "Checking open conversations", "recovery_index": "Checking saved conversations",
		"recovery_scan": "Scanning conversation history", "team_member": "Initializing team member",
		"prompt": "Saving initial request", "terminal": "Preparing terminal", "evidence": "Verifying session",
	}
	label := labels[event.Stage]
	if event.Member != "" {
		label += " " + event.Member
	}
	if event.Event == "finish" {
		return fmt.Sprintf("%s completed (%.1f s).", label, float64(event.ElapsedMs)/1000)
	}
	return label + "…"
}

func (s *Server) creationProgressObserver(receipt creationReceipt) creationprogress.Observer {
	updates := 0
	warned := false
	return func(event creationprogress.Event) {
		if !event.Valid() {
			return
		}
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		if updates >= 256 {
			return
		}
		current, exists := s.creations[receipt.Request.Slug]
		if !exists || current.Workspace != receipt.Workspace || current.Workspace != s.config.Workspace ||
			current.Request.Slug != receipt.Request.Slug || current.ReceiptID != receipt.ReceiptID ||
			current.Attempt != receipt.Attempt || current.State != "running" {
			return
		}
		phase := creationPhase(event)
		if current.Phase == phase {
			return
		}
		updates++
		// Merge into the current receipt; never replay captured settings or authority.
		current.Phase = phase
		current.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := s.replaceCreation(current); err != nil {
			if !warned {
				s.config.Logger.Printf("save creation progress for %s: %v", receipt.Request.Slug, err)
				warned = true
			}
			return
		}
		s.creations[receipt.Request.Slug] = current
	}
}

func (s *Server) runCreation(receipt creationReceipt) {
	defer s.operationWG.Done()
	err := s.initializeCreation(&receipt)
	receipt.explicitRetry = false
	if err == nil {
		receipt.State = "ready"
		receipt.Phase = "Session is ready."
		receipt.Error = ""
	} else {
		receipt.State = "failed"
		receipt.Phase = "Session initialization stopped."
		receipt.Error = err.Error()
		if len(receipt.Error) > 4096 {
			receipt.Error = receipt.Error[:4096]
		}
		if s.operationContext.Err() != nil {
			receipt.State = "paused"
			receipt.Phase = "Initialization was interrupted. Retry to continue."
		}
	}
	if err := s.updateCreation(receipt); err != nil {
		s.config.Logger.Printf("save creation outcome for %s: %v", receipt.Request.Slug, err)
		// A finished goroutine must not leave the page claiming that work is
		// still running when persistence failed. Keep retry available; a later
		// status read can also prove and durably reconcile completed work.
		s.operationMu.Lock()
		current := s.creations[receipt.Request.Slug]
		if current.ReceiptID == receipt.ReceiptID && current.Attempt == receipt.Attempt {
			s.creationStopped[receipt.Request.Slug] = err.Error()
		}
		s.operationMu.Unlock()
	}
}

func (s *Server) initializeCreation(receipt *creationReceipt) error {
	if receipt.Schema == 4 || receipt.Schema == 5 {
		if receipt.Schema == 5 {
			return s.initializePiFork(*receipt)
		}
		return s.initializePiCreation(*receipt)
	}
	if receipt.Schema < 1 || receipt.Schema > 3 {
		return errors.New("complete Pi creation validation is unavailable")
	}
	if err := s.requireCodexSessionBackend(receipt.Request.Slug); err != nil {
		return err
	}
	if receipt.Schema == 2 {
		return errors.New("virtual team creation cannot resume after the direct-team cutover")
	}
	ctx, cancel := context.WithTimeout(s.operationContext, 4*time.Minute)
	defer cancel()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	if receipt.Request.SourceFork != nil {
		if _, err := s.admitAcceptedForkExecution(ctx, *receipt); err != nil {
			return err
		}
	} else if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	if receipt.Validated && s.proveCreation(*receipt) == nil {
		return s.bindCreationUploads(ctx, *receipt)
	}
	request := receipt.Request
	requiredProvider, err := s.inheritedDaybreakStartingProvider(ctx, *receipt)
	if err != nil {
		return err
	}
	var unlockSnapshot func()
	defer func() {
		if unlockSnapshot != nil {
			unlockSnapshot()
		}
	}()
	if request.Source != "" && !receipt.Validated {
		lock := s.messageLock(request.Source)
		if err := lock.Lock(ctx); err != nil {
			return err
		}
		unlockSnapshot = lock.Unlock
	}
	if request.Source != "" && !receipt.Validated {
		source, identity, err := s.creationSource(request.Source)
		if err != nil {
			if errors.Is(err, errSourceIdentityChanged) {
				return fmt.Errorf("%w: %v", errStaleSourcePlan, err)
			}
			return err
		}
		if identity != request.SourceIdentity || source.Codex.ThreadID != request.SourceThreadID {
			return fmt.Errorf("%w: source session changed; the recorded request cannot use its replacement", errStaleSourcePlan)
		}
		s.normalizeInteractivity(ctx, source)
		if !source.Interactive {
			return errors.New("source session is not ready for browser changes")
		}
		if !receipt.Validated {
			if s.config.Codex == nil {
				return errors.New("Codex is unavailable")
			}
			nativeSource := request.SourceThreadID
			if request.SourceFork != nil {
				_, _, current, err := s.creationForkSource(ctx, request.Source)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(current, request.SourceFork) {
					return errors.New("accepted native fork source changed")
				}
				nativeSource = request.SourceFork.ThreadID
			}
			transcript, err := s.config.Codex.ReadThread(ctx, nativeSource)
			if err != nil {
				return err
			}
			if request.Kind == "plan" {
				plan, ok := completedPlan(transcript)
				if !ok || plan.TurnID != request.PlanTurnID || planDigest(plan.Text) != request.PlanSHA256 || (request.PlanText != "" && plan.Text != request.PlanText) {
					return fmt.Errorf("%w: the displayed plan is stale; review the latest plan before implementing it", errStaleSourcePlan)
				}
				if transcript.Status == "active" || transcript.CollaborationMode != "plan" {
					return fmt.Errorf("%w: the source conversation is no longer ready to implement this plan", errStaleSourcePlan)
				}
				if receipt.Schema == 1 && !request.DestinationSettings && request.Model != "" && (transcript.Model != request.Model || transcript.ReasoningEffort != request.Effort) {
					return errors.New("source model settings changed; review the plan before implementing it")
				}
				receipt.Goal = planCreationGoal(request.Source, plan.Text)
				if receipt.Schema == 1 && !request.DestinationSettings {
					receipt.Model = transcript.Model
					receipt.Effort = transcript.ReasoningEffort
				} else if receipt.Schema == 1 {
					models, err := s.modelsForSession(ctx, "", request.Provider)
					if err != nil {
						return err
					}
					settings, err := workspacecodex.ResolveNewThreadSettings(models, codex.ThreadSettings{Model: request.Model, ReasoningEffort: request.Effort})
					if err != nil {
						return err
					}
					receipt.Model, receipt.Effort = settings.Model, settings.ReasoningEffort
				}
			} else {
				var models []codex.Model
				var err error
				if request.SourceFork != nil {
					models, err = s.modelsForAcceptedFork(ctx, *receipt)
				} else {
					models, err = s.modelsForSession(ctx, "", request.Provider)
				}
				if err != nil {
					return err
				}
				settings, err := codex.ResolveForkThreadSettings(models,
					codex.ThreadSettings{Model: transcript.Model, ReasoningEffort: transcript.ReasoningEffort},
					codex.ThreadSettings{Model: request.Model, ReasoningEffort: request.Effort})
				if err != nil {
					return err
				}
				receipt.Model = settings.Model
				receipt.Effort = settings.ReasoningEffort
			}
		}
	}
	// New Daybreak sessions have no source lock to release between validation and launch.
	recheckModels := receipt.Validated || !request.Daybreak
	if !receipt.Validated {
		if request.Kind == "new" {
			receipt.Goal = request.Goal
			settings := codex.ThreadSettings{Model: request.Model, ReasoningEffort: request.Effort}
			if receipt.Schema == 2 || receipt.Schema == 3 {
				settings = codex.ThreadSettings{Model: receipt.Model, ReasoningEffort: receipt.Effort}
			}
			if receipt.Schema == 1 && settings.Model != "" && !request.Daybreak {
				if s.config.Codex == nil {
					return errors.New("Codex model catalog is unavailable")
				}
				models, err := s.modelsForSession(ctx, "", request.Provider)
				if err != nil {
					return err
				}
				settings, err = workspacecodex.ResolveNewThreadSettings(models, settings)
				if err != nil {
					return err
				}
			}
			if receipt.Schema == 1 {
				receipt.Model = settings.Model
				receipt.Effort = settings.ReasoningEffort
			}
		}
		if request.Kind != "fork" && (receipt.Goal == "" || len(receipt.Goal) > session.MaxMessageBytes) {
			return errors.New("initial request is too large or empty")
		}
		if err := s.validateCreationModels(ctx, *receipt, requiredProvider, codex.ThreadSettings{Model: receipt.Model, ReasoningEffort: receipt.Effort}, true); err != nil {
			return err
		}
		if err := s.confirmCreationWorkUploads(ctx, *receipt); err != nil {
			return err
		}
		receipt.Validated = true
		receipt.Phase = "Initializing the conversation and terminal…"
		if err := s.updateCreation(*receipt); err != nil {
			return err
		}
	}
	if unlockSnapshot != nil {
		unlockSnapshot()
		unlockSnapshot = nil
	}
	if recheckModels {
		// Revalidate availability on retries without changing the captured settings.
		allowCapturedDefault := request.Kind == "new" &&
			request.Model == "" && request.Effort == "" &&
			receipt.Model == "" && receipt.Effort == ""
		if err := s.validateCreationModels(ctx, *receipt, requiredProvider, codex.ThreadSettings{Model: receipt.Model, ReasoningEffort: receipt.Effort}, allowCapturedDefault); err != nil {
			return err
		}
	}
	if err := s.confirmCreationWorkUploads(ctx, *receipt); err != nil {
		return err
	}
	args := []string{}
	if request.Kind == "fork" {
		args = []string{"fork", request.Source, request.Slug, "--as-is", "--json"}
	} else {
		file, err := os.CreateTemp(s.creationDirectory(), ".goal-*.txt")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		if _, err = file.WriteString(receipt.Goal); err != nil {
			file.Close()
			return err
		}
		if err = file.Close(); err != nil {
			return err
		}
		args = []string{"start", request.Slug, "--as-is", "--exclusive", "--no-attach", "--goal-file", file.Name(), "--json"}
	}
	if request.AutomaticGoals != nil {
		args = append(args, "--automatic-goals", strconv.FormatBool(*request.AutomaticGoals))
	}
	if request.Daybreak {
		args = append(args, "--daybreak")
	}
	if request.Sensitive {
		args = append(args, "--sensitive")
	}
	if receipt.Schema == 3 {
		if receipt.DirectTeam == nil {
			return errors.New("direct creation receipt has no team snapshot")
		}
		presetPath, err := writeDirectTeamPreset(s.creationDirectory(), *receipt.DirectTeam)
		if err != nil {
			return err
		}
		defer os.Remove(presetPath)
		args = append(args, "--team-preset", presetPath)
	}
	if receipt.Model != "" {
		args = append(args, "--model", receipt.Model)
	}
	if receipt.Effort != "" {
		args = append(args, "--effort", receipt.Effort)
	}
	if request.Provider != "" {
		args = append(args, "--provider", request.Provider)
	}
	if requiredProvider != "" {
		args = append(args, "--require-inherited-provider", requiredProvider)
	}
	args = append(args, "--creation-receipt-id", receipt.ReceiptID, "--creation-evidence", s.creationEvidencePath(*receipt))
	if request.Source != "" {
		args = append(args, "--expected-source", request.Source, "--expected-source-thread", request.SourceThreadID, "--expected-source-identity", request.SourceIdentity)
	}
	// The viewer understands reservations written by the current portal,
	// including managed preparations alongside Codex sessions.
	cli := s.config.DevSession
	if s.config.CodexViewerCLI != nil {
		cli = s.config.CodexViewerCLI()
		if cli == "" {
			return errors.New("Codex creation command selection changed")
		}
	}
	stdout, stderr, err := runCreationCommand(cli, ctx, 210*time.Second, transition, s.creationProgressObserver(*receipt), args...)
	if err != nil {
		if s.proveCreation(*receipt) == nil {
			return s.bindCreationUploads(ctx, *receipt)
		}
		return commandFailure("initialize session", stdout, stderr, err)
	}
	var result struct {
		Slug string `json:"slug"`
	}
	if json.Unmarshal([]byte(stdout), &result) != nil || result.Slug != request.Slug {
		return errors.New("dev-session returned invalid session metadata")
	}
	if err := s.proveCreation(*receipt); err != nil {
		return err
	}
	return s.bindCreationUploads(ctx, *receipt)
}

func writeDirectTeamPreset(directory string, preset teamruntime.Preset) (string, error) {
	if err := validDirectTeamPreset(preset); err != nil {
		return "", err
	}
	data, err := json.Marshal(preset)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(directory, ".direct-team-*.json")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Chmod(0o600); err == nil {
		_, err = file.Write(append(data, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// Peek only the bounded action field. The same-session path retains its full
// runtime locking and transcript checks in sessionAPIForSummary.
func (s *Server) earlyCreationRequest(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) != 2 || r.Method != http.MethodPost || (parts[1] != "fork" && parts[1] != "implement-plan") {
		return false
	}
	if parts[1] == "implement-plan" {
		if s.snajpagentImplementPlan(w, r, parts[0]) {
			return true
		}
		r.Body = http.MaxBytesReader(w, r.Body, session.MaxFormRequestBodyBytes)
		var payload json.RawMessage
		if !s.decodeJSON(w, r, &payload) {
			return true
		}
		var action struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(payload, &action); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
			return true
		}
		r.Body = io.NopCloser(strings.NewReader(string(payload)))
		if strings.TrimSpace(action.Action) != "new" {
			return false
		}
	}
	if parts[1] == "fork" && s.snajpagentForkRequest(w, r, parts[0]) {
		return true
	}
	s.withCreationMutation(w, r, func(*os.File) {
		if parts[1] == "fork" {
			source, err := session.Find(s.config.Workspace, parts[0])
			if err != nil {
				s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
			kind := agentbackend.Codex
			if (source.Schema == 6 || source.Schema == 7) && source.Codex.BindingSchema >= 3 {
				// The strict manifest and marked admission identify this Codex
				// origin. Keep the legacy/Pi workflow classifier unchanged.
				err = s.requireCodexSessionBackend(source.Slug)
			} else {
				kind, _, err = s.workflowPageBackend(source)
			}
			if err != nil {
				workflowError(w, err)
				return
			}
			if kind == agentbackend.Pi {
				s.piForkAPI(w, r, source)
				return
			}
		}
		source, _, err := s.creationSource(parts[0])
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if parts[1] == "fork" {
			s.forkSession(w, r, source)
		} else {
			s.implementPlan(w, r, source)
		}
	})
	return true
}

func (s *Server) acceptPlanCreation(w http.ResponseWriter, r *http.Request, source *session.Summary, request creationRequest) {
	current, identity, err := s.creationSource(source.Slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	request.Source = current.Slug
	request.SourceThreadID = current.Codex.ThreadID
	request.SourceIdentity = identity
	if !messageDigestPattern.MatchString(request.PlanSHA256) || request.PlanTurnID == "" || len(request.PlanTurnID) > 256 ||
		(request.PlanText != "" && planDigest(request.PlanText) != request.PlanSHA256) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "approved plan identity is invalid"})
		return
	}
	if len(request.PlanText)+len(request.Source)+70 > session.MaxMessageBytes {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the approved plan is too large for a new session"})
		return
	}
	input := agentteams.CreationSelectionInput{
		Team:            agentteams.StringPresence{Present: request.teamSubmitted, Value: request.Team},
		CatalogDigest:   agentteams.StringPresence{Present: request.digestSubmitted, Value: request.CatalogDigest},
		Model:           agentteams.StringPresence{Present: request.modelSubmitted && request.Model != "", Value: request.Model},
		ReasoningEffort: agentteams.StringPresence{Present: request.effortSubmitted && request.Effort != "", Value: request.Effort},
	}
	resolved, resolveErr := s.resolveManagedCreation(r.Context(), request, input)
	if resolveErr != nil {
		status := http.StatusBadRequest
		if strings.Contains(resolveErr.Error(), "catalog digest is stale") {
			status = http.StatusConflict
		} else if strings.Contains(resolveErr.Error(), "launch evidence") || strings.Contains(resolveErr.Error(), "Codex socket") {
			status = http.StatusServiceUnavailable
		}
		s.writeJSON(w, status, map[string]string{"error": resolveErr.Error()})
		return
	}
	request = resolved
	settingsModel, settingsEffort := request.Model, request.Effort
	if request.directTeam != nil {
		settingsModel, settingsEffort = request.directTeam.LeadModel, request.directTeam.LeadEffort
	}
	if err := validateCreationSettings(settingsModel, settingsEffort); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	receipt, err := s.acceptCreation(request)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusAccepted, receipt.status())
}

func (s *Server) readCreationBinding(receipt creationReceipt) (bool, error) {
	var binding struct {
		Daybreak               bool                    `json:"daybreak,omitempty"`
		Schema                 int                     `json:"schema"`
		Workspace              string                  `json:"workspace"`
		Slug                   string                  `json:"slug"`
		Kind                   string                  `json:"kind"`
		ReceiptID              string                  `json:"receipt_id"`
		DeletionHistorySHA256  string                  `json:"deletion_history_sha256"`
		SourceThread           string                  `json:"source_thread"`
		SourceFork             *teamruntime.SourceFork `json:"source_fork,omitempty"`
		SourceIdentity         string                  `json:"source_identity"`
		AutomaticGoals         *bool                   `json:"automatic_goals,omitempty"`
		GoalSHA256             *string                 `json:"goal_sha256"`
		Model                  string                  `json:"model"`
		Effort                 string                  `json:"effort"`
		AgentTeamBinding       string                  `json:"agent_team_binding,omitempty"`
		AgentTeamBindingDigest string                  `json:"agent_team_binding_digest,omitempty"`
		DirectTeam             *teamruntime.Preset     `json:"direct_team,omitempty"`
	}
	if err := readCreationJSON(s.creationEvidencePath(receipt)+".request", &binding); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	kind, goalMatches := "start", binding.GoalSHA256 != nil && *binding.GoalSHA256 == creationGoalDigest(receipt.Goal)
	if receipt.Request.Kind == "fork" {
		kind, goalMatches = "fork", binding.GoalSHA256 == nil
	}
	if !receipt.Validated || binding.Schema != receipt.Schema || binding.Workspace != s.config.Workspace || binding.Slug != receipt.Request.Slug || binding.Kind != kind ||
		binding.ReceiptID != receipt.ReceiptID || binding.SourceThread != receipt.Request.SourceThreadID || binding.SourceIdentity != receipt.Request.SourceIdentity || !reflect.DeepEqual(binding.SourceFork, receipt.Request.SourceFork) ||
		!reflect.DeepEqual(binding.AutomaticGoals, receipt.Request.AutomaticGoals) || binding.Daybreak != receipt.Request.Daybreak || !goalMatches || binding.Model != receipt.Model || binding.Effort != receipt.Effort || binding.DeletionHistorySHA256 != receipt.DeletionHistorySHA256 {
		return false, errors.New("creation binding does not match the recorded request")
	}
	if receipt.Schema == 2 {
		if binding.AgentTeamBinding != receipt.AgentTeamBinding ||
			binding.AgentTeamBindingDigest != receipt.AgentTeamBindingDigest {
			return false, errors.New("managed creation binding does not match the recorded request")
		}
	}
	if receipt.Schema == 3 {
		if receipt.DirectTeam == nil || binding.DirectTeam == nil || !reflect.DeepEqual(*binding.DirectTeam, *receipt.DirectTeam) {
			return false, errors.New("direct creation binding does not match the recorded request")
		}
	}
	return true, nil
}

func (s *Server) validateCreationModels(ctx context.Context, receipt creationReceipt, requiredProvider string, settings codex.ThreadSettings, allowDefault bool) error {
	if receipt.Request.Daybreak {
		provider := receipt.Request.Provider
		if requiredProvider != "" {
			provider = requiredProvider
		}
		return s.validateDaybreakCreation(ctx, provider, settings, receipt.DirectTeam)
	}
	if receipt.Request.SourceFork != nil {
		return s.validateAcceptedForkModelSettings(ctx, receipt, settings, allowDefault)
	}
	return s.validateModelSettings(ctx, settings, allowDefault, "", receipt.Request.Provider)
}

func (s *Server) validateDaybreakCreation(ctx context.Context, provider string, lead codex.ThreadSettings, preset *teamruntime.Preset) error {
	models, err := s.creationProviderModels(ctx, provider)
	if err != nil {
		return err
	}
	return validateDaybreakCreationModels(models, lead, preset)
}

func (s *Server) creationProviderModels(ctx context.Context, provider string) ([]codex.Model, error) {
	if s.config.Codex == nil {
		return nil, errors.New("Codex model catalog is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.modelsForSession(ctx, "", provider)
}

func validateDirectCreationModels(models []codex.Model, lead codex.ThreadSettings, preset *teamruntime.Preset) error {
	if preset == nil {
		return validateModelMembership(models, lead, true)
	}
	lead.Model, lead.ReasoningEffort = preset.LeadModel, preset.LeadEffort
	if _, err := workspacecodex.ResolveNewThreadSettings(models, lead); err != nil {
		return fmt.Errorf("lead: %w", err)
	}
	for _, member := range preset.Members {
		settings := codex.ThreadSettings{Model: member.Model, ReasoningEffort: member.Effort}
		if _, err := workspacecodex.ResolveNewThreadSettings(models, settings); err != nil {
			return fmt.Errorf("%s: %w", member.Address, err)
		}
	}
	return nil
}

func validateDaybreakCreationModels(models []codex.Model, lead codex.ThreadSettings, preset *teamruntime.Preset) error {
	var members []teamruntime.MemberSpec
	if preset != nil {
		lead.Model, lead.ReasoningEffort = preset.LeadModel, preset.LeadEffort
		members = preset.Members
	}
	return teamruntime.ValidateDaybreakWorkers(models, lead, members)
}
