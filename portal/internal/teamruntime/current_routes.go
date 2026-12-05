package teamruntime

import (
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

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
	eligible := member == "lead" && original == read.root
	if member != "lead" {
		if err := read.loadRoster(); err != nil {
			return codexproviders.ResolvedBinding{}, err
		}
		for _, row := range read.roster.Members {
			if row.Address == member && row.Thread == original && row.State == "ready" && row.RemovedAt == nil && row.RetireIntent == "" {
				eligible = true
			}
		}
	}
	if !eligible {
		return codexproviders.ResolvedBinding{}, errors.New("conversation member is not current")
	}
	return read.resolveEligible(member, original)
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
