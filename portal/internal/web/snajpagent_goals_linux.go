package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"strconv"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// The private caller binds the admitted recipient, audience and grant
// lifetime. It keeps publication authority beyond the reader's final check.
// Connect must return a fresh passive client and recheck for that exact peer.
type snajpagentGoalDirectory struct {
	identity backend.Identity
	ref      agentbackend.ConversationRef
	owner    sessionview.Identity
	audience string
	grant    string
	key      [sha256.Size]byte

	read               func(context.Context, backend.Identity) error
	connect            func(context.Context) (*sessionview.Client, func(context.Context) error, error)
	field              func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField) error
	publish            func(context.Context, backend.Identity) error
	guardObjective     func(func(context.Context) error)
	guardDetails       func(func(context.Context) error, func())
	step               *history.ReadStep
	stepContext        context.Context
	checkStepState     func(context.Context, snajpagentGoalRead) error
	openOptionalReader func(context.Context) (string, error)
	fallback           func(context.Context, snajpagentGoalRead, sessionview.GoalRow, backend.GoalDirectoryField, string) (snajpagentGoalFieldProof, error)
	fallbackDetails    snajpagentGoalDetailsFallback
	managed            bool
	checkOriginalIdle  bool
	write              func(context.Context, backend.Identity, sessionview.State, backend.GoalAction) error
}

var _ backend.GoalDirectoryReader = snajpagentGoalDirectory{}
var _ backend.GoalDirectoryObjectiveReader = snajpagentGoalDirectory{}
var _ backend.GoalDirectoryWriter = snajpagentGoalDirectory{}
var _ backend.Verifier = snajpagentGoalDirectory{}

var snajpagentGoalToken = base64.RawURLEncoding.Strict()

type snajpagentGoalRead struct {
	client *sessionview.Client
	check  func(context.Context) error
	native sessionview.GoalReadScope
	scope  backend.GoalDirectoryScope
	state  sessionview.State
}

type snajpagentGoalFieldProof struct {
	value *string
	check func(context.Context) error
	close func()
}

func (proof *snajpagentGoalFieldProof) release() {
	if proof.close != nil {
		proof.close()
		proof.close = nil
	}
}

func (d snajpagentGoalDirectory) Verify(ctx context.Context, id backend.Identity) error {
	if id != d.identity || d.read == nil || ctx.Err() != nil || d.read(ctx, id) != nil || ctx.Err() != nil {
		return backend.ErrGoalUnavailable
	}
	return nil
}

