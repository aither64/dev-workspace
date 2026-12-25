// Package teamruntime owns the small, durable roster that connects a
// development session to independent Codex threads.  It deliberately does not
// store message bodies: each member's Codex thread is the message history.
package teamruntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"golang.org/x/sys/unix"
)

const (
	schema         = 1
	maxRosterBytes = 256 * 1024
)

var fullTeamIDPattern = regexp.MustCompile(`^delegated(?:_[0-9]+)?$`)

var rolePattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var projectUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var messageIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// Roster is the durable identity of an independent team.  Lead is always the
// session's normal root conversation and therefore has no separate member
// record.
type Roster struct {
	Schema           int                 `json:"schema"`
	Workspace        string              `json:"workspace"`
	Slug             string              `json:"slug"`
	RootThreadID     string              `json:"rootThreadId"`
	Revision         uint64              `json:"revision"`
	CreatedAt        time.Time           `json:"createdAt"`
	UpdatedAt        time.Time           `json:"updatedAt"`
	PresetID         string              `json:"presetId,omitempty"`
	CatalogDigest    string              `json:"catalogDigest,omitempty"`
	TeamDigest       string              `json:"teamDigest,omitempty"`
	LeadModel        string              `json:"leadModel,omitempty"`
	LeadEffort       string              `json:"leadEffort,omitempty"`
	LeadInstructions string              `json:"leadInstructions,omitempty"`
	ForkSource       *ForkSourceSnapshot `json:"forkSource,omitempty"`
	Members          []Member            `json:"members"`
}

// ForkSourceSnapshot is the immutable source roster selection used by every
// retry of a destination fork. The digest also detects later source mutations
// whenever the source roster remains readable.
// SourceFork freezes current native sources at the browser/CLI acceptance
// boundary. Original roster/root fields remain the logical provenance.
type SourceFork struct {
	Incarnation  string             `json:"incarnation"`
	Revision     uint64             `json:"revision"`
	ThreadID     string             `json:"threadId"`
	RosterDigest *string            `json:"rosterDigest"`
	Members      []SourceForkMember `json:"members"`
}
type SourceForkMember struct {
	Member           string `json:"member"`
	OriginalThreadID string `json:"originalThreadId"`
	ThreadID         string `json:"threadId"`
}

func (source SourceFork) Validate() error {
	validThread := func(id string) bool {
		return len(id) > 0 && len(id) <= 512 && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsSpace) && !strings.ContainsRune(id, 0)
	}
	if !digestPattern.MatchString(source.Incarnation) || source.Revision == 0 || !validThread(source.ThreadID) || source.Members == nil || source.RosterDigest != nil && !digestPattern.MatchString(*source.RosterDigest) || source.RosterDigest == nil && len(source.Members) != 0 {
		return errors.New("invalid accepted native fork source")
	}
	members, origins, threads := map[string]bool{}, map[string]bool{}, map[string]bool{source.ThreadID: true}
	previous := ""
	for _, m := range source.Members {
		if !codexproviders.ValidID(m.Member) || m.Member == "lead" || m.Member <= previous || !validThread(m.OriginalThreadID) || !validThread(m.ThreadID) || members[m.Member] || origins[m.OriginalThreadID] || threads[m.ThreadID] {
			return errors.New("invalid or duplicate accepted fork member")
		}
		members[m.Member], origins[m.OriginalThreadID], threads[m.ThreadID] = true, true, true
		previous = m.Member
	}
	return nil
}
func (source *SourceFork) UnmarshalJSON(data []byte) error {
	type plain SourceFork
	var fields map[string]json.RawMessage
	if err := monitoroperation.DecodeMixedPiRecord(data, &fields, maxRosterBytes); err != nil {
		return err
	}
	for _, key := range []string{"incarnation", "revision", "threadId", "rosterDigest", "members"} {
		if _, ok := fields[key]; !ok {
			return errors.New("incomplete accepted fork source")
		}
	}
	var value plain
	if err := monitoroperation.DecodeMixedPiRecord(data, &value, maxRosterBytes); err != nil {
		return err
	}
	*source = SourceFork(value)
	return source.Validate()
}

type ForkSourceSnapshot struct {
	Workspace            string             `json:"workspace"`
	Slug                 string             `json:"slug"`
	RootThreadID         string             `json:"rootThreadId"`
	SourceNativeThreadID string             `json:"sourceNativeThreadId,omitempty"`
	Revision             uint64             `json:"revision"`
	Digest               string             `json:"digest"`
	Members              []ForkSourceMember `json:"members"`
}

type ForkSourceMember struct {
	Address              string `json:"address"`
	Role                 string `json:"role"`
	Index                uint64 `json:"index"`
	Thread               string `json:"threadId"`
	SourceNativeThreadID string `json:"sourceNativeThreadId,omitempty"`
	Model                string `json:"model"`
	Effort               string `json:"reasoningEffort"`
	Behavior             string `json:"behavior"`
	Purpose              string `json:"purpose,omitempty"`
	Instructions         string `json:"instructions,omitempty"`
	Access               string `json:"access"`
	PolicyCatalogDigest  string `json:"policyCatalogDigest,omitempty"`
	State                string `json:"state"`
}

// The containing legacy roster remains permissive; a present native-source
// extension must nevertheless be complete and cannot mean empty/legacy.
func (source *ForkSourceSnapshot) UnmarshalJSON(data []byte) error {
	type plain ForkSourceSnapshot
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	_, native := fields["sourceNativeThreadId"]
	valid := func(id string) bool {
		return id != "" && len(id) <= 512 && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsSpace) && !strings.ContainsRune(id, 0)
	}
	if native && !valid(value.SourceNativeThreadID) {
		return errors.New("invalid frozen native root source")
	}
	var members []map[string]json.RawMessage
	if err := json.Unmarshal(fields["members"], &members); err != nil {
		return err
	}
	if len(members) != len(value.Members) {
		return errors.New("frozen native source member count changed")
	}
	for index, raw := range members {
		_, present := raw["sourceNativeThreadId"]
		expected := native && value.Members[index].State != "removed"
		if present != expected || present && !valid(value.Members[index].SourceNativeThreadID) {
			return errors.New("incomplete frozen native member source")
		}
	}
	*source = ForkSourceSnapshot(value)
	return nil
}

type Member struct {
	InitialDaybreak     bool       `json:"initialDaybreak,omitempty"`
	Address             string     `json:"address"`
	Role                string     `json:"role"`
	Index               uint64     `json:"index"`
	Thread              string     `json:"threadId"`
	Model               string     `json:"model,omitempty"`
	Effort              string     `json:"reasoningEffort,omitempty"`
	Behavior            string     `json:"behavior,omitempty"`
	Purpose             string     `json:"purpose,omitempty"`
	Instructions        string     `json:"instructions,omitempty"`
	Access              string     `json:"access,omitempty"`
	PolicyCatalogDigest string     `json:"policyCatalogDigest,omitempty"`
	ProjectID           string     `json:"projectId,omitempty"`
	CreateAttempted     bool       `json:"createAttempted,omitempty"`
	BootstrapAttempted  bool       `json:"bootstrapAttempted,omitempty"`
	RetireIntent        string     `json:"retireIntent,omitempty"`
	State               string     `json:"state"`
	AddedAt             time.Time  `json:"addedAt"`
	RemovedAt           *time.Time `json:"removedAt,omitempty"`
}

type Preset struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	Roles            []string     `json:"roles"`
	CatalogDigest    string       `json:"catalogDigest,omitempty"`
	TeamDigest       string       `json:"teamDigest,omitempty"`
	LeadModel        string       `json:"leadModel,omitempty"`
	LeadEffort       string       `json:"leadEffort,omitempty"`
	LeadInstructions string       `json:"leadInstructions,omitempty"`
	Members          []MemberSpec `json:"members"`
}

// DaybreakWorkerError identifies the first worker that failed validation.
type DaybreakWorkerError struct {
	Worker string
	Model  string
	Err    error
}

func (e *DaybreakWorkerError) Error() string { return fmt.Sprintf("%s: %v", e.Worker, e.Err) }
func (e *DaybreakWorkerError) Unwrap() error { return e.Err }

// ValidateDaybreakWorkers checks the frozen team against a single provider catalog.
func ValidateDaybreakWorkers(models []codex.Model, lead codex.ThreadSettings, members []MemberSpec) error {
	return validateDaybreakWorkers(models, lead, members, false)
}

func ValidateDaybreakBlueWorkers(models []codex.Model, lead codex.ThreadSettings, members []MemberSpec) error {
	return validateDaybreakWorkers(models, lead, members, true)
}

func validateDaybreakWorkers(models []codex.Model, lead codex.ThreadSettings, members []MemberSpec, blue bool) error {
	validate := func(address string, settings codex.ThreadSettings) error {
		settings.Daybreak = "on"
		if blue && settings.Model == DaybreakBluePreset {
			return &DaybreakWorkerError{Worker: address, Model: settings.Model, Err: errors.New("select a Codex model")}
		}
		_, err := workspacecodex.ResolveNewThreadSettings(models, settings)
		if err == nil && blue && !advertisesDaybreakBlue(models, settings.Model) {
			err = fmt.Errorf("Daybreak Blue is unavailable for %q", settings.Model)
		}
		if err != nil {
			return &DaybreakWorkerError{Worker: address, Model: settings.Model, Err: err}
		}
		return nil
	}
	if err := validate("lead", lead); err != nil {
		return err
	}
	for _, member := range members {
		settings := codex.ThreadSettings{Model: member.Model, ReasoningEffort: member.Effort}
		if err := validate(member.Address, settings); err != nil {
			return err
		}
	}
	return nil
}

func (preset Preset) MemberCount() int {
	if preset.CatalogDigest == "" && len(preset.Members) == 0 {
		return len(preset.Roles) + 1
	}
	return len(preset.Members) + 1
}

func (preset Preset) RoleSummary() string {
	counts := map[string]int{"lead": 1}
	if preset.CatalogDigest == "" && len(preset.Members) == 0 {
		for _, role := range preset.Roles {
			counts[role]++
		}
	} else {
		for _, member := range preset.Members {
			counts[member.Role]++
		}
	}
	roles := []string{"lead", "architect", "implementer", "reviewer"}
	extraRoles := make([]string, 0)
	for role := range counts {
		if role != "lead" && role != "architect" && role != "implementer" && role != "reviewer" {
			extraRoles = append(extraRoles, role)
		}
	}
	sort.Strings(extraRoles)
	roles = append(roles, extraRoles...)
	parts := make([]string, 0, len(counts))
	for _, role := range roles {
		count := counts[role]
		if count == 0 {
			continue
		}
		label := role
		if count != 1 {
			label += "s"
		}
		parts = append(parts, fmt.Sprintf("%d %s", count, label))
	}
	return strings.Join(parts, ", ")
}

// ValidateCreationSize checks a fresh selection before any receipt or root is
// created. Reserve the largest filesystem component for the eventual CLI slug
// and include the creating journal envelope, JSON escaping and trailing newline.
// Retained selections keep their original validation and byte limits.
func (preset Preset) ValidateCreationSize() error {
	journal := map[string]any{
		"schema": 3, "slug": strings.Repeat("s", 255),
		"goal_sha256": strings.Repeat("0", 64), "run_codex": true,
		"state": "creating", "model": preset.LeadModel, "effort": preset.LeadEffort,
		"direct_team": preset, "tmux_identity": strings.Repeat("0", 64), "sensitive": true,
	}
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	if len(data)+1 > agentteams.MaxCreationJournalBytes {
		return errors.New("starting team exceeds the 64 KiB creation journal limit")
	}
	return nil
}

