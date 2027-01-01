package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const snajpagentOrdinarySendHeader = "X-Workspace-Ordinary-Send"

type snajpagentOrdinaryFailedDirect = history.PublicFailedDirectInput

// Keep the ordinary choice outside the Direct signing domain while retaining
// all of the existing selected idle frontier's commitments.
func snajpagentOrdinarySendFrontier(key [32]byte, directFrontier string) string {
	if !messageDigestPattern.MatchString(directFrontier) {
		return ""
	}
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("dev-workspace/snajpagent/ordinary-send-v1\x00"))
	_, _ = mac.Write([]byte(directFrontier))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) proveSnajpagentOrdinaryTerminal(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, store *inputdelivery.ManagedStore, input snajpagentOrdinaryFailedDirect,
) error {
	return s.proveSnajpagentPublicIdleCut(ctx, grant, lead, pinned, store, &input, nil)
}

func (s *Server) proveSnajpagentPublicIdleCut(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, store *inputdelivery.ManagedStore, input *snajpagentOrdinaryFailedDirect,
	verify func(history.PublicDisplayAdmission) error,
) error {
	installed := s.config.SnajpagentNew
	if grant == nil || grant.audience != lead.audience || installed == nil || installed.CheckOperator == nil ||
		installed.CheckOperator(ctx) != nil || pinned.idlePin == nil || pinned.active ||
		pinned.state.Active || pinned.recheck == nil || s.snajpagentHistory.services.protected.openReader == nil {
		return sessionlaunch.ErrHeld
	}
	openReader := s.snajpagentHistory.services.protected.openReader
	executable := pinned.snapshot.Executable
	reader, err := openReader(ctx, executable)
	if err != nil || reader == "" {
		return sessionlaunch.ErrHeld
	}
	if input != nil {
		if installed.FailedDirectReaderMode == nil {
			return sessionlaunch.ErrHeld
		}
		mode := installed.FailedDirectReaderMode(executable, reader)
		if mode != history.FailedDirectLegacy && mode != history.FailedDirectBound {
			return sessionlaunch.ErrHeld
		}
		verify = func(admission history.PublicDisplayAdmission) error {
			return grant.helpers.VerifyPublicFailedDirect(ctx, admission, *input, mode)
		}
	}
	selected := grant.publicReader.Load()
	if selected == snajpagentStrictHistorySelection {
		selected = nil
	}
	witness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, selected)
	candidate := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	if err != nil || selected != nil && *selected != candidate {
		return sessionlaunch.ErrHeld
	}
	proof, err := s.prepareSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, candidate, false)
	if err != nil {
		return err
	}
	attached := make(map[uint64]inputdelivery.ManagedAttempt)
	inputs, digest, err := readSnajpagentPublicInputsWithFiles(ctx, lead, pinned.bound, store, nil, attached, false)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	if input != nil {
		prior, ok := inputs[input.Sequence]
		if !ok || !prior.matchesFailedDirect(lead.custody.Owner.SessionID, *input) {
			return sessionlaunch.ErrHeld
		}
	}
	files, err := s.openSnajpagentPublicAttachments(ctx, grant, lead, store, inputs, attached)
	if err != nil {
		return err
	}
	proof.admission.InputSHA256, proof.admission.PrivateInputs = digest, files.setup
	if input == nil { // The passive timer caller is separate from failed-Direct proof.
		proof.admission.ManagedPlain = s.snajpagentPublicManagedPlain(lead, candidate.executable, inputs)
	}
	if err := verify(proof.admission); err != nil {
		return err
	}
	afterWitness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, &candidate)
	afterReader, readerErr := openReader(ctx, executable)
	if err != nil || afterWitness != witness || readerErr != nil || afterReader != reader || !proof.files.unchanged() ||
		(files.check != nil && files.check(ctx) != nil) || pinned.recheck(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

func (prior snajpagentPublicInput) matchesFailedDirect(sessionID string, input snajpagentOrdinaryFailedDirect) bool {
	return input.RequestID != "" && input.InstanceID != "" &&
		prior.claim == (inputdelivery.ManagedClaim{SessionID: sessionID, InstanceID: input.InstanceID, RequestID: input.RequestID}) &&
		history.Watermark(prior.predecessor) == input.Predecessor && prior.textSHA256 == input.WireSHA256 &&
		prior.steerTurn == "" && prior.privateSHA256 == "" && !prior.ordinary
}

// A successful close for the latest turn rules out ordinary failure recovery
// at this cut. A public final or a completed response alone can predate a
// failure. Join both to the current native timing before excluding the offer.
func snajpagentOrdinaryHistoryCompleted(pinned snajpagentPinnedHistory, state sessionview.State,
	timing *snajpagentHistoryTiming, page *backend.TranscriptPage,
) bool {
	bound := history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}
	if state.Active || pinned.active || timing == nil || timing.owner != pinned.snapshot.Owner ||
		timing.bound != pinned.bound || timing.bound != bound ||
		timing.turn.TurnID == "" || timing.turn.CompletedAtMS <= 0 {
		return false
	}
	if response, _, ok := strings.Cut(timing.displayFinalID, "/"); ok && response != "" &&
		response == state.LastCompleted.Response && timing.turn.TurnID == state.LastCompleted.Turn {
		return true
	}
	for _, row := range page.Entries {
		if row.TurnID == timing.turn.TurnID && row.TurnStatus == "completed" {
			return true
		}
	}
	return false
}