func (d snajpagentGoalDirectory) open(ctx context.Context, id backend.Identity) (snajpagentGoalRead, error) {
	var zero snajpagentGoalRead
	ref := d.ref
	if id != d.identity || id.BackendID != snajpagentNewBackend || id.BackendID != string(ref.Backend) ||
		id.ScopeKey == "" || id.Directory == "" || id.ConversationID != ref.NativeID || ref.NativeID != d.owner.SessionID ||
		id.Generation != d.owner.InstanceID || !snajpagentNativeID.MatchString(d.owner.SessionID) ||
		!snajpagentNativeID.MatchString(d.owner.InstanceID) || ref.Session.Workspace == "" || ref.Session.Slug == "" ||
		ref.Member == "" || !messageDigestPattern.MatchString(ref.Session.Incarnation) ||
		!messageDigestPattern.MatchString(ref.Incarnation) || d.key == ([sha256.Size]byte{}) ||
		d.audience == "" || d.grant == "" || d.read == nil || d.connect == nil || d.publish == nil {
		return zero, backend.ErrGoalUnavailable
	}
	if ctx.Err() != nil || d.read(ctx, id) != nil || ctx.Err() != nil {
		return zero, backend.ErrGoalUnavailable
	}
	client, peer, err := d.connect(ctx)
	keep := false
	if client != nil {
		defer func() {
			if !keep {
				_ = client.Close()
			}
		}()
	}
	if err != nil || client == nil || peer == nil || client.Identity() != d.owner {
		return zero, backend.ErrGoalUnavailable
	}
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || peer(ctx) != nil || d.read(ctx, id) != nil || ctx.Err() != nil {
			return backend.ErrGoalUnavailable
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	if !client.Supports(sessionview.GoalReadCapability) {
		return zero, backend.ErrGoalUnsupported
	}
	state, err := client.NextState(ctx)
	if err != nil || state.ActiveGoals.Owner != d.owner || state.GoalPolicy.Present() != d.managed {
		return zero, backend.ErrGoalUnavailable
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	revision := state.ActiveGoals.GoalSetRevision
	keep = true
	return snajpagentGoalRead{
		client: client, check: check, native: sessionview.GoalReadScope{Owner: d.owner, GoalSetRevision: revision, Policy: state.GoalPolicy},
		scope: d.observationAt(revision, state.GoalPolicy), state: state,
	}, nil
}

func (d snajpagentGoalDirectory) ReadGoalPage(ctx context.Context, id backend.Identity, cursor backend.GoalDirectoryContinuation) (backend.GoalDirectoryPage, error) {
	var zero backend.GoalDirectoryPage
	read, err := d.open(ctx, id)
	if err != nil {
		return zero, err
	}
	defer read.client.Close()

	page, _, err := d.readPage(ctx, read, cursor)
	if err != nil {
		return zero, err
	}
	if err := d.publishPage(ctx, id, read); err != nil {
		return zero, err
	}
	return page, nil
}

func (d snajpagentGoalDirectory) ReadGoalPageWithObjective(ctx context.Context, id backend.Identity,
) (backend.GoalDirectoryPage, *backend.GoalDirectorySelectedObjective, error) {
	var zero backend.GoalDirectoryPage
	if !d.managed || d.field == nil || d.guardObjective == nil {
		return zero, nil, backend.ErrGoalUnsupported
	}
	read, err := d.open(ctx, id)
	if err != nil {
		return zero, nil, err
	}
	defer read.client.Close()

	page, rows, err := d.readPage(ctx, read, "")
	if err != nil {
		return zero, nil, err
	}
	var objective *backend.GoalDirectorySelectedObjective
	if selected := page.AutomaticObjectiveID(); selected != "" {
		for _, row := range rows {
			if row.ID != selected {
				continue
			}
			const field = backend.GoalDirectoryObjective
			value, err := d.readAdmittedGoalField(ctx, id, read, selected, field, &row)
			if err != nil {
				return zero, nil, err
			}
			d.guardObjective(func(ctx context.Context) error {
				return d.field(ctx, id, read.scope, selected, field)
			})
			objective = &backend.GoalDirectorySelectedObjective{Scope: read.scope, ID: selected, Value: value}
			break
		}
		if objective == nil {
			return zero, nil, backend.ErrGoalUnavailable
		}
	}
	if err := d.publishPage(ctx, id, read); err != nil {
		return zero, nil, err
	}
	return page, objective, nil
}

func (d snajpagentGoalDirectory) publishPage(ctx context.Context, id backend.Identity, read snajpagentGoalRead) error {
	if err := read.check(ctx); err != nil {
		return err
	}
	if err := d.publish(ctx, id); err != nil {
		return backend.ErrGoalUnavailable
	}
	return nil
}

func (d snajpagentGoalDirectory) readPage(ctx context.Context, read snajpagentGoalRead, cursor backend.GoalDirectoryContinuation,
) (backend.GoalDirectoryPage, []sessionview.GoalRow, error) {
	var zero backend.GoalDirectoryPage
	var err error
	var after *string
	if cursor != "" {
		cut, err := d.cut(read.scope, cursor)
		if err != nil {
			return zero, nil, err
		}
		after = &cut
	}
	var native sessionview.GoalPage
	if d.managed {
		native, err = read.client.ReadGoalAccountingPage(ctx, read.native, after)
	} else {
		native, err = read.client.ReadGoalPage(ctx, read.native, after)
	}
	if err != nil {
		if check := read.check(ctx); check != nil {
			return zero, nil, check
		}
		return zero, nil, snajpagentGoalReadError(err)
	}
	if len(native.Goals) == 0 && after != nil {
		return zero, nil, backend.ErrGoalUnavailable
	}
	page := backend.GoalDirectoryPage{Scope: read.scope, Goals: make([]backend.GoalDirectoryEntry, len(native.Goals))}
	for i, row := range native.Goals {
		page.Goals[i] = backend.GoalDirectoryEntry{
			ID: row.ID, Status: backend.GoalDirectoryStatus(row.Status), Revision: int64(row.Revision),
			Locked: row.Locked, Turns: int64(row.Turns), Parent: row.Parent, ReplacedBy: row.ReplacedBy,
		}
		if row.Accounting != nil {
			page.Goals[i].Accounting = &backend.GoalDirectoryAccounting{
				TokenBudget: row.Accounting.TokenBudget, TokensUsed: row.Accounting.TokensUsed,
				ActiveMS: row.Accounting.ActiveMS,
			}
		}
	}
	if native.Next != nil {
		next := d.continuation(read.scope, *native.Next)
		page.Next = &next
	}
	if !page.Valid() {
		return zero, nil, backend.ErrGoalUnavailable
	}
	return page, native.Goals, nil
}

func (d snajpagentGoalDirectory) ReadGoalField(ctx context.Context, id backend.Identity, scope backend.GoalDirectoryScope,
	goal string, field backend.GoalDirectoryField) (*string, error) {
	if d.field == nil || !snajpagentNativeID.MatchString(goal) {
		return nil, backend.ErrGoalUnavailable
	}
	switch field {
	case backend.GoalDirectoryObjective, backend.GoalDirectoryBlocker, backend.GoalDirectoryWaitFor:
	default:
		return nil, backend.ErrGoalUnavailable
	}
	if d.step != nil {
		ctx = d.stepContext
	}
	read, err := d.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer read.client.Close()
	if !hmac.Equal([]byte(scope), []byte(read.scope)) {
		return nil, backend.ErrGoalStale
	}
	value, err := d.readAdmittedGoalField(ctx, id, read, goal, field, nil)
	var progress *backend.ReadProgress
	if err != nil && !errors.As(err, &progress) {
		return nil, err
	}
	if d.step != nil {
		d.guardObjective(func(ctx context.Context) error {
			if err := d.field(ctx, id, read.scope, goal, field); err != nil {
				return err
			}
			return d.checkStepState(ctx, read)
		})
	}
	if err := d.publish(ctx, id); err != nil {
		return nil, backend.ErrGoalUnavailable
	}
	return value, err
}

func (d snajpagentGoalDirectory) readAdmittedGoalField(ctx context.Context, id backend.Identity, read snajpagentGoalRead,
	goal string, field backend.GoalDirectoryField, row *sessionview.GoalRow,
) (*string, error) {
	permit := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return backend.ErrGoalUnavailable
		}
		if err := d.field(ctx, id, read.scope, goal, field); err != nil {
			if row != nil && ctx.Err() == nil {
				return backend.ErrGoalFieldDenied
			}
			return backend.ErrGoalUnavailable
		}
		return read.check(ctx)
	}
	if err := permit(ctx); err != nil {
		return nil, err
	}
	proof, err := d.readGoalField(ctx, read, goal, field, row, permit)
	defer proof.release()
	if check := permit(ctx); check != nil {
		return nil, check
	}
	if err != nil {
		return nil, err
	}
	return proof.value, nil
}

