package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
)

const snajpagentQueueSequencesHeader = "X-Workspace-Queue-Sequences"

func (s *Server) snajpagentProtectedComposer() bool {
	installed, runtime := s.config.SnajpagentNew, s.snajpagentHistoryIssuer()
	return installed != nil && installed.ManagedSessionV1 && installed.CheckOperator != nil &&
		runtime != nil && runtime.services.protected.turns
}

type snajpagentQueueProjection struct {
	revision  uint64
	key       [32]byte
	grant     *snajpagentHistoryGrant
	target    stop.Target
	selection snajpagentFrontierSelection
	settled   string
	editable  bool
}

type snajpagentQueuedInput struct {
	row    backend.QueueEntry
	target sessionview.QueueTarget
}

// Project the rows and their creation sequences together. An edit changes
// the row's opaque mutation selector, while its creation sequence stays fixed.
func snajpagentQueueRows(entries []snajpagentQueuedInput) ([]backend.QueueEntry, string, error) {
	if len(entries) > history.MaxEntries {
		return nil, "", sessionlaunch.ErrHeld
	}
	rows := make([]backend.QueueEntry, len(entries))
	sequences := make([]string, len(entries))
	var previous uint64
	for i, entry := range entries {
		sequence := entry.target.QueueSeq
		if sequence <= previous || sequence > math.MaxInt64 {
			return nil, "", sessionlaunch.ErrHeld
		}
		rows[i] = entry.row
		sequences[i] = strconv.FormatUint(sequence, 10)
		previous = sequence
	}
	return rows, strings.Join(sequences, ","), nil
}

func (p snajpagentQueueProjection) entryID(target sessionview.QueueTarget) string {
	exact, err := json.Marshal(struct {
		Grant, Epoch, Receipt, Stop string
		Target                      stop.Target
		BindingRevision             uint64
		Selection                   snajpagentFrontierSelection
		Entry                       sessionview.QueueTarget
	}{
		Grant: p.grant.scope, Epoch: p.grant.audience.deletionEpoch, Receipt: p.grant.audience.receiptSHA256,
		Stop: p.settled, Target: p.target, Selection: p.selection, Entry: target, BindingRevision: p.revision,
	})
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, p.key[:])
	mac.Write([]byte("dev-workspace/snajpagent/queue-entry-v1\x00"))
	mac.Write(exact)
	return hex.EncodeToString(mac.Sum(nil))
}

// Read a complete bounded projection for the unpaginated shared list. A stale
// cut or overflow invalidates the response, including earlier good pages.
func (p snajpagentQueueProjection) read(ctx context.Context, client *sessionview.Client,
	firstCut sessionview.DirectWatermark,
) ([]snajpagentQueuedInput, error) {
	out := make([]snajpagentQueuedInput, 0)
	identities := make(map[string]bool)
	bytes := 3 // Array delimiters and the encoder's newline.
	var cursor *sessionview.QueueCursor
	for {
		page, err := client.ReadQueuePage(ctx, client.Identity(), cursor)
		if err != nil || firstCut != (sessionview.DirectWatermark{}) && page.Watermark != firstCut {
			return nil, errors.Join(sessionlaunch.ErrHeld, err)
		}
		for _, entry := range page.Entries {
			if len(out) == history.MaxEntries || identities[entry.QueueID] {
				return nil, sessionlaunch.ErrHeld
			}
			edit := p.editable && entry.Editable
			row := backend.QueueEntry{ID: p.entryID(entry.QueueTarget), Editable: &edit}
			if entry.Text != nil {
				row.Text = *entry.Text
			}
			raw, err := json.Marshal(row)
			if err != nil || row.ID == "" {
				return nil, sessionlaunch.ErrHeld
			}
			bytes += len(raw)
			if len(out) != 0 {
				bytes++ // Separator.
			}
			if bytes > history.MaxPageBytes {
				return nil, sessionlaunch.ErrHeld
			}
			out = append(out, snajpagentQueuedInput{row: row, target: entry.QueueTarget})
			identities[entry.QueueID] = true
		}
		if page.Next == nil {
			return out, nil
		}
		if len(out) == history.MaxEntries {
			return nil, sessionlaunch.ErrHeld
		}
		cursor = page.Next
	}
}

type snajpagentQueueView struct {
	id   backend.Identity
	read func(context.Context) ([]backend.QueueEntry, error)
}

func (v snajpagentQueueView) Verify(ctx context.Context, id backend.Identity) error {
	if id != v.id {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}
func (v snajpagentQueueView) ListQueue(ctx context.Context, id backend.Identity) ([]backend.QueueEntry, error) {
	if err := v.Verify(ctx, id); err != nil {
		return nil, err
	}
	return v.read(ctx)
}

func (s *Server) resolveSnajpagentQueueView(ctx context.Context, slug string) (conversation.BackendTarget, error) {
	operator := s.config.SnajpagentNew.CheckOperator
	op, err := s.openSnajpagentSnapshot(ctx, slug, operator)
	if err != nil {
		return conversation.BackendTarget{}, err
	}
	lead, services := op.lead, op.runtime.services.protected
	scope := op.grant.audience.receipt
	view := snajpagentQueueView{id: op.identity, read: func(_ context.Context) ([]backend.QueueEntry, error) {
		group, err := op.proveSnapshot(operator)
		if err != nil {
			return nil, err
		}
		readCtx, cancelRead := context.WithTimeout(op.ctx, time.Second)
		defer cancelRead()
		client, peer, err := s.connectSnajpagentProvedOwner(readCtx, lead.custody, group)
		if err != nil {
			return nil, err
		}
		defer client.Close()
		state, err := client.NextState(readCtx)
		if err != nil || !snajpagentStopExecution(lead.custody, state) {
			return nil, sessionlaunch.ErrHeld
		}
		selection, err := s.snajpagentComposerSelection(readCtx, lead, state)
		if err != nil {
			return nil, err
		}
		// Read visibility does not depend on fresh Send or a settled Stop.
		projection := snajpagentQueueProjection{key: op.runtime.key, grant: op.grant, target: op.target,
			selection: selection, revision: lead.binding.Revision}
		var settled stop.Settled
		var stopErr error
		if services.admitSend != nil && services.admitSend(readCtx, scope, lead.custody, selection) == nil {
			read := func(ctx context.Context) error { return errors.Join(peer(ctx), op.checkRead(ctx)) }
			settled, _, stopErr = s.readSnajpagentLiveSettledStop(readCtx, lead, op.target, group, state, read)
			projection.editable = stopErr == nil
		} else {
			settled, stopErr = (stop.Store{Root: scope.UserStateRoot}).ReadSettled(op.target)
		}
		projection.settled = settled.OperationID
		if stopErr != nil {
			projection.settled = "unsettled"
		}
		cut := sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
		entries, err := projection.read(readCtx, client, cut)
		if err != nil || operator(readCtx) != nil {
			return nil, sessionlaunch.ErrHeld
		}
		rows, sequences, err := snajpagentQueueRows(entries)
		if err != nil {
			return nil, err
		}
		if err := op.publish(readCtx, peer); err != nil {
			return nil, err
		}
		op.transport.checkPublication = operator
		if sequences != "" {
			op.transport.Header().Set(snajpagentQueueSequencesHeader, sequences)
		}
		return rows, nil
	}}
	return conversation.BackendTarget{
		Identity: op.identity, Operations: backend.Operations{Verify: view, QueueRead: view},
		Capabilities: conversation.Capabilities{QueueRead: true}, Release: op.release,
	}, nil
}
