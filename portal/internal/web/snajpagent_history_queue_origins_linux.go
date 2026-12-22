package web

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const snajpagentHistoryQueueOriginsHeader = "X-Workspace-History-Queue-Origins"

func (s *Server) snajpagentHistoryQueueOrigins(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	continuity sessionlaunch.WriterContinuity, pinned snajpagentPinnedHistory, page *backend.TranscriptPage,
) string {
	if len(page.Entries) > history.MaxEntries || grant.audience.archived ||
		grant.audience.handle.Conversation.Member != "lead" || !s.snajpagentProtectedComposer() {
		return ""
	}
	candidates := make(map[uint64]uint64)
	for _, entry := range page.Entries {
		if entry.Kind != "userMessage" || (entry.TurnStatus != "completed" && entry.TurnStatus != "interrupted") {
			continue
		}
		raw, event := strings.CutPrefix(entry.ItemID, "event/")
		decimal, edit := strings.CutSuffix(raw, "/future_turn_edited")
		if !event || !edit {
			continue
		}
		seq, err := strconv.ParseUint(decimal, 10, 63)
		if err != nil || seq == 0 || seq > pinned.bound.Sequence || strconv.FormatUint(seq, 10) != decimal {
			return ""
		}
		if _, duplicate := candidates[seq]; duplicate {
			return ""
		}
		candidates[seq] = 0
	}
	if len(candidates) == 0 || !continuity.Through(pinned.snapshot) {
		return ""
	}

	// Optional metadata must not delay an independently valid History page.
	// Keep the same bounded receipt-read window used for the ordinary offer.
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if s.config.SnajpagentNew.CheckOperator(wait) != nil {
		return ""
	}
	store, err := s.openSnajpagentDisplayStore(wait, grant)
	if err != nil {
		return ""
	}
	ref := grant.audience.handle.Conversation
	creations := make(map[uint64]bool)
	err = store.ReadComposer(wait, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		seq := row.InputProof.Sequence
		previous, needed := candidates[seq]
		if !needed || row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation {
			return true
		}
		origin := snajpagentQueueOriginFromEdit(lead, continuity, pinned.bound, row)
		if origin == 0 || previous != 0 || creations[origin] {
			return false
		}
		candidates[seq] = origin
		creations[origin] = true
		return true
	})
	closeErr := store.Close(context.WithoutCancel(wait))
	if err != nil || closeErr != nil || wait.Err() != nil {
		return ""
	}

	var value strings.Builder
	for _, edit := range slices.Sorted(maps.Keys(candidates)) {
		creation := candidates[edit]
		if creation == 0 {
			continue
		}
		if value.Len() != 0 {
			value.WriteByte(',')
		}
		value.WriteString(strconv.FormatUint(edit, 10))
		value.WriteByte(':')
		value.WriteString(strconv.FormatUint(creation, 10))
	}
	return value.String()
}

func snajpagentQueueOriginFromEdit(lead *snajpagentHistoryLead, continuity sessionlaunch.WriterContinuity,
	bound history.Watermark, row inputdelivery.ManagedAttempt,
) uint64 {
	ref := lead.audience.handle.Conversation
	intent, claim, proof := row.Intent, row.Claim, row.InputProof
	if row.Key.Kind != inputdelivery.ManagedComposer || row.Key.Session != ref.Session ||
		row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation ||
		claim == nil || claim.SessionID != ref.NativeID || !row.InputIssued || row.Retired ||
		intent.ComposerAction != inputdelivery.ComposerEdit || intent.BindingRevision != lead.originalBinding.Revision ||
		proof.State != inputdelivery.ManagedProofAccepted || proof.Event != "future_turn_edited" ||
		proof.Sequence <= intent.Frontier.Sequence || intent.Frontier.End >= bound.End {
		return 0
	}
	issuer, ok := continuity.ClaimedBy(claim.SessionID, claim.InstanceID)
	if !ok || !snajpagentLeadBindingPrefix(issuer.Binding, lead.originalBinding, ref) ||
		!issuer.Contains(proof.Sequence, bound.Sequence) || !issuer.ContainsFrontier(sessionview.DirectWatermark(intent.Frontier)) {
		return 0
	}
	var detail snajpagentComposerDetail
	if json.Unmarshal(intent.Detail, &detail) != nil || detail.Schema != 1 || detail.Queue == nil ||
		detail.Queue.TextSeq > intent.Frontier.Sequence ||
		detail.ReceiptID != lead.receipt.ReceiptID || detail.ReceiptSHA256 != lead.audience.receiptSHA256 ||
		detail.Boot != issuer.Owner.BootID || detail.PID != issuer.Owner.PID || detail.Start != issuer.Owner.StartTicks ||
		!detail.Settings.valid() || (detail.StopOperation != "" && !snajpagentNativeID.MatchString(detail.StopOperation)) {
		return 0
	}
	canonical, err := json.Marshal(detail)
	if err != nil || !bytes.Equal(canonical, intent.Detail) {
		return 0
	}
	target, err := sessionview.NewQueueMutationRequest(sessionview.Identity{SessionID: claim.SessionID, InstanceID: claim.InstanceID},
		claim.RequestID, intent.ControllerGeneration, sessionview.QueueEdit, *detail.Queue, intent.Wire)
	if err != nil {
		return 0
	}
	receipt := sessionview.QueueMutationReceipt{Request: target, Scoped: true, Status: sessionview.Committed,
		Sequence: proof.Sequence, Event: proof.Event}
	if !receipt.ScopedFor(target) {
		return 0
	}
	expected, err := snajpagentComposerProof(row, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
		RequestID: target.RequestID, Status: receipt.Status, Sequence: receipt.Sequence, Event: receipt.Event,
	}})
	if err != nil || !reflect.DeepEqual(expected, proof) {
		return 0
	}
	return target.Target.QueueSeq
}

func bindSnajpagentHistoryQueueOrigins(transport *snajpagentHistoryTransport, value string, operator func(context.Context) error) {
	transport.Header().Set(snajpagentHistoryQueueOriginsHeader, value)
	previous := transport.checkPublication
	transport.checkPublication = func(ctx context.Context) error {
		if previous != nil {
			if err := previous(ctx); err != nil {
				transport.Header().Del(snajpagentHistoryQueueOriginsHeader)
				return err
			}
		}
		if transport.status != http.StatusOK {
			return ctx.Err()
		}
		if value != "" && operator(ctx) != nil {
			transport.Header().Del(snajpagentHistoryQueueOriginsHeader)
			value = ""
			if transport.wrote {
				return sessionlaunch.ErrHeld
			}
		}
		return ctx.Err()
	}
}
