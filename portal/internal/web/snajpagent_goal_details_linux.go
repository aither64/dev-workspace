//go:build linux

package web

import (
	"context"
	"errors"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentGoalFieldSelection struct {
	row   sessionview.GoalRow
	field backend.GoalDirectoryField
}

type snajpagentGoalDetailsProof struct {
	values []*string
	check  func(context.Context) error
	close  func()
}

type snajpagentGoalDetailsFallback func(context.Context, snajpagentGoalRead, []snajpagentGoalFieldSelection) (snajpagentGoalDetailsProof, error)

var _ backend.GoalDirectoryDetailsReader = snajpagentGoalDirectory{}

func (d snajpagentGoalDirectory) ReadGoalPageWithDetails(ctx context.Context, id backend.Identity,
) (backend.GoalDirectoryPage, []backend.GoalDirectoryFieldValue, error) {
	var zero backend.GoalDirectoryPage
	if !d.managed || d.step == nil || d.field == nil || d.fallbackDetails == nil || d.guardDetails == nil {
		return zero, nil, backend.ErrGoalUnsupported
	}
	ctx = d.stepContext
	read, err := d.open(ctx, id)
	if err != nil {
		return zero, nil, err
	}
	defer read.client.Close()
	page, rows, err := d.readPage(ctx, read, "")
	if err != nil {
		return zero, nil, err
	}
	wanted := page.AutomaticDetailsSelection()
	selections := make([]snajpagentGoalFieldSelection, 0, len(wanted))
	for _, field := range wanted {
		index := slices.IndexFunc(rows, func(row sessionview.GoalRow) bool { return row.ID == field.ID })
		if index < 0 || field.Field != backend.GoalDirectoryObjective && rows[index].Status != sessionview.GoalBlocked {
			return zero, nil, backend.ErrGoalUnavailable
		}
		selections = append(selections, snajpagentGoalFieldSelection{row: rows[index], field: field.Field})
	}
	if len(selections) == 0 {
		if d.step.Lane() != 0 {
			return zero, nil, backend.ErrGoalStale
		}
		return page, nil, d.publishPage(ctx, id, read)
	}
	rights := func(ctx context.Context) error {
		for _, selection := range selections {
			if d.field(ctx, id, read.scope, selection.row.ID, selection.field) != nil {
				return backend.ErrGoalFieldDenied
			}
		}
		return ctx.Err()
	}
	direct := func(ctx context.Context, selection snajpagentGoalFieldSelection) (*string, error) {
		if err := d.field(ctx, id, read.scope, selection.row.ID, selection.field); err != nil {
			return nil, backend.ErrGoalFieldDenied
		}
		return read.client.ReadGoalField(ctx, read.native, selection.row.ID, sessionview.GoalField(selection.field))
	}
	values, proof, err := readSnajpagentGoalDetails(ctx, selections, direct, func(ctx context.Context,
		fallback []snajpagentGoalFieldSelection,
	) (snajpagentGoalDetailsProof, error) {
		if err := rights(ctx); err != nil {
			return snajpagentGoalDetailsProof{}, err
		}
		if err := read.check(ctx); err != nil {
			return snajpagentGoalDetailsProof{}, err
		}
		return d.fallbackDetails(ctx, read, fallback)
	})
	keep := false
	defer func() {
		if !keep && proof.close != nil {
			proof.close()
		}
	}()
	var advance *backend.ReadProgress
	if err != nil && !errors.As(err, &advance) {
		return zero, nil, err
	}
	if d.step.Lane() != 0 && proof.check == nil {
		return zero, nil, backend.ErrGoalStale
	}
	check := func(ctx context.Context) error {
		if err := rights(ctx); err != nil {
			return err
		}
		if proof.check != nil {
			return proof.check(ctx)
		}
		return d.checkStepState(ctx, read)
	}
	if err := check(ctx); err != nil {
		return zero, nil, err
	}
	// Both the terminal payload and a step response carry the current grant
	// and all field rights through the transport's final checks.
	d.guardDetails(check, proof.close)
	keep = true
	if err := d.publishPage(ctx, id, read); err != nil {
		return zero, nil, err
	}
	if advance != nil {
		return zero, nil, advance
	}
	fields := make([]backend.GoalDirectoryFieldValue, len(wanted))
	for i, selection := range wanted {
		fields[i] = backend.GoalDirectoryFieldValue{
			Scope: read.scope, GoalDirectoryFieldSelection: selection, Value: values[i],
		}
	}
	return page, fields, nil
}

// Each exact SV/1 refusal joins the same ordered passive reduction. Re-read
// every directly supplied literal on the same connection before publication.
func readSnajpagentGoalDetails(ctx context.Context, fields []snajpagentGoalFieldSelection,
	direct func(context.Context, snajpagentGoalFieldSelection) (*string, error),
	fallback func(context.Context, []snajpagentGoalFieldSelection) (snajpagentGoalDetailsProof, error),
) ([]*string, snajpagentGoalDetailsProof, error) {
	var proof snajpagentGoalDetailsProof
	values := make([]*string, len(fields))
	var missing []snajpagentGoalFieldSelection
	var pending, directFields []int
	for i, selection := range fields {
		value, err := direct(ctx, selection)
		switch {
		case err == sessionview.ErrGoalUnavailable:
			missing = append(missing, selection)
			pending = append(pending, i)
		case errors.Is(err, backend.ErrGoalFieldDenied):
			return nil, proof, backend.ErrGoalFieldDenied
		case err != nil:
			return nil, proof, snajpagentGoalReadError(err)
		case !selection.field.Valid(value):
			return nil, proof, backend.ErrGoalUnavailable
		default:
			directFields = append(directFields, i)
			values[i] = value
		}
	}
	if len(missing) != 0 {
		var err error
		proof, err = fallback(ctx, missing)
		if err != nil {
			return nil, proof, err
		}
		if len(proof.values) != len(pending) {
			return nil, proof, backend.ErrGoalUnavailable
		}
		for i, index := range pending {
			value := proof.values[i]
			if !fields[index].field.Valid(value) || value == nil && fields[index].field != backend.GoalDirectoryWaitFor {
				return nil, proof, backend.ErrGoalUnavailable
			}
			values[index] = value
		}
	}
	for _, index := range directFields {
		value, err := direct(ctx, fields[index])
		if errors.Is(err, backend.ErrGoalFieldDenied) {
			return nil, proof, backend.ErrGoalFieldDenied
		}
		if err != nil {
			return nil, proof, snajpagentGoalReadError(err)
		}
		before := values[index]
		if (before == nil) != (value == nil) || before != nil && *before != *value {
			return nil, proof, backend.ErrGoalStale
		}
	}
	return values, proof, nil
}