type MemberSpec struct {
	Role         string `json:"role"`
	Address      string `json:"address"`
	Model        string `json:"model"`
	Effort       string `json:"reasoningEffort"`
	Behavior     string `json:"behavior"`
	Purpose      string `json:"purpose,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	Access       string `json:"access"`
}

// Legacy rosters predate retained instructions. Keep their original behavioral
// text so an installed catalog update cannot alter an existing member's job.
var legacyBehaviorInstructions = map[string]string{
	"designer":    "Develop and assess the technical design. Do not edit application source.",
	"implementer": "Implement the assigned change and keep unrelated files untouched.",
	"reviewer":    "Independently review the assigned change for correctness, security, and verification gaps. Do not edit application source.",
}

var purposeForBehavior = map[string]string{
	"designer": "design", "implementer": "implementation", "reviewer": "review", "general": "general",
}

func validateMemberPolicy(role, behavior, purpose, instructions, access string) error {
	if !rolePattern.MatchString(role) || role == "lead" || role == "team_lead" ||
		purposeForBehavior[behavior] == "" || (purpose != "" && purpose != purposeForBehavior[behavior]) ||
		!validRetainedInstructions(instructions) || (access != "read_only" && access != "workspace_write") {
		return fmt.Errorf("team role %s has invalid retained policy", role)
	}
	if purpose == "" || instructions == "" {
		legacy := map[string]string{"architect": "designer", "implementer": "implementer", "reviewer": "reviewer"}
		if purpose != "" || instructions != "" || behavior != legacy[role] || access != map[string]string{
			"architect": "read_only", "implementer": "workspace_write", "reviewer": "read_only",
		}[role] {
			return fmt.Errorf("team role %s has incomplete retained policy", role)
		}
	} else if (purpose == "implementation" && access != "workspace_write") ||
		(purpose == "review" && access != "read_only") {
		return fmt.Errorf("team role %s has incompatible access", role)
	}
	return nil
}

func validRetainedInstructions(instructions string) bool {
	return len(instructions) <= 4096 && utf8.ValidString(instructions) && !strings.ContainsRune(instructions, '\x00')
}

func memberPolicy(workspace, slug string, member Member) (codex.ThreadPolicy, error) {
	if err := validateMemberPolicy(member.Role, member.Behavior, member.Purpose, member.Instructions, member.Access); err != nil {
		return codex.ThreadPolicy{}, err
	}
	instructions := member.Instructions
	if instructions == "" {
		instructions = legacyBehaviorInstructions[member.Behavior]
	}
	var sandbox string
	switch member.Access {
	case "read_only":
		sandbox = "read-only"
	case "workspace_write":
		sandbox = "workspace-write"
	}
	if !session.ValidSlug(slug) || workspace == "" || member.Address == "" {
		return codex.ThreadPolicy{}, errors.New("member policy has incomplete session identity")
	}
	identity := fmt.Sprintf("This Codex conversation is bound to development session %q in workspace %q as team member %q. Before working as this session, run dev-session current and confirm it prints this session slug. DEV_SESSION_SLUG and DEV_SESSION_WORKSPACE must either both be absent or both match this binding. Stop and report any mismatch. %s\n\n", slug, workspace, member.Address, session.CrossSessionReadInstructions+" "+workspacecodex.CoordinationInstructions)
	return codex.ThreadPolicy{DeveloperInstructions: session.SensitiveInstructions(workspace, slug) + identity + instructions, Sandbox: sandbox}, nil
}

func validateCatalogInstructions(catalog *agentteams.Catalog, teamID, roleName string, role agentteams.Role) error {
	if len(catalog.NativeAgentConfigs.Roles) == 0 {
		// Hand-constructed catalog fixtures have no generated native variants.
		return nil
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(role.Instructions)))
	for _, variant := range catalog.NativeAgentConfigs.Roles {
		if variant.Team == teamID && variant.Role == roleName && variant.Effort == role.Effort {
			if variant.Identity.BehaviorDigest != want {
				return fmt.Errorf("catalog instructions for %s/%s differ from this runtime", teamID, roleName)
			}
			return nil
		}
	}
	return fmt.Errorf("catalog has no instructions for %s/%s", teamID, roleName)
}

type ResolvedRole struct {
	agentteams.Role
	Source string
}

// ResolveRole uses the same policy order for browser defaults and member creation.
func ResolveRole(catalog *agentteams.Catalog, teamID, role string, managed bool) (ResolvedRole, error) {
	if catalog == nil {
		if managed {
			return ResolvedRole{}, errors.New("installed team catalog is required to add a member")
		}
		// Unmanaged installations have no pinned catalog. Keep their supported
		// direct roles explicit, rather than creating an ungoverned thread.
		switch role {
		case "architect":
			return ResolvedRole{Role: agentteams.Role{Behavior: "designer", Access: "read_only"}, Source: "unmanaged"}, nil
		case "implementer":
			return ResolvedRole{Role: agentteams.Role{Behavior: "implementer", Access: "workspace_write"}, Source: "unmanaged"}, nil
		case "reviewer":
			return ResolvedRole{Role: agentteams.Role{Behavior: "reviewer", Access: "read_only"}, Source: "unmanaged"}, nil
		default:
			return ResolvedRole{}, errors.New("team role has no policy; choose architect, implementer, or reviewer")
		}
	}
	if !digestPattern.MatchString(catalog.CatalogDigest) {
		return ResolvedRole{}, errors.New("installed team catalog has no valid digest")
	}
	if role == "lead" || role == "team_lead" {
		return ResolvedRole{}, errors.New("lead cannot be added as a member")
	}
	find := func(id string) (agentteams.Role, bool, error) {
		team, ok := catalog.Teams[id]
		if !ok {
			return agentteams.Role{}, false, nil
		}
		name := role
		candidate, ok := team.Roles[name]
		if !ok && name == "architect" {
			name = "designer"
			candidate, ok = team.Roles[name]
		}
		if !ok || name == "team_lead" {
			return agentteams.Role{}, false, nil
		}
		if err := validateMemberPolicy(role, candidate.Behavior, candidate.Purpose, candidate.Instructions, candidate.Access); err != nil {
			return agentteams.Role{}, false, err
		}
		if err := validateCatalogInstructions(catalog, id, name, candidate); err != nil {
			return agentteams.Role{}, false, err
		}
		return candidate, true, nil
	}
	// A retained team's own role wins. Otherwise the configured development
	// default supplies additions to older or smaller teams.
	preferred := []string{teamID}
	if catalog.DefaultDevelopmentTeam != nil {
		preferred = append(preferred, *catalog.DefaultDevelopmentTeam)
	}
	preferred = append(preferred, catalog.DefaultTeam)
	seen := map[string]bool{}
	for _, id := range preferred {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		found, ok, err := find(id)
		if err != nil {
			return ResolvedRole{}, err
		}
		if ok {
			return ResolvedRole{Role: found, Source: id}, nil
		}
	}
	ids := make([]string, 0, len(catalog.Teams))
	for id := range catalog.Teams {
		if !seen[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var found *agentteams.Role
	var source string
	for _, id := range ids {
		candidate, ok, err := find(id)
		if err != nil {
			return ResolvedRole{}, err
		}
		if !ok {
			continue
		}
		if found != nil && (found.Behavior != candidate.Behavior || found.Purpose != candidate.Purpose ||
			found.Instructions != candidate.Instructions || found.Access != candidate.Access ||
			found.Model != candidate.Model || found.Effort != candidate.Effort) {
			return ResolvedRole{}, fmt.Errorf("team role %s has conflicting catalog policies", role)
		}
		copy := candidate
		if found == nil {
			found = &copy
			source = id
		}
	}
	if found == nil {
		return ResolvedRole{}, fmt.Errorf("team role %s has no pinned catalog policy", role)
	}
	return ResolvedRole{Role: *found, Source: source}, nil
}

func catalogRole(catalog *agentteams.Catalog, teamID, role string, managed bool) (agentteams.Role, error) {
	resolved, err := ResolveRole(catalog, teamID, role, managed)
	return resolved.Role, err
}

// PresetsFromCatalog projects the installed site policy into real persistent
// threads. The old managed catalog is an immutable source of settings, not a
// virtual-team dispatcher. Its designer role has the user-facing address
// `architect0` in the direct roster.
func PresetsFromCatalog(catalog agentteams.Catalog) ([]Preset, error) {
	return presetsFromCatalog(catalog, pairedStartingModels)
}

// A paired portal can update starting models before the profile owning its
// execution policy is replaced. An ordinary installation uses the catalog.
var pairedStartingModels string

func presetsFromCatalog(catalog agentteams.Catalog, models string) ([]Preset, error) {
	if catalog.CatalogDigest == "" {
		return nil, errors.New("installed team catalog has no digest")
	}
	ids := make([]string, 0, len(catalog.Teams))
	for id := range catalog.Teams {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	presets := make([]Preset, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			return nil, errors.New("installed team catalog has an empty team ID")
		}
		team := catalog.Teams[id]
		lead, ok := team.Roles["team_lead"]
		if !ok || lead.Model == "" || lead.Effort == "" || lead.Purpose != "lead" ||
			lead.Instructions == "" || team.TeamDigest == "" {
			return nil, fmt.Errorf("team %s has incomplete lead settings", id)
		}
		if err := validateCatalogInstructions(&catalog, id, "team_lead", lead); err != nil {
			return nil, err
		}
		name := map[string]string{"solo": "Solo", "delegated": "Full team", "lead_designed": "Lead-designed team", "lead_reviewed": "Lead and reviewer"}[id]
		if fullTeamIDPattern.MatchString(id) {
			count := team.InitialMemberCount("implementer")
			if _, exists := team.Roles["implementer"]; !exists {
				count = 0
			}
			noun := "implementers"
			if count == 1 {
				noun = "implementer"
			}
			name = fmt.Sprintf("Full team (%d %s)", count, noun)
		}
		if name == "" {
			name = strings.ReplaceAll(id, "_", " ")
			name = strings.ToUpper(name[:1]) + name[1:]
		}
		preset := Preset{ID: id, Name: name, Description: team.Description, Members: []MemberSpec{},
			CatalogDigest: catalog.CatalogDigest, TeamDigest: team.TeamDigest,
			LeadModel: lead.Model, LeadEffort: lead.Effort, LeadInstructions: lead.Instructions,
			Roles: []string{"lead"}}
		roleNames := make([]string, 0, len(team.Roles))
		for roleName := range team.Roles {
			if roleName != "team_lead" {
				roleNames = append(roleNames, roleName)
			}
		}
		sort.Strings(roleNames)
		addresses := make(map[string]bool, len(roleNames))
		memberAddresses := make(map[string]bool)
		for _, roleName := range roleNames {
			role := team.Roles[roleName]
			addressRole := roleName
			if addressRole == "designer" {
				addressRole = "architect"
			}
			if !rolePattern.MatchString(addressRole) || addressRole == "lead" || addresses[addressRole] ||
				role.Model == "" || role.Effort == "" {
				return nil, fmt.Errorf("team %s has invalid direct member %s", id, roleName)
			}
			addresses[addressRole] = true
			if err := validateMemberPolicy(addressRole, role.Behavior, role.Purpose, role.Instructions, role.Access); err != nil {
				return nil, fmt.Errorf("team %s member %s: %w", id, roleName, err)
			}
			if err := validateCatalogInstructions(&catalog, id, roleName, role); err != nil {
				return nil, err
			}
			count := team.InitialMemberCount(roleName)
			if count < 1 || count > 63 || len(preset.Members)+count > 63 {
				return nil, fmt.Errorf("team %s has invalid initial member count", id)
			}
			for index := 0; index < count; index++ {
				address := fmt.Sprintf("%s%d", addressRole, index)
				if memberAddresses[address] {
					return nil, fmt.Errorf("team %s has duplicate member address %s", id, address)
				}
				memberAddresses[address] = true
				preset.Members = append(preset.Members, MemberSpec{Role: addressRole,
					Address: address, Model: role.Model, Effort: role.Effort,
					Behavior: role.Behavior, Purpose: role.Purpose, Instructions: role.Instructions, Access: role.Access})
				preset.Roles = append(preset.Roles, address)
			}
		}
		if models != "" {
			if roleModels(models) == nil {
				return nil, errors.New("invalid paired starting models")
			}
			mapped, err := ProjectDaybreakPreset(preset, models)
			if err != nil {
				return nil, err
			}
			preset = mapped
		}
		presets = append(presets, preset)
	}
	return presets, nil
}

func FindCatalogPreset(catalog agentteams.Catalog, id string) (Preset, error) {
	return findCatalogPreset(catalog, id, pairedStartingModels)
}

// SourceCatalogPreset is only for matching receipts issued by the profile
// before a paired portal changed its starting models.
func SourceCatalogPreset(catalog agentteams.Catalog, id string) (Preset, error) {
	return findCatalogPreset(catalog, id, "")
}

func findCatalogPreset(catalog agentteams.Catalog, id, models string) (Preset, error) {
	presets, err := presetsFromCatalog(catalog, models)
	if err != nil {
		return Preset{}, err
	}
	for _, preset := range presets {
		if preset.ID == id {
			if err := preset.ValidateCreationSize(); err != nil {
				return Preset{}, err
			}
			return preset, nil
		}
	}
	return Preset{}, errors.New("unknown team preset")
}

func Presets() []Preset {
	return []Preset{
		{ID: "solo", Name: "Solo", Description: "lead", Roles: nil, Members: []MemberSpec{}},
		{ID: "delivery", Name: "Delivery", Description: "lead · implementer0 · reviewer0", Roles: []string{"implementer", "reviewer"}, Members: []MemberSpec{}},
		{ID: "full", Name: "Full team", Description: "lead · architect0 · implementer0 · reviewer0", Roles: []string{"architect", "implementer", "reviewer"}, Members: []MemberSpec{}},
	}
}

func FindPreset(id string) (Preset, bool) {
	for _, preset := range Presets() {
		if preset.ID == id {
			return preset, true
		}
	}
	return Preset{}, false
}

func (roster Roster) Validate(workspace, slug, rootThreadID string) error {
	if roster.Schema != schema || roster.Workspace != workspace || roster.Slug != slug ||
		roster.RootThreadID != rootThreadID || roster.Revision == 0 || !session.ValidSlug(slug) {
		return errors.New("team roster has the wrong session identity")
	}
	if roster.PresetID != "" {
		if !session.ValidSlug(roster.PresetID) || !digestPattern.MatchString(roster.CatalogDigest) ||
			!digestPattern.MatchString(roster.TeamDigest) || roster.LeadModel == "" || roster.LeadEffort == "" ||
			!validRetainedInstructions(roster.LeadInstructions) {
			return errors.New("team roster has an invalid preset identity")
		}
	} else if roster.CatalogDigest != "" || roster.TeamDigest != "" || roster.LeadModel != "" ||
		roster.LeadEffort != "" || roster.LeadInstructions != "" {
		return errors.New("team roster has settings without a preset")
	}
	if roster.ForkSource != nil {
		source := roster.ForkSource
		if source.Workspace != workspace || !session.ValidSlug(source.Slug) || source.Slug == slug ||
			source.RootThreadID == "" || source.Revision == 0 || !digestPattern.MatchString(source.Digest) {
			return errors.New("team roster has an invalid fork source snapshot")
		}
	}
	seen := make(map[string]struct{}, len(roster.Members))
	seenThreads := make(map[string]struct{}, len(roster.Members))
	for _, member := range roster.Members {
		if !rolePattern.MatchString(member.Role) || member.Address != fmt.Sprintf("%s%d", member.Role, member.Index) ||
			(member.State != "creating" && member.State != "ready" && member.State != "archived" && member.State != "removed") || member.AddedAt.IsZero() ||
			(member.Thread == "" && member.State != "creating" && member.State != "removed") {
			return errors.New("team roster contains an invalid member")
		}
		if _, found := seen[member.Address]; found {
			return errors.New("team roster contains a duplicate member address")
		}
		seen[member.Address] = struct{}{}
		if member.Thread != "" {
			if member.Thread == rootThreadID {
				return errors.New("team roster member uses the root thread")
			}
			if _, found := seenThreads[member.Thread]; found {
				return errors.New("team roster contains a duplicate member thread")
			}
			seenThreads[member.Thread] = struct{}{}
		}
		if member.Behavior != "" || member.Access != "" {
			if err := validateMemberPolicy(member.Role, member.Behavior, member.Purpose, member.Instructions, member.Access); err != nil {
				return fmt.Errorf("team roster member %s policy: %w", member.Address, err)
			}
		} else if member.Purpose != "" || member.Instructions != "" {
			return errors.New("team roster member has instructions without a policy")
		}
		if member.PolicyCatalogDigest != "" && !digestPattern.MatchString(member.PolicyCatalogDigest) {
			return errors.New("team roster member has an invalid policy catalog digest")
		}
		if member.PolicyCatalogDigest != "" && (member.Behavior == "" || member.Access == "") {
			return errors.New("team roster member has a catalog digest without policy")
		}
		if member.ProjectID != "" && member.ProjectID != memberProjectKey(workspace, slug, rootThreadID, member.Address) &&
			!projectUUIDPattern.MatchString(member.ProjectID) {
			return errors.New("team roster member has the wrong project identity")
		}
		if member.CreateAttempted && member.ProjectID == "" && roster.ForkSource == nil {
			return errors.New("team roster member has an attempt without a project identity")
		}
		if member.BootstrapAttempted && member.Thread == "" {
			return errors.New("team roster member has a bootstrap attempt without a thread")
		}
		if member.RetireIntent != "" && (member.RetireIntent != "replace" && member.RetireIntent != "remove" ||
			member.Thread == "" || !projectUUIDPattern.MatchString(member.ProjectID) ||
			(member.State != "creating" && member.State != "ready")) {
			return errors.New("team roster member has an invalid retirement reservation")
		}
	}
	return nil
}

// memberProjectKey is also the synthetic projectId used by the first direct-team
// release. Keep it stable so project/create replays and legacy recovery work.
func memberProjectKey(workspace, slug, rootThreadID, address string) string {
	data, _ := json.Marshal([]string{workspace, slug, rootThreadID, address})
	digest := sha256.Sum256(data)
	return "dev-workspace-member:" + hex.EncodeToString(digest[:])
}

func memberBootstrapMarker(slug, address, threadID string) string {
	return fmt.Sprintf("Internal team member initialization for %s in session %s (thread %s). No assignment has been sent yet.", address, slug, threadID)
}

func snapshotSource(source *Roster) (*ForkSourceSnapshot, error) {
	data, err := json.Marshal(source)
	if err != nil {
		return nil, fmt.Errorf("encode fork source roster: %w", err)
	}
	digest := sha256.Sum256(data)
	snapshot := &ForkSourceSnapshot{Workspace: source.Workspace, Slug: source.Slug,
		RootThreadID: source.RootThreadID, Revision: source.Revision,
		Digest: hex.EncodeToString(digest[:]), Members: make([]ForkSourceMember, 0, len(source.Members))}
	for _, member := range source.Members {
		snapshot.Members = append(snapshot.Members, ForkSourceMember{
			Address: member.Address, Role: member.Role, Index: member.Index,
			Thread: member.Thread, Model: member.Model, Effort: member.Effort,
			Behavior: member.Behavior, Purpose: member.Purpose, Instructions: member.Instructions, Access: member.Access,
			PolicyCatalogDigest: member.PolicyCatalogDigest, State: member.State,
		})
	}
	return snapshot, nil
}

type Store struct {
	directory string
	workspace string
	stateRoot string
}

func NewStore(stateRoot, workspace string) (*Store, error) {
	if stateRoot == "" || workspace == "" || !filepath.IsAbs(stateRoot) || filepath.Clean(stateRoot) != stateRoot ||
		!filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return nil, errors.New("team roster requires canonical absolute state and workspace paths")
	}
	return &Store{directory: userstate.WorkspaceDirectory(stateRoot, "codex-teams", workspace), workspace: workspace, stateRoot: stateRoot}, nil
}

// Marked Codex sessions use the existing host socket layout only as a locator.
// Private state, authority, origin/incarnation and revision establish identity.
func (store *Store) codexBindingContext(summary *session.Summary) (*codexproviders.State, session.RuntimeAuthority, error) {
	state, err := store.codexBindingState(summary)
	if err != nil || state == nil {
		return state, session.RuntimeAuthority{}, err
	}
	authority, err := session.LoadRuntimeAuthority(filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority"), summary.Slug, store.workspace)
	return state, authority, err
}

func (store *Store) codexBindingState(summary *session.Summary) (*codexproviders.State, error) {
	if summary.Codex.BindingSchema < 3 {
		return nil, nil
	}
	return store.codexProviderState(summary)
}

// providerCountContext is the count-only legacy route reader. Unlike the
// generic binding context, it validates committed provider state and runtime
// authority before a session has acquired a binding marker.
func (store *Store) providerCountContext(summary *session.Summary) (*codexproviders.State, session.RuntimeAuthority, error) {
	state, err := store.codexProviderState(summary)
	if err != nil {
		return nil, session.RuntimeAuthority{}, err
	}
	authority, err := session.LoadRuntimeAuthority(filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority"), summary.Slug, store.workspace)
	return state, authority, err
}

func (store *Store) codexProviderState(summary *session.Summary) (*codexproviders.State, error) {
	socket := summary.Codex.SocketPath
	name := filepath.Base(filepath.Dir(socket))
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || filepath.Base(socket) != "app-server.sock" || !codexproviders.ValidID(name) {
		return nil, errors.New("binding runtime locator is invalid")
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return nil, err
	}
	state, err := codexproviders.ReadBindingState(store.stateRoot, name, store.workspace, socket, catalog)
	if err != nil {
		return nil, err
	}
	if state.Schema < summary.Codex.BindingSchema {
		return nil, errors.New("provider state cannot satisfy manifest binding version")
	}
	return &state, nil
}

// History reads use committed routes and sealed provenance, including during a
// transition or after archival. They grant no execution or reporting authority.
func (store *Store) ResolveHistoryConversation(slug, root, member, original string) (codexproviders.ResolvedBinding, error) {
	resolved, _, err := store.historyConversationTargets(slug, root, member, original)
	return resolved, err
}

func (store *Store) historyConversationTargets(slug, root, member, original string) (codexproviders.ResolvedBinding, []codexproviders.ReceiptTarget, error) {
	summary, err := session.Find(store.workspace, slug)
	if err != nil || summary.Codex.ThreadID != root {
		return codexproviders.ResolvedBinding{}, nil, errors.New("history origin session changed")
	}
	eligible := member == "lead" && original == root
	if member != "lead" {
		roster, err := store.Load(slug, root)
		if err != nil {
			return codexproviders.ResolvedBinding{}, nil, err
		}
		for _, row := range roster.Members {
			if row.Address == member && row.Thread == original {
				eligible = true
			}
		}
	}
	if !eligible {
		return codexproviders.ResolvedBinding{}, nil, errors.New("history member origin changed")
	}
	state, err := store.codexBindingState(summary)
	if err != nil {
		return codexproviders.ResolvedBinding{}, nil, err
	}
	if state == nil {
		return codexproviders.ResolvedBinding{ThreadID: original}, []codexproviders.ReceiptTarget{{ThreadID: original}}, nil
	}
	b, ok := state.Bindings[slug]
	if !ok {
		return codexproviders.ResolvedBinding{}, nil, errors.New("history binding is missing")
	}
	key := codexproviders.BindingKey{Workspace: store.workspace, Slug: slug, RootThreadID: root, Incarnation: b.Incarnation, Member: member, OriginalThreadID: original}
	targets, err := state.ReceiptTargets(key, true, func(op string) ([]byte, error) {
		return codexproviders.ReadBindingEvidence(store.stateRoot, state.Workspace, op)
	})
	if err != nil || len(targets) == 0 {
		return codexproviders.ResolvedBinding{}, nil, err
	}
	resolved := codexproviders.ResolvedBinding{Key: key, ThreadID: targets[0].ThreadID, Provider: targets[0].Provider, Revision: b.Revision, Socket: state.Socket}
	return resolved, targets, err
}

// ResolveConversation grants no roster membership: roots are session anchors,
// and members must match their exact current ready original roster entry.
func (store *Store) ResolveConversation(slug, root, member, original string) (codexproviders.ResolvedBinding, error) {
	read, err := store.readCurrentRoutes(slug, root)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	return read.resolve(member, original)
}

func (store *Store) path(slug string) string     { return filepath.Join(store.directory, slug+".json") }
func (store *Store) lockPath(slug string) string { return filepath.Join(store.directory, slug+".lock") }
func (store *Store) operationLockPath(slug string) string {
	return filepath.Join(store.directory, slug+".operation.lock")
}

// withOperationLock spans App Server calls as well as local journal writes.
// It is distinct from the short roster file lock used by Update.
func (store *Store) withOperationLock(ctx context.Context, slug string, run func() error) error {
	release, err := store.LockOperation(ctx, slug)
	if err != nil {
		return err
	}
	defer release()
	return run()
}

// LockOperation owns roster-changing commands and excludes every delivery/read.
func (store *Store) LockOperation(ctx context.Context, slug string) (func(), error) {
	return store.lockOperation(ctx, slug, unix.LOCK_EX, true)
}

// LockOperationShared preserves roster/binding authority without excluding
// unrelated conversations. Runtime ownership still fences lifecycle/provider
// writers; callers serialize native mutations separately by exact recipient.
func (store *Store) LockOperationShared(ctx context.Context, slug string) (func(), error) {
	return store.lockOperation(ctx, slug, unix.LOCK_SH, true)
}

// TryLockOperationShared lets an optional read yield to a Team operation.
func (store *Store) TryLockOperationShared(ctx context.Context, slug string) (func(), error) {
	return store.lockOperation(ctx, slug, unix.LOCK_SH, false)
}

func (store *Store) lockOperation(ctx context.Context, slug string, mode int, wait bool) (func(), error) {
	if ctx == nil || !session.ValidSlug(slug) {
		return nil, errors.New("invalid team operation")
	}
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		return nil, err
	}
	if err := store.ensureDirectoryMode(); err != nil {
		return nil, err
	}
	return acquireTeamFile(ctx, store.operationLockPath(slug), mode, wait, nil)
}

func (store *Store) ensureDirectoryMode() error {
	var directory unix.Stat_t
	if err := unix.Stat(store.directory, &directory); err != nil {
		return err
	}
	// Reapplying the same mode emits an attribute event on the roster's
	// parent. A Team authorization read must leave an armed IRC watch intact.
	if directory.Uid == uint32(os.Geteuid()) && directory.Mode&0o7777 == 0o700 {
		return nil
	}
	return os.Chmod(store.directory, 0o700)
}

// LockConversation serializes CLI and portal mutations for one native target,
// including same-ID receipt recovery. Acquire after runtime -> team ownership.
func (store *Store) LockConversation(ctx context.Context, slug, thread string) (func(), error) {
	return store.LockConversationOnContention(ctx, slug, thread, nil)
}

// LockConversationOnContention does the normal exclusive acquisition. The
// callback runs only after a busy flock, in the same context and before retry.
func (store *Store) LockConversationOnContention(ctx context.Context, slug, thread string, onContention func()) (func(), error) {
	return store.lockConversation(ctx, slug, thread, unix.LOCK_EX, true, onContention)
}

// LockConversationShared excludes mutations while independent stopped readers
// reprove the same destination under their runtime and Team read locks.
func (store *Store) LockConversationShared(ctx context.Context, slug, thread string) (func(), error) {
	return store.lockConversation(ctx, slug, thread, unix.LOCK_SH, true, nil)
}

// TryLockConversationShared lets an optional read yield to an exclusive
// conversation operation without waiting or using a second lock inode.
func (store *Store) TryLockConversationShared(ctx context.Context, slug, thread string) (func(), error) {
	return store.lockConversation(ctx, slug, thread, unix.LOCK_SH, false, nil)
}

func (store *Store) lockConversation(ctx context.Context, slug, thread string, mode int, wait bool, onContention func()) (func(), error) {
	if ctx == nil || !session.ValidSlug(slug) || strings.TrimSpace(thread) == "" {
		return nil, errors.New("invalid team conversation")
	}
	digest := sha256.Sum256([]byte(thread))
	return acquireTeamFile(ctx, filepath.Join(store.directory, slug+".conversation-"+hex.EncodeToString(digest[:])+".lock"), mode, wait, onContention)
}

func lockTeamFile(ctx context.Context, path string, mode int) (func(), error) {
	return acquireTeamFile(ctx, path, mode, true, nil)
}

func acquireTeamFile(ctx context.Context, path string, mode int, wait bool, onContention func()) (func(), error) {
	if err := ctx.Err(); !wait && err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var tick <-chan time.Time
	if wait {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		if err := ctx.Err(); err != nil {
			lock.Close()
			return nil, err
		}
		err = unix.Flock(int(lock.Fd()), mode|unix.LOCK_NB)
		if err == nil {
			return func() {
				_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
				_ = lock.Close()
			}, nil
		}
		if !wait || err != unix.EWOULDBLOCK && err != unix.EAGAIN {
			lock.Close()
			return nil, err
		}
		if onContention != nil {
			onContention()
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-tick:
		}
	}
}

// TryLockOperation is the fail-fast cross-session fork lock. Callers already
// holding destination ownership must not wait for another source operation.
func (store *Store) TryLockOperation(slug string) (func(), error) {
	if !session.ValidSlug(slug) {
		return nil, errors.New("invalid source team operation")
	}
	if err := os.MkdirAll(store.directory, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(store.operationLockPath(slug), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("source team operation is busy: %w", err)
	}
	return func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN); _ = lock.Close() }, nil
}

// CaptureLifecycleTargets reads a single native selection under the caller's
// runtime then team ownership. The lifecycle owner still proves eligibility
// and any unstarted deletion reservation before an effect.
func (store *Store) CaptureLifecycleTargets(slug, root, operation string) (*session.CodexTargets, error) {
	if operation != "archive" && operation != "delete" && operation != "revive" {
		return nil, errors.New("invalid lifecycle capture operation")
	}
	summary, err := session.Find(store.workspace, slug)
	if err != nil || summary.Codex.ThreadID != root {
		return nil, errors.New("lifecycle capture origin changed")
	}
	state, err := store.codexBindingState(summary)
	if err != nil || state == nil {
		return nil, err
	}
	if state.BlocksSession(slug, root) {
		return nil, errors.New("lifecycle capture scope is fenced")
	}
	current, err := store.ResolveHistoryConversation(slug, root, "lead", root)
	if err != nil {
		return nil, err
	}
	targets := &session.CodexTargets{Incarnation: current.Key.Incarnation, Revision: current.Revision, ThreadID: current.ThreadID, Members: []session.CodexTargetMember{}}
	roster, err := store.Load(slug, root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if roster != nil {
		if operation == "delete" {
			unstarted, _, err := deletionManifestEligibility(store.workspace, slug, root, summary)
			if err != nil {
				return nil, err
			}
			if _, err := deletionCandidates(roster, unstarted); err != nil {
				return nil, err
			}
		}
		for _, member := range SortedMembers(roster) {
			if member.State == "removed" {
				continue
			}
			if member.RemovedAt != nil || member.RetireIntent != "" {
				return nil, errors.New("lifecycle capture member has pending retirement")
			}
			row := session.CodexTargetMember{Member: member.Address}
			if member.Thread == "" {
				if operation != "delete" {
					return nil, errors.New("lifecycle capture member has no known thread")
				}
			} else {
				resolved, err := store.ResolveHistoryConversation(slug, root, member.Address, member.Thread)
				if err != nil || resolved.Revision != targets.Revision || resolved.Key.Incarnation != targets.Incarnation {
					return nil, errors.New("lifecycle capture member binding changed")
				}
				original, native := member.Thread, resolved.ThreadID
				row.OriginalThreadID, row.ThreadID = &original, &native
			}
			targets.Members = append(targets.Members, row)
		}
	}
	after, err := store.codexBindingState(summary)
	if err != nil || after == nil || !reflect.DeepEqual(state.Bindings[slug], after.Bindings[slug]) || after.BlocksSession(slug, root) {
		return nil, errors.New("lifecycle capture binding changed during selection")
	}
	return targets, targets.Validate(operation == "delete")
}

// CaptureSourceFork reads owning state while its caller holds source runtime
// then team operation locks. It has no native effect and grants no dispatch.
func (store *Store) CaptureSourceFork(slug, root string) (*SourceFork, error) {
	summary, err := session.Find(store.workspace, slug)
	if err != nil || summary.Codex.ThreadID != root {
		return nil, errors.New("fork source origin changed")
	}
	if summary.Codex.BindingSchema < 3 {
		return nil, nil
	}
	if summary.Archived || session.RequireRetainedReady(summary, summary.Codex.SocketPath) != nil {
		return nil, errors.New("bound fork source is not ready")
	}
	current, err := store.ResolveConversation(slug, root, "lead", root)
	if err != nil {
		return nil, err
	}
	capture := &SourceFork{Incarnation: current.Key.Incarnation, Revision: current.Revision, ThreadID: current.ThreadID, Members: []SourceForkMember{}}
	before, readErr := os.ReadFile(store.path(slug))
	roster, err := store.Load(slug, root)
	if errors.Is(readErr, os.ErrNotExist) && errors.Is(err, os.ErrNotExist) {
		return capture, capture.Validate()
	}
	if readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(store.path(slug))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || len(before) > maxRosterBytes {
		return nil, errors.New("fork source roster is not a bounded private record")
	}
	for _, member := range SortedMembers(roster) {
		if member.State == "removed" || member.RemovedAt != nil {
			continue
		}
		if member.State == "creating" || member.Thread == "" || member.RetireIntent != "" {
			return nil, errors.New("fork source member is not stable")
		}
		var resolved codexproviders.ResolvedBinding
		if member.State == "archived" {
			resolved, err = store.ResolveHistoryConversation(slug, root, member.Address, member.Thread)
		} else {
			resolved, err = store.ResolveConversation(slug, root, member.Address, member.Thread)
		}
		if err != nil {
			return nil, err
		}
		if resolved.Revision != capture.Revision || resolved.Key.Incarnation != capture.Incarnation {
			return nil, errors.New("fork source binding revision changed")
		}
		capture.Members = append(capture.Members, SourceForkMember{Member: member.Address, OriginalThreadID: member.Thread, ThreadID: resolved.ThreadID})
	}
	after, err := os.ReadFile(store.path(slug))
	if err != nil || !bytes.Equal(before, after) {
		return nil, errors.New("fork source roster bytes changed")
	}
	sum := sha256.Sum256(before)
	digest := hex.EncodeToString(sum[:])
	capture.RosterDigest = &digest
	return capture, capture.Validate()
}

func (store *Store) Load(slug, rootThreadID string) (*Roster, error) {
	return store.load(slug, rootThreadID, false)
}

func (store *Store) load(slug, rootThreadID string, discover bool) (*Roster, error) {
	if !session.ValidSlug(slug) {
		return nil, errors.New("invalid session slug")
	}
	file, err := os.Open(store.path(slug))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxRosterBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read team roster: %w", err)
	}
	if len(data) > maxRosterBytes {
		return nil, errors.New("team roster exceeds 256 KiB")
	}
	roster, cached := decodedRosters.get(data)
	if !cached {
		if err := json.Unmarshal(data, &roster); err != nil {
			return nil, fmt.Errorf("decode team roster: %w", err)
		}
	}
	if discover {
		rootThreadID = roster.RootThreadID
		if rootThreadID == "" {
			return nil, errors.New("team roster has no lead")
		}
	}
	if err := roster.Validate(store.workspace, slug, rootThreadID); err != nil {
		return nil, err
	}
	if !cached {
		decodedRosters.put(data, roster)
	}
	return &roster, nil
}

func (store *Store) Update(ctx context.Context, slug, rootThreadID string, create bool, mutate func(*Roster) error) (*Roster, error) {
	if ctx == nil || !session.ValidSlug(slug) || rootThreadID == "" || mutate == nil {
		return nil, errors.New("invalid team roster update")
	}
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		return nil, fmt.Errorf("create team roster directory: %w", err)
	}
	if err := store.ensureDirectoryMode(); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(store.lockPath(slug), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return nil, err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	roster, err := store.Load(slug, rootThreadID)
	if errors.Is(err, os.ErrNotExist) && create {
		now := time.Now().UTC()
		roster = &Roster{Schema: schema, Workspace: store.workspace, Slug: slug, RootThreadID: rootThreadID, Revision: 1, CreatedAt: now, UpdatedAt: now}
	} else if err != nil {
		return nil, err
	}
	if err := mutate(roster); err != nil {
		return nil, err
	}
	roster.UpdatedAt = time.Now().UTC()
	roster.Revision++
	if err := roster.Validate(store.workspace, slug, rootThreadID); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(roster, "", "  ")
	if err != nil {
		return nil, err
	}
	// The trailing newline is part of the on-disk record. Reject it here so
	// a successful update can always be loaded by the next operation.
	if len(data) >= maxRosterBytes {
		return nil, errors.New("team roster exceeds 256 KiB")
	}
	temporary, err := os.CreateTemp(store.directory, ".team-*.tmp")
	if err != nil {
		return nil, err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return nil, err
	}
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		temporary.Close()
		return nil, err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return nil, err
	}
	if err := temporary.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(temporaryPath, store.path(slug)); err != nil {
		return nil, err
	}
	directory, err := os.Open(store.directory)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return nil, err
	}
	return roster, nil
}

type Client interface {
	CreateProject(context.Context, string, string) (codex.ProjectMetadata, error)
	ReadProject(context.Context, string) (codex.ProjectMetadata, error)
	StartThreadWithSettings(context.Context, string, map[string]string, codex.ThreadSettings) (string, error)
	ListThreads(context.Context, codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error)
	LoadedThreadIDs(context.Context) ([]string, error)
	ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error)
	ListQueue(context.Context, string) ([]codex.QueueEntry, error)
	ProveArchivedThread(context.Context, string, string, string) (workspacecodex.ArchiveState, error)
	ProveArchivedRootThread(context.Context, string, string) (workspacecodex.ArchiveState, error)
	RequireRootArchiveReady(context.Context, string, string) (workspacecodex.ArchiveState, error)
	RequireArchiveThreadIdle(context.Context, string, string, workspacecodex.ArchiveState) error
	ProveMaterializedActiveThread(context.Context, string, string) (workspacecodex.ArchiveState, error)
	ResumeThreadWithSettings(context.Context, string, string, map[string]string, codex.ThreadSettings) (string, error)
	ForkThread(context.Context, string, string, map[string]string, codex.ThreadSettings) (string, error)
	ArchiveThread(context.Context, string) error
	RequireThreadIdle(context.Context, string, string) error
	RequireSubmissionAttemptsResolved(context.Context, string) error
	VerifyThread(context.Context, string, string) error
	ActiveTurnID(context.Context, string) (string, error)
	Interrupt(context.Context, string) error
	RequireThreadTurnsIdle(context.Context, string) error
	UnarchiveThread(context.Context, string) (codex.ThreadMetadata, error)
	SetName(context.Context, string, string) error
	HeadlessThreadMaterialized(context.Context, string, string, string) (bool, error)
	ForkedHeadlessThreadMaterialized(context.Context, string, string, string) (bool, error)
	BootstrapHeadlessThread(context.Context, string, string, string, string) error
	BootstrapForkedHeadlessThread(context.Context, string, string, string, string) error
	VerifyHeadlessBootstrap(context.Context, string, string, string, string) error
	VerifyForkedHeadlessBootstrap(context.Context, string, string, string, string) error
	DeleteFreshHeadlessThread(context.Context, string, string, string) error
	SendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, error)
	OriginalSendOptions(string, string, string, string) (codex.TurnOptions, bool, error)
	ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error)
	CompactAcceptedSendOptions(string) error
	ClearRetiredThreadAttempts(string) error
	QuiesceExplicitArchive(context.Context, string, string) error
	QuiesceHistoricalArchive(context.Context, string, string) error
	QuiesceNativeDescendants(context.Context, string, string) error
}

type Service struct {
	Progress               creationprogress.Observer
	Store                  *Store
	Client                 Client
	Workspace              string
	HostProfile            string
	ExpectedReporterThread string
	Catalog                *agentteams.Catalog
	ValidateSettings       func(context.Context, codex.ThreadSettings) error
	// Only the CLI owns a fresh client and a parent budget for discovery.
	PreflightAssignment func(context.Context, string, string, string, string, *codexproviders.ResolvedBinding) (func(context.Context) (context.Context, error), error)
}

type MemberSettingsError struct{ Err error }

func (failure *MemberSettingsError) Error() string { return failure.Err.Error() }
func (failure *MemberSettingsError) Unwrap() error { return failure.Err }

// Reporting is installed once at daemon startup. A warm materialized native
// thread ignores a newly inserted per-thread MCP server on resume. Keep saved
// sandbox/instructions here; legacy queued policies remain readable unchanged.
func (service Service) memberTurnPolicy(slug, rootThreadID string, member Member) (codex.ThreadPolicy, error) {
	if service.Store == nil || member.Thread == "" || !session.ValidSlug(slug) || rootThreadID == "" || member.Address == "" {
		return codex.ThreadPolicy{}, errors.New("member policy has incomplete roster identity")
	}
	return service.executionPolicy(slug, member)
}

func (service Service) executionPolicy(slug string, member Member) (codex.ThreadPolicy, error) {
	policy, err := memberPolicy(service.Store.workspace, slug, member)
	if err == nil && service.Catalog.FullExecutionAccess() {
		policy.Sandbox, policy.ApprovalPolicy = "danger-full-access", "never"
	}
	return policy, err
}

// MemberTurnPolicy is the same package-owned policy used by team assignments.
// Portal conversations must rebind it before every direct member turn too.
func (service Service) MemberTurnPolicy(slug, rootThreadID string, member Member) (codex.ThreadPolicy, error) {
	return service.memberTurnPolicy(slug, rootThreadID, member)
}

func (service Service) Add(ctx context.Context, slug, rootThreadID, cwd string, environment map[string]string, role, model, effort string) (Member, error) {
	if service.Store == nil || service.Client == nil || !rolePattern.MatchString(role) || role == "lead" {
		return Member{}, errors.New("invalid team member request")
	}
	if (model == "") != (effort == "") {
		return Member{}, &MemberSettingsError{Err: errors.New("model and reasoning effort must be selected together")}
	}
	var pending Member
	err := service.Store.withOperationLock(ctx, slug, func() error {
		_, err := service.Store.Update(ctx, slug, rootThreadID, true, func(roster *Roster) error {
			policyRole, err := ResolveRole(service.Catalog, roster.PresetID, role, roster.PresetID != "")
			if err != nil {
				return err
			}
			selectedModel, selectedEffort := model, effort
			if selectedModel == "" {
				selectedModel, selectedEffort = policyRole.Model, policyRole.Effort
				if selectedModel == "" || selectedEffort == "" {
					return &MemberSettingsError{Err: errors.New("role has no model and reasoning effort; choose both explicitly")}
				}
			}
			if service.ValidateSettings != nil {
				if err := service.ValidateSettings(ctx, codex.ThreadSettings{Model: selectedModel, ReasoningEffort: selectedEffort}); err != nil {
					return &MemberSettingsError{Err: err}
				}
			}
			var next uint64
			occupied := make(map[string]bool, len(roster.Members))
			for _, member := range roster.Members {
				occupied[member.Address] = true
				if member.Role == role && member.Index >= next {
					if member.Index == ^uint64(0) {
						return errors.New("team member index is exhausted")
					}
					next = member.Index + 1
				}
			}
			for occupied[fmt.Sprintf("%s%d", role, next)] {
				if next == ^uint64(0) {
					return errors.New("team member index is exhausted")
				}
				next++
			}
			var catalogDigest string
			if service.Catalog != nil {
				catalogDigest = service.Catalog.CatalogDigest
			}
			pending = Member{Address: fmt.Sprintf("%s%d", role, next), Role: role, Index: next,
				Model: selectedModel, Effort: selectedEffort, Behavior: policyRole.Behavior, Purpose: policyRole.Purpose,
				Instructions: policyRole.Instructions, Access: policyRole.Access,
				PolicyCatalogDigest: catalogDigest,
				State:               "creating", AddedAt: time.Now().UTC()}
			roster.Members = append(roster.Members, pending)
			return nil
		})
		return err
	})
	if err != nil {
		return Member{}, err
	}
	return service.RetryCreating(ctx, slug, rootThreadID, cwd, environment, pending.Address)
}

func (service Service) ApplyPreset(ctx context.Context, slug, rootThreadID, cwd string, environment map[string]string, preset string, model, effort string) ([]Member, error) {
	if service.Store == nil || service.Client == nil {
		return nil, errors.New("team runtime is unavailable")
	}
	selected, ok := FindPreset(preset)
	if !ok {
		return nil, errors.New("unknown team preset")
	}
	var expected []Member
	indices := make(map[string]uint64)
	for _, role := range selected.Roles {
		policy, err := catalogRole(service.Catalog, "", role, false)
		if err != nil {
			return nil, err
		}
		index := indices[role]
		indices[role]++
		member := Member{Address: fmt.Sprintf("%s%d", role, index), Role: role, Index: index,
			Model: model, Effort: effort, Behavior: policy.Behavior, Purpose: policy.Purpose,
			Instructions: policy.Instructions, Access: policy.Access}
		if service.Catalog != nil {
			member.PolicyCatalogDigest = service.Catalog.CatalogDigest
		}
		expected = append(expected, member)
	}
	if len(selected.Roles) == 0 {
		// Unmanaged Solo has no persisted preset identity. Serialize its empty
		// roster check, but keep it a no-op when there is no roster to reserve.
		var err error
		err = service.Store.withOperationLock(ctx, slug, func() error {
			roster, loadErr := service.Store.Load(slug, rootThreadID)
			if errors.Is(loadErr, os.ErrNotExist) {
				return nil
			}
			if loadErr != nil {
				return loadErr
			}
			if roster.PresetID != "" || len(roster.Members) != 0 {
				return errors.New("a preset can only create an empty team")
			}
			return nil
		})
		return nil, err
	}
	err := service.Store.withOperationLock(ctx, slug, func() error {
		_, updateErr := service.Store.Update(ctx, slug, rootThreadID, true, func(roster *Roster) error {
			// A partial creating prefix could come from a concurrent manual Add.
			// Only the complete atomic reservation can be retried safely.
			if roster.PresetID != "" || (len(roster.Members) != 0 && len(roster.Members) != len(expected)) {
				return errors.New("a preset can only create an empty team")
			}
			creating := false
			for index, member := range roster.Members {
				want := expected[index]
				if member.Address != want.Address || member.Role != want.Role || member.Index != want.Index ||
					member.Model != want.Model || member.Effort != want.Effort ||
					member.Behavior != want.Behavior || member.Purpose != want.Purpose ||
					member.Instructions != want.Instructions || member.Access != want.Access ||
					member.PolicyCatalogDigest != want.PolicyCatalogDigest ||
					(member.State != "creating" && member.State != "ready") {
					return errors.New("team preset differs from the retained roster")
				}
				creating = creating || member.State == "creating"
			}
			// An all-ready roster could also be a manually built team, so it
			// cannot prove a preset retry.
			if len(roster.Members) > 0 && !creating {
				return errors.New("a preset can only create an empty team")
			}
			now := time.Now().UTC()
			for _, member := range expected[len(roster.Members):] {
				member.State, member.AddedAt = "creating", now
				roster.Members = append(roster.Members, member)
			}
			return nil
		})
		return updateErr
	})
	if err != nil {
		return nil, err
	}
	created := make([]Member, 0, len(expected))
	for _, member := range expected {
		finish := creationprogress.Begin(service.Progress, "team_member", member.Address)
		member, err := service.RetryCreating(ctx, slug, rootThreadID, cwd, environment, member.Address)
		if err != nil {
			return created, err
		}
		created = append(created, member)
		finish()
	}
	return created, nil
}

// ApplyPresetSpec reserves every member before starting any thread. A retry of
// the same immutable selection resumes only its unfinished members; it never
// silently appends a changed preset to a team that the user has edited.
func (service Service) ApplyPresetSpec(ctx context.Context, slug, rootThreadID, cwd string, environment map[string]string, preset Preset, initialDaybreak bool) (*Roster, error) {
	if service.Store == nil || service.Client == nil || preset.ID == "" || preset.CatalogDigest == "" ||
		preset.TeamDigest == "" || preset.LeadModel == "" || preset.LeadEffort == "" || len(preset.Members) > 63 {
		return nil, errors.New("team preset is incomplete")
	}
	indices := make(map[string]uint64)
	for _, member := range preset.Members {
		if !rolePattern.MatchString(member.Role) || member.Role == "lead" ||
			member.Address != fmt.Sprintf("%s%d", member.Role, indices[member.Role]) || member.Model == "" || member.Effort == "" {
			return nil, errors.New("team preset contains an invalid member")
		}
		indices[member.Role]++
		if err := validateMemberPolicy(member.Role, member.Behavior, member.Purpose, member.Instructions, member.Access); err != nil {
			return nil, fmt.Errorf("team preset member %s: %w", member.Address, err)
		}
	}
	err := service.Store.withOperationLock(ctx, slug, func() error {
		_, err := service.Store.Update(ctx, slug, rootThreadID, true, func(roster *Roster) error {
			if roster.PresetID == "" {
				if len(roster.Members) != 0 {
					return errors.New("a preset can only create an empty team")
				}
				roster.PresetID, roster.CatalogDigest, roster.TeamDigest = preset.ID, preset.CatalogDigest, preset.TeamDigest
				roster.LeadModel, roster.LeadEffort = preset.LeadModel, preset.LeadEffort
				roster.LeadInstructions = preset.LeadInstructions
				now := time.Now().UTC()
				indices := make(map[string]uint64)
				for _, member := range preset.Members {
					roster.Members = append(roster.Members, Member{Address: member.Address, Role: member.Role,
						InitialDaybreak: initialDaybreak, Index: indices[member.Role], Model: member.Model, Effort: member.Effort,
						Behavior: member.Behavior, Purpose: member.Purpose, Instructions: member.Instructions,
						Access: member.Access, PolicyCatalogDigest: preset.CatalogDigest,
						State: "creating", AddedAt: now})
					indices[member.Role]++
				}
				return nil
			}
			if roster.PresetID != preset.ID || roster.CatalogDigest != preset.CatalogDigest ||
				roster.TeamDigest != preset.TeamDigest || roster.LeadModel != preset.LeadModel ||
				roster.LeadEffort != preset.LeadEffort || roster.LeadInstructions != preset.LeadInstructions ||
				len(roster.Members) != len(preset.Members) {
				return errors.New("team preset differs from the retained roster")
			}
			for index, spec := range preset.Members {
				member := roster.Members[index]
				if member.InitialDaybreak != initialDaybreak || member.Address != spec.Address || member.Role != spec.Role || fmt.Sprintf("%s%d", member.Role, member.Index) != spec.Address || member.Model != spec.Model ||
					member.Effort != spec.Effort || member.Behavior != spec.Behavior ||
					member.Purpose != spec.Purpose || member.Instructions != spec.Instructions || member.Access != spec.Access ||
					(member.State != "creating" && member.State != "ready") {
					return errors.New("team preset differs from the retained roster")
				}
			}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, member := range preset.Members {
		finish := creationprogress.Begin(service.Progress, "team_member", member.Address)
		if _, err := service.RetryCreating(ctx, slug, rootThreadID, cwd, environment, member.Address); err != nil {
			return nil, err
		}
		finish()
	}
	return service.Store.Load(slug, rootThreadID)
}

// findStartedMember is deliberately read-only. A zero-result list may race a
// start whose response was lost, so it never authorizes a second start.
func (service Service) findStartedMember(ctx context.Context, projectID, cwd string) (string, error) {
	matches, err := service.listMemberThreads(ctx, projectID, cwd)
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", errors.New("member thread start outcome is unknown; retry after App Server lists the project identity")
	}
	return matches[0], nil
}

func (service Service) listMemberThreads(ctx context.Context, projectID, cwd string) ([]string, error) {
	if projectID == "" || cwd == "" {
		return nil, errors.New("member thread recovery requires project identity and cwd")
	}
	archived := false
	var matches []string
	cursor := ""
	seenCursors := map[string]bool{}
	for {
		threads, next, err := service.Client.ListThreads(ctx, codex.ThreadListOptions{
			ProjectID: projectID, Cwd: cwd, Archived: &archived, Limit: 100, Cursor: cursor,
		})
		if err != nil {
			return nil, fmt.Errorf("list member threads: %w", err)
		}
		for _, thread := range threads {
			if thread.ID == "" || thread.Cwd != cwd || thread.ProjectID == nil || *thread.ProjectID != projectID || thread.ForkedFromID != "" {
				return nil, errors.New("member thread listing contains an unexpected identity")
			}
			matches = append(matches, thread.ID)
		}
		if len(matches) > 1 {
			return nil, errors.New("member thread recovery is ambiguous: multiple threads have the project identity")
		}
		if next == nil || *next == "" {
			break
		}
		if seenCursors[*next] {
			return nil, errors.New("member thread listing repeated a cursor")
		}
		seenCursors[*next] = true
		cursor = *next
	}
	return matches, nil
}

// recycleFreshMemberLocked replaces an empty headless thread that App Server
// unloaded before it acquired a rollout. The address and project stay stable;
// only a verified no-history thread may be deleted.
func (service Service) recycleFreshMemberLocked(ctx context.Context, slug, rootThreadID, cwd string, member Member) error {
	if err := service.reserveFreshRetirementLocked(ctx, slug, rootThreadID, &member, "replace"); err != nil {
		return err
	}
	if materialized, err := service.Client.HeadlessThreadMaterialized(ctx, member.Thread, cwd, member.ProjectID); err == nil && materialized {
		marker := memberBootstrapMarker(slug, member.Address, member.Thread)
		if err := service.Client.VerifyHeadlessBootstrap(ctx, member.Thread, cwd, member.ProjectID, marker); err != nil {
			return fmt.Errorf("member rollout appeared during replacement without its exact bootstrap marker: %w", err)
		}
		_, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
			for index := range roster.Members {
				current := &roster.Members[index]
				if current.Address == member.Address && current.Thread == member.Thread && current.RetireIntent == "replace" {
					current.RetireIntent = ""
					return nil
				}
			}
			return errors.New("member bootstrap reconciliation changed")
		})
		return err
	}
	if err := service.deleteUniqueFreshMemberLocked(ctx, slug, cwd, member); err != nil {
		return err
	}
	_, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
		for index := range roster.Members {
			current := &roster.Members[index]
			if current.Address == member.Address && current.Thread == member.Thread &&
				current.ProjectID == member.ProjectID && current.State == member.State && current.RetireIntent == "replace" {
				current.Thread = ""
				current.CreateAttempted = false
				current.BootstrapAttempted = false
				current.RetireIntent = ""
				current.State = "creating"
				return nil
			}
		}
		return errors.New("member recovery reservation changed")
	})
	return err
}

func (service Service) reserveFreshRetirementLocked(ctx context.Context, slug, rootThreadID string, member *Member, intent string) error {
	if member.RetireIntent == intent {
		return nil
	}
	if member.RetireIntent != "" || (intent != "replace" && intent != "remove") {
		return errors.New("member has a conflicting retirement reservation")
	}
	_, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
		for index := range roster.Members {
			current := &roster.Members[index]
			if current.Address == member.Address && current.Thread == member.Thread &&
				current.ProjectID == member.ProjectID && current.State == member.State && current.RetireIntent == "" {
				current.RetireIntent = intent
				return nil
			}
		}
		return errors.New("member retirement reservation changed")
	})
	if err == nil {
		member.RetireIntent = intent
	}
	return err
}

func (service Service) deleteUniqueFreshMemberLocked(ctx context.Context, slug, cwd string, member Member) error {
	if member.Thread == "" || !projectUUIDPattern.MatchString(member.ProjectID) {
		return errors.New("member has no confirmed thread and project to recycle")
	}
	project, err := service.Client.ReadProject(ctx, member.ProjectID)
	if err != nil || project.ID != member.ProjectID || project.Name != slug+" "+member.Address {
		return fmt.Errorf("member project identity changed before recovery: %v", err)
	}
	matches, err := service.listMemberThreads(ctx, member.ProjectID, cwd)
	if err != nil {
		return err
	}
	// Fresh no-turn threads can be absent from thread/list while thread/read
	// still finds them. The exact thread ID, not an empty project listing,
	// determines whether retirement has completed.
	if len(matches) == 1 && matches[0] != member.Thread {
		return errors.New("member thread recovery is not a unique project match")
	}
	deleteErr := service.Client.DeleteFreshHeadlessThread(ctx, member.Thread, cwd, member.ProjectID)
	if deleteErr != nil {
		// A successful thread/delete response is authoritative even when the
		// deleted no-rollout thread later reads as "thread not loaded". An
		// uncertain response needs stronger proof: exact not-found from read.
		_, readErr := service.Client.ReadThreadMetadata(ctx, member.Thread, false)
		if !codex.IsThreadNotFound(readErr, member.Thread) {
			if readErr == nil {
				readErr = errors.New("retired member thread still exists")
			}
			return errors.Join(deleteErr, fmt.Errorf("verify retired member thread: %w", readErr))
		}
	}
	matches, err = service.listMemberThreads(ctx, member.ProjectID, cwd)
	if err != nil {
		return errors.Join(deleteErr, err)
	}
	if len(matches) != 0 {
		return errors.Join(deleteErr, errors.New("retired member thread still appears under its project"))
	}
	// A lost thread/delete response is reconciled only after thread/read
	// reports that the exact old member no longer exists. Project-scoped list
	// remains an ambiguity check, not proof of deletion for a fresh thread.
	return nil
}

// RetryCreating completes a reserved member without allocating another
// address or repeating an uncertain thread/start request.
func (service Service) RetryCreating(ctx context.Context, slug, rootThreadID, cwd string, environment map[string]string, address string) (Member, error) {
	if service.Store == nil || service.Client == nil {
		return Member{}, errors.New("team runtime is unavailable")
	}
	var result Member
	err := service.Store.withOperationLock(ctx, slug, func() error {
		var err error
		result, err = service.retryCreatingLocked(ctx, slug, rootThreadID, cwd, environment, address)
		return err
	})
	return result, err
}

func (service Service) retryCreatingLocked(ctx context.Context, slug, rootThreadID, cwd string, environment map[string]string, address string) (Member, error) {
	roster, err := service.Store.Load(slug, rootThreadID)
	if err != nil {
		return Member{}, err
	}
	var pending *Member
	for index := range roster.Members {
		if roster.Members[index].Address == address {
			pending = &roster.Members[index]
			break
		}
	}
	if pending == nil {
		return Member{}, errors.New("unknown team member")
	}
	if pending.State == "ready" {
		return *pending, nil
	}
	if pending.State != "creating" {
		return Member{}, errors.New("team member cannot be resumed")
	}
	if pending.RetireIntent == "replace" {
		if err := service.recycleFreshMemberLocked(ctx, slug, rootThreadID, cwd, *pending); err != nil {
			return Member{}, fmt.Errorf("finish %s replacement: %w", address, err)
		}
		return service.retryCreatingLocked(ctx, slug, rootThreadID, cwd, environment, address)
	}
	if pending.RetireIntent != "" {
		return Member{}, errors.New("member retirement has a conflicting intent")
	}
	marked, err := service.memberCreationMarked(slug, rootThreadID)
	if err != nil {
		return Member{}, err
	}
	if pending.Thread != "" && !marked {
		materialized, err := service.Client.HeadlessThreadMaterialized(ctx, pending.Thread, cwd, pending.ProjectID)
		if err != nil {
			return Member{}, fmt.Errorf("inspect %s bootstrap: %w", address, err)
		}
		if !materialized {
			if err := service.recycleFreshMemberLocked(ctx, slug, rootThreadID, cwd, *pending); err != nil {
				return Member{}, fmt.Errorf("recover %s bootstrap: %w", address, err)
			}
			return service.retryCreatingLocked(ctx, slug, rootThreadID, cwd, environment, address)
		}
	}
	threadID := pending.Thread
	wasStarted := threadID != ""
	policy, err := service.executionPolicy(slug, *pending)
	if err != nil {
		return Member{}, fmt.Errorf("member %s has no retained policy: %w", address, err)
	}
	memberEnvironment := make(map[string]string, len(environment)+1)
	for key, value := range environment {
		memberEnvironment[key] = value
	}
	memberEnvironment["DEV_SESSION_MEMBER_ADDRESS"] = address
	if threadID == "" {
		projectKey := memberProjectKey(service.Store.workspace, slug, rootThreadID, address)
		projectName := slug + " " + address
		if pending.ProjectID == projectKey {
			// The previous client passed this idempotency key as projectId. In
			// the pinned App Server, thread/start rejects a missing project
			// before allocating a thread. Only that exact missing-project
			// result proves the old attempt could not have started one.
			if _, readErr := service.Client.ReadProject(ctx, projectKey); !codex.IsProjectNotFound(readErr, projectKey) {
				if readErr == nil {
					readErr = errors.New("legacy project exists")
				}
				return Member{}, fmt.Errorf("legacy %s start needs project reconciliation: %w", address,
					readErr)
			}
			if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
				for index := range updated.Members {
					member := &updated.Members[index]
					if member.Address == address && member.State == "creating" && member.Thread == "" &&
						member.ProjectID == projectKey && member.CreateAttempted == pending.CreateAttempted {
						member.ProjectID = ""
						member.CreateAttempted = false
						return nil
					}
				}
				return errors.New("legacy member reservation changed")
			}); err != nil {
				return Member{}, err
			}
			pending.ProjectID = ""
			pending.CreateAttempted = false
		}
		project, err := service.Client.CreateProject(ctx, projectName, projectKey)
		if err != nil {
			return Member{}, fmt.Errorf("register %s project: %w", address, err)
		}
		if !projectUUIDPattern.MatchString(project.ID) || project.Name != projectName ||
			(pending.ProjectID != "" && pending.ProjectID != project.ID) {
			return Member{}, errors.New("member project registration returned a different identity")
		}
		if pending.ProjectID == "" {
			if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
				for index := range updated.Members {
					member := &updated.Members[index]
					if member.Address == address && member.State == "creating" && member.Thread == "" &&
						!member.CreateAttempted && member.ProjectID == "" {
						member.ProjectID = project.ID
						return nil
					}
				}
				return errors.New("member project reservation changed")
			}); err != nil {
				return Member{}, err
			}
			pending.ProjectID = project.ID
		}
		verified, err := service.Client.ReadProject(ctx, pending.ProjectID)
		if err != nil {
			return Member{}, fmt.Errorf("verify %s project: %w", address, err)
		}
		if verified.ID != pending.ProjectID || verified.Name != projectName {
			return Member{}, errors.New("member project lookup returned a different identity")
		}
		if !pending.CreateAttempted {
			if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
				for index := range updated.Members {
					member := &updated.Members[index]
					if member.Address == address && member.State == "creating" && member.Thread == "" && !member.CreateAttempted && member.ProjectID == pending.ProjectID {
						member.CreateAttempted = true
						return nil
					}
				}
				return errors.New("member start reservation changed")
			}); err != nil {
				return Member{}, err
			}
			settings := codex.ThreadSettings{Model: pending.Model, ReasoningEffort: pending.Effort, Policy: policy, ProjectID: pending.ProjectID}
			if pending.InitialDaybreak {
				settings.Daybreak = "on"
			}
			threadID, err = service.Client.StartThreadWithSettings(ctx, cwd, memberEnvironment, settings)
			if err != nil {
				threadID, err = service.findStartedMember(ctx, pending.ProjectID, cwd)
				if err != nil {
					return Member{}, fmt.Errorf("start %s thread outcome is uncertain: %w", address, err)
				}
			}
		} else {
			threadID, err = service.findStartedMember(ctx, pending.ProjectID, cwd)
			if err != nil {
				return Member{}, fmt.Errorf("recover %s thread: %w", address, err)
			}
		}
		if threadID == "" {
			return Member{}, errors.New("member start returned an empty thread identity")
		}
		if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			for index := range updated.Members {
				if updated.Members[index].Address == address && updated.Members[index].State == "creating" && updated.Members[index].Thread == "" && updated.Members[index].CreateAttempted && updated.Members[index].ProjectID == pending.ProjectID {
					updated.Members[index].Thread = threadID
					return nil
				}
			}
			return errors.New("team member creation was interrupted")
		}); err != nil {
			return Member{}, err
		}
		pending.Thread = threadID
	}
	if pending.InitialDaybreak {
		if err := workspacecodex.RequireDaybreak(ctx, service.Client, threadID, cwd, pending.Model, pending.Effort); err != nil {
			return Member{}, err
		}
	}
	if marked {
		if wasStarted {
			if _, ok := service.Client.(interface {
				ResumeRegisteredCreatingThread(context.Context, workspacecodex.CreatingMemberResume, map[string]string, codex.ThreadSettings) (string, error)
			}); !ok {
				return Member{}, errors.New("registered creating resume is unavailable")
			}
		}
		if err := service.registerMemberOrigin(ctx, slug, rootThreadID, address); err != nil {
			return Member{}, fmt.Errorf("register %s origin: %w", address, err)
		}
	}
	marker := memberBootstrapMarker(slug, address, threadID)
	if !pending.BootstrapAttempted {
		if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			for index := range updated.Members {
				member := &updated.Members[index]
				if member.Address == address && member.State == "creating" && member.Thread == threadID && !member.BootstrapAttempted {
					member.BootstrapAttempted = true
					return nil
				}
			}
			return errors.New("member bootstrap reservation changed")
		}); err != nil {
			return Member{}, err
		}
		if err := service.Client.BootstrapHeadlessThread(ctx, threadID, cwd, pending.ProjectID, marker); err != nil {
			return Member{}, fmt.Errorf("bootstrap %s thread outcome is uncertain: %w", address, err)
		}
	} else if err := service.Client.VerifyHeadlessBootstrap(ctx, threadID, cwd, pending.ProjectID, marker); err != nil {
		return Member{}, fmt.Errorf("verify %s bootstrap: %w", address, err)
	}
	if wasStarted {
		boundPolicy, err := service.memberTurnPolicy(slug, rootThreadID, *pending)
		if err != nil {
			return Member{}, fmt.Errorf("bind %s report tool: %w", address, err)
		}
		settings := codex.ThreadSettings{Model: pending.Model, ReasoningEffort: pending.Effort, Policy: boundPolicy}
		var resumeErr error
		if marked {
			state, authority, member, err := service.memberOriginContext(slug, rootThreadID, address, true)
			if err != nil {
				return Member{}, err
			}
			roster, err := service.Store.Load(slug, rootThreadID)
			if err != nil {
				return Member{}, err
			}
			owner, ok := service.Client.(interface {
				ResumeRegisteredCreatingThread(context.Context, workspacecodex.CreatingMemberResume, map[string]string, codex.ThreadSettings) (string, error)
			})
			if !ok {
				return Member{}, errors.New("registered creating resume is unavailable")
			}
			proof := workspacecodex.CreatingMemberResume{Key: codexproviders.BindingKey{Workspace: service.Store.workspace, Slug: slug, RootThreadID: rootThreadID, Incarnation: authority.TmuxIdentity, Member: address, OriginalThreadID: member.Thread}, ExpectedRevision: state.Bindings[slug].Revision, Provider: state.Provider(slug, rootThreadID), RosterRevision: roster.Revision, ProjectID: member.ProjectID}
			_, resumeErr = owner.ResumeRegisteredCreatingThread(ctx, proof, memberEnvironment, settings)
		} else {
			_, resumeErr = service.Client.ResumeThreadWithSettings(ctx, threadID, cwd, memberEnvironment, settings)
		}
		if resumeErr != nil {
			return Member{}, fmt.Errorf("resume %s thread: %w", address, resumeErr)
		}
	}
	if err := service.Client.SetName(ctx, threadID, slug+" "+address); err != nil {
		return Member{}, fmt.Errorf("name %s thread: %w", address, err)
	}
	if marked {
		if _, _, _, err := service.memberOriginContext(slug, rootThreadID, address, true); err != nil {
			return Member{}, fmt.Errorf("verify %s origin before ready: %w", address, err)
		}
	}
	updated, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
		for index := range roster.Members {
			if roster.Members[index].Address == address && roster.Members[index].State == "creating" && roster.Members[index].Thread == threadID {
				roster.Members[index].State = "ready"
				return nil
			}
		}
		return errors.New("team member creation was interrupted")
	})
	if err != nil {
		return Member{}, err
	}
	for _, member := range updated.Members {
		if member.Address == address {
			return member, nil
		}
	}
	return Member{}, errors.New("team member disappeared")
}

func (service Service) memberCreationMarked(slug, root string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(service.Store.workspace, "work", slug, "portal.yml")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	summary, err := session.Find(service.Store.workspace, slug)
	if err != nil || summary.Archived || summary.Codex.ThreadID != root {
		return false, errors.New("member creation session changed")
	}
	return summary.Codex.BindingSchema >= 3, nil
}

// A creating row reserves identity only. It is never made an eligible current
// execution principal to register or look up its provider.
func (service Service) memberOriginContext(slug, root, address string, registered bool) (*codexproviders.State, session.RuntimeAuthority, Member, error) {
	summary, err := session.Find(service.Store.workspace, slug)
	if err != nil || summary.Archived || summary.Codex.BindingSchema < 3 || summary.Codex.ThreadID != root {
		return nil, session.RuntimeAuthority{}, Member{}, errors.New("member origin session changed")
	}
	state, authority, err := service.Store.codexBindingContext(summary)
	if err != nil {
		return nil, authority, Member{}, err
	}
	binding, ok := state.Bindings[slug]
	if !ok || state.BlocksSession(slug, root) || authority.Schema != summary.Codex.BindingSchema || authority.State != "ready" ||
		authority.Workspace != service.Store.workspace || authority.CodexThreadID != root || authority.CodexSocketPath != summary.Codex.SocketPath ||
		authority.TmuxIdentity != binding.Incarnation || binding.RootThreadID != root || authority.CodexActiveThreadID != binding.Conversations[root].ThreadID ||
		authority.CodexBindingRevision > binding.Revision || (registered && authority.CodexBindingRevision != binding.Revision) {
		return nil, authority, Member{}, errors.New("member origin binding or authority changed")
	}
	roster, err := service.Store.Load(slug, root)
	if err != nil {
		return nil, authority, Member{}, err
	}
	for _, member := range roster.Members {
		if member.Address != address {
			continue
		}
		if member.State != "creating" || !member.CreateAttempted || member.Thread == "" || !projectUUIDPattern.MatchString(member.ProjectID) || member.RemovedAt != nil || member.RetireIntent != "" {
			break
		}
		if existing, found := binding.Conversations[member.Thread]; found {
			if existing.Member != address || existing.ThreadID != member.Thread || existing.Provider != state.Provider(slug, root) || existing.OperationID != "" || existing.EvidenceDigest != "" {
				break
			}
		} else if registered || member.BootstrapAttempted || authority.CodexBindingRevision != binding.Revision {
			break
		}
		return state, authority, member, nil
	}
	return nil, authority, Member{}, errors.New("member origin creating identity changed")
}

func (service Service) registerMemberOrigin(ctx context.Context, slug, root, address string) error {
	state, authority, member, err := service.memberOriginContext(slug, root, address, false)
	if err != nil {
		return err
	}
	selected, err := filepath.EvalSymlinks(service.HostProfile)
	if err != nil || !filepath.IsAbs(selected) || filepath.Clean(selected) != selected {
		return errors.New("member origin source package is unavailable")
	}
	data, err := os.ReadFile(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"))
	var contract map[string]json.RawMessage
	if err != nil || len(data) > 64<<10 || json.Unmarshal(data, &contract) != nil ||
		string(contract["codexProviderBindingStateSchema"]) != "4" || string(contract["codexProviderForkTransitionPolicy"]) != "2" || string(contract["codexRuntimeAuthoritySchema"]) != "4" {
		return errors.New("member binding consumers are unavailable")
	}
	roster, err := service.Store.Load(slug, root)
	if err != nil {
		return err
	}
	rosterBytes, err := os.ReadFile(service.Store.path(slug))
	if err != nil || len(rosterBytes) > maxRosterBytes {
		return errors.New("member registration roster is unavailable")
	}
	var frozen Roster
	if json.Unmarshal(rosterBytes, &frozen) != nil || !reflect.DeepEqual(roster, &frozen) {
		return errors.New("member registration roster changed")
	}
	key := codexproviders.BindingKey{Workspace: service.Store.workspace, Slug: slug, RootThreadID: root,
		Incarnation: authority.TmuxIdentity, Member: address, OriginalThreadID: member.Thread}
	rosterDigest := sha256.Sum256(rosterBytes)
	proof, err := json.Marshal(map[string]any{"schema": 1, "kind": "member-origin", "sourcePackage": selected, "workspace": state.Workspace,
		"root": state.Root, "socket": state.Socket, "key": key, "expectedRevision": state.Bindings[slug].Revision, "provider": state.Provider(slug, root),
		"rosterRevision": roster.Revision, "rosterDigest": hex.EncodeToString(rosterDigest[:]), "projectId": member.ProjectID})
	if err != nil || len(proof) > 16<<10 {
		return errors.New("member registration proof exceeds bounds")
	}
	digest := sha256.Sum256(proof)
	proofDigest := hex.EncodeToString(digest[:])
	command := exec.CommandContext(ctx, filepath.Join(selected, "bin/workspace-host"), "provider", "bind-root", state.Workspace, slug, root, "--member-registration", proofDigest)
	command.Stdin = bytes.NewReader(proof)
	command.Env = append(os.Environ(), "DEV_WORKSPACES_STATE="+service.Store.stateRoot, "DEV_WORKSPACES_PROFILE="+service.HostProfile, "DEV_WORKSPACE_NAME="+state.Workspace)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.WaitDelay = 2 * time.Second
	command.Cancel = func() error {
		err := unix.Kill(-command.Process.Pid, unix.SIGKILL)
		if errors.Is(err, unix.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	output, err := command.Output()
	if err != nil {
		return errors.New("member registration acknowledgement failed; reconcile the same known member")
	}
	var ack struct {
		Schema      int    `json:"schema"`
		Kind        string `json:"kind"`
		ProofDigest string `json:"proofDigest"`
		Revision    uint64 `json:"revision"`
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.DisallowUnknownFields()
	if len(output) > 4096 || decoder.Decode(&ack) != nil || decoder.Decode(new(any)) != io.EOF || ack.Schema != 1 || ack.Kind != "member-origin" || ack.ProofDigest != proofDigest {
		return errors.New("member registration acknowledgement changed")
	}
	current, _, _, err := service.memberOriginContext(slug, root, address, true)
	if err != nil || current.Bindings[slug].Revision != ack.Revision {
		return errors.New("member registration durable identity changed")
	}
	return nil
}

func (service Service) Remove(ctx context.Context, slug, rootThreadID, address string) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		return service.removeLocked(ctx, slug, rootThreadID, address)
	})
}

func (service Service) removeLocked(ctx context.Context, slug, rootThreadID, address string) error {
	roster, err := service.Store.Load(slug, rootThreadID)
	if err != nil {
		return err
	}
	for _, member := range roster.Members {
		if member.Address != address {
			continue
		}
		if member.State == "removed" {
			return service.clearPreviouslyRetiredMemberAttempts(ctx, slug, member, false)
		}
		if err := service.cancelAutomaticRetry(ctx, member.Thread); err != nil {
			return err
		}
		if member.RetireIntent == "replace" {
			return errors.New("member replacement is pending; finish recovery before removal")
		}
		if member.State == "creating" && member.Thread == "" && (member.CreateAttempted || member.ProjectID == "") {
			return errors.New("member thread start outcome is unknown; reconcile it before removal")
		}
		// A creation that failed before App Server returned a thread is still a
		// durable reservation. Retiring it preserves the non-reuse guarantee
		// without attempting an invalid App Server operation.
		if member.Thread != "" {
			cwd := filepath.Join(service.Store.workspace, "work", slug)
			archived, err := service.archivedMemberThread(ctx, member, cwd)
			if err != nil && !(member.RetireIntent == "remove" && codex.IsThreadNotFound(err, member.Thread)) {
				return fmt.Errorf("inspect archived member %s: %w", address, err)
			}
			if !archived {
				materialized := true
				if member.ProjectID != "" {
					materialized, err = service.Client.HeadlessThreadMaterialized(ctx, member.Thread, cwd, member.ProjectID)
					if err != nil && member.RetireIntent == "" {
						return fmt.Errorf("inspect %s thread: %w", address, err)
					}
					if err != nil {
						materialized = false
					}
				}
				if !materialized || member.RetireIntent == "remove" {
					if materialized {
						if err := service.Client.VerifyHeadlessBootstrap(ctx, member.Thread, cwd, member.ProjectID,
							memberBootstrapMarker(slug, member.Address, member.Thread)); err != nil {
							return fmt.Errorf("member rollout appeared during removal without its exact bootstrap marker: %w", err)
						}
						if err := service.Client.RequireThreadIdle(ctx, member.Thread, cwd); err != nil {
							return fmt.Errorf("member %s is not idle: %w", address, err)
						}
						if err := service.archiveMemberThread(ctx, member, cwd); err != nil {
							return fmt.Errorf("archive %s: %w", address, err)
						}
					} else {
						if err := service.reserveFreshRetirementLocked(ctx, slug, rootThreadID, &member, "remove"); err != nil {
							return fmt.Errorf("reserve retirement of %s: %w", address, err)
						}
						if err := service.deleteUniqueFreshMemberLocked(ctx, slug, cwd, member); err != nil {
							return fmt.Errorf("retire %s: %w", address, err)
						}
					}
				} else {
					if err := service.Client.RequireThreadIdle(ctx, member.Thread, cwd); err != nil {
						return fmt.Errorf("member %s is not idle: %w", address, err)
					}
					if err := service.archiveMemberThread(ctx, member, cwd); err != nil {
						return fmt.Errorf("archive %s: %w", address, err)
					}
				}
			}
			// A failed ledger cleanup leaves this member nonterminal. Retrying
			// proves the same archived or deleted thread before clearing again.
			if err := service.clearRetiredMemberAttempts(ctx, member.Thread, false); err != nil {
				return fmt.Errorf("clear retired %s attempts: %w", address, err)
			}
		}
		_, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			for index := range updated.Members {
				if updated.Members[index].Address == address {
					now := time.Now().UTC()
					updated.Members[index].State = "removed"
					updated.Members[index].RemovedAt = &now
					updated.Members[index].RetireIntent = ""
					return nil
				}
			}
			return errors.New("team member disappeared")
		})
		return err
	}
	return errors.New("unknown team member")
}

// ArchiveAll and ReviveAll mirror the root session lifecycle for every
// independent member. They are deliberately idempotent so a lifecycle journal
// can resume after an interrupted transition.
func (service Service) RequireIdleAll(ctx context.Context, slug, rootThreadID string) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		if err := service.requireMonitorIdle(ctx, slug, rootThreadID, false); err != nil {
			return err
		}
		return service.requireIdleAllLocked(ctx, slug, rootThreadID)
	})
}

// RequireExecutionIdleAll is reserved for a drained package transition. It
// retains the same roster/retirement and archived-identity checks as lifecycle
// idle, while preserving dormant submission attempts.
func (service Service) RequireExecutionIdleAll(ctx context.Context, slug, rootThreadID string) error {
	proof, ok := service.Client.(interface {
		RequireThreadExecutionIdle(context.Context, string, string) error
		RequireTransitionStorage(context.Context, string) error
	})
	if service.Store == nil || !ok {
		return errors.New("transition proof is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		if err := service.requireMonitorIdle(ctx, slug, rootThreadID, true); err != nil {
			return err
		}
		roster, err := service.Store.Load(slug, rootThreadID)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		for _, member := range roster.Members {
			if member.State == "archived" || member.State == "removed" {
				continue
			}
			if member.State != "ready" || member.Thread == "" || member.RetireIntent != "" {
				return fmt.Errorf("member %s has pending runtime or retirement work", member.Address)
			}
			archived, err := service.archivedMemberThread(ctx, member, cwd)
			if err != nil {
				return err
			}
			if archived {
				err = proof.RequireTransitionStorage(ctx, member.Thread)
			} else {
				err = proof.RequireThreadExecutionIdle(ctx, member.Thread, cwd)
			}
			if err != nil {
				return fmt.Errorf("member %s is not execution-idle: %w", member.Address, err)
			}
		}
		return nil
	})
}

func (service Service) RequireArchivedAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		monitor, err := service.monitorLifecycle()
		if err != nil {
			return err
		}
		if err := monitor.RequireArchived(ctx, slug, rootThreadID); err != nil {
			return err
		}
		roster, err := service.Store.Load(slug, rootThreadID)
		if errors.Is(err, os.ErrNotExist) {
			roster = &Roster{}
		} else if err != nil {
			return err
		}
		native, _, err := service.lifecycleMemberTargets(slug, rootThreadID, roster, selection)
		if err != nil {
			return err
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		for _, member := range roster.Members {
			if member.State == "removed" {
				continue
			}
			if (member.State != "ready" && member.State != "archived") || member.Thread == "" ||
				(member.State == "ready" && member.RetireIntent != "") {
				return fmt.Errorf("member %s has no retained archive-ready identity", member.Address)
			}
			archived, err := service.archivedNativeMemberThread(ctx, member, native[member.Address], cwd)
			if err != nil {
				return fmt.Errorf("inspect archived member %s: %w", member.Address, err)
			}
			if !archived {
				return fmt.Errorf("member %s is not archived", member.Address)
			}
			if err := service.Client.RequireSubmissionAttemptsResolved(ctx, native[member.Address]); err != nil {
				return fmt.Errorf("member %s has unresolved submission attempts: %w", member.Address, err)
			}
		}
		return nil
	})
}

// RequireArchiveIdentitiesAll checks the retained native set without idle
// requirements. It reads atomic roster snapshots and never initializes members
// or takes the operation lock, which would create private state on observation.
func (service Service) RequireArchiveIdentitiesAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	roster, err := service.Store.Load(slug, rootThreadID)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if len(selection) > 0 {
		if err := service.Store.ValidateLifecycleSelection(slug, rootThreadID, firstLifecycleSelection(selection)); err != nil {
			return err
		}
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	summary, summaryErr := session.Find(service.Store.workspace, slug)
	if summaryErr == nil && summary.Codex.BindingSchema >= 3 {
		rows := roster
		if rows == nil {
			rows = &Roster{}
		}
		routes, err := service.Store.retainedObservationRoutes(slug, rootThreadID, rows)
		if err != nil {
			return err
		}
		for _, route := range routes {
			if route.Member == "lead" {
				state, err := service.Client.ProveArchivedRootThread(ctx, route.Thread, cwd)
				if err != nil {
					return fmt.Errorf("verify retained %s identity: %w", route.Address, err)
				}
				if state != workspacecodex.ArchiveActive && state != workspacecodex.ArchiveFresh && state != workspacecodex.ArchiveArchived {
					return errors.New("retained root has no proved identity")
				}
			} else {
				var row *Member
				for _, original := range rows.Members {
					if original.Address == route.Member {
						copy := original
						row = &copy
					}
				}
				if row == nil || row.ProjectID != route.Project {
					return errors.New("retained member original identity changed")
				}
				if _, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, *row, route.Thread, cwd, route.parent); err != nil {
					return fmt.Errorf("verify retained %s identity: %w", route.Address, err)
				}
			}
		}
		if err := service.includeMonitorActive(ctx, slug, rootThreadID, map[string]string{routes[0].Thread: ""}); err != nil {
			return err
		}
		again, loadErr := service.Store.Load(slug, rootThreadID)
		if missing && errors.Is(loadErr, os.ErrNotExist) {
			again = &Roster{}
		} else if loadErr != nil {
			return loadErr
		}
		if !reflect.DeepEqual(rows, again) {
			return errors.New("retained team changed during identity checks")
		}
		after, err := service.Store.retainedObservationRoutes(slug, rootThreadID, again)
		if err != nil || !reflect.DeepEqual(routes, after) {
			return errors.New("retained bindings changed during identity checks")
		}
		return nil
	}
	if summaryErr != nil && !errors.Is(summaryErr, os.ErrNotExist) {
		return summaryErr
	}
	state, err := service.Client.ProveArchivedRootThread(ctx, rootThreadID, cwd)
	if err != nil {
		return fmt.Errorf("verify retained root identity: %w", err)
	}
	if state != workspacecodex.ArchiveActive && state != workspacecodex.ArchiveFresh && state != workspacecodex.ArchiveArchived {
		return errors.New("retained root has no proved identity")
	}
	if err := service.includeMonitorActive(ctx, slug, rootThreadID, map[string]string{rootThreadID: ""}); err != nil {
		return err
	}
	if roster != nil {
		for _, member := range roster.Members {
			if member.State == "removed" {
				continue
			}
			if _, err := service.retainedMemberArchiveState(ctx, member, cwd, ""); err != nil {
				return fmt.Errorf("verify retained %s identity: %w", member.Address, err)
			}
		}
	}
	again, err := service.Store.Load(slug, rootThreadID)
	if missing && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if missing || !reflect.DeepEqual(roster, again) {
		return errors.New("retained team changed during identity checks")
	}
	return nil
}

// RequireArchiveReadyAll owns the retained-set preflight for ordinary archive
// and selected-executor recovery. It neither creates members nor changes the
// roster, and discovery may only confirm identities already proved exactly.
func (service Service) RequireArchiveReadyAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		if err := service.requireMonitorIdle(ctx, slug, rootThreadID, false); err != nil {
			return err
		}
		roster, err := service.Store.Load(slug, rootThreadID)
		if errors.Is(err, os.ErrNotExist) {
			roster = &Roster{}
		} else if err != nil {
			return err
		}
		native, _, err := service.lifecycleMemberTargets(slug, rootThreadID, roster, selection)
		if err != nil {
			return err
		}
		nativeRoot := rootThreadID
		if len(selection) > 0 && selection[0].Targets != nil {
			nativeRoot = selection[0].Targets.ThreadID
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		rootState, err := service.Client.RequireRootArchiveReady(ctx, nativeRoot, cwd)
		if err != nil {
			return fmt.Errorf("verify retained root: %w", err)
		}
		if rootState != workspacecodex.ArchiveActive && rootState != workspacecodex.ArchiveFresh && rootState != workspacecodex.ArchiveArchived {
			return errors.New("retained root has no proved archive state")
		}
		active := map[string]string{}
		if rootState != workspacecodex.ArchiveArchived {
			active[nativeRoot] = ""
		}
		for _, member := range roster.Members {
			if member.State == "removed" {
				continue
			}
			archived, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, "")
			if err != nil {
				return fmt.Errorf("verify retained %s: %w", member.Address, err)
			}
			if err := service.Client.RequireSubmissionAttemptsResolved(ctx, native[member.Address]); err != nil {
				return fmt.Errorf("member %s has unresolved submission attempts: %w", member.Address, err)
			}
			state := workspacecodex.ArchiveActive
			if archived {
				state = workspacecodex.ArchiveArchived
			}
			if err := service.Client.RequireArchiveThreadIdle(ctx, native[member.Address], cwd, state); err != nil {
				return fmt.Errorf("member %s is not idle: %w", member.Address, err)
			}
			again, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, "")
			if err != nil {
				return fmt.Errorf("recheck retained %s: %w", member.Address, err)
			}
			if again != archived {
				return fmt.Errorf("member %s archive state changed during preflight", member.Address)
			}
			if !archived {
				active[native[member.Address]] = member.ProjectID
			}
		}
		predecessors, err := service.lifecyclePredecessors(ctx, slug, rootThreadID, firstLifecycleSelection(selection), false)
		if err != nil {
			return err
		}
		for _, predecessor := range predecessors {
			if predecessor.state != workspacecodex.ArchiveArchived {
				active[predecessor.thread] = predecessor.project
			}
		}
		if err := service.includeMonitorActive(ctx, slug, rootThreadID, active); err != nil {
			return err
		}
		return workspacecodex.RequireExactActiveConversations(ctx, service.Client, cwd, nativeRoot, active)
	})
}

func (service Service) requireIdleAllLocked(ctx context.Context, slug, rootThreadID string) error {
	roster, err := service.Store.Load(slug, rootThreadID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	for _, member := range roster.Members {
		if err := service.requireIdleMember(ctx, member, cwd); err != nil {
			return err
		}
	}
	return nil
}

func (service Service) requireIdleMember(ctx context.Context, member Member, cwd string) error {
	return service.requireIdleNativeMember(ctx, member, member.Thread, cwd)
}

func (service Service) requireIdleNativeMember(ctx context.Context, member Member, native, cwd string) error {
	if member.State == "archived" || member.State == "removed" {
		return nil
	}
	if member.State != "ready" || member.Thread == "" {
		return fmt.Errorf("member %s has no confirmed idle thread", member.Address)
	}
	if member.RetireIntent != "" {
		return fmt.Errorf("member %s retirement is pending", member.Address)
	}
	archived, err := service.archivedNativeMemberThread(ctx, member, native, cwd)
	if err != nil {
		return fmt.Errorf("inspect archived member %s: %w", member.Address, err)
	}
	if archived {
		if err := service.Client.RequireSubmissionAttemptsResolved(ctx, native); err != nil {
			return fmt.Errorf("member %s has unresolved submission attempts: %w", member.Address, err)
		}
		return nil
	}
	if err := service.Client.RequireThreadIdle(ctx, native, cwd); err != nil {
		return fmt.Errorf("member %s is not idle: %w", member.Address, err)
	}
	return nil
}

// LifecycleSelection comes only from the existing command's proved durable
// owner, or the narrowly owned fresh explicit-archive memory selection.
type LifecycleSelection struct {
	Operation string
	Targets   *session.CodexTargets
}

func firstLifecycleSelection(selections []LifecycleSelection) LifecycleSelection {
	if len(selections) == 0 {
		return LifecycleSelection{}
	}
	return selections[0]
}

// ValidateLifecycleSelection is read-only and requires the caller's runtime
// then team operation ownership. It verifies saved data; it never captures it.
func (store *Store) ValidateLifecycleSelection(slug, root string, selection LifecycleSelection) error {
	roster, err := store.Load(slug, root)
	if errors.Is(err, os.ErrNotExist) {
		roster = &Roster{}
	} else if err != nil {
		return err
	}
	_, _, err = (Service{Store: store}).lifecycleMemberTargets(slug, root, roster, []LifecycleSelection{selection})
	return err
}

func (service Service) lifecycleMemberTargets(slug, root string, roster *Roster, selections []LifecycleSelection) (map[string]string, bool, error) {
	native := map[string]string{}
	for _, member := range roster.Members {
		native[member.Address] = member.Thread
	}
	if len(selections) > 1 {
		return nil, false, errors.New("lifecycle command has multiple selections")
	}
	if len(selections) == 1 && selections[0].Operation == "archive" {
		if err := session.RequireNoPendingRemoval(service.Store.workspace, slug, service.Store.stateRoot); err != nil {
			return nil, false, err
		}
	}
	if len(selections) == 0 || selections[0].Targets == nil {
		return native, false, nil // Accepted legacy absence remains original IDs.
	}
	selection := selections[0]
	if selection.Operation != "archive" && selection.Operation != "delete" && selection.Operation != "revive" {
		return nil, false, errors.New("lifecycle selection has no operation")
	}
	if err := selection.Targets.Validate(selection.Operation == "delete"); err != nil {
		return nil, false, err
	}
	summary, err := session.Find(service.Store.workspace, slug)
	if err != nil || summary.Codex.ThreadID != root || summary.Codex.BindingSchema < 3 {
		return nil, false, errors.New("captured lifecycle original root changed")
	}
	state, err := service.Store.codexBindingState(summary)
	if err != nil || state == nil || state.BlocksSession(slug, root) {
		return nil, false, errors.New("captured lifecycle binding is unavailable or fenced")
	}
	current, err := service.Store.ResolveHistoryConversation(slug, root, "lead", root)
	if err != nil || current.ThreadID != selection.Targets.ThreadID || current.Key.Incarnation != selection.Targets.Incarnation || current.Revision != selection.Targets.Revision {
		return nil, false, errors.New("captured lifecycle root selection changed")
	}
	rows := map[string]Member{}
	for _, member := range roster.Members {
		rows[member.Address] = member
	}
	for _, target := range selection.Targets.Members {
		member, found := rows[target.Member]
		if !found || member.RetireIntent != "" || member.State != "removed" && member.RemovedAt != nil {
			return nil, false, errors.New("captured lifecycle original member changed")
		}
		delete(rows, target.Member)
		if target.ThreadID == nil {
			eligible := member.State == "removed"
			if !eligible && selection.Operation == "delete" {
				unstarted, _, err := deletionManifestEligibility(service.Store.workspace, slug, root, summary)
				candidates, candidateErr := deletionCandidates(roster, unstarted)
				eligible = err == nil && candidateErr == nil && candidates[member.Address]
			}
			if selection.Operation != "delete" || member.Thread != "" || !eligible || !member.CreateAttempted || member.BootstrapAttempted || !projectUUIDPattern.MatchString(member.ProjectID) {
				return nil, false, errors.New("unstarted lifecycle reservation differs from its deletion proof")
			}
			native[target.Member] = ""
			continue
		}
		if member.State == "removed" {
			return nil, false, errors.New("captured lifecycle member was removed")
		}
		if member.Thread != *target.OriginalThreadID {
			return nil, false, errors.New("captured lifecycle original member thread changed")
		}
		current, err := service.Store.ResolveHistoryConversation(slug, root, target.Member, member.Thread)
		if err != nil || current.ThreadID != *target.ThreadID || current.Key.Incarnation != selection.Targets.Incarnation || current.Revision != selection.Targets.Revision {
			return nil, false, errors.New("captured lifecycle member selection changed")
		}
		native[target.Member] = *target.ThreadID
	}
	for _, member := range rows {
		if member.State != "removed" {
			return nil, false, errors.New("captured lifecycle roster is incomplete")
		}
	}
	return native, true, nil
}

func (service Service) ArchiveAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		return service.archiveAllLocked(ctx, slug, rootThreadID, false, false, selection...)
	})
}

func (service Service) ArchiveRetainedAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		return service.archiveAllLocked(ctx, slug, rootThreadID, false, true, selection...)
	})
}

// ArchiveExplicitAll keeps retained identities and saves prompts before forced
// retirement. Fresh members are archived as they stand, without recreation.
func (service Service) ArchiveExplicitAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		roster, err := service.Store.Load(slug, rootThreadID)
		if errors.Is(err, os.ErrNotExist) {
			return service.Store.ValidateLifecycleSelection(slug, rootThreadID, firstLifecycleSelection(selection))
		}
		if err != nil {
			return err
		}
		native, _, err := service.lifecycleMemberTargets(slug, rootThreadID, roster, selection)
		if err != nil {
			return err
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		for _, member := range roster.Members {
			if member.State == "removed" || member.State == "archived" {
				continue
			}
			if member.Thread == "" {
				return fmt.Errorf("member %s has no retained identity", member.Address)
			}
			archived, err := service.archivedNativeMemberThread(ctx, member, native[member.Address], cwd)
			if err != nil {
				return err
			}
			if !archived {
				if err := service.Client.QuiesceExplicitArchive(ctx, native[member.Address], cwd); err != nil {
					return err
				}
				if err := service.Client.QuiesceNativeDescendants(ctx, native[member.Address], cwd); err != nil {
					return err
				}
			}
		}
		return service.archiveAllLocked(ctx, slug, rootThreadID, true, true, selection...)
	})
}

// RetireAll is reserved for a confirmed forced session deletion. Its bounded
// context covers interruption, the wait for each turn to stop, and archival.
func (service Service) RetireAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil || ctx == nil {
		return errors.New("team runtime is unavailable")
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	return service.Store.withOperationLock(bounded, slug, func() error {
		return service.archiveAllLocked(bounded, slug, rootThreadID, true, false, selection...)
	})
}

func (service Service) archiveAllLocked(ctx context.Context, slug, rootThreadID string, force, retainedOnly bool, selection ...LifecycleSelection) error {
	roster, err := service.Store.Load(slug, rootThreadID)
	if errors.Is(err, os.ErrNotExist) {
		return service.Store.ValidateLifecycleSelection(slug, rootThreadID, firstLifecycleSelection(selection))
	}
	if err != nil {
		return err
	}
	native, captured, err := service.lifecycleMemberTargets(slug, rootThreadID, roster, selection)
	if err != nil {
		return err
	}
	// Bound native children are retained conversations. Lifecycle never turns
	// them into fresh replaceable headless reservations or starts replacements.
	retainedOnly = retainedOnly || captured
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	if retainedOnly && !force {
		for _, member := range roster.Members {
			if member.State == "removed" {
				continue
			}
			if member.State == "archived" {
				if _, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, ""); err != nil {
					return fmt.Errorf("verify retired %s: %w", member.Address, err)
				}
				if err := service.Client.RequireSubmissionAttemptsResolved(ctx, native[member.Address]); err != nil {
					return fmt.Errorf("retired %s has unresolved attempts: %w", member.Address, err)
				}
				continue
			}
			if _, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, ""); err != nil {
				return fmt.Errorf("verify retained %s: %w", member.Address, err)
			}
		}
	}
	if !retainedOnly {
		for _, member := range roster.Members {
			if member.State != "ready" || member.ProjectID == "" {
				continue
			}
			if member.RetireIntent == "remove" {
				return fmt.Errorf("member %s removal is pending", member.Address)
			}
			archived, err := service.archivedNativeMemberThread(ctx, member, native[member.Address], cwd)
			if err != nil {
				return fmt.Errorf("inspect archived member %s before recovery: %w", member.Address, err)
			}
			if archived {
				continue
			}
			materialized := false
			if member.RetireIntent != "replace" {
				materialized, err = service.Client.HeadlessThreadMaterialized(ctx, native[member.Address], cwd, member.ProjectID)
				if err != nil {
					return fmt.Errorf("inspect %s before archive: %w", member.Address, err)
				}
			}
			if materialized {
				continue
			}
			if err := service.recycleFreshMemberLocked(ctx, slug, rootThreadID, cwd, member); err != nil {
				return fmt.Errorf("recover %s before archive: %w", member.Address, err)
			}
			if _, err := service.retryCreatingLocked(ctx, slug, rootThreadID, cwd,
				map[string]string{"DEV_SESSION_SLUG": slug, "DEV_SESSION_WORKSPACE": service.Store.workspace, "DEV_SESSION_WORK_DIR": cwd}, member.Address); err != nil {
				return fmt.Errorf("recreate %s before archive: %w", member.Address, err)
			}
		}
	}
	roster, err = service.Store.Load(slug, rootThreadID)
	if err != nil {
		return err
	}
	if !captured {
		for _, member := range roster.Members {
			native[member.Address] = member.Thread
		}
	}
	if !force {
		for _, member := range roster.Members {
			if err := service.requireIdleNativeMember(ctx, member, native[member.Address], cwd); err != nil {
				return err
			}
		}
	}
	archivedMembers := make(map[string]bool, len(roster.Members))
	for _, member := range roster.Members {
		if member.State == "archived" || member.State == "removed" {
			continue
		}
		if member.Thread == "" || (member.State != "ready" && (!force || member.State != "creating")) {
			return fmt.Errorf("member %s has no confirmed thread; finish or resolve creation before archive", member.Address)
		}
		archived, err := service.archivedNativeMemberThread(ctx, member, native[member.Address], cwd)
		if err != nil {
			return fmt.Errorf("inspect archived member %s: %w", member.Address, err)
		}
		archivedMembers[member.Address] = archived
		if retainedOnly && !force && !archived {
			if _, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, ""); err != nil {
				return fmt.Errorf("recheck retained %s: %w", member.Address, err)
			}
		}
		if force && !archived {
			if err := service.Client.VerifyThread(ctx, native[member.Address], cwd); err != nil {
				return fmt.Errorf("verify member %s thread: %w", member.Address, err)
			}
		}
	}
	for _, member := range roster.Members {
		if member.State == "archived" {
			if err := service.clearPreviouslyRetiredNativeMemberAttempts(ctx, slug, member, native[member.Address], force); err != nil {
				return fmt.Errorf("reconcile archived %s attempts: %w", member.Address, err)
			}
			continue
		}
		if member.State == "removed" {
			continue
		}
		if force && (!retainedOnly || captured) && !archivedMembers[member.Address] {
			activeTurn, err := service.Client.ActiveTurnID(ctx, native[member.Address])
			if err != nil {
				return fmt.Errorf("inspect active turn for %s: %w", member.Address, err)
			}
			if activeTurn != "" {
				if err := service.Client.Interrupt(ctx, native[member.Address]); err != nil {
					return fmt.Errorf("interrupt %s: %w", member.Address, err)
				}
			}
			for {
				if err := service.Client.RequireThreadTurnsIdle(ctx, native[member.Address]); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("wait for interrupted member %s: %w", member.Address, ctx.Err())
				case <-time.After(25 * time.Millisecond):
				}
			}
		}
		if retainedOnly && !force && !archivedMembers[member.Address] {
			archived, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, "")
			if err != nil {
				return fmt.Errorf("recheck retained %s before archive: %w", member.Address, err)
			}
			archivedMembers[member.Address] = archived
		}
		if !archivedMembers[member.Address] {
			if err := service.archiveNativeMemberThread(ctx, member, native[member.Address], cwd); err != nil {
				return fmt.Errorf("archive %s: %w", member.Address, err)
			}
		}
		if err := service.clearRetiredMemberAttempts(ctx, native[member.Address], force); err != nil {
			return fmt.Errorf("clear retired %s attempts: %w", member.Address, err)
		}
		if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			for index := range updated.Members {
				if updated.Members[index].Address == member.Address {
					updated.Members[index].State = "archived"
					return nil
				}
			}
			return errors.New("team member disappeared")
		}); err != nil {
			return err
		}
	}
	return nil
}

// Original project identity is retained in the roster; provider children use
// their exact immediate parent from sealed lineage, including historical hops.
// This read-only provenance lookup grants no current execution authority.
func (service Service) memberThreadMaterialized(ctx context.Context, slug, root string, member Member, native, cwd string) (bool, error) {
	if native == member.Thread {
		return service.Client.HeadlessThreadMaterialized(ctx, native, cwd, member.ProjectID)
	}
	_, targets, err := service.Store.historyConversationTargets(slug, root, member.Address, member.Thread)
	if err != nil {
		return false, err
	}
	for i, target := range targets {
		if target.ThreadID == native {
			if i+1 == len(targets) || targets[i+1].ThreadID == "" {
				return false, errors.New("bound member has no sealed immediate parent")
			}
			return service.Client.ForkedHeadlessThreadMaterialized(ctx, native, cwd, targets[i+1].ThreadID)
		}
	}
	return false, errors.New("member target is not in sealed lineage")
}

// An explicit observation parent is already sealed by the route reader; an
// empty parent preserves the original-only path without another lineage read.
func (service Service) retainedMemberArchiveState(ctx context.Context, member Member, cwd, parent string) (bool, error) {
	return service.retainedNativeMemberArchiveState(ctx, "", "", member, member.Thread, cwd, parent)
}

func (service Service) retainedNativeMemberArchiveState(ctx context.Context, slug, rootThreadID string, member Member, native, cwd, parent string) (bool, error) {
	if member.Thread == "" || native == "" || member.RetireIntent != "" ||
		(member.State != "ready" && member.State != "archived") {
		return false, errors.New("member has no stable retained thread identity")
	}
	state, err := service.Client.ProveArchivedThread(ctx, native, cwd, member.ProjectID)
	if err != nil {
		return false, err
	}
	if member.State == "archived" {
		if state != workspacecodex.ArchiveArchived {
			return false, errors.New("retired member is not archived")
		}
		return true, nil
	}
	if state == workspacecodex.ArchiveArchived {
		return true, nil
	}
	if state != workspacecodex.ArchiveActive {
		return false, errors.New("retained member is not a materialized active thread")
	}
	if parent != "" || member.ProjectID != "" {
		var materialized bool
		if parent != "" {
			materialized, err = service.Client.ForkedHeadlessThreadMaterialized(ctx, native, cwd, parent)
		} else {
			materialized, err = service.memberThreadMaterialized(ctx, slug, rootThreadID, member, native, cwd)
		}
		if err != nil {
			return false, fmt.Errorf("retained member is not materialized: %w", err)
		}
		if !materialized {
			return false, errors.New("retained member is not materialized")
		}
	} else {
		active, err := service.Client.ProveMaterializedActiveThread(ctx, native, cwd)
		if err != nil {
			return false, fmt.Errorf("legacy retained member is not materialized: %w", err)
		}
		if active != workspacecodex.ArchiveActive {
			return false, errors.New("legacy retained member is not materialized")
		}
	}
	return false, nil
}

// archiveMemberThread proves the exact roster thread reached archived history,
// including when App Server accepted the archive but its response was lost.
func (service Service) archiveMemberThread(ctx context.Context, member Member, cwd string) error {
	return service.archiveNativeMemberThread(ctx, member, member.Thread, cwd)
}

func (service Service) archiveNativeMemberThread(ctx context.Context, member Member, native, cwd string) error {
	archiveErr := service.Client.ArchiveThread(ctx, native)
	archived, lookupErr := service.archivedNativeMemberThread(ctx, member, native, cwd)
	if lookupErr != nil {
		return errors.Join(archiveErr, lookupErr)
	}
	if !archived {
		return errors.Join(archiveErr, errors.New("retired member thread is not archived"))
	}
	return nil
}

// Older generations could leave attempts behind after recording a terminal
// member state. A retry may clear them only with fresh proof of that exact
// thread's retirement. A missing active thread is insufficient by itself:
// archived threads are listed separately, and deleted fresh threads must also
// be absent from their dedicated project.
func (service Service) clearPreviouslyRetiredMemberAttempts(ctx context.Context, slug string, member Member, force bool) error {
	return service.clearPreviouslyRetiredNativeMemberAttempts(ctx, slug, member, member.Thread, force)
}

func (service Service) clearPreviouslyRetiredNativeMemberAttempts(ctx context.Context, slug string, member Member, native string, force bool) error {
	if native == "" {
		return nil
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	archived, err := service.archivedNativeMemberThread(ctx, member, native, cwd)
	if err != nil && !(member.State == "removed" && codex.IsThreadNotFound(err, native)) {
		return err
	}
	if !archived {
		if member.State != "removed" || !projectUUIDPattern.MatchString(member.ProjectID) {
			return errors.New("retired member thread has no archived or deleted identity proof")
		}
		project, err := service.Client.ReadProject(ctx, member.ProjectID)
		if err != nil || project.ID != member.ProjectID || project.Name != slug+" "+member.Address {
			return fmt.Errorf("retired member project identity changed: %v", err)
		}
		matches, err := service.listMemberThreads(ctx, member.ProjectID, cwd)
		if err != nil {
			return err
		}
		if len(matches) != 0 {
			return errors.New("retired member thread still appears under its project")
		}
		_, readErr := service.Client.ReadThreadMetadata(ctx, native, false)
		if !codex.IsThreadNotFound(readErr, native) {
			if readErr == nil {
				readErr = errors.New("retired member thread still exists")
			}
			return fmt.Errorf("verify retired member thread: %w", readErr)
		}
	}
	return service.clearRetiredMemberAttempts(ctx, native, force)
}

// Forced session deletion intentionally discards unresolved attempts after
// interrupting the member. Ordinary retirement keeps their retry markers
// until the owning thread's attempts are resolved.
func (service Service) clearRetiredMemberAttempts(ctx context.Context, threadID string, force bool) error {
	if !force {
		if err := service.Client.RequireSubmissionAttemptsResolved(ctx, threadID); err != nil {
			return fmt.Errorf("unresolved member submission attempts: %w", err)
		}
	}
	return service.Client.ClearRetiredThreadAttempts(threadID)
}

func (service Service) archivedMemberThread(ctx context.Context, member Member, cwd string) (bool, error) {
	return service.archivedNativeMemberThread(ctx, member, member.Thread, cwd)
}

func (service Service) archivedNativeMemberThread(ctx context.Context, member Member, native, cwd string) (bool, error) {
	state, err := service.Client.ProveArchivedThread(ctx, native, cwd, member.ProjectID)
	return state == workspacecodex.ArchiveArchived, err
}

func (service Service) ReviveAll(ctx context.Context, slug, rootThreadID string, selection ...LifecycleSelection) error {
	if service.Store == nil || service.Client == nil {
		return errors.New("team runtime is unavailable")
	}
	return service.Store.withOperationLock(ctx, slug, func() error {
		return service.reviveAllLocked(ctx, slug, rootThreadID, selection)
	})
}

func (service Service) reviveAllLocked(ctx context.Context, slug, rootThreadID string, selection []LifecycleSelection) error {
	roster, err := service.Store.Load(slug, rootThreadID)
	if errors.Is(err, os.ErrNotExist) {
		return service.Store.ValidateLifecycleSelection(slug, rootThreadID, firstLifecycleSelection(selection))
	}
	if err != nil {
		return err
	}
	native, captured, err := service.lifecycleMemberTargets(slug, rootThreadID, roster, selection)
	if err != nil {
		return err
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	for _, member := range roster.Members {
		if member.State != "archived" || member.Thread == "" {
			continue
		}
		if captured {
			if _, err := service.retainedNativeMemberArchiveState(ctx, slug, rootThreadID, member, native[member.Address], cwd, ""); err != nil {
				return fmt.Errorf("prove retained revive %s: %w", member.Address, err)
			}
		}
		result, err := service.Client.UnarchiveThread(ctx, native[member.Address])
		if err != nil {
			return fmt.Errorf("revive %s: %w", member.Address, err)
		}
		if captured && (result.ID != native[member.Address] || result.Cwd != cwd) {
			return errors.New("unarchive returned a different captured member")
		}
		if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			for index := range updated.Members {
				if updated.Members[index].Address == member.Address {
					updated.Members[index].State = "ready"
					updated.Members[index].RemovedAt = nil
					return nil
				}
			}
			return errors.New("team member disappeared")
		}); err != nil {
			return err
		}
	}
	return nil
}

// Configure changes the settings retained for the member's next assignment.
// App Server applies model and effort when that next idle turn starts.
func (service Service) cancelAutomaticRetry(ctx context.Context, thread string) error {
	if thread == "" {
		return nil
	}
	if client, ok := service.Client.(interface {
		CancelAutomaticRetry(context.Context, string, string) error
	}); ok {
		return client.CancelAutomaticRetry(ctx, thread, "settings_changed")
	}
	return nil
}

func (service Service) Configure(ctx context.Context, slug, rootThreadID, address, model, effort string) (*Roster, error) {
	if address == "lead" {
		return nil, errors.New("configure lead through the conversation controls")
	}
	if service.Store == nil {
		return nil, errors.New("team runtime is unavailable")
	}
	var result *Roster
	err := service.Store.withOperationLock(ctx, slug, func() error {
		roster, loadErr := service.Store.Load(slug, rootThreadID)
		if loadErr != nil {
			return loadErr
		}
		for _, member := range roster.Members {
			if member.Address == address {
				thread := member.Thread
				if summary, findErr := session.Find(service.Store.workspace, slug); findErr == nil && summary.Codex.BindingSchema >= 3 {
					current, err := service.Store.ResolveConversation(slug, rootThreadID, address, member.Thread)
					if err != nil {
						return err
					}
					thread = current.ThreadID
				} else if findErr != nil && !errors.Is(findErr, os.ErrNotExist) {
					return findErr
				}
				if err := service.cancelAutomaticRetry(ctx, thread); err != nil {
					return err
				}
			}
		}
		var err error
		result, err = service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
			for index := range roster.Members {
				if roster.Members[index].Address == address && roster.Members[index].State == "ready" {
					roster.Members[index].Model, roster.Members[index].Effort = model, effort
					return nil
				}
			}
			return errors.New("team member is unavailable")
		})
		return err
	})
	return result, err
}

// UpdateAccess changes one idle member's retained sandbox policy without
// replacing its thread, instructions, or model settings. Purpose constraints
// still apply; the next turn rebinds the saved policy through memberTurnPolicy.
func (service Service) UpdateAccess(ctx context.Context, slug, rootThreadID, address, access string) (*Roster, error) {
	if service.Store == nil || service.Client == nil {
		return nil, errors.New("team runtime is unavailable")
	}
	if access != "read_only" && access != "workspace_write" {
		return nil, errors.New("access must be read_only or workspace_write")
	}
	var result *Roster
	err := service.Store.withOperationLock(ctx, slug, func() error {
		roster, err := service.Store.Load(slug, rootThreadID)
		if err != nil {
			return err
		}
		var member *Member
		for index := range roster.Members {
			if roster.Members[index].Address == address {
				member = &roster.Members[index]
				break
			}
		}
		if member == nil || member.State != "ready" || member.RetireIntent != "" {
			return errors.New("team member is unavailable")
		}
		if err := validateMemberPolicy(member.Role, member.Behavior, member.Purpose, member.Instructions, access); err != nil {
			return fmt.Errorf("member %s access: %w", address, err)
		}
		if member.Access == access {
			result = roster
			return nil
		}
		thread := member.Thread
		if summary, findErr := session.Find(service.Store.workspace, slug); findErr == nil && summary.Codex.BindingSchema >= 3 {
			current, err := service.Store.ResolveConversation(slug, rootThreadID, address, member.Thread)
			if err != nil {
				return err
			}
			thread = current.ThreadID
		} else if findErr != nil && !errors.Is(findErr, os.ErrNotExist) {
			return findErr
		}
		if err := service.cancelAutomaticRetry(ctx, thread); err != nil {
			return err
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		if err := service.Client.RequireThreadIdle(ctx, thread, cwd); err != nil {
			return fmt.Errorf("member %s is not idle: %w", address, err)
		}
		result, err = service.Store.Update(ctx, slug, rootThreadID, false, func(updated *Roster) error {
			if updated.Revision != roster.Revision {
				return errors.New("team roster changed during access update")
			}
			for index := range updated.Members {
				if updated.Members[index].Address == address {
					updated.Members[index].Access = access
					updated.Members[index].PolicyCatalogDigest = ""
					return nil
				}
			}
			return errors.New("team member disappeared during access update")
		})
		return err
	})
	return result, err
}

func (service Service) Assign(ctx context.Context, slug, rootThreadID, from, to, message, model, effort, messageID string) (codex.SendReceipt, error) {
	if service.Store == nil || service.Client == nil {
		return codex.SendReceipt{}, errors.New("team runtime is unavailable")
	}
	if !messageIDPattern.MatchString(messageID) {
		return codex.SendReceipt{}, errors.New("assignment requires a stable lowercase UUID or 32-hex message ID")
	}
	// Snapshot authority under the normal operation lock, but do not retain
	// team-wide exclusion while inspecting an unrelated recipient's native
	// thread/queue. A cold or unhealthy member must not stall root activity.
	var snapshot assignmentTarget
	unlock, err := service.Store.LockOperationShared(ctx, slug)
	if err != nil {
		return codex.SendReceipt{}, err
	}
	snapshot, err = service.assignmentTarget(slug, rootThreadID, from, to, message)
	unlock()
	if err != nil {
		return codex.SendReceipt{}, err
	}
	materialized, err := service.inspectAssignmentTarget(ctx, slug, rootThreadID, to, snapshot)
	if err != nil {
		return codex.SendReceipt{}, err
	}
	// Only genuine legacy fresh-member replacement can change the roster.
	// Never upgrade SH in place or send a known current binding into recovery.
	lock := service.Store.LockOperationShared
	if to != "lead" && snapshot.member.ProjectID != "" && !materialized && snapshot.currentBinding == nil {
		lock = service.Store.LockOperation
	}
	var bindHistory func(context.Context) (context.Context, error)
	dispatch := func(yieldOnFresh bool) (codex.SendReceipt, error) {
		unlock, err := lock(ctx, slug)
		if err != nil {
			return codex.SendReceipt{}, err
		}
		defer unlock()
		current, err := service.assignmentTarget(slug, rootThreadID, from, to, message)
		if err != nil {
			return codex.SendReceipt{}, err
		}
		if !reflect.DeepEqual(current, snapshot) {
			return codex.SendReceipt{}, errors.New("assignment authority changed during recipient inspection")
		}
		// Stable sends hold team SH and only their own recipient's EX.
		bounded, cancel := context.WithTimeout(ctx, assignmentTimeout)
		defer cancel()
		release, err := service.Store.LockConversation(bounded, slug, current.thread)
		if err != nil {
			return codex.SendReceipt{}, err
		}
		defer release()
		if bindHistory != nil {
			if materialized {
				cwd := filepath.Join(service.Store.workspace, "work", slug)
				ok, err := service.memberThreadMaterialized(bounded, slug, rootThreadID, current.member, current.thread, cwd)
				if err != nil {
					return codex.SendReceipt{}, fmt.Errorf("recheck %s thread: %w", to, err)
				}
				if !ok {
					return codex.SendReceipt{}, errors.New("assignment recipient is no longer materialized")
				}
			}
			bounded, err = bindHistory(bounded)
			if err != nil {
				return codex.SendReceipt{}, err
			}
		}
		return service.assignLocked(bounded, slug, rootThreadID, from, to, message, model, effort, messageID, current, materialized, yieldOnFresh)
	}
	hasPreflight := service.PreflightAssignment != nil && (to == "lead" || materialized)
	receipt, err := dispatch(hasPreflight)
	if err != errAssignmentHistoryPreflight {
		return receipt, err
	}
	// No delivery or compaction took place. Reopen current authority and
	// original options after the unlocked native walk.
	envelope := teamAssignmentEnvelope(from, snapshot.member.Address, message)
	action := "team:" + slug + ":" + from + ":" + to
	bindHistory, err = service.PreflightAssignment(ctx, snapshot.thread, envelope, messageID, action, snapshot.currentBinding)
	if err != nil {
		return codex.SendReceipt{}, err
	}
	return dispatch(false)
}

const assignmentTimeout = 10 * time.Second

var errAssignmentHistoryPreflight = errors.New("assignment needs history preflight")

type assignmentTarget struct {
	roster         *Roster
	member         Member
	thread         string
	currentBinding *codexproviders.ResolvedBinding
}

// Only local authority reads belong here; callers hold team operation ownership.
func (service Service) assignmentTarget(slug, rootThreadID, from, to, message string) (assignmentTarget, error) {
	roster, err := service.Store.Load(slug, rootThreadID)
	if err != nil {
		return assignmentTarget{}, err
	}
	if service.ExpectedReporterThread != "" {
		if from == "lead" || to != "lead" {
			return assignmentTarget{}, errors.New("report identity requires a member-to-lead assignment")
		}
		reporter, err := service.Store.ResolveReporter(service.ExpectedReporterThread)
		if err != nil || reporter.Slug != slug || reporter.RootThreadID != rootThreadID || reporter.Member.Address != from {
			return assignmentTarget{}, errors.New("report caller or lead changed before delivery")
		}
	}
	if from != "lead" {
		found := false
		for _, member := range roster.Members {
			if member.Address == from && member.State == "ready" && member.RemovedAt == nil && member.RetireIntent == "" {
				found = true
				break
			}
		}
		if !found {
			return assignmentTarget{}, errors.New("sender is not an active member of this team")
		}
	}
	var target *Member
	if to == "lead" {
		target = &Member{Address: "lead", Thread: rootThreadID, State: "ready"}
	} else {
		for index := range roster.Members {
			if roster.Members[index].Address == to {
				target = &roster.Members[index]
				break
			}
		}
	}
	if target == nil || target.State != "ready" {
		return assignmentTarget{}, errors.New("team member is unavailable")
	}
	// The roster remains the origin/policy identity. Only this execution target
	// changes, and a known binding never enters legacy fresh-member replacement.
	targetThread := target.Thread
	var currentBinding *codexproviders.ResolvedBinding
	if summary, findErr := session.Find(service.Store.workspace, slug); findErr == nil && summary.Codex.BindingSchema >= 3 {
		resolved, err := service.Store.ResolveConversation(slug, rootThreadID, to, target.Thread)
		if err != nil {
			return assignmentTarget{}, err
		}
		targetThread = resolved.ThreadID
		currentBinding = &resolved
	} else if findErr != nil && !errors.Is(findErr, os.ErrNotExist) {
		return assignmentTarget{}, findErr
	}
	if strings.TrimSpace(message) == "" {
		return assignmentTarget{}, errors.New("assignment is empty")
	}
	if target.RetireIntent == "remove" {
		return assignmentTarget{}, errors.New("member removal is pending")
	}
	return assignmentTarget{roster: roster, member: *target, thread: targetThread, currentBinding: currentBinding}, nil
}

func (service Service) inspectAssignmentTarget(ctx context.Context, slug, root, to string, target assignmentTarget) (bool, error) {
	// A durable legacy replacement may have deleted its predecessor already.
	// Reconcile it under team EX using the original project/deletion proofs;
	// queue liveness of that old thread cannot admit or refuse the retry.
	if to != "lead" && target.member.ProjectID != "" && target.member.RetireIntent == "replace" && target.currentBinding == nil {
		return false, nil
	}
	bounded, cancel := context.WithTimeout(ctx, assignmentTimeout)
	defer cancel()
	materialized := false
	if to != "lead" && target.member.ProjectID != "" && target.member.RetireIntent != "replace" {
		var err error
		materialized, err = service.memberThreadMaterialized(bounded, slug, root, target.member, target.thread, filepath.Join(service.Store.workspace, "work", slug))
		if err != nil {
			return false, fmt.Errorf("inspect %s thread: %w", to, err)
		}
	}
	// In particular, zero turns alone must not send an unhealthy legacy
	// recipient into fresh-member recovery while holding team-wide exclusion.
	// This read does not reserve a message, consume a queue or grant authority.
	if _, err := service.Client.ListQueue(bounded, target.thread); err != nil {
		return false, fmt.Errorf("inspect %s queue: %w", to, err)
	}
	return materialized, nil
}

func (service Service) assignLocked(ctx context.Context, slug, rootThreadID, from, to, message, model, effort, messageID string, prepared assignmentTarget, materialized, yieldOnFresh bool) (codex.SendReceipt, error) {
	target := &prepared.member
	targetThread, currentBinding := prepared.thread, prepared.currentBinding
	var err error
	if to != "lead" && target.ProjectID != "" {
		if target.RetireIntent == "remove" {
			return codex.SendReceipt{}, errors.New("member removal is pending")
		}
		cwd := filepath.Join(service.Store.workspace, "work", slug)
		if !materialized {
			if currentBinding != nil {
				return codex.SendReceipt{}, errors.New("current bound member is not materialized")
			}
			if err := service.recycleFreshMemberLocked(ctx, slug, rootThreadID, cwd, *target); err != nil {
				return codex.SendReceipt{}, fmt.Errorf("recover %s thread: %w", to, err)
			}
			recovered, err := service.retryCreatingLocked(ctx, slug, rootThreadID, cwd,
				map[string]string{"DEV_SESSION_SLUG": slug, "DEV_SESSION_WORKSPACE": service.Store.workspace, "DEV_SESSION_WORK_DIR": cwd}, to)
			if err != nil {
				return codex.SendReceipt{}, fmt.Errorf("recreate %s thread: %w", to, err)
			}
			target = &recovered
			targetThread = target.Thread
		}
	}
	if model == "" {
		model = target.Model
	}
	if effort == "" {
		effort = target.Effort
	}
	var policy codex.ThreadPolicy
	if to != "lead" {
		policy, err = service.memberTurnPolicy(slug, rootThreadID, *target)
		if err != nil {
			return codex.SendReceipt{}, fmt.Errorf("member %s has no report policy: %w", to, err)
		}
	}
	envelope := teamAssignmentEnvelope(from, target.Address, message)
	action := "team:" + slug + ":" + from + ":" + to
	options, accepted, fresh, err := resolveReadPolicyRetry(ctx, service.Client, service.Store.workspace, slug, targetThread, envelope, messageID, action, codex.TurnOptions{Model: model, ReasoningEffort: effort, ThreadPolicy: policy})
	if err != nil {
		return codex.SendReceipt{}, err
	}
	if accepted != nil {
		return *accepted, nil
	}
	if fresh && yieldOnFresh {
		return codex.SendReceipt{}, errAssignmentHistoryPreflight
	}
	// Recover options before compaction. Compact only accepted
	// team attempts before SendWithOptions reserves another ledger entry; the
	// retained digests still bind a same-ID retry to its original request.
	if err := service.Client.CompactAcceptedSendOptions("team:"); err != nil {
		return codex.SendReceipt{}, fmt.Errorf("compact accepted team assignments: %w", err)
	}
	if currentBinding != nil {
		current, err := service.Store.ResolveConversation(slug, rootThreadID, to, target.Thread)
		if err != nil || current != *currentBinding {
			return codex.SendReceipt{}, errors.New("assignment current binding changed")
		}
	}
	// Only the stable, materialized member still matches the recipient EX
	// acquired by Assign. Legacy replacement holds its old thread lock and
	// must retain ordinary dispatch until a later assignment owns the new one.
	if to != "lead" && materialized && targetThread == prepared.thread {
		if client, ok := service.Client.(interface {
			SendMemberAssignmentWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, error)
		}); ok {
			return client.SendMemberAssignmentWithOptions(ctx, targetThread, envelope, messageID, action, options)
		}
	}
	return service.Client.SendWithOptions(ctx, targetThread, envelope, messageID, action, options)
}

func teamAssignmentEnvelope(from, to, message string) string {
	envelope := fmt.Sprintf("Team assignment from %s to %s:\n\n%s", from, to, strings.TrimSpace(message))
	if to != "lead" {
		envelope += "\n\nSend results or blocking questions to lead with report_to_lead. Use a new message_id for each message; reuse it only to retry that message."
	}
	return envelope
}

// Saved-only reconciliation owns destination team exclusion and reads only the
// frozen snapshot. A missing source never supplies a replacement roster/digest.
func (service Service) savedForkDestination(ctx context.Context, slug, root, cwd string, capture *SourceFork) (*Roster, bool, error) {
	release, err := service.Store.TryLockOperation(slug)
	if err != nil {
		return nil, true, err
	}
	defer release()
	destination, err := service.Store.Load(slug, root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	frozen := destination.ForkSource
	if frozen == nil || frozen.Workspace != service.Store.workspace || !session.ValidSlug(frozen.Slug) || frozen.Slug == slug || frozen.RootThreadID == "" ||
		frozen.SourceNativeThreadID != capture.ThreadID || frozen.Revision == 0 || !digestPattern.MatchString(frozen.Digest) || len(frozen.Members) != len(destination.Members) ||
		cwd != filepath.Join(service.Store.workspace, "work", slug) {
		return nil, true, errors.New("saved fork snapshot changed")
	}
	targets := map[string]SourceForkMember{}
	for _, m := range capture.Members {
		targets[m.Member] = m
	}
	needsSource := false
	for index, old := range frozen.Members {
		member := destination.Members[index]
		if member.Address != old.Address || member.Role != old.Role || member.Index != old.Index || member.Model != old.Model || member.Effort != old.Effort ||
			member.Behavior != old.Behavior || member.Purpose != old.Purpose || member.Instructions != old.Instructions || member.Access != old.Access || member.PolicyCatalogDigest != old.PolicyCatalogDigest {
			return nil, true, errors.New("saved fork member settings changed")
		}
		if old.State == "removed" {
			if member.State != "removed" {
				return nil, true, errors.New("saved removed fork member changed")
			}
			continue
		}
		target, ok := targets[old.Address]
		if !ok || target.OriginalThreadID != old.Thread || target.ThreadID != old.SourceNativeThreadID || old.SourceNativeThreadID == "" ||
			(member.State != "creating" && member.State != "ready") || member.RemovedAt != nil || member.RetireIntent != "" {
			return nil, true, errors.New("saved fork native member map changed")
		}
		delete(targets, old.Address)
		if member.Thread == "" && !member.CreateAttempted {
			needsSource = true
		}
	}
	if len(targets) != 0 {
		return nil, true, errors.New("saved fork capture has unexpected members")
	}
	if err := service.savedForkOwner(slug, root, frozen, capture); err != nil {
		return nil, true, err
	}
	if needsSource {
		return nil, false, nil
	} // release destination before acquiring source locks
	// Unknown rows stop the whole operation before reconciling another row.
	for _, member := range destination.Members {
		if member.State != "removed" && (member.Thread == "" || !member.CreateAttempted) {
			return nil, true, errors.New("member fork outcome is unknown; no discovery or replay is permitted")
		}
	}
	for index, old := range frozen.Members {
		if old.State == "removed" {
			continue
		}
		if err := service.finishForkMember(ctx, slug, root, cwd, index, old, destination.Members[index]); err != nil {
			return nil, true, err
		}
	}
	result, err := service.Store.Load(slug, root)
	return result, true, err
}

func (service Service) savedForkOwner(slug, root string, frozen *ForkSourceSnapshot, capture *SourceFork) error {
	path := filepath.Join(service.Store.workspace, "worktrees", ".locks", slug+".fork.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 64<<10 {
		return errors.New("saved fork journal is unavailable")
	}
	data, err := os.ReadFile(path)
	var fields map[string]json.RawMessage
	if err != nil || monitoroperation.DecodeMixedPiRecord(data, &fields, 64<<10) != nil {
		return errors.New("saved fork journal is malformed")
	}
	var accepted SourceFork
	var destination, source, sourceRoot, incarnation, phase string
	var progress struct {
		State  string `json:"state"`
		Thread string `json:"threadId"`
	}
	if json.Unmarshal(fields["source_fork"], &accepted) != nil || !reflect.DeepEqual(&accepted, capture) ||
		json.Unmarshal(fields["slug"], &destination) != nil || destination != slug || json.Unmarshal(fields["source_slug"], &source) != nil || source != frozen.Slug ||
		json.Unmarshal(fields["source_thread_id"], &sourceRoot) != nil || sourceRoot != frozen.RootThreadID ||
		json.Unmarshal(fields["tmux_identity"], &incarnation) != nil || !digestPattern.MatchString(incarnation) ||
		json.Unmarshal(fields["state"], &phase) != nil || phase != "creating" ||
		monitoroperation.DecodeMixedPiRecord(fields["root_fork"], &progress, 1024) != nil || progress.State != "known" || progress.Thread != root {
		return errors.New("saved fork outer owner changed")
	}
	selected, err := filepath.EvalSymlinks(service.HostProfile)
	if err != nil {
		return err
	}
	data, err = os.ReadFile(filepath.Join(selected, "share/workspace-portal/runtime-contract.json"))
	var contract map[string]json.RawMessage
	if err != nil || session.DecodePiCreationJSON(data, &contract, 64<<10) != nil || string(contract["codexProviderBindingStateSchema"]) != "4" || string(contract["codexProviderForkTransitionPolicy"]) != "2" || string(contract["codexRuntimeAuthoritySchema"]) != "4" {
		return errors.New("saved fork consumers are unavailable")
	}
	summary, err := session.Find(service.Store.workspace, slug)
	if err != nil {
		return fmt.Errorf("saved fork destination origin is unavailable: %w", err)
	}
	if summary.Archived || summary.Codex.ThreadID != root {
		return errors.New("saved fork destination origin changed")
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return err
	}
	state, err := codexproviders.ReadBindingState(service.Store.stateRoot, filepath.Base(filepath.Dir(summary.Codex.SocketPath)), service.Store.workspace, summary.Codex.SocketPath, catalog)
	if err != nil {
		return err
	}
	binding, ok := state.Bindings[frozen.Slug]
	if !ok || binding.RootThreadID != frozen.RootThreadID || binding.Incarnation != capture.Incarnation || state.BlocksSession(frozen.Slug, frozen.RootThreadID) || state.BlocksSession(slug, root) {
		return errors.New("saved fork source/state is changed or fenced")
	}
	var provider string
	if raw, ok := fields["provider"]; ok && (json.Unmarshal(raw, &provider) != nil || !codexproviders.ValidID(provider)) {
		return errors.New("saved fork provider is malformed")
	}
	selection, explicit := state.Sessions[slug]
	if provider == "" {
		if explicit {
			return errors.New("saved inherited fork selection changed")
		}
	} else if !explicit || selection.Provider != provider || selection.CreationID != incarnation || selection.RootThreadID != "" && selection.RootThreadID != root {
		return errors.New("saved explicit fork selection changed")
	}
	if b, ok := state.Bindings[slug]; ok && (b.RootThreadID != root || b.Incarnation != incarnation) {
		return errors.New("saved fork destination binding changed")
	}
	return nil
}

func (service Service) Fork(ctx context.Context, source *Roster, slug, rootThreadID, cwd string, environment map[string]string, captures ...*SourceFork) (*Roster, error) {
	if service.Store == nil || service.Client == nil || len(captures) > 1 {
		return nil, errors.New("fork requires one source roster and team runtime")
	}
	var capture *SourceFork
	if len(captures) == 1 {
		capture = captures[0]
		if capture == nil {
			return nil, errors.New("empty accepted fork capture")
		}
	}
	if capture != nil {
		if err := capture.Validate(); err != nil {
			return nil, err
		}
		if saved, handled, err := service.savedForkDestination(ctx, slug, rootThreadID, cwd, capture); handled || err != nil {
			return saved, err
		}
		if source == nil {
			return nil, errors.New("accepted fork requires its source for unattempted members")
		}
		summary, err := session.Find(service.Store.workspace, source.Slug)
		if err != nil {
			return nil, err
		}
		runtime, err := session.LockRuntimeShared(filepath.Join(filepath.Dir(summary.Codex.SocketPath), "authority"), source.Slug)
		if err != nil {
			return nil, err
		}
		defer runtime.Close()
		sourceRelease, err := service.Store.TryLockOperation(source.Slug)
		if err != nil {
			return nil, err
		}
		defer sourceRelease()
		destinationRelease, err := service.Store.TryLockOperation(slug)
		if err != nil {
			return nil, err
		}
		defer destinationRelease()
		destination, loadErr := service.Store.Load(slug, rootThreadID)
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			return nil, loadErr
		}
		needsSource := destination == nil
		if destination != nil {
			for _, m := range destination.Members {
				if m.State == "creating" && m.Thread == "" && !m.CreateAttempted {
					needsSource = true
				}
			}
		}
		if needsSource {
			current, err := service.Store.CaptureSourceFork(source.Slug, source.RootThreadID)
			if err != nil {
				return nil, err
			}
			if !reflect.DeepEqual(current, capture) {
				return nil, errors.New("accepted fork source changed before member intent")
			}
		}
		return service.forkLocked(ctx, source, slug, rootThreadID, cwd, environment, capture)
	}
	if source == nil {
		return nil, errors.New("legacy fork requires its source roster")
	}
	var result *Roster
	err := service.Store.withOperationLock(ctx, slug, func() error {
		var err error
		result, err = service.forkLocked(ctx, source, slug, rootThreadID, cwd, environment, nil)
		return err
	})
	return result, err
}

// The team owner supplies the roster proof under source runtime/team and
// destination team ownership. The client independently proves the native tuple.
func (service Service) acceptedMemberForkProof(source *Roster, member ForkSourceMember, slug, root string, capture *SourceFork) (workspacecodex.AcceptedBoundFork, error) {
	var proof workspacecodex.AcceptedBoundFork
	current, err := service.Store.ResolveHistoryConversation(source.Slug, source.RootThreadID, member.Address, member.Thread)
	if err != nil {
		return proof, fmt.Errorf("accepted member fork source is unavailable: %w", err)
	}
	if current.Revision != capture.Revision || current.Key.Incarnation != capture.Incarnation || current.ThreadID != member.SourceNativeThreadID {
		return proof, errors.New("accepted member fork source changed")
	}
	path := filepath.Join(service.Store.workspace, "worktrees", ".locks", slug+".fork.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 64<<10 {
		return proof, errors.New("accepted member fork journal is unavailable")
	}
	data, err := os.ReadFile(path)
	var fields map[string]json.RawMessage
	if err != nil || monitoroperation.DecodeMixedPiRecord(data, &fields, 64<<10) != nil {
		return proof, errors.New("accepted member fork journal is malformed")
	}
	var accepted SourceFork
	var destination, sourceSlug, sourceRoot, incarnation, phase, provider string
	var progress struct {
		State    string `json:"state"`
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(fields["source_fork"], &accepted) != nil || !reflect.DeepEqual(&accepted, capture) ||
		json.Unmarshal(fields["slug"], &destination) != nil || destination != slug ||
		json.Unmarshal(fields["source_slug"], &sourceSlug) != nil || sourceSlug != source.Slug ||
		json.Unmarshal(fields["source_thread_id"], &sourceRoot) != nil || sourceRoot != source.RootThreadID ||
		json.Unmarshal(fields["tmux_identity"], &incarnation) != nil || !digestPattern.MatchString(incarnation) ||
		json.Unmarshal(fields["state"], &phase) != nil || phase != "creating" ||
		json.Unmarshal(fields["root_fork"], &progress) != nil || progress.State != "known" || progress.ThreadID != root {
		return proof, errors.New("accepted member fork journal selection changed")
	}
	if raw, ok := fields["provider"]; ok && (json.Unmarshal(raw, &provider) != nil || !codexproviders.ValidID(provider)) {
		return proof, errors.New("accepted member fork provider is malformed")
	}
	summary, err := session.Find(service.Store.workspace, source.Slug)
	if err != nil {
		return proof, err
	}
	state, _, err := service.Store.codexBindingContext(summary)
	if err != nil || state == nil {
		return proof, errors.New("accepted member fork state is unavailable")
	}
	if provider == "" {
		provider = state.Active
	}
	selected, err := filepath.EvalSymlinks(service.HostProfile)
	if err != nil {
		return proof, err
	}
	digest := sha256.Sum256(fields["source_fork"])
	return workspacecodex.AcceptedBoundFork{SourceKey: current.Key, SourceThreadID: current.ThreadID, SourceRevision: current.Revision,
		SourceProvider: current.Provider, DestinationSlug: slug, DestinationIncarnation: incarnation, DestinationRootThreadID: root,
		DestinationProvider: provider, SourceForkDigest: hex.EncodeToString(digest[:]), SourcePackage: selected}, nil
}

func (service Service) forkLocked(ctx context.Context, source *Roster, slug, rootThreadID, cwd string, environment map[string]string, capture *SourceFork) (*Roster, error) {
	if err := source.Validate(service.Store.workspace, source.Slug, source.RootThreadID); err != nil {
		return nil, fmt.Errorf("invalid fork source: %w", err)
	}
	if source.Slug == slug || source.RootThreadID == rootThreadID || cwd == "" {
		return nil, errors.New("fork source and destination must be distinct")
	}
	nativeSource := func(member Member) (string, error) {
		if capture == nil {
			return member.Thread, nil
		}
		for _, m := range capture.Members {
			if m.Member == member.Address && m.OriginalThreadID == member.Thread {
				return m.ThreadID, nil
			}
		}
		return "", errors.New("accepted fork source lacks original member")
	}
	// A creating source member has not acquired its final thread identity yet.
	// Reject the whole fork before reserving any destination member.
	for _, member := range source.Members {
		if member.State == "creating" {
			return nil, fmt.Errorf("fork source member %s is still creating", member.Address)
		}
		if member.State == "ready" && member.ProjectID != "" {
			thread, err := nativeSource(member)
			if err != nil {
				return nil, err
			}
			materialized, err := service.memberThreadMaterialized(ctx, source.Slug, source.RootThreadID, member, thread,
				filepath.Join(service.Store.workspace, "work", source.Slug))
			if err != nil {
				return nil, fmt.Errorf("inspect fork source member %s: %w", member.Address, err)
			}
			if !materialized {
				return nil, fmt.Errorf("fork source member %s has no persisted rollout", member.Address)
			}
		}
	}
	requested, err := snapshotSource(source)
	if err != nil {
		return nil, err
	}
	if capture != nil {
		requested.SourceNativeThreadID = capture.ThreadID
		for index, old := range requested.Members {
			if old.State != "removed" {
				thread, err := nativeSource(Member{Address: old.Address, Thread: old.Thread})
				if err != nil {
					return nil, err
				}
				requested.Members[index].SourceNativeThreadID = thread
			}
		}
	}
	if live, err := service.Store.Load(source.Slug, source.RootThreadID); err == nil {
		current, err := snapshotSource(live)
		if err != nil {
			return nil, err
		}
		if current.Digest != requested.Digest {
			return nil, errors.New("fork source roster changed since it was selected")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read fork source roster: %w", err)
	}
	destination, err := service.Store.Load(slug, rootThreadID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if destination == nil {
		destination, err = service.Store.Update(ctx, slug, rootThreadID, true, func(roster *Roster) error {
			roster.PresetID, roster.CatalogDigest, roster.TeamDigest = source.PresetID, source.CatalogDigest, source.TeamDigest
			roster.LeadModel, roster.LeadEffort = source.LeadModel, source.LeadEffort
			roster.LeadInstructions = source.LeadInstructions
			roster.ForkSource = requested
			for _, old := range source.Members {
				member := old
				member.Thread, member.ProjectID, member.CreateAttempted, member.BootstrapAttempted = "", "", false, false
				if member.State != "removed" {
					member.State, member.RemovedAt = "creating", nil
				}
				member.AddedAt = time.Now().UTC()
				roster.Members = append(roster.Members, member)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if destination.ForkSource == nil || destination.ForkSource.Digest != requested.Digest ||
		destination.ForkSource.Slug != requested.Slug || destination.ForkSource.RootThreadID != requested.RootThreadID || destination.ForkSource.SourceNativeThreadID != requested.SourceNativeThreadID ||
		destination.LeadInstructions != source.LeadInstructions ||
		len(destination.Members) != len(requested.Members) {
		return nil, errors.New("destination team roster differs from its frozen fork source")
	}
	for index, old := range destination.ForkSource.Members {
		member := destination.Members[index]
		if old.SourceNativeThreadID != requested.Members[index].SourceNativeThreadID || member.Address != old.Address || member.Role != old.Role || member.Index != old.Index ||
			member.Model != old.Model || member.Effort != old.Effort || member.Behavior != old.Behavior ||
			member.Purpose != old.Purpose || member.Instructions != old.Instructions ||
			member.Access != old.Access || member.PolicyCatalogDigest != old.PolicyCatalogDigest ||
			(old.State == "removed" && member.State != "removed") ||
			(old.State != "removed" && member.State != "creating" && member.State != "ready") {
			return nil, errors.New("destination team roster differs from its frozen fork source")
		}
		if old.State == "removed" || member.State == "ready" {
			continue
		}
		if old.Thread == "" {
			return nil, fmt.Errorf("fork source member %s has no thread", old.Address)
		}
		sourceThread := old.Thread
		if old.SourceNativeThreadID != "" {
			sourceThread = old.SourceNativeThreadID
		}
		finish := creationprogress.Begin(service.Progress, "team_member", member.Address)
		threadID := member.Thread
		if threadID == "" {
			// thread/fork cannot carry a deterministic projectId. A cwd and
			// forkedFromId match could belong to an older destination session,
			// so an uncertain result must be resolved outside this retry path.
			if member.CreateAttempted {
				return nil, fmt.Errorf("fork %s outcome is unknown; App Server does not provide a unique fork retry identity", old.Address)
			}
			policy, err := service.executionPolicy(slug, member)
			if err != nil {
				return nil, fmt.Errorf("fork %s without retained policy: %w", old.Address, err)
			}
			var boundProof workspacecodex.AcceptedBoundFork
			var boundClient interface {
				ForkAcceptedBoundSource(context.Context, workspacecodex.AcceptedBoundFork, map[string]string, codex.ThreadSettings) (string, error)
			}
			if capture != nil {
				var ok bool
				boundClient, ok = service.Client.(interface {
					ForkAcceptedBoundSource(context.Context, workspacecodex.AcceptedBoundFork, map[string]string, codex.ThreadSettings) (string, error)
				})
				if !ok {
					return nil, errors.New("accepted member fork provider proof is unavailable")
				}
				boundProof, err = service.acceptedMemberForkProof(source, old, slug, rootThreadID, capture)
				if err != nil {
					return nil, err
				}
			}
			if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
				candidate := &roster.Members[index]
				if candidate.Address != old.Address || candidate.State != "creating" || candidate.Thread != "" || candidate.CreateAttempted {
					return errors.New("fork reservation changed")
				}
				candidate.CreateAttempted = true
				return nil
			}); err != nil {
				return nil, err
			}
			memberEnvironment := make(map[string]string, len(environment)+1)
			for key, value := range environment {
				memberEnvironment[key] = value
			}
			memberEnvironment["DEV_SESSION_MEMBER_ADDRESS"] = old.Address
			settings := codex.ThreadSettings{Model: old.Model, ReasoningEffort: old.Effort, Policy: policy}
			if capture != nil {
				threadID, err = boundClient.ForkAcceptedBoundSource(ctx, boundProof, memberEnvironment, settings)
			} else {
				threadID, err = service.Client.ForkThread(ctx, sourceThread, cwd, memberEnvironment, settings)
			}
			if err != nil {
				return nil, fmt.Errorf("fork %s outcome is unknown; retry requires manual reconciliation: %w", old.Address, err)
			}
			if threadID == "" {
				return nil, errors.New("fork returned an empty thread identity")
			}
			if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
				candidate := &roster.Members[index]
				if candidate.Address != old.Address || candidate.State != "creating" || candidate.Thread != "" || !candidate.CreateAttempted {
					return errors.New("fork result binding changed")
				}
				candidate.Thread = threadID
				return nil
			}); err != nil {
				return nil, err
			}
		}
		member.Thread = threadID
		if err := service.finishForkMember(ctx, slug, rootThreadID, cwd, index, old, member); err != nil {
			return nil, err
		}
		finish()
	}
	return service.Store.Load(slug, rootThreadID)
}

func SortedMembers(roster *Roster) []Member {
	if roster == nil {
		return nil
	}
	members := append([]Member(nil), roster.Members...)
	sort.Slice(members, func(i, j int) bool { return members[i].Address < members[j].Address })
	return members
}

func (service Service) finishForkMember(ctx context.Context, slug, rootThreadID, cwd string, index int, old ForkSourceMember, member Member) error {
	threadID := member.Thread
	sourceThread := old.Thread
	if old.SourceNativeThreadID != "" {
		sourceThread = old.SourceNativeThreadID
	}
	if threadID == "" {
		return errors.New("fork member has no saved child")
	}
	marker := memberBootstrapMarker(slug, old.Address, threadID)
	if member.State == "ready" {
		return service.Client.VerifyForkedHeadlessBootstrap(ctx, threadID, cwd, sourceThread, marker)
	}
	materialized, err := service.Client.ForkedHeadlessThreadMaterialized(ctx, threadID, cwd, sourceThread)
	if err != nil {
		return fmt.Errorf("inspect fork %s bootstrap: %w", old.Address, err)
	}
	if !materialized && member.BootstrapAttempted {
		return fmt.Errorf("fork %s bootstrap outcome is uncertain; reconcile the exact thread before retry", old.Address)
	}
	if !member.BootstrapAttempted {
		if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
			candidate := &roster.Members[index]
			if candidate.Address != old.Address || candidate.State != "creating" || candidate.Thread != threadID || candidate.BootstrapAttempted {
				return errors.New("fork bootstrap reservation changed")
			}
			candidate.BootstrapAttempted = true
			return nil
		}); err != nil {
			return err
		}
		if err := service.Client.BootstrapForkedHeadlessThread(ctx, threadID, cwd, sourceThread, marker); err != nil {
			return fmt.Errorf("fork %s bootstrap outcome is uncertain: %w", old.Address, err)
		}
	} else if err := service.Client.VerifyForkedHeadlessBootstrap(ctx, threadID, cwd, sourceThread, marker); err != nil {
		return fmt.Errorf("verify fork %s bootstrap: %w", old.Address, err)
	}
	if err := service.Client.SetName(ctx, threadID, slug+" "+old.Address); err != nil {
		return fmt.Errorf("name %s thread: %w", old.Address, err)
	}
	if _, err := service.Store.Update(ctx, slug, rootThreadID, false, func(roster *Roster) error {
		candidate := &roster.Members[index]
		if candidate.Address != old.Address || candidate.State != "creating" || candidate.Thread != threadID {
			return errors.New("fork completion changed")
		}
		candidate.State = "ready"
		return nil
	}); err != nil {
		return err
	}
	return nil
}
