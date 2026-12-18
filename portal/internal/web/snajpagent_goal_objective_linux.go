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

func (s *Server) readSnajpagentCompactedGoalObjective(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, group string, read snajpagentGoalRead, row sessionview.GoalRow,
	fieldRight func(context.Context) error,
) (string, func(context.Context) error, func(), error) {
	services := s.snajpagentHistory.services.protected
	if services.openReader == nil || grant.helpers == nil || !read.native.Policy.Present() ||
		read.native.Policy.Selectable || !lead.custody.Spec.Worker.FixedPrimarySelection || fieldRight(ctx) != nil {
		return "", nil, nil, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	reader, err := services.openReader(ctx, executable)
	if err != nil || reader == "" {
		return "", nil, nil, sessionlaunch.ErrHeld
	}
	state := read.state
	cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	pin, err := ownerlaunch.PinExactHistoryJournal(ctx, dotdir, executable, custody.Owner, group, cut)
	if err != nil {
		return "", nil, nil, err
	}
	closeProof := pin.Close
	keep := false
	defer func() {
		if !keep {
			closeProof()
		}
	}()
	matches := func(fresh sessionview.State) bool {
		return fresh.Sequence == cut.Sequence && fresh.End == cut.End && fresh.SHA256 == cut.SHA256 &&
			fresh.ActiveGoals.Owner == read.native.Owner && fresh.ActiveGoals.GoalSetRevision == read.native.GoalSetRevision &&
			fresh.GoalPolicy == read.native.Policy && fresh.AuthDirectory == state.AuthDirectory &&
			fresh.Provider == state.Provider && fresh.Model == state.Model && fresh.Effort == state.Effort
	}
	if !matches(pin.State) {
		return "", nil, nil, sessionlaunch.ErrHeld
	}
	snapshot, observe := pin.Idle.Snapshot, pin.Idle.RecheckState
	if pin.Active != nil {
		snapshot, observe = pin.Active.Snapshot, pin.Active.RecheckState
	}
	journal, err := snapshot()
	if err != nil || journal.Owner != custody.Owner || journal.Executable != executable {
		return "", nil, nil, sessionlaunch.ErrHeld
	}
	checkState := func(ctx context.Context) error {
		fresh, err := observe(ctx)
		if err != nil || !matches(fresh) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	pinned := snajpagentPinnedHistory{bound: history.Watermark(cut), snapshot: journal, state: pin.State,
		authDirectory: pin.State.AuthDirectory, idlePin: pin.Idle, activePin: pin.Active, active: pin.Active != nil,
		recheck: checkState}
	readWitness := func(ctx context.Context) (snajpagentPublicHistoryWitness, error) {
		return s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, nil, snajpagentPublicObjectiveStartup)
	}
	witness, err := readWitness(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	selected := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	opened, err := s.openSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, selected)
	if err != nil {
		return "", nil, nil, err
	}
	closeProof = func() {
		opened.close()
		pin.Close()
	}
	inputs, inputSHA, err := readSnajpagentPublicInputs(ctx, lead, pinned.bound, opened.store, nil)
	if err != nil {
		return "", nil, nil, err
	}
	opened.admission.InputSHA256 = inputSHA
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
	value, err := grant.helpers.ReadPublicGoalObjective(ctx, opened.admission, pin, read.native, row)
	if err != nil {
		return "", nil, nil, err
	}
	if err := check(ctx); err != nil {
		return "", nil, nil, err
	}
	keep = true
	return value, check, closeProof, nil
}
