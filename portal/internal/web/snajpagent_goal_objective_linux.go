package web

import (
	"context"
	"errors"
	"maps"
	"path/filepath"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentProtectedGoalRead struct {
	admission history.PublicDisplayAdmission
	frozen    sessionview.State
	recheck   func(context.Context) error
	check     func(context.Context) error
	close     func()
}

func (s *Server) openSnajpagentProtectedGoalRead(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, group string, read snajpagentGoalRead,
	reader string, step *history.ReadStep, fieldRight func(context.Context) error,
) (snajpagentProtectedGoalRead, error) {
	var zero snajpagentProtectedGoalRead
	services := s.snajpagentHistory.services.protected
	if services.openReader == nil || grant.helpers == nil || !read.native.Policy.Present() ||
		read.native.Policy.Selectable || !lead.custody.Spec.Worker.FixedPrimarySelection || fieldRight(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	if reader == "" {
		var err error
		reader, err = services.openReader(ctx, executable)
		if err != nil || reader == "" {
			return zero, sessionlaunch.ErrHeld
		}
	}
	if step != nil && !services.historyReadSteps(reader) {
		return zero, sessionlaunch.ErrHeld
	}
	idle, active, frozen, err := ownerlaunch.PinHistoryJournal(ctx, dotdir, executable, custody.Owner, group)
	if err != nil {
		return zero, err
	}
	snapshot, observe, closePin := idle.Snapshot, idle.RecheckState, idle.Close
	if active != nil {
		snapshot, observe, closePin = active.Snapshot, active.RecheckState, active.Close
	}
	closeProof := closePin
	keep := false
	defer func() {
		if !keep {
			closeProof()
		}
	}()
	stale := error(sessionlaunch.ErrHeld)
	if step != nil {
		stale = backend.ErrGoalStale
	}
	if !sameSnajpagentGoalObjectiveScope(read.state, frozen, read.native) {
		return zero, stale
	}
	journal, err := snapshot()
	if err != nil || journal.Owner != custody.Owner || journal.Executable != executable {
		return zero, sessionlaunch.ErrHeld
	}
	checkState := func(ctx context.Context) error {
		fresh, err := observe(ctx)
		if err != nil {
			return sessionlaunch.ErrHeld
		}
		if !sameSnajpagentGoalObjectiveScope(frozen, fresh, read.native) {
			return stale
		}
		return ctx.Err()
	}
	cut := history.Watermark{Sequence: frozen.Sequence, End: frozen.End, SHA256: frozen.SHA256}
	pinned := snajpagentPinnedHistory{bound: cut, snapshot: journal, state: frozen,
		authDirectory: frozen.AuthDirectory, idlePin: idle, activePin: active, active: active != nil,
		recheck: checkState}
	readWitness := func(ctx context.Context) (snajpagentPublicHistoryWitness, error) {
		return s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, nil, snajpagentPublicObjectiveStartup)
	}
	witness, err := readWitness(ctx)
	if err != nil {
		return zero, err
	}
	selected := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	opened, err := s.openSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, selected)
	if err != nil {
		return zero, err
	}
	closeProof = func() {
		opened.close()
		closePin()
	}
	if step != nil && step.Cut() != (history.Watermark{}) {
		// The current pin still proves the source. Its continuation reduces
		// only the previous cut and must use that cut's input inventory.
		cut = step.Cut()
	}
	inputs, inputSHA, err := readSnajpagentPublicInputs(ctx, lead, cut, opened.store, nil)
	if err != nil {
		return zero, err
	}
	opened.admission.InputSHA256 = inputSHA
	opened.admission.TimerWakes = s.snajpagentTimerDisplayScope(lead, reader)
	opened.admission.ManagedPlain = s.snajpagentPublicManagedPlain(lead, reader, inputs)
	opened.admission.ReadSteps = step != nil
	check := func(ctx context.Context) error {
		current, err := services.openReader(ctx, executable)
		currentWitness, witnessErr := readWitness(ctx)
		if err != nil || current != reader || witnessErr != nil || currentWitness != witness ||
			step != nil && !services.historyReadSteps(current) || fieldRight(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		currentInputs, digest, err := readSnajpagentPublicInputs(ctx, lead, cut, opened.store, nil)
		if err != nil || digest != inputSHA || !maps.Equal(currentInputs, inputs) ||
			!opened.files.unchanged() {
			return sessionlaunch.ErrHeld
		}
		return checkState(ctx)
	}
	keep = true
	return snajpagentProtectedGoalRead{admission: opened.admission, frozen: frozen,
		recheck: checkState, check: check, close: closeProof}, nil
}

// Keep the exact pin and grant proof on both terminal success and progress.
func (read snajpagentProtectedGoalRead) retain(ctx context.Context, err error) error {
	var advance *history.ReadProgress
	if err != nil && !errors.As(err, &advance) {
		read.close()
		return err
	}
	if check := read.check(ctx); check != nil {
		if advance != nil {
			advance.Discard()
		}
		read.close()
		return check
	}
	return err
}

// sameSnajpagentGoalObjectiveScope allows an unrelated append only while the
// original turn and selected-goal scope remain open. The passive reader still
// verifies the originally pinned bytes.
func sameSnajpagentGoalObjectiveScope(previous, fresh sessionview.State, scope sessionview.GoalReadScope) bool {
	if fresh.Active != previous.Active || fresh.ActiveTurnID != previous.ActiveTurnID ||
		fresh.ActiveGoals.Owner != scope.Owner || fresh.ActiveGoals.GoalSetRevision != scope.GoalSetRevision ||
		fresh.GoalPolicy != scope.Policy || fresh.AuthDirectory != previous.AuthDirectory ||
		fresh.Provider != previous.Provider || fresh.Model != previous.Model ||
		fresh.Effort != previous.Effort || fresh.ServiceTier != previous.ServiceTier ||
		fresh.Schema < previous.Schema || (fresh.Active && fresh.ActiveTurnID == "") {
		return false
	}
	if fresh.Sequence == previous.Sequence && fresh.End == previous.End {
		return fresh.SHA256 == previous.SHA256
	}
	return fresh.Active && fresh.Sequence > previous.Sequence && fresh.End > previous.End
}
