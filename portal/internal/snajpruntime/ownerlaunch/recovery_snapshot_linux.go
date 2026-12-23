//go:build linux

package ownerlaunch

import "context"

// RecoverySnapshot checks the existing two-name fence under the retained OFD
// pin and returns its exact stopped cut. The caller retains the pin.
func (pin *StoppedJournalPin) RecoverySnapshot(ctx context.Context) (StoppedJournalSnapshot, error) {
	pin.mu.Lock()
	defer pin.mu.Unlock()
	if pin.dir == nil || pin.recheckRecoveryLockPair(ctx) != nil {
		return StoppedJournalSnapshot{}, errJournalCustody
	}
	pin.legacyWritersFenced = true
	return pin.snapshot, nil
}