func (d snajpagentGoalDirectory) readGoalField(ctx context.Context, read snajpagentGoalRead,
	goal string, field backend.GoalDirectoryField, row *sessionview.GoalRow, permit func(context.Context) error,
) (snajpagentGoalFieldProof, error) {
	value, err := read.client.ReadGoalField(ctx, read.native, goal, sessionview.GoalField(field))
	proof := snajpagentGoalFieldProof{value: value}
	if d.step != nil && d.step.Lane() != 0 && err != sessionview.ErrGoalUnavailable {
		if err != nil {
			return snajpagentGoalFieldProof{}, snajpagentGoalReadError(err)
		}
		return snajpagentGoalFieldProof{}, backend.ErrGoalStale
	}
	if err == sessionview.ErrGoalUnavailable && d.managed && d.fallback != nil {
		if field != backend.GoalDirectoryObjective && d.openOptionalReader == nil {
			return snajpagentGoalFieldProof{}, backend.ErrGoalUnavailable
		}
		if err := permit(ctx); err != nil {
			return snajpagentGoalFieldProof{}, err
		}
		var reader string
		if field != backend.GoalDirectoryObjective {
			reader, err = d.openOptionalReader(ctx)
			if err != nil || reader == "" {
				return snajpagentGoalFieldProof{}, backend.ErrGoalUnavailable
			}
		}
		if row == nil {
			resolved, rowErr := read.accountingRow(ctx, goal)
			if rowErr != nil {
				return snajpagentGoalFieldProof{}, snajpagentGoalReadError(rowErr)
			}
			row = &resolved
		}
		if row.ID != goal || field != backend.GoalDirectoryObjective && row.Status != sessionview.GoalBlocked {
			return snajpagentGoalFieldProof{}, backend.ErrGoalUnavailable
		}
		proof, err = d.fallback(ctx, read, *row, field, reader)
	}
	var progress *backend.ReadProgress
	if d.step != nil {
		if errors.As(err, &progress) {
			return proof, progress
		}
		if errors.Is(err, backend.ErrGoalStale) {
			return proof, backend.ErrGoalStale
		}
	}
	if err != nil || !field.Valid(proof.value) {
		proof.release()
		return snajpagentGoalFieldProof{}, snajpagentGoalReadError(err)
	}
	return proof, nil
}

