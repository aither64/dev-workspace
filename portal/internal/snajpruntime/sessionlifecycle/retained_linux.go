package sessionlifecycle

import (
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

// InspectRetainedArchiveDrain reads an existing native archive checkpoint.
// Acknowledgement is historical evidence and does not authorize cleanup.
func InspectRetainedArchiveDrain(workspace, slug string, retained Retained) (bool, error) {
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || workspace == "/" || !session.ValidSlug(slug) {
		return false, ErrHeld
	}
	journal, err := readArchiveDrainJournal(filepath.Join(workspace, "worktrees", ".locks", slug+".archive.json"))
	if err != nil {
		return false, err
	}
	target, err := retained.Target()
	if err != nil || journal.Workspace != workspace || journal.Slug != slug || journal.Target != target {
		return false, ErrHeld
	}
	return journal.Drained != nil, nil
}
