package inputdelivery

import "context"

// HasAnyIntakeWork checks the entire provisioned store under the caller's
// transition exclusion. Work can outlive its tracking or binding entry.
func (s *ManagedStore) HasAnyIntakeWork(ctx context.Context) (bool, error) {
	var pending bool
	err := s.access(ctx, func(ctx context.Context) error {
		available, err := s.intakeAvailable(ctx)
		if err != nil || !available {
			return err
		}
		return s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+managedIntakeTable+
			" WHERE "+managedIntakeActive+")").Scan(&pending)
	})
	return pending, err
}
