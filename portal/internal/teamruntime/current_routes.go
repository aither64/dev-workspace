package teamruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

// ProviderMemberCounts is one detached, all-or-nothing projection of current
// logical team membership. It contains no member or conversation identities.
type ProviderMemberCounts struct {
	Counts          map[string]int
	RosterRevision  uint64
	BindingRevision uint64
	Incarnation     string
	legacyToken     string
}

// A currentRouteRead exists only on one synchronous method's stack. It shares
// freshly read inputs, never a resolved decision or a permission to act. Every
// separate admission, native-read, presentation and publication check opens a
// new operation; callers retain their existing locks and final validation.
type currentRouteRead struct {
	store         *Store
	summary       *session.Summary
	root          string
	roster        *Roster
	rosterLoaded  bool
	state         *codexproviders.State
	authority     session.RuntimeAuthority
	contextLoaded bool
}

func (store *Store) readCurrentRoutes(slug, root string) (*currentRouteRead, error) {
	summary, err := session.Find(store.workspace, slug)
	if err != nil || summary.Codex.ThreadID != root {
		return nil, errors.New("conversation origin session changed")
	}
	return &currentRouteRead{store: store, summary: summary, root: root}, nil
}

func (read *currentRouteRead) loadRoster() error {
	if read.rosterLoaded {
		return nil
	}
	roster, err := read.store.Load(read.summary.Slug, read.root)
	if err != nil {
		return err
	}
	read.roster = roster
	read.rosterLoaded = true
	return nil
}

func (read *currentRouteRead) readyOriginal(member string) (string, error) {
	if member == "lead" {
		return read.root, nil
	}
	if err := read.loadRoster(); err != nil {
		return "", err
	}
	for _, row := range read.roster.Members {
		if row.Address == member && row.State == "ready" && row.RemovedAt == nil && row.RetireIntent == "" && row.Thread != "" {
			return row.Thread, nil
		}
	}
	return "", errors.New("team member is unavailable")
}

func (read *currentRouteRead) resolve(member, original string) (codexproviders.ResolvedBinding, error) {
	eligible, err := read.eligible(member, original)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	if !eligible {
		return codexproviders.ResolvedBinding{}, errors.New("conversation member is not current")
	}
	return read.resolveEligible(member, original)
}

func (read *currentRouteRead) eligible(member, original string) (bool, error) {
	if member == "lead" {
		return original == read.root, nil
	}
	if err := read.loadRoster(); err != nil {
		return false, err
	}
	for _, row := range read.roster.Members {
		if row.Address == member && row.Thread == original && row.State == "ready" && row.RemovedAt == nil && row.RetireIntent == "" {
			return true, nil
		}
	}
	return false, nil
}

// Only callers holding an eligible row from this operation may use this.
func (read *currentRouteRead) resolveEligible(member, original string) (codexproviders.ResolvedBinding, error) {
	if !read.contextLoaded {
		state, authority, err := read.store.codexBindingContext(read.summary)
		if err != nil {
			return codexproviders.ResolvedBinding{}, err
		}
		read.state, read.authority, read.contextLoaded = state, authority, true
	}
	if read.state == nil {
		return codexproviders.ResolvedBinding{ThreadID: original}, nil
	}
	if read.state.BlocksSession(read.summary.Slug, read.root) {
		return codexproviders.ResolvedBinding{}, errors.New("session binding transition is unfinished")
	}
	return read.authority.ResolveCodexBinding(read.summary, *read.state, member, original, true)
}

func (read *currentRouteRead) resolveProviderCount(member, original string) (codexproviders.ResolvedBinding, error) {
	eligible, err := read.eligible(member, original)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	if !eligible {
		return codexproviders.ResolvedBinding{}, errors.New("conversation member is not current")
	}
	return read.resolveEligibleProviderCount(member, original)
}

func (read *currentRouteRead) resolveEligibleProviderCount(member, original string) (codexproviders.ResolvedBinding, error) {
	if !read.contextLoaded {
		state, authority, err := read.store.providerCountContext(read.summary)
		if err != nil {
			return codexproviders.ResolvedBinding{}, err
		}
		read.state, read.authority, read.contextLoaded = state, authority, true
	}
	if read.state.BlocksSession(read.summary.Slug, read.root) {
		return codexproviders.ResolvedBinding{}, errors.New("session binding transition is unfinished")
	}
	return read.authority.ResolveCodexBinding(read.summary, *read.state, member, original, true)
}

