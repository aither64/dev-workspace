//go:build linux

package inputdelivery

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// Each equality matches the leading columns of the managed primary key.
// Include malformed BLOB aliases so corruption within the target prefix
// cannot make an earlier selection disappear from the observation.
const managedSelectionScopeRead = managedSelectionRead + `
WHERE kind IN (?2,CAST(?2 AS BLOB))
  AND session_workspace IN (?3,CAST(?3 AS BLOB))
  AND session_slug IN (?4,CAST(?4 AS BLOB))
  AND session_incarnation IN (?5,CAST(?5 AS BLOB))
  AND member IN ('lead',CAST('lead' AS BLOB))
  AND conversation IN (?6,CAST(?6 AS BLOB))`

// VisitSelections visits terminal evidence for just one v2 lead. Visit runs
// under the store gate and must validate the typed proof without acquiring
// locks or doing I/O. There is no operation ordering guarantee. On error the
// caller must discard any results accumulated during the visit.
func (s *ManagedStore) VisitSelections(ctx context.Context, session agentbackend.SessionRef, leadIncarnation string, visit ManagedSelectionValidator) error {
	if s.version != 2 || managedSessionValid(session, s.workspace) != nil || !managedHex(leadIncarnation, 64) || visit == nil {
		return ErrInvalid
	}
	err := s.access(ctx, func(ctx context.Context) error {
		rows, err := s.db.QueryContext(ctx, managedSelectionScopeRead, managedDetailLimit, ManagedSelection,
			session.Workspace, session.Slug, session.Incarnation, leadIncarnation)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			record, err := s.scanManagedSelection(rows)
			if err != nil {
				return err
			}
			if record.Key.Session != session || record.Key.Member != "lead" || record.Key.Conversation != leadIncarnation {
				return ErrInvalid
			}
			if record.Proof == nil {
				return ErrConflict
			}
			if err := visit(record); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}
