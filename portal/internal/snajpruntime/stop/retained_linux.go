package stop

import (
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// RetainedDirectory locates the private Stop directory for this slug.
// It does not inspect records or establish absence.
func (s Store) RetainedDirectory(ref agentbackend.ConversationRef) (string, error) {
	path, err := s.path(ref)
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

// LoadRetainedEntry verifies an independently discovered filename before
// reading the original Stop intent. An alternate slot cannot claim custody.
func (s Store) LoadRetainedEntry(ref agentbackend.ConversationRef, name string) (Intent, error) {
	path, err := s.path(ref)
	if err != nil || filepath.Base(path) != name {
		return Intent{}, ErrConflict
	}
	return s.Load(ref)
}
