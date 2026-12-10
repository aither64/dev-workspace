package teamruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

// ArchiveLifecyclePredecessors runs under the admitted lifecycle command's
// runtime and team operation locks, after current members have been retired.
// Sealed provider lineage supplies identities, never independent authority to
// archive them. The original captured selection and native identity proofs own
// that authority. Legacy operations keep their accepted absence of a capture.
func (service Service) ArchiveLifecyclePredecessors(ctx context.Context, slug, root string, selection LifecycleSelection, force bool) error {
	if selection.Targets == nil {
		return nil
	}
	if selection.Operation != "archive" && selection.Operation != "delete" {
		return errors.New("predecessor retirement requires archive or deletion")
	}
	if err := service.Store.ValidateLifecycleSelection(slug, root, selection); err != nil {
		return err
	}
	predecessors, err := service.lifecyclePredecessors(ctx, slug, root, selection, force)
	if err != nil {
		return err
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	for _, predecessor := range predecessors {
		if predecessor.state != workspacecodex.ArchiveArchived {
			if force {
				if err := service.Client.QuiesceHistoricalArchive(ctx, predecessor.thread, cwd); err != nil {
					return err
				}
				if err := service.Client.QuiesceNativeDescendants(ctx, predecessor.thread, cwd); err != nil {
					return err
				}
			}
			member := Member{ProjectID: predecessor.project}
			if err := service.archiveNativeMemberThread(ctx, member, predecessor.thread, cwd); err != nil {
				return fmt.Errorf("archive provider predecessor %s: %w", predecessor.thread, err)
			}
		}
		if err := service.clearRetiredMemberAttempts(ctx, predecessor.thread, force); err != nil {
			return err
		}
	}
	return nil
}

// The caller validates the captured selection under runtime/team ownership.
// This read-only inventory is shared by ordinary preflight and retirement so
// discovery recognizes the same sealed predecessors that retirement will own.
type lifecyclePredecessor struct {
	thread, project string
	state           workspacecodex.ArchiveState
}

func (service Service) lifecyclePredecessors(ctx context.Context, slug, root string, selection LifecycleSelection, force bool) ([]lifecyclePredecessor, error) {
	if selection.Targets == nil {
		return nil, nil
	}
	roster, err := service.Store.Load(slug, root)
	if errors.Is(err, os.ErrNotExist) {
		roster = &Roster{}
	} else if err != nil {
		return nil, err
	}
	type conversation struct{ member, original, current, project string }
	conversations := []conversation{{"lead", root, selection.Targets.ThreadID, ""}}
	for _, target := range selection.Targets.Members {
		if target.ThreadID == nil { // An unstarted deletion reservation has no history.
			continue
		}
		for _, member := range roster.Members {
			if member.Address == target.Member {
				conversations = append(conversations, conversation{target.Member, *target.OriginalThreadID, *target.ThreadID, member.ProjectID})
			}
		}
	}
	cwd := filepath.Join(service.Store.workspace, "work", slug)
	var predecessors []lifecyclePredecessor
	seen := map[string]bool{}
	for _, conversation := range conversations {
		current, lineage, err := service.Store.historyConversationTargets(slug, root, conversation.member, conversation.original)
		if err != nil {
			return nil, err
		}
		if current.ThreadID != conversation.current || current.Revision != selection.Targets.Revision || current.Key.Incarnation != selection.Targets.Incarnation {
			return nil, errors.New("predecessor lineage differs from captured lifecycle selection")
		}
		for i, target := range lineage {
			if seen[target.ThreadID] {
				return nil, errors.New("predecessor lineage duplicates conversation ownership")
			}
			seen[target.ThreadID] = true
			if i == 0 {
				continue // The existing member/root executor owns current targets.
			}
			state, err := service.Client.ProveArchivedThread(ctx, target.ThreadID, cwd, conversation.project)
			if err != nil {
				return nil, fmt.Errorf("verify provider predecessor %s: %w", target.ThreadID, err)
			}
			if state != workspacecodex.ArchiveActive && state != workspacecodex.ArchiveArchived {
				return nil, errors.New("provider predecessor has no retained history")
			}
			if !force {
				// Archived headless predecessors keep the member retirement policy:
				// prove their rollout and reconcile submissions without loading them.
				err = service.Client.RequireSubmissionAttemptsResolved(ctx, target.ThreadID)
				if err == nil && state != workspacecodex.ArchiveArchived {
					err = service.Client.RequireThreadIdle(ctx, target.ThreadID, cwd)
				}
				if err != nil {
					return nil, fmt.Errorf("provider predecessor %s is not idle: %w", target.ThreadID, err)
				}
			}
			predecessors = append(predecessors, lifecyclePredecessor{target.ThreadID, conversation.project, state})
		}
	}
	return predecessors, nil
}