func (read *currentRouteRead) legacyProviderCountToken(provider string) (string, error) {
	if read.summary.Codex.BindingSchema >= 3 {
		return "", nil
	}
	if read.state == nil || read.authority.Schema != 1 || read.authority.TmuxIdentity == "" || provider == "" ||
		read.state.Provider(read.summary.Slug, read.root) != provider {
		return "", errors.New("legacy provider count authority is unavailable")
	}
	type legacyRouteProof struct {
		Kind          string                    `json:"kind"`
		BindingSchema int                       `json:"bindingSchema"`
		Authority     session.RuntimeAuthority  `json:"authority"`
		Selection     *codexproviders.Selection `json:"selection"`
		Provider      string                    `json:"provider"`
	}
	proof := legacyRouteProof{Kind: "inherited", BindingSchema: read.summary.Codex.BindingSchema, Authority: read.authority, Provider: provider}
	if selection, ok := read.state.Sessions[read.summary.Slug]; ok && selection.RootThreadID == read.root {
		copy := selection
		proof.Kind, proof.Selection = "session", &copy
	}
	data, err := json.Marshal(proof)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

// ResolveReadyConversation derives the original identity from the same fresh
// ready roster used for resolution. The explicit-original API remains separate.
func (store *Store) ResolveReadyConversation(slug, root, member string) (codexproviders.ResolvedBinding, error) {
	read, err := store.readCurrentRoutes(slug, root)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	original, err := read.readyOriginal(member)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	return read.resolveEligible(member, original)
}

// ResolveCurrentThread returns the current lead only after matching the lead
// or an eligible member in roster order. Candidate errors remain ordered and a
// successful early match does not require resolving unrelated later members.
func (store *Store) ResolveCurrentThread(slug, root, target string) (codexproviders.ResolvedBinding, error) {
	read, err := store.readCurrentRoutes(slug, root)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	lead, err := read.resolve("lead", root)
	if err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	if lead.ThreadID == target {
		return lead, nil
	}
	if err := read.loadRoster(); err != nil {
		return codexproviders.ResolvedBinding{}, err
	}
	for _, row := range read.roster.Members {
		if row.State != "ready" || row.RemovedAt != nil || row.RetireIntent != "" {
			continue
		}
		if row.Thread == "" {
			return codexproviders.ResolvedBinding{}, errors.New("team member is unavailable")
		}
		current, err := read.resolveEligible(row.Address, row.Thread)
		if err != nil {
			return codexproviders.ResolvedBinding{}, err
		}
		if current.ThreadID == target {
			return lead, nil
		}
	}
	return codexproviders.ResolvedBinding{}, errors.New("recovery target is not current")
}

// CurrentProviderMemberCounts resolves every current logical team member from
// one fresh route read. The caller owns runtime and team admission for the
// whole call; this method performs no native reads or effects.
func (store *Store) CurrentProviderMemberCounts(slug, root string) (ProviderMemberCounts, error) {
	read, err := store.readCurrentRoutes(slug, root)
	if err != nil {
		return ProviderMemberCounts{}, err
	}
	lead, err := read.resolveProviderCount("lead", root)
	if err != nil || read.state == nil {
		return ProviderMemberCounts{}, errors.New("current provider membership is unsupported")
	}
	if lead.Provider == "" || lead.ThreadID == "" {
		return ProviderMemberCounts{}, errors.New("current lead provider is unavailable")
	}
	result := ProviderMemberCounts{
		Counts:          map[string]int{lead.Provider: 1},
		BindingRevision: lead.Revision,
		Incarnation:     lead.Key.Incarnation,
	}
	result.legacyToken, err = read.legacyProviderCountToken(lead.Provider)
	if err != nil {
		return ProviderMemberCounts{}, err
	}
	logical := map[string]bool{"lead": true}
	originals := map[string]bool{root: true}
	destinations := map[string]bool{lead.ThreadID: true}

	if err := read.loadRoster(); err != nil {
		if result.legacyToken != "" {
			return ProviderMemberCounts{}, err
		}
		if !errors.Is(err, os.ErrNotExist) || read.summary.Archived || read.summary.HasCreation() {
			return ProviderMemberCounts{}, err
		}
		binding, ok := read.state.Bindings[slug]
		if !ok || binding.Revision != result.BindingRevision || binding.Incarnation != result.Incarnation || len(binding.Conversations) != 1 {
			return ProviderMemberCounts{}, errors.New("team roster is missing for retained member bindings")
		}
		rootBinding, ok := binding.Conversations[root]
		if !ok || rootBinding.Member != "lead" {
			return ProviderMemberCounts{}, errors.New("solo lead binding is incomplete")
		}
		return result, nil
	}
	result.RosterRevision = read.roster.Revision
	for _, row := range read.roster.Members {
		if row.State != "ready" || row.RemovedAt != nil || row.RetireIntent != "" {
			continue
		}
		if row.Address == "" || row.Thread == "" || logical[row.Address] || originals[row.Thread] {
			return ProviderMemberCounts{}, errors.New("current team membership is ambiguous")
		}
		logical[row.Address], originals[row.Thread] = true, true
		current, err := read.resolveEligibleProviderCount(row.Address, row.Thread)
		if err != nil {
			return ProviderMemberCounts{}, err
		}
		if current.Provider == "" || current.ThreadID == "" || destinations[current.ThreadID] || current.Revision != result.BindingRevision || current.Key.Incarnation != result.Incarnation {
			return ProviderMemberCounts{}, errors.New("current provider membership is inconsistent")
		}
		destinations[current.ThreadID] = true
		result.Counts[current.Provider]++
	}
	return result, nil
}

// ValidateCurrentProviderMemberCounts repeats only the owning read identities
// after the aggregate is complete. It does not resolve every member again.
func (store *Store) ValidateCurrentProviderMemberCounts(slug, root string, expected ProviderMemberCounts) error {
	read, err := store.readCurrentRoutes(slug, root)
	if err != nil {
		return err
	}
	lead, err := read.resolveProviderCount("lead", root)
	if err != nil || read.state == nil || lead.Revision != expected.BindingRevision || lead.Key.Incarnation != expected.Incarnation {
		return errors.New("current provider membership changed")
	}
	legacyToken, err := read.legacyProviderCountToken(lead.Provider)
	if err != nil || legacyToken != expected.legacyToken {
		return errors.New("current provider membership changed")
	}
	err = read.loadRoster()
	if expected.legacyToken != "" {
		if err != nil || expected.RosterRevision == 0 || read.roster.Revision != expected.RosterRevision {
			return errors.New("current team roster changed")
		}
		return nil
	}
	if expected.RosterRevision == 0 {
		if !errors.Is(err, os.ErrNotExist) {
			return errors.New("current team roster changed")
		}
		return nil
	}
	if err != nil || read.roster.Revision != expected.RosterRevision {
		return errors.New("current team roster changed")
	}
	return nil
}