func (read snajpagentGoalRead) accountingRow(ctx context.Context, id string) (sessionview.GoalRow, error) {
	var after *string
	seen := make(map[string]bool)
	for {
		page, err := read.client.ReadGoalAccountingPage(ctx, read.native, after)
		if err != nil {
			return sessionview.GoalRow{}, err
		}
		for _, row := range page.Goals {
			if row.ID == id {
				return row, nil
			}
		}
		if page.Next == nil {
			return sessionview.GoalRow{}, sessionview.ErrGoalMissing
		}
		if seen[*page.Next] {
			return sessionview.GoalRow{}, sessionview.ErrGoalUnavailable
		}
		seen[*page.Next] = true
		after = page.Next
	}
}

func snajpagentGoalReadError(err error) error {
	switch {
	case errors.Is(err, sessionview.ErrGoalConflict):
		return backend.ErrGoalStale
	case errors.Is(err, sessionview.ErrGoalMissing):
		return backend.ErrGoalMissing
	case errors.Is(err, sessionview.ErrUnsupported):
		return backend.ErrGoalUnsupported
	default:
		return backend.ErrGoalUnavailable
	}
}

func (d snajpagentGoalDirectory) observation(revision uint64) backend.GoalDirectoryScope {
	return d.observationAt(revision, sessionview.ManagedGoalPolicy{})
}

func (d snajpagentGoalDirectory) observationAt(revision uint64, policy sessionview.ManagedGoalPolicy) backend.GoalDirectoryScope {
	id, ref := d.identity, d.ref
	values := []string{id.BackendID, id.ScopeKey, id.ConversationID, id.Directory, id.Generation,
		ref.Session.Workspace, ref.Session.Slug, ref.Session.Incarnation, ref.Member, ref.Incarnation,
		d.audience, d.grant, d.owner.SessionID, d.owner.InstanceID, strconv.FormatUint(revision, 10)}
	if policy.Present() {
		values = append(values, strconv.FormatUint(policy.Generation, 10), string(policy.Phase), strconv.FormatBool(policy.Enabled))
	}
	sum := d.mac("snajpagent-goal-directory-v1", values...)
	return backend.GoalDirectoryScope(snajpagentGoalToken.EncodeToString(sum))
}

func (d snajpagentGoalDirectory) continuation(scope backend.GoalDirectoryScope, cut string) backend.GoalDirectoryContinuation {
	sum := d.mac("snajpagent-goal-cut-v1", string(scope), cut)
	return backend.GoalDirectoryContinuation(snajpagentGoalToken.EncodeToString(append([]byte(cut), sum...)))
}

func (d snajpagentGoalDirectory) cut(scope backend.GoalDirectoryScope, cursor backend.GoalDirectoryContinuation) (string, error) {
	const cutBytes = 32
	if len(cursor) != snajpagentGoalToken.EncodedLen(cutBytes+sha256.Size) {
		return "", backend.ErrGoalStale
	}
	value, err := snajpagentGoalToken.DecodeString(string(cursor))
	if err != nil || len(value) != cutBytes+sha256.Size {
		return "", backend.ErrGoalStale
	}
	cut := string(value[:cutBytes])
	if !snajpagentNativeID.MatchString(cut) ||
		!hmac.Equal(value[cutBytes:], d.mac("snajpagent-goal-cut-v1", string(scope), cut)) {
		return "", backend.ErrGoalStale
	}
	return cut, nil
}

func (d snajpagentGoalDirectory) mac(domain string, values ...string) []byte {
	digest := hmac.New(sha256.New, d.key[:])
	_, _ = io.WriteString(digest, domain)
	var size [8]byte
	for _, value := range values {
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		_, _ = digest.Write(size[:])
		_, _ = io.WriteString(digest, value)
	}
	return digest.Sum(nil)
}
