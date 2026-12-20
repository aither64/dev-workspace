package web

import (
	"context"
	"maps"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func (s *Server) readSnajpagentProtectedGoalField(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, group string, read snajpagentGoalRead, row sessionview.GoalRow,
	field sessionview.GoalField, reader string, fieldRight func(context.Context) error,
) (*string, func(context.Context) error, func(), error) {
	services := s.snajpagentHistory.services.protected
	if services.openReader == nil || grant.helpers == nil || !read.native.Policy.Present() ||
		read.native.Policy.Selectable || !lead.custody.Spec.Worker.FixedPrimarySelection || fieldRight(ctx) != nil {
		return nil, nil, nil, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	if field == sessionview.GoalObjective {
		var err error
		reader, err = services.openReader(ctx, executable)
		if err != nil || reader == "" {
			return nil, nil, nil, sessionlaunch.ErrHeld
		}
	} else if reader == "" {
		return nil, nil, nil, sessionlaunch.ErrHeld
	}
	idle, active, frozen, err := ownerlaunch.PinHistoryJournal(ctx, dotdir, executable, custody.Owner, group)
	if err != nil {
		return nil, nil, nil, err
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
	if !sameSnajpagentGoalObjectiveScope(read.state, frozen, read.native) {
		return nil, nil, nil, sessionlaunch.ErrHeld
	}
	journal, err := snapshot()
	if err != nil || journal.Owner != custody.Owner || journal.Executable != executable {
		return nil, nil, nil, sessionlaunch.ErrHeld
	}
	checkState := func(ctx context.Context) error {
		fresh, err := observe(ctx)
		if err != nil || !sameSnajpagentGoalObjectiveScope(frozen, fresh, read.native) {
			return sessionlaunch.ErrHeld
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
		return nil, nil, nil, err
	}
	selected := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	opened, err := s.openSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, selected)
	if err != nil {
		return nil, nil, nil, err
	}
	closeProof = func() {
		opened.close()
		closePin()
	}
	inputs, inputSHA, err := readSnajpagentPublicInputs(ctx, lead, pinned.bound, opened.store, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	opened.admission.InputSHA256 = inputSHA
	opened.admission.TimerWakes = s.snajpagentTimerDisplayScope(lead, reader)
	opened.admission.ManagedPlain = s.snajpagentPublicManagedPlain(lead, reader, inputs)
	check := func(ctx context.Context) error {
		current, err := services.openReader(ctx, executable)
		currentWitness, witnessErr := readWitness(ctx)
		if err != nil || current != reader || witnessErr != nil || currentWitness != witness ||
			fieldRight(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		currentInputs, digest, err := readSnajpagentPublicInputs(ctx, lead, pinned.bound, opened.store, nil)
		if err != nil || digest != inputSHA || !maps.Equal(currentInputs, inputs) ||
			!opened.files.unchanged() {
			return sessionlaunch.ErrHeld
		}
		return checkState(ctx)
	}
	value, err := grant.helpers.ReadPublicGoalField(ctx, opened.admission, frozen, read.native, row, field, checkState)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := check(ctx); err != nil {
		return nil, nil, nil, err
	}
	keep = true
	return value, check, closeProof, nil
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
