package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

const (
	ManifestName    = "portal.yml"
	manifestMaxSize = 1024 * 1024
	TrackingMaxSize = 8 * 1024 * 1024

	snajpagentManifestSchema = 8
)

var slugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var gitHubPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var gitObjectPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var rfc3339Pattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$`)
var legacyBooleanPattern = regexp.MustCompile(`(?i)^(?:yes|no|on|off)$`)
var lifecyclePattern = regexp.MustCompile(`\A---\r?\nlifecycle: (active|complete|abandoned|archived)\r?\n---(?:\r?\n|\z)`)
var socketPathPattern = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
var clientVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

type Codex struct {
	BindingSchema       int    `yaml:"binding_schema,omitempty" json:"bindingSchema,omitempty"`
	BindingOriginSchema int    `yaml:"binding_origin_schema,omitempty" json:"bindingOriginSchema,omitempty"`
	ThreadID            string `yaml:"thread_id,omitempty" json:"threadId,omitempty"`
	SocketPath          string `yaml:"socket_path,omitempty" json:"socketPath,omitempty"`
	ClientVersion       string `yaml:"client_version,omitempty" json:"clientVersion,omitempty"`
}

type Creation struct {
	State                string `yaml:"state,omitempty" json:"state,omitempty"`
	InitialGoalSent      bool   `yaml:"initial_goal_sent,omitempty" json:"initialGoalSent,omitempty"`
	InitialGoalAttempted *bool  `yaml:"initial_goal_attempted,omitempty" json:"initialGoalAttempted,omitempty"`
	GoalSHA256           string `yaml:"goal_sha256,omitempty" json:"goalSha256,omitempty"`
	TrackingOrigin       string `yaml:"tracking_origin,omitempty" json:"-"`
	TrackingPlanSHA256   string `yaml:"tracking_plan_sha256,omitempty" json:"-"`
	TrackingStateSHA256  string `yaml:"tracking_state_sha256,omitempty" json:"-"`
}

type Tmux struct {
	SocketPath         string `yaml:"socket_path,omitempty" json:"socketPath,omitempty"`
	CodexThreadID      string `yaml:"codex_thread_id,omitempty" json:"codexThreadId,omitempty"`
	CodexSocketPath    string `yaml:"codex_socket_path,omitempty" json:"codexSocketPath,omitempty"`
	CodexClientVersion string `yaml:"codex_client_version,omitempty" json:"codexClientVersion,omitempty"`
}

type Repository struct {
	Name           string `yaml:"name" json:"name"`
	Project        string `yaml:"project" json:"project"`
	GitHub         string `yaml:"github,omitempty" json:"github,omitempty"`
	Branch         string `yaml:"branch,omitempty" json:"branch,omitempty"`
	DefaultBranch  string `yaml:"default_branch,omitempty" json:"defaultBranch,omitempty"`
	InitialBaseSHA string `yaml:"initial_base_sha,omitempty" json:"initialBaseSha,omitempty"`
	FinalHeadSHA   string `yaml:"final_head_sha,omitempty" json:"finalHeadSha,omitempty"`
}

type Artifact struct {
	Label string `yaml:"label" json:"label"`
	Path  string `yaml:"path" json:"path"`
}

func (a *Artifact) UnmarshalYAML(node *yaml.Node) error {
	var value struct {
		Label string `yaml:"label"`
		Name  string `yaml:"name"`
		Path  string `yaml:"path"`
	}
	if err := node.Decode(&value); err != nil {
		return err
	}
	a.Label, a.Path = value.Label, value.Path
	if strings.TrimSpace(a.Label) == "" {
		a.Label = value.Name
	}
	return nil
}

var builtInArtifacts = []Artifact{
	{Label: "Plan", Path: "plan.md"},
	{Label: "State", Path: "state.md"},
}

// AvailableArtifacts returns the complete portal artifact catalog. Plan and
// state are built in; the manifest only declares additional curated files.
// Repeated normalized paths retain their first label and position without
// changing the manifest used by lifecycle projections.
func AvailableArtifacts(summary *Summary) []Artifact {
	artifacts := append([]Artifact(nil), builtInArtifacts...)
	seen := make(map[string]struct{}, len(artifacts)+len(summary.Artifacts))
	for _, artifact := range artifacts {
		seen[filepath.Clean(artifact.Path)] = struct{}{}
	}
	for _, artifact := range summary.Artifacts {
		clean := ArtifactRelativePath(summary, artifact.Path)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		artifact.Path = clean
		artifacts = append(artifacts, artifact)
	}
	return artifacts
}

type Manifest struct {
	Sensitive          bool `yaml:"sensitive,omitempty" json:"sensitive,omitempty"`
	creationPresent    bool
	scopeExplicit      bool
	Schema             int              `yaml:"schema" json:"schema"`
	Backend            *ManifestBackend `yaml:"backend,omitempty" json:"backend,omitempty"`
	Slug               string           `yaml:"slug" json:"slug"`
	ForkedFrom         string           `yaml:"forked_from,omitempty" json:"forkedFrom,omitempty"`
	Codex              Codex            `yaml:"codex,omitempty" json:"codex"`
	Creation           Creation         `yaml:"creation,omitempty" json:"creation"`
	Repositories       []Repository     `yaml:"repositories,omitempty" json:"repositories"`
	Artifacts          []Artifact       `yaml:"artifacts,omitempty" json:"artifacts"`
	ArchiveOperationID string           `yaml:"archive_operation_id,omitempty" json:"archiveOperationId,omitempty"`
	FinalizedAt        string           `yaml:"finalized_at,omitempty" json:"finalizedAt,omitempty"`
}

type Summary struct {
	Manifest
	ObservationIdentity string    `json:"-"`
	Tmux                Tmux      `json:"tmux"`
	Archived            bool      `json:"archived"`
	Terminal            bool      `json:"terminal"`
	Interactive         bool      `json:"interactive"`
	ExecutionHeld       bool      `json:"executionHeld"`
	RecoveryReady       bool      `json:"-"`
	PersistedThread     bool      `json:"-"`
	Lifecycle           string    `json:"lifecycle"`
	UpdatedAt           time.Time `json:"updatedAt"`
	ManifestUpdatedAt   time.Time `json:"-"`
	Workspace           string    `json:"-"`
	Root                string    `json:"-"`
}

func ValidSlug(slug string) bool {
	return slugPattern.MatchString(slug)
}

func validSocketPath(path string) bool {
	return len(path) <= 4096 && socketPathPattern.MatchString(path) && filepath.Clean(path) == path
}

func (m *Manifest) Validate(expectedSlug string) error {
	if m.Schema == 6 || m.Schema == 7 {
		if m.Codex.BindingSchema != m.Schema-3 || m.Codex.BindingOriginSchema < 1 || m.Codex.BindingOriginSchema > 3 || m.Codex.ThreadID == "" || m.Codex.SocketPath == "" || m.Codex.ClientVersion == "" || m.Backend != nil {
			return errors.New("invalid Codex binding requirement")
		}
		// Origin is immutable provenance. Lifecycle changes validate the current
		// legacy shape without rewriting the original schema or conversation.
		current := *m
		current.Schema = 1
		if m.Creation.InitialGoalAttempted != nil {
			if m.Codex.BindingOriginSchema != 2 || m.ArchiveOperationID != "" {
				return errors.New("invalid bound creation provenance")
			}
			current.Schema = 2
		} else if m.ArchiveOperationID != "" {
			current.Schema = 3
		}
		current.Codex.BindingSchema = 0
		current.Codex.BindingOriginSchema = 0
		return current.Validate(expectedSlug)
	}
	if m.Codex.BindingSchema != 0 || m.Codex.BindingOriginSchema != 0 {
		return errors.New("Codex binding requirement needs schema6")
	}
	if m.Schema != 1 && m.Schema != 2 && m.Schema != 3 && m.Schema != 4 && m.Schema != 5 {
		return fmt.Errorf("unsupported schema %d", m.Schema)
	}
	if m.Schema == 4 || m.Schema == 5 {
		if m.Repositories == nil || m.Backend == nil || m.Backend.Kind != "pi" || m.Backend.Contract != 1 || !sha256Pattern.MatchString(m.Backend.SessionIncarnation) ||
			m.Codex != (Codex{}) || (m.Schema == 4 && m.ForkedFrom != "") || (m.Schema == 5 && (!ValidSlug(m.ForkedFrom) || m.ForkedFrom == m.Slug)) ||
			m.Creation.InitialGoalAttempted != nil || m.Creation.TrackingOrigin != "" || m.Creation.TrackingPlanSHA256 != "" || m.Creation.TrackingStateSHA256 != "" ||
			(m.Schema == 4 && !sha256Pattern.MatchString(m.Creation.GoalSHA256)) || (m.Schema == 5 && m.Creation.GoalSHA256 != "") || (m.Creation.State != "creating" && m.Creation.State != "ready") ||
			m.Creation.InitialGoalSent != (m.Creation.State == "ready" && m.Schema == 4) {
			return errors.New("invalid Pi tracking projection")
		}
	} else if m.Backend != nil {
		return errors.New("backend tracking requires schema 4")
	}
	return m.validateTrackingFields(expectedSlug)
}

func (m *Manifest) validateSnajpagentTracking(expectedSlug string) error {
	if m.Schema != snajpagentManifestSchema || m.Repositories == nil || m.Backend == nil ||
		m.Backend.Kind != snajpagentBindingKind || m.Backend.Contract != 1 ||
		!sha256Pattern.MatchString(m.Backend.SessionIncarnation) || m.Codex != (Codex{}) ||
		(m.Creation.State != "creating" && m.Creation.State != "ready") ||
		m.Creation.InitialGoalAttempted != nil || m.Creation.TrackingOrigin != "" ||
		m.Creation.TrackingPlanSHA256 != "" || m.Creation.TrackingStateSHA256 != "" {
		return errors.New("invalid snajpagent tracking projection")
	}
	if m.ForkedFrom == "" {
		if !sha256Pattern.MatchString(m.Creation.GoalSHA256) ||
			m.Creation.InitialGoalSent != (m.Creation.State == "ready") {
			return errors.New("invalid snajpagent initial input projection")
		}
	} else if m.Creation.GoalSHA256 != "" || m.Creation.InitialGoalSent {
		return errors.New("invalid snajpagent fork input projection")
	}
	return m.validateTrackingFields(expectedSlug)
}

func (m *Manifest) validateTrackingFields(expectedSlug string) error {
	if !ValidSlug(m.Slug) {
		return errors.New("invalid slug")
	}
	if expectedSlug != "" && m.Slug != expectedSlug {
		return fmt.Errorf("manifest slug %q does not match directory %q", m.Slug, expectedSlug)
	}
	if m.ForkedFrom != "" && (!ValidSlug(m.ForkedFrom) || m.ForkedFrom == m.Slug) {
		return errors.New("invalid fork source")
	}
	if m.Creation.State != "" && m.Creation.State != "creating" && m.Creation.State != "ready" {
		return fmt.Errorf("invalid creation state %q", m.Creation.State)
	}
	if m.Creation.GoalSHA256 != "" && !sha256Pattern.MatchString(m.Creation.GoalSHA256) {
		return errors.New("invalid creation goal digest")
	}
	trackingFields := []string{
		m.Creation.TrackingOrigin,
		m.Creation.TrackingPlanSHA256,
		m.Creation.TrackingStateSHA256,
	}
	trackingPresent := 0
	for _, value := range trackingFields {
		if value != "" {
			trackingPresent++
		}
	}
	if trackingPresent != 0 && (trackingPresent != len(trackingFields) ||
		(m.Creation.TrackingOrigin != "revived" && m.Creation.TrackingOrigin != "retained") ||
		!sha256Pattern.MatchString(m.Creation.TrackingPlanSHA256) ||
		!sha256Pattern.MatchString(m.Creation.TrackingStateSHA256)) {
		return errors.New("invalid preserved tracking provenance")
	}
	if (m.Schema == 1 || m.Schema == 3) && m.Creation.InitialGoalAttempted != nil {
		return errors.New("schema 1 must not contain an initial goal attempt marker")
	}
	if m.Schema == 2 && (m.Creation.State != "creating" || m.Creation.InitialGoalSent ||
		m.Creation.InitialGoalAttempted == nil) {
		return errors.New("invalid in-flight creation state")
	}
	if m.Codex.SocketPath != "" && !validSocketPath(m.Codex.SocketPath) {
		return errors.New("invalid Codex socket path")
	}
	if m.Codex.ClientVersion != "" && !clientVersionPattern.MatchString(m.Codex.ClientVersion) {
		return errors.New("invalid Codex client version")
	}
	if (m.Codex.SocketPath != "" || m.Codex.ClientVersion != "") &&
		(m.Codex.SocketPath == "" || m.Codex.ClientVersion == "" || m.Codex.ThreadID == "") {
		return errors.New("incomplete Codex provenance")
	}
	seenRepositories := make(map[string]struct{})
	for _, repository := range m.Repositories {
		if !ValidSlug(repository.Name) {
			return fmt.Errorf("invalid repository name %q", repository.Name)
		}
		if !ValidSlug(repository.Project) {
			return fmt.Errorf("invalid repository project %q", repository.Project)
		}
		if _, ok := seenRepositories[repository.Name]; ok {
			return fmt.Errorf("duplicate repository %q", repository.Name)
		}
		seenRepositories[repository.Name] = struct{}{}
		if repository.GitHub != "" && !gitHubPattern.MatchString(repository.GitHub) {
			return fmt.Errorf("invalid GitHub repository %q", repository.GitHub)
		}
		for name, value := range map[string]string{
			"initial_base_sha": repository.InitialBaseSHA,
			"final_head_sha":   repository.FinalHeadSHA,
		} {
			if value != "" && !gitObjectPattern.MatchString(value) {
				return fmt.Errorf("invalid repository %s", name)
			}
		}
	}
	for _, artifact := range m.Artifacts {
		if strings.TrimSpace(artifact.Label) == "" {
			return errors.New("artifact label is empty")
		}
		clean, ok := NormalizeArtifactPath(artifact.Path)
		if !ok {
			return fmt.Errorf("artifact path escapes tracking directory: %q", artifact.Path)
		}
		if m.Schema == snajpagentManifestSchema {
			for _, builtIn := range builtInArtifacts {
				if clean == builtIn.Path {
					return fmt.Errorf("artifact path %q is built in", clean)
				}
			}
		}
	}
	if m.Schema == 3 {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(m.ArchiveOperationID) || m.FinalizedAt == "" {
			return errors.New("invalid explicit archive identity")
		}
	} else if (m.Schema == 4 || m.Schema == 5) && (m.ArchiveOperationID != "" || m.FinalizedAt != "") {
		if !sha256Pattern.MatchString(m.ArchiveOperationID) || m.FinalizedAt == "" {
			return errors.New("invalid Pi archive identity")
		}
	} else if m.Schema == snajpagentManifestSchema {
		if (m.ArchiveOperationID != "" || m.FinalizedAt != "") &&
			(!sha256Pattern.MatchString(m.ArchiveOperationID) || m.FinalizedAt == "") {
			return errors.New("invalid snajpagent archive identity")
		}
	} else if m.ArchiveOperationID != "" {
		return errors.New("archive identity requires schema 3")
	}
	if m.FinalizedAt != "" {
		if !validRFC3339(m.FinalizedAt) {
			return errors.New("invalid finalized_at: expected an RFC3339 timestamp")
		}
		if _, err := time.Parse(time.RFC3339, m.FinalizedAt); err != nil {
			return fmt.Errorf("invalid finalized_at: %w", err)
		}
		for _, repository := range m.Repositories {
			if repository.FinalHeadSHA == "" && m.Schema != 3 && m.Schema != 4 && m.Schema != 5 && m.Schema != snajpagentManifestSchema {
				return fmt.Errorf("finalized repository %q has no immutable final head", repository.Name)
			}
		}
	}
	return nil
}

func validRFC3339(value string) bool {
	if !rfc3339Pattern.MatchString(value) {
		return false
	}
	if strings.HasSuffix(value, "Z") {
		return true
	}
	offset := value[len(value)-6:]
	hour, hourErr := strconv.Atoi(offset[1:3])
	minute, minuteErr := strconv.Atoi(offset[4:6])
	return hourErr == nil && minuteErr == nil && hour < 24 && minute < 60
}

// Discover separates ordinary session summaries from strictly decoded native
// tracking slugs in the same catalog pass. A discovered slug grants no read,
// recovery or execution permission.
func Discover(workspace string) (ordinary []Summary, managedSlugs []string, err error) {
	values, err := discoverSummaries(workspace)
	ordinary = values[:0]
	for _, value := range values {
		if value.Schema == snajpagentManifestSchema {
			managedSlugs = append(managedSlugs, value.Slug)
		} else {
			ordinary = append(ordinary, value)
		}
	}
	clear(values[len(ordinary):])
	if len(ordinary) == 0 {
		ordinary = nil
	}
	return ordinary, managedSlugs, err
}

// DiscoverSnajpagentWork returns only active candidates from ordinary
// discovery. Callers must acquire current authority before exposing a link.
func DiscoverSnajpagentWork(workspace string) []string {
	return DiscoverSnajpagentNavigation(workspace, false)
}

// DiscoverSnajpagentNavigation selects candidates for just one index section.
// A terminal archive candidate still needs the exact terminal opener.
func DiscoverSnajpagentNavigation(workspace string, archived bool) []string {
	values, _ := discoverSummaries(workspace)
	var slugs []string
	for _, value := range values {
		if value.Schema == snajpagentManifestSchema && value.Archived == archived && (value.Terminal == archived || value.Lifecycle == "complete") {
			slugs = append(slugs, value.Slug)
		}
	}
	return slugs
}

func discoverSummaries(workspace string) ([]Summary, error) {
	if c := activeCatalog(workspace); c != nil {
		return c.list()
	}
	return listUncached(workspace)
}

func List(workspace string) ([]Summary, error) {
	ordinary, _, err := Discover(workspace)
	return ordinary, err
}

func listUncached(workspace string) ([]Summary, error) {
	var summaries []Summary
	var problems []error
	seen := make(map[string]string)
	duplicates := make(map[string]bool)
	record := func(root, slug string) {
		if previous, ok := seen[slug]; ok {
			problems = append(problems, fmt.Errorf("duplicate session %q in %s and %s", slug, previous, root))
			duplicates[slug] = true
		}
		seen[slug] = root
	}
	for _, root := range []struct {
		name     string
		archived bool
	}{{"work", false}, {"archive", true}} {
		base := filepath.Join(workspace, root.name)
		info, err := os.Lstat(base)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("inspect %s: %w", root.name, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			problems = append(problems, fmt.Errorf("%s root is not a real directory", root.name))
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			problems = append(problems, fmt.Errorf("read %s: %w", root.name, err))
			continue
		}
		for _, entry := range entries {
			if !ValidSlug(entry.Name()) {
				continue
			}
			entryInfo, err := entry.Info()
			if err != nil {
				record(root.name, entry.Name())
				problems = append(problems, fmt.Errorf("inspect %s/%s: %w", root.name, entry.Name(), err))
				continue
			}
			if entryInfo.Mode()&os.ModeSymlink != 0 {
				record(root.name, entry.Name())
				problems = append(problems, fmt.Errorf("%s/%s is a symlink", root.name, entry.Name()))
				continue
			}
			if !entryInfo.IsDir() {
				continue
			}
			summary, err := loadSummaryMode(workspace, root.name, entry.Name(), root.archived, discoverTracking)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			record(root.name, entry.Name())
			if err != nil {
				problems = append(problems, err)
				continue
			}
			summaries = append(summaries, *summary)
		}
	}
	if len(duplicates) != 0 {
		summaries = slices.DeleteFunc(summaries, func(summary Summary) bool { return duplicates[summary.Slug] })
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Archived != summaries[j].Archived {
			return !summaries[i].Archived
		}
		if !summaries[i].UpdatedAt.Equal(summaries[j].UpdatedAt) {
			return summaries[i].UpdatedAt.After(summaries[j].UpdatedAt)
		}
		return summaries[i].Slug < summaries[j].Slug
	})
	return summaries, errors.Join(problems...)
}

func Find(workspace, slug string) (*Summary, error) {
	return findTracking(workspace, slug, loadSummary)
}

// FindDeletionTracking admits schema 8 only for explicit lifecycle target
// selection. The removal executor still has to prove exact native custody.
func FindDeletionTracking(workspace, slug string) (*Summary, error) {
	return FindTracking(workspace, slug)
}

// FindTracking reads current or archived metadata, including managed sessions.
// This alone does not grant access to native runtime operations.
func FindTracking(workspace, slug string) (*Summary, error) {
	summary, err := Find(workspace, slug)
	if errors.Is(err, errSnajpagentTrackingOnly) {
		return FindSnajpagentTracking(workspace, slug)
	}
	return summary, err
}

// FindSnajpagentTracking reads the exact slug's schema 8 tracking projection.
// It supplies repository and artifact metadata without granting any native
// session, lifecycle, or portal capability.
func FindSnajpagentTracking(workspace, slug string) (*Summary, error) {
	return findTracking(workspace, slug, func(workspace, root, slug string, archived bool) (*Summary, error) {
		return loadTrackingSummary(workspace, root, slug, archived, snajpagentTracking)
	})
}

func findTracking(workspace, slug string, load func(string, string, string, bool) (*Summary, error)) (*Summary, error) {
	if !ValidSlug(slug) {
		return nil, fs.ErrNotExist
	}
	var found *Summary
	for _, root := range []struct {
		name     string
		archived bool
	}{{"work", false}, {"archive", true}} {
		summary, err := load(workspace, root.name, slug, root.archived)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if found != nil {
			return nil, fmt.Errorf("duplicate session %q in work and archive", slug)
		}
		found = summary
	}
	if found == nil {
		return nil, fs.ErrNotExist
	}
	return found, nil
}

type trackingMode uint8

const (
	ordinaryTracking trackingMode = iota
	snajpagentTracking
	discoverTracking
)

// ErrIncompleteSnajpagentTracking identifies a validated native manifest
// whose required tracking companion is missing.
var ErrIncompleteSnajpagentTracking = errors.New("snajpagent tracking is incomplete")

var errSnajpagentTrackingOnly = errors.New("schema 8 requires the dedicated snajpagent tracking reader")

func loadSummary(workspace, root, slug string, archived bool) (*Summary, error) {
	return loadSummaryMode(workspace, root, slug, archived, ordinaryTracking)
}

func loadSummaryMode(workspace, root, slug string, archived bool, mode trackingMode) (*Summary, error) {
	if c := activeCatalog(workspace); c != nil {
		return c.load(root, slug, archived, mode)
	}
	return loadTrackingSummary(workspace, root, slug, archived, mode)
}

func missingTrackingCompanion(mode trackingMode, path string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		// A missing companion is distinct from an absent manifest.
		switch mode {
		case snajpagentTracking:
			return ErrIncompleteSnajpagentTracking
		case discoverTracking:
			return fmt.Errorf("required tracking file %s is missing", path)
		}
	}
	return err
}

func loadTrackingSummary(workspace, root, slug string, archived bool, mode trackingMode) (*Summary, error) {
	flags := unix.O_RDONLY
	if mode != ordinaryTracking {
		// Check file shape after open without waiting for a FIFO writer.
		flags |= unix.O_NONBLOCK
	}
	relative := filepath.Join(root, slug, ManifestName)
	file, err := openConfined(workspace, relative, flags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > manifestMaxSize {
		return nil, fmt.Errorf("%s is not a regular manifest of at most 1 MiB", relative)
	}
	data, err := io.ReadAll(io.LimitReader(file, manifestMaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > manifestMaxSize {
		return nil, fmt.Errorf("%s exceeds 1 MiB", relative)
	}
	var manifest Manifest
	if err := decodeTrackingManifest(data, &manifest, mode); err != nil {
		return nil, fmt.Errorf("parse %s: %w", relative, err)
	}
	snajpagent := manifest.Schema == snajpagentManifestSchema
	if snajpagent {
		err = manifest.validateSnajpagentTracking(slug)
	} else {
		err = manifest.Validate(slug)
	}
	if err != nil {
		return nil, fmt.Errorf("validate %s: %w", relative, err)
	}
	lifecycle, stateUpdatedAt, err := loadTrackingLifecycle(workspace, root, slug, flags)
	if err != nil {
		return nil, fmt.Errorf("validate %s/%s/state.md: %w", root, slug, missingTrackingCompanion(mode, "state.md", err))
	}
	planUpdatedAt, err := trackingModTime(workspace, root, slug, "plan.md", flags)
	if err != nil && (snajpagent || !missingWorkPlan(root, "plan.md", err)) {
		return nil, fmt.Errorf("validate %s/%s/plan.md: %w", root, slug, missingTrackingCompanion(mode, "plan.md", err))
	}
	terminal := lifecycle == "complete" || lifecycle == "abandoned" || lifecycle == "archived"
	if archived && (!terminal || manifest.FinalizedAt == "") {
		return nil, fmt.Errorf("validate %s: archived session lacks terminal lifecycle or finalization metadata", relative)
	}
	if !archived && lifecycle == "active" && manifest.FinalizedAt != "" {
		return nil, fmt.Errorf("validate %s: active session contains finalization metadata", relative)
	}
	updatedAt := info.ModTime()
	if stateUpdatedAt.After(updatedAt) {
		updatedAt = stateUpdatedAt
	}
	if planUpdatedAt.After(updatedAt) {
		updatedAt = planUpdatedAt
	}
	if manifest.FinalizedAt != "" {
		finalizedAt, _ := time.Parse(time.RFC3339, manifest.FinalizedAt)
		if archived || finalizedAt.After(updatedAt) {
			updatedAt = finalizedAt
		}
	}
	if mode == discoverTracking && snajpagent {
		// The catalog retains only discovery metadata for schema 8. The
		// owning reader reloads current tracking before exposing any of it.
		manifest = Manifest{Schema: manifest.Schema, Slug: manifest.Slug}
	}
	return &Summary{
		Manifest: manifest, Archived: archived, Terminal: terminal, Interactive: false,
		PersistedThread: manifest.Codex.ThreadID != "", ExecutionHeld: snajpagent,
		Lifecycle: lifecycle, UpdatedAt: updatedAt, ManifestUpdatedAt: info.ModTime(),
		Workspace: workspace, Root: root,
	}, nil
}

func loadLifecycle(workspace, root, slug string) (string, time.Time, error) {
	return loadTrackingLifecycle(workspace, root, slug, unix.O_RDONLY)
}

func loadTrackingLifecycle(workspace, root, slug string, flags int) (string, time.Time, error) {
	relative := filepath.Join(root, slug, "state.md")
	file, err := openConfined(workspace, relative, flags, 0)
	if err != nil {
		return "", time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", time.Time{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > TrackingMaxSize {
		return "", time.Time{}, errors.New("state file is not a regular file of at most 8 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, TrackingMaxSize+1))
	if err != nil {
		return "", time.Time{}, err
	}
	if len(data) > TrackingMaxSize {
		return "", time.Time{}, errors.New("state file exceeds 8 MiB")
	}
	if !utf8.Valid(data) {
		return "", time.Time{}, errors.New("state file is not valid UTF-8")
	}
	match := lifecyclePattern.FindSubmatch(data)
	if match == nil {
		return "", time.Time{}, errors.New("state file has no anchored lifecycle front matter")
	}
	return string(match[1]), info.ModTime(), nil
}

// During a rewrite the plan may temporarily disappear. Only the manifest
// and state establish the identity and lifecycle of a working session.
func missingWorkPlan(root, name string, err error) bool {
	return root == "work" && name == "plan.md" && errors.Is(err, fs.ErrNotExist)
}

func trackingModTime(workspace, root, slug, name string, flags int) (time.Time, error) {
	file, err := openConfined(workspace, filepath.Join(root, slug, name), flags, 0)
	if err != nil {
		return time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return time.Time{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > TrackingMaxSize {
		return time.Time{}, fmt.Errorf("%s is not a regular file of at most 8 MiB", name)
	}
	return info.ModTime(), nil
}

func decodeManifest(data []byte, manifest *Manifest) error {
	return decodeTrackingManifest(data, manifest, ordinaryTracking)
}

func decodeTrackingManifest(data []byte, manifest *Manifest, mode trackingMode) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("manifest must contain one mapping")
	}
	if err := validateManifestNode(document.Content[0], mode); err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(manifest); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("manifest contains multiple documents")
		}
		return err
	}
	fields, _ := strictMapping(document.Content[0], []string{
		"schema", "slug", "forked_from", "codex", "creation", "repositories", "artifacts", "finalized_at", "archive_operation_id", "sensitive", "backend",
	}, []string{"schema", "slug"})
	manifest.creationPresent = fields["creation"] != nil
	manifest.scopeExplicit = fields["repositories"] != nil && (manifest.Schema == 4 || manifest.Schema == 5 || manifest.Schema == snajpagentManifestSchema || fields["artifacts"] != nil)
	return nil
}

// HasCreation preserves YAML key presence, including an explicitly empty block.
// Programmatically constructed manifests retain the same nonempty-state meaning.
func (m *Manifest) HasCreation() bool {
	return m.creationPresent || m.Creation != (Creation{})
}

func validateManifestNode(root *yaml.Node, mode trackingMode) error {
	if err := rejectAliasesAndDuplicateKeys(root); err != nil {
		return err
	}
	fields, err := strictMapping(root, []string{
		"schema", "slug", "forked_from", "codex", "creation", "repositories", "artifacts", "finalized_at", "archive_operation_id", "sensitive", "backend",
	}, []string{"schema", "slug"})
	if err != nil {
		return err
	}
	if err := scalarTag(fields["schema"], "!!int", "schema"); err != nil {
		return err
	}
	if err := scalarTag(fields["slug"], "!!str", "slug"); err != nil {
		return err
	}
	var schema int
	if err := fields["schema"].Decode(&schema); err != nil {
		return err
	}
	if mode == snajpagentTracking && schema != snajpagentManifestSchema {
		return errors.New("schema 8 snajpagent tracking is required")
	}
	if schema == snajpagentManifestSchema {
		if mode == ordinaryTracking {
			return errSnajpagentTrackingOnly
		}
		if err := validateSnajpagentManifestNode(fields); err != nil {
			return err
		}
	} else if schema == 4 || schema == 5 {
		if err := validatePiManifestNode(root); err != nil {
			return err
		}
	} else if fields["backend"] != nil {
		return errors.New("backend tracking requires schema 4")
	}
	if err := optionalString(fields, "archive_operation_id"); err != nil {
		return err
	}
	if (schema == 6 || schema == 7) && fields["archive_operation_id"] != nil && fields["archive_operation_id"].Value == "" {
		return errors.New("bound archive identity must not be empty")
	}
	if node := fields["sensitive"]; node != nil {
		if err := scalarTag(node, "!!bool", "sensitive"); err != nil {
			return err
		}
		if node.Value != "true" {
			return errors.New("sensitive must be true when present")
		}
	}
	if err := optionalString(fields, "forked_from"); err != nil {
		return err
	}
	if node := fields["codex"]; node != nil {
		allowed := []string{"thread_id", "socket_path", "client_version"}
		required := []string{}
		if schema == 6 || schema == 7 {
			allowed = append(allowed, "binding_schema", "binding_origin_schema")
			required = []string{"thread_id", "socket_path", "client_version", "binding_schema", "binding_origin_schema"}
		}
		items, err := strictMapping(node, allowed, required)
		if err != nil {
			return fmt.Errorf("codex: %w", err)
		}
		if schema == 6 || schema == 7 {
			for _, key := range []string{"binding_schema", "binding_origin_schema"} {
				if err := scalarTag(items[key], "!!int", key); err != nil {
					return err
				}
			}
		}
		if err := optionalString(items, "thread_id"); err != nil {
			return fmt.Errorf("codex: %w", err)
		}
		for _, key := range []string{"socket_path", "client_version"} {
			if err := optionalString(items, key); err != nil {
				return fmt.Errorf("codex: %w", err)
			}
			if value := items[key]; value != nil && value.Value == "" {
				return fmt.Errorf("codex: %s must not be empty", key)
			}
		}
	}
	if node := fields["creation"]; node != nil {
		items, err := strictMapping(
			node,
			[]string{
				"state", "initial_goal_sent", "initial_goal_attempted", "goal_sha256",
				"tracking_origin", "tracking_plan_sha256", "tracking_state_sha256",
			},
			nil,
		)
		if err != nil {
			return fmt.Errorf("creation: %w", err)
		}
		if err := optionalString(items, "state"); err != nil {
			return fmt.Errorf("creation: %w", err)
		}
		if value := items["state"]; value != nil && value.Value == "" {
			return errors.New("creation: state must not be empty")
		}
		if value := items["initial_goal_sent"]; value != nil {
			if err := scalarTag(value, "!!bool", "initial_goal_sent"); err != nil {
				return fmt.Errorf("creation: %w", err)
			}
		}
		if value := items["initial_goal_attempted"]; value != nil {
			if err := scalarTag(value, "!!bool", "initial_goal_attempted"); err != nil {
				return fmt.Errorf("creation: %w", err)
			}
		}
		for _, key := range []string{
			"goal_sha256", "tracking_origin", "tracking_plan_sha256", "tracking_state_sha256",
		} {
			if err := optionalString(items, key); err != nil {
				return fmt.Errorf("creation: %w", err)
			}
			if value := items[key]; value != nil && value.Value == "" {
				return fmt.Errorf("creation: %s must not be empty", key)
			}
		}
	}
	if node := fields["repositories"]; node != nil {
		if node.Kind != yaml.SequenceNode {
			return errors.New("repositories must be a sequence")
		}
		for index, repository := range node.Content {
			items, err := strictMapping(repository, []string{
				"name", "project", "github", "branch", "default_branch", "initial_base_sha", "final_head_sha",
			}, []string{"name", "project"})
			if err != nil {
				return fmt.Errorf("repository %d: %w", index, err)
			}
			for _, key := range []string{"name", "project", "github", "branch", "default_branch", "initial_base_sha", "final_head_sha"} {
				if err := optionalString(items, key); err != nil {
					return fmt.Errorf("repository %d: %w", index, err)
				}
			}
			for _, key := range []string{"github", "initial_base_sha", "final_head_sha"} {
				if value := items[key]; value != nil && value.Value == "" {
					return fmt.Errorf("repository %d: %s must not be empty", index, key)
				}
			}
		}
	}
	if node := fields["artifacts"]; node != nil {
		if node.Kind != yaml.SequenceNode {
			return errors.New("artifacts must be a sequence")
		}
		for index, artifact := range node.Content {
			items, err := strictMapping(artifact, []string{"label", "name", "path"}, []string{"path"})
			if err != nil {
				return fmt.Errorf("artifact %d: %w", index, err)
			}
			if items["label"] == nil && items["name"] == nil {
				return fmt.Errorf("artifact %d: missing field %q", index, "label")
			}
			for _, key := range []string{"label", "name", "path"} {
				if err := optionalString(items, key); err != nil {
					return fmt.Errorf("artifact %d: %w", index, err)
				}
			}
		}
	}
	if err := optionalString(fields, "finalized_at"); err != nil {
		return err
	}
	if value := fields["finalized_at"]; value != nil && value.Value == "" {
		return errors.New("finalized_at must not be empty")
	}
	return nil
}

func validateSnajpagentManifestNode(fields map[string]*yaml.Node) error {
	if fields["backend"] == nil || fields["creation"] == nil || fields["repositories"] == nil || fields["codex"] != nil {
		return errors.New("schema 8 requires backend, creation, and repository scope and forbids Codex provenance")
	}
	if source := fields["forked_from"]; source != nil && source.Value == "" {
		return errors.New("snajpagent fork source must not be empty")
	}
	for _, key := range []string{"archive_operation_id", "finalized_at"} {
		if node := fields[key]; node != nil && node.Value == "" {
			return fmt.Errorf("snajpagent %s must not be empty", key)
		}
	}
	backendKeys := []string{"kind", "contract", "session_incarnation"}
	backend, err := strictMapping(fields["backend"], backendKeys, backendKeys)
	if err != nil {
		return fmt.Errorf("snajpagent backend: %w", err)
	}
	if scalarTag(backend["kind"], "!!str", "kind") != nil ||
		scalarTag(backend["contract"], "!!int", "contract") != nil ||
		scalarTag(backend["session_incarnation"], "!!str", "session_incarnation") != nil {
		return errors.New("invalid snajpagent backend field type")
	}
	creationKeys := []string{"state"}
	if fields["forked_from"] == nil {
		creationKeys = append(creationKeys, "goal_sha256", "initial_goal_sent")
	}
	if _, err := strictMapping(fields["creation"], creationKeys, creationKeys); err != nil {
		return fmt.Errorf("snajpagent creation: %w", err)
	}
	return nil
}

func rejectAliasesAndDuplicateKeys(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		return errors.New("YAML aliases are not supported")
	}
	if node.Style&yaml.TaggedStyle != 0 {
		return errors.New("explicit YAML tags are not supported")
	}
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]struct{}, len(node.Content)/2)
		for index := 0; index < len(node.Content); index += 2 {
			key := node.Content[index]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return errors.New("mapping keys must be strings")
			}
			if _, ok := seen[key.Value]; ok {
				return fmt.Errorf("duplicate mapping key %q", key.Value)
			}
			seen[key.Value] = struct{}{}
		}
	}
	for _, child := range node.Content {
		if err := rejectAliasesAndDuplicateKeys(child); err != nil {
			return err
		}
	}
	return nil
}

func strictMapping(node *yaml.Node, allowed, required []string) (map[string]*yaml.Node, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("value must be a mapping")
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		allowedSet[key] = struct{}{}
	}
	result := make(map[string]*yaml.Node, len(node.Content)/2)
	for index := 0; index < len(node.Content); index += 2 {
		key := node.Content[index].Value
		if _, ok := allowedSet[key]; !ok {
			return nil, fmt.Errorf("unknown field %q", key)
		}
		result[key] = node.Content[index+1]
	}
	for _, key := range required {
		if result[key] == nil {
			return nil, fmt.Errorf("missing field %q", key)
		}
	}
	return result, nil
}

func optionalString(fields map[string]*yaml.Node, key string) error {
	if node := fields[key]; node != nil {
		return scalarTag(node, "!!str", key)
	}
	return nil
}

func scalarTag(node *yaml.Node, tag, name string) error {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != tag {
		return fmt.Errorf("%s must be a %s scalar", name, strings.TrimPrefix(tag, "!!"))
	}
	if tag == "!!str" && node.Style == 0 && legacyBooleanPattern.MatchString(node.Value) {
		return fmt.Errorf("%s must quote YAML 1.1 boolean-like strings", name)
	}
	return nil
}

// NormalizeArtifactPath defines the relative path contract shared by artifact
// registration and access. Authorization still requires catalog membership.
func NormalizeArtifactPath(value string) (string, bool) {
	clean := filepath.Clean(value)
	return clean, value != "" && !filepath.IsAbs(value) && clean != "." && clean != ".." &&
		!strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

// ArtifactRelativePath preserves literal nested files. Older declarations that
// included their own workspace tracking prefix are aliases only when the literal
// file is absent and the confined suffix exists. Other failures never fall back.
func ArtifactRelativePath(summary *Summary, value string) string {
	clean, ok := NormalizeArtifactPath(value)
	if !ok {
		return value
	}
	open := func(path string) error {
		file, _, err := OpenRegularFile(summary.Workspace, filepath.Join(summary.Root, summary.Slug, path))
		if file != nil {
			file.Close()
		}
		return err
	}
	if !errors.Is(open(clean), fs.ErrNotExist) {
		return clean
	}
	for _, root := range []string{"work", "archive"} {
		if suffix, found := strings.CutPrefix(clean, root+"/"+summary.Slug+"/"); found && open(suffix) == nil {
			return suffix
		}
	}
	return clean
}

func OpenArtifact(summary *Summary, artifactPath string, maxSize int64) (*os.File, os.FileInfo, error) {
	clean, ok := NormalizeArtifactPath(artifactPath)
	if !ok {
		return nil, nil, fs.ErrPermission
	}
	clean = ArtifactRelativePath(summary, clean)
	allowed := false
	for _, artifact := range AvailableArtifacts(summary) {
		if filepath.Clean(artifact.Path) == clean {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, nil, fs.ErrPermission
	}
	relative := filepath.Join(summary.Root, summary.Slug, clean)
	file, info, err := OpenRegularFile(summary.Workspace, relative)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > maxSize {
		file.Close()
		return nil, nil, fmt.Errorf("artifact exceeds %d bytes", maxSize)
	}
	return file, info, nil
}

// OpenRegularFile opens a read-only file below root without following symlinks.
// Callers must separately authorize the relative path. Nonblocking open avoids
// waiting on a FIFO before the regular-file check can reject it.
func OpenRegularFile(root, relative string) (*os.File, os.FileInfo, error) {
	file, err := openConfined(root, relative, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, nil, fs.ErrPermission
	}
	return file, info, nil
}

func openConfined(workspace, relative string, flags int, mode uint32) (*os.File, error) {
	clean := filepath.Clean(relative)
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fs.ErrPermission
	}
	root, err := unix.Open(workspace, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(root)
	fd, err := unix.Openat2(root, clean, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW),
		Mode:    uint64(mode),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), clean), nil
}
