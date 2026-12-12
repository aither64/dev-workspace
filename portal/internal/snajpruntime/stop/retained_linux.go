package stop

import (
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// LoadRetainedEntry verifies an independently discovered filename before
// reading the original Stop intent. An alternate slot cannot claim custody.
func (s Store) LoadRetainedEntry(ref agentbackend.ConversationRef, name string) (Intent, error) {
	path, err := s.path(ref)
	if err != nil || filepath.Base(path) != name {
		return Intent{}, ErrConflict
	}
	return s.Load(ref)
}