// Only the retained lead Newest path calls this after its normal Send admission.
// A failed optional observation leaves the existing Direct projection usable.
func (s *Server) snajpagentOrdinaryHistoryOffer(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, frontier string, state sessionview.State,
	timing *snajpagentHistoryTiming, page *backend.TranscriptPage,
) string {
	if frontier == "" || !grant.audience.lookupSend || !s.snajpagentOrdinarySendScope(lead) ||
		snajpagentOrdinaryHistoryCompleted(pinned, state, timing, page) {
		return ""
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	store, err := s.openSnajpagentDisplayStore(wait, grant)
	if err != nil {
		return ""
	}
	defer store.Close(context.WithoutCancel(ctx))
	admission, err := readSnajpagentOrdinaryAdmission(wait, lead, store, pinned.bound)
	if err != nil || s.proveSnajpagentOrdinaryTerminal(wait, grant, lead, pinned, store, admission.ProofInput) != nil {
		return ""
	}
	return snajpagentOrdinarySendFrontier(s.snajpagentHistory.key, frontier)
}

func bindSnajpagentOrdinaryHistoryOffer(transport *snajpagentHistoryTransport, frontier string, check func(context.Context) error) {
	transport.Header().Set(snajpagentSendFrontierHeader, frontier)
	transport.Header().Set(snajpagentOrdinarySendHeader, "1")
	previousCheck := transport.checkPublication
	transport.checkPublication = func(ctx context.Context) error {
		scopeLost := previousCheck != nil && previousCheck(ctx) != nil
		if frontier != "" && (scopeLost || check(ctx) != nil) {
			if transport.wrote {
				return sessionlaunch.ErrHeld
			}
			frontier = ""
			transport.Header().Del(snajpagentSendFrontierHeader)
			transport.Header().Del(snajpagentOrdinarySendHeader)
		}
		if scopeLost {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
}

// Read only the saved native Submit outcome. Unlike a Direct receipt it has
// no echoed predecessor or wire. The private page independently verifies them
// from the pinned journal against the plain input inventory before projection.
func snajpagentPublicOrdinaryReceipt(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (sessionview.Receipt, bool, error) {
	receipt, ordinary, err := snajpagentSavedOrdinaryReceipt(row)
	if err != nil || !ordinary {
		return receipt, ordinary, err
	}
	ref := lead.audience.handle.Conversation
	owner, ok := lead.publicInputOwner(row)
	var detail snajpagentDirectIntentDetail
	if !ok || row.Retired || row.Claim == nil || row.Key.Session != ref.Session || row.Key.Member != ref.Member ||
		row.Key.Conversation != ref.Incarnation || row.Intent.Incarnation != ref.Incarnation || row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
		row.Intent.BindingRevision != lead.originalBinding.Revision || json.Unmarshal(row.Intent.Detail, &detail) != nil ||
		detail.ReceiptID != lead.receipt.ReceiptID || detail.ReceiptSHA256 != lead.audience.receiptSHA256 ||
		detail.Boot != owner.BootID || detail.PID != owner.PID || detail.Start != owner.StartTicks {
		return sessionview.Receipt{}, true, sessionlaunch.ErrHeld
	}
	return receipt, true, nil
}

func snajpagentPublicOrdinaryInput(row inputdelivery.ManagedAttempt) snajpagentPublicInput {
	return snajpagentPublicInput{claim: *row.Claim, predecessor: row.Intent.Frontier,
		textSHA256: row.Intent.TextSHA256, ordinary: true}
}

// Compute the earliest affected frontier before collecting the complete input
// and file inventory. The receipt proves delivery independently of History.
type snajpagentOrdinaryHistoryLimit struct {
	bound   history.Watermark
	pending bool
}

// A clipped display does not inspect the live suffix. Fence unresolved input
// at the live cut without using its receipts as transcript rows or looking up
// an outcome. Direct admission still independently checks the live owner.
func checkSnajpagentClippedHistorySend(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore,
) error {
	ref := lead.audience.handle.Conversation
	settled := func(row inputdelivery.ManagedAttempt) bool {
		if !row.InputIssued || row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation {
			return true
		}
		return snajpagentClippedHistorySettledInput(lead, bound, row)
	}
	if err := store.ReadDirect(ctx, ref.Session, settled); err != nil {
		return err
	}
	return store.ReadComposer(ctx, ref.Session, settled)
}

func snajpagentClippedHistorySettledInput(lead *snajpagentHistoryLead, bound history.Watermark, row inputdelivery.ManagedAttempt) bool {
	ref, owner := lead.audience.handle.Conversation, lead.custody.Owner
	frontier := history.Watermark(row.Intent.Frontier)
	if row.Claim == nil || row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
		row.Intent.Incarnation != ref.Incarnation || row.Intent.BindingRevision != lead.originalBinding.Revision ||
		frontier != bound && (frontier.Sequence >= bound.Sequence || frontier.End >= bound.End) {
		return false
	}
	switch row.InputProof.State {
	case inputdelivery.ManagedProofAccepted, inputdelivery.ManagedProofUnexpected, inputdelivery.ManagedProofRefused:
		return row.InputProof.Sequence <= bound.Sequence
	default:
		return false
	}
}

func readSnajpagentOrdinaryHistoryLimit(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore, recovery *snajpagentPublicInputRecovery,
) (snajpagentOrdinaryHistoryLimit, error) {
	limit := snajpagentOrdinaryHistoryLimit{bound: bound}
	ref := lead.audience.handle.Conversation
	origin, _, err := lead.custody.Origin()
	if err != nil {
		return limit, err
	}
	err = store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		frontier := history.Watermark(row.Intent.Frontier)
		if row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation || !row.InputIssued || frontier.Sequence > bound.Sequence {
			return true
		}
		receipt, ordinary, err := snajpagentPublicOrdinaryReceipt(lead, row)
		if err != nil || !ordinary {
			return err == nil
		}
		if frontier.Sequence < origin {
			return false
		}
		if frontier.Sequence == bound.Sequence {
			return frontier == bound // The inventory retains the existing Send fence here.
		}
		if frontier.End >= bound.End {
			return false
		}
		pending := receipt.Status == "" || receipt.Status == sessionview.Pending
		raced := receipt.Status == sessionview.Committed &&
			(receipt.Event != "input_received" || receipt.Sequence != frontier.Sequence+1)
		if !pending && !raced {
			return true
		}
		if frontier.Sequence == limit.bound.Sequence && frontier != limit.bound ||
			frontier.Sequence < limit.bound.Sequence && frontier.End >= limit.bound.End ||
			frontier.Sequence > limit.bound.Sequence && frontier.End <= limit.bound.End {
			return false
		}
		if frontier.Sequence < limit.bound.Sequence {
			limit.bound = frontier
		}
		limit.pending = limit.pending || pending
		return recovery.rememberOrdinary(row, 0, pending)
	})
	return limit, err
}
