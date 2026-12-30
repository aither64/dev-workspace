//go:build linux

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	snajpagentEarlierVersion      = "earlier-v1"
	snajpagentEarlierCursorPrefix = "earlier-v1_"
	snajpagentEarlierAcceptHeader = "X-Workspace-History-Accept"
	snajpagentEarlierBoundHeader  = "X-Workspace-History-Earlier-Bound"
)

type snajpagentEarlierHistoryKey struct{}

var errSnajpagentEarlierDiscoveryUnsupported = errors.New("earlier history discovery found no usable prefix")

func (s *Server) readSnajpagentEarlierHistory(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, id backend.Identity, writer, executable, group string, selected *snajpagentPublicHistoryReader,
	cursor backend.HistoryCursor, step *history.ReadStep, transport *snajpagentHistoryTransport, unlockPublication, closeStore *func(),
) (backend.TranscriptPage, bool, error) {
	var empty backend.TranscriptPage
	runtime, installed := s.snajpagentHistory, s.config.SnajpagentNew
	custody, audience := lead.custody, grant.audience
	worker, app := custody.Spec.Worker, custody.Spec.Descriptor.AppStorePath
	scope := audience.receipt
	if installed == nil || installed.CheckOperator == nil || installed.SupportsHistoryEarlier == nil ||
		!installed.SupportsHistoryEarlier(executable) || !installed.earlierHistoryWriter(app) || pinned.idlePin == nil ||
		pinned.active || pinned.state.Active || lead.fork != nil || lead.receipt.Request.WholeFork != nil ||
		!worker.ManagedResume.IsZero() || worker.PrimaryDaybreak ||
		!snajpagentFixedGatewayFallback(worker, lead.receipt) {
		return empty, false, nil
	}
	witness, err := s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, nil, snajpagentEarlierHistoryStartup)
	if err != nil || witness.startup.AuthRevisionSHA256 == "" || installed.CheckOperator(ctx) != nil {
		return empty, false, nil
	}
	candidate := snajpagentPublicHistoryReader{executable: executable, witness: witness}
	authDirectory := runtime.services.protected.authDirectory
	launch, err := readSnajpagentPublicLaunch(lead, writer, authDirectory)
	if err != nil {
		return empty, false, nil
	}
	named, err := sampleSnajpagentPublicLaunchFiles(launch, authDirectory, pinned.authDirectory)
	if err != nil {
		return empty, false, nil
	}
	login := named.login
	if !witness.startup.NamedAuthRevisionChanged(ownerlaunch.JournalFileID{Device: login.device, Inode: login.inode}, login.ctime) {
		return empty, false, nil
	}
	if selected != nil && selected != snajpagentStrictHistorySelection &&
		(selected.executable != executable || selected.witness.OwnerSHA256 != witness.OwnerSHA256 ||
			selected.witness.AuthRevisionSHA256 != witness.AuthRevisionSHA256 ||
			selected.witness.startup.AuthRevisionSHA256 != "" && selected.witness.startup != witness.startup) {
		return empty, true, sessionlaunch.ErrHeld
	}
	if s.verifySnajpagentPublicStartup(ctx, grant, lead, pinned, candidate) != nil {
		return empty, true, sessionlaunch.ErrHeld
	}
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		return empty, true, err
	}
	*closeStore = func() { _ = store.Close(context.WithoutCancel(ctx)) }
	census, err := readSnajpagentEarlierDeliveries(ctx, lead, pinned.bound, store)
	if err != nil {
		return empty, true, err
	}
	needsFrontierProof := census.frontier != (history.Watermark{})
	if needsFrontierProof && (installed.SupportsHistoryEarlierFrontier == nil ||
		!installed.SupportsHistoryEarlierFrontier(executable)) {
		return empty, true, sessionlaunch.ErrHeld
	}
	ref := audience.handle.Conversation
	proof, source, err := grant.helpers.EarlierTurnsSource(ctx, history.ProtectedAdmission{
		Conversation: ref, Pin: pinned.idlePin, PolicyRevision: grant.policyRevision,
		InitialSequence: custody.Input.Sequence, InitialID: custody.Input.RequestID,
	}, executable, census.digest, census.frontier)
	if err != nil {
		if !needsFrontierProof && errors.Is(err, history.ErrProtectedUnsupported) {
			(*closeStore)()
			*closeStore = nil
			return empty, true, errSnajpagentEarlierDiscoveryUnsupported
		}
		return empty, true, err
	}
	bound := proof.Bound()
	attached := make(map[uint64]inputdelivery.ManagedAttempt)
	inputs, _, err := readSnajpagentPublicInputsWithFiles(ctx, lead, bound, store, nil, attached, true)
	if err != nil {
		return empty, true, err
	}
	files, err := s.openSnajpagentPublicAttachments(ctx, grant, lead, store, inputs, attached)
	if err != nil {
		return empty, true, err
	}
	key, err := snajpagentEarlierPageKey(runtime.key, grant, lead, pinned.snapshot, proof.IndexIdentity(), bound, pinned.bound, census)
	if err != nil {
		return empty, true, err
	}
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: "unknown", Watermark: bound}, source, key)
	if err != nil {
		return empty, true, err
	}
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || runtime.grants[scope] != grant || grant.audience != audience ||
			grant.publicReader.Load() != selected || installed.CheckOperator(ctx) != nil ||
			runtime.services.protected.checkPair(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		current, err := lead.reopen(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, custody) {
			return sessionlaunch.ErrHeld
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, runtime.services.protected.host, custody)
		if err != nil || currentGroup != group || pinned.recheck(ctx) != nil ||
			proof.Recheck(ctx) != nil || !named.unchanged() {
			return sessionlaunch.ErrHeld
		}
		currentReader, err := runtime.services.protected.openReader(ctx, writer)
		currentWitness, witnessErr := pinned.readManagedStartupWitness(custody.Input.Sequence)
		currentCensus, censusErr := readSnajpagentEarlierDeliveries(ctx, lead, pinned.bound, store)
		if err != nil || currentReader != executable || !installed.SupportsHistoryEarlier(currentReader) ||
			needsFrontierProof && (installed.SupportsHistoryEarlierFrontier == nil ||
				!installed.SupportsHistoryEarlierFrontier(currentReader)) ||
			witnessErr != nil || currentWitness != witness.startup || censusErr != nil || census != currentCensus {
			return sessionlaunch.ErrHeld
		}
		if files.check != nil && files.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	pageContext := ctx
	if step != nil {
		pageContext = step.Context(pageContext)
	}
	page, err := reader.ReadPage(pageContext, id, backend.HistoryCursor(strings.TrimPrefix(string(cursor), snajpagentEarlierCursorPrefix)))
	var progress *history.ReadProgress
	if errors.As(err, &progress) {
		runtime.publication.RLock()
		if err := transport.bindReadProgress(ctx, progress, check); err != nil {
			runtime.publication.RUnlock()
			return empty, true, err
		}
		*unlockPublication = runtime.publication.RUnlock
		return empty, true, &backend.ReadProgress{Continuation: progress.Continuation}
	}
	if err != nil {
		return empty, true, err
	}
	s.presentSteerFiles(ctx, grant, nil, &page)
	if !projectSnajpagentEarlierMessages(&page) {
		return empty, true, history.ErrInvalidPage
	}
	runtime.publication.RLock()
	if err := check(ctx); err != nil {
		runtime.publication.RUnlock()
		return empty, true, err
	}
	*unlockPublication = runtime.publication.RUnlock
	transport.checkPublication = check
	transport.stageBody = true
	transport.checkBodyFirst = true
	transport.single = true
	transport.firstWriteCtx = ctx
	token := sha256.Sum256(key[:])
	transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentEarlierVersion)
	transport.Header().Set(snajpagentEarlierBoundHeader, hex.EncodeToString(token[:]))
	return page, true, nil
}

func (installed *SnajpagentNewServices) earlierHistoryWriter(app string) bool {
	for _, writer := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.RetainedPairedWriter,
		installed.PreviousPrimaryWriter, installed.SavedPrimaryWriter} {
		if writer != nil && writer.PackageRoot == app && writer.EarlierHistory {
			return true
		}
	}
	return false
}

func snajpagentEarlierPageKey(key [32]byte, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	snapshot ownerlaunch.JournalSnapshot, index ownerlaunch.JournalFileID, prefix, live history.Watermark,
	census snajpagentEarlierDeliveryCensus,
) ([32]byte, error) {
	var scoped [32]byte
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("dev-workspace/snajpagent/earlier-history-v1\x00"))
	scope := []any{grant.scope, grant.audience.handle, grant.audience.receiptSHA256,
		snapshot.Owner, snapshot.Directory, snapshot.Journal, index, lead.custody.Input.Sequence, lead.custody.Input.RequestID, prefix}
	if census.frontier != (history.Watermark{}) {
		// An older unresolved claim authorizes only this proved cut and census.
		scope = append(scope, live, census.frontier, census.digest)
	}
	err := json.NewEncoder(mac).Encode(scope)
	if err == nil {
		copy(scoped[:], mac.Sum(nil))
	}
	return scoped, err
}

func projectSnajpagentEarlierMessages(page *backend.TranscriptPage) bool {
	var hasText bool
	entries := page.Entries[:0]
	for _, entry := range page.Entries {
		switch entry.Kind {
		case "tool":
			// Its sealed group and order have already been checked by strict History.
			continue
		case "userMessage", "agentMessage":
			if entry.TurnID == "" || entry.TurnStatus != "completed" && entry.TurnStatus != "interrupted" {
				return false
			}
		default:
			return false
		}
		hasText = hasText || entry.Text != ""
		plain, _ := snajpagentDisplayText(entry)
		entries = append(entries, backend.TranscriptEntry{Kind: entry.Kind, Text: plain, ItemID: entry.ItemID,
			TurnID: entry.TurnID, TurnStatus: entry.TurnStatus, Timestamp: entry.Timestamp})
	}
	if !hasText {
		return false
	}
	if page.OlderCursor != nil {
		token := backend.HistoryCursor(snajpagentEarlierCursorPrefix + string(*page.OlderCursor))
		page.OlderCursor = &token
	}
	page.Transcript = backend.Transcript{ThreadID: page.ThreadID, Status: "unknown", Entries: entries}
	page.AssistantPreview = nil
	return true
}

type snajpagentEarlierDeliveryCensus struct {
	digest   [32]byte
	frontier history.Watermark // Nonzero only when discovery must prove the older pending predecessor.
}

func readSnajpagentEarlierDeliveries(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore,
) (snajpagentEarlierDeliveryCensus, error) {
	var empty snajpagentEarlierDeliveryCensus
	hash := sha256.New()
	encode := json.NewEncoder(hash)
	ref := lead.audience.handle.Conversation
	var pending *inputdelivery.ManagedAttempt
	observe := func(row inputdelivery.ManagedAttempt) bool {
		if !row.InputIssued || row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation {
			return true
		}
		settled := snajpagentClippedHistorySettledInput(lead, bound, row)
		if !settled {
			if pending != nil || !snajpagentEarlierPendingDirect(lead, bound, row) {
				return false
			}
			pending = &row
		}
		return encode.Encode(row) == nil
	}
	if err := store.ReadDirect(ctx, ref.Session, observe); err != nil {
		return empty, err
	}
	if err := store.ReadComposer(ctx, ref.Session, observe); err != nil {
		return empty, err
	}
	limit, err := readSnajpagentOrdinaryHistoryLimit(ctx, lead, bound, store, &snajpagentPublicInputRecovery{})
	if err != nil || limit.bound != bound || limit.pending {
		return empty, sessionlaunch.ErrHeld
	}
	census := snajpagentEarlierDeliveryCensus{}
	if pending != nil {
		current, err := store.Claimed(ctx, *pending.Claim)
		if err != nil || !reflect.DeepEqual(current, *pending) || requireSnajpagentComposerKeyMiss(ctx, store, pending.Key) != nil {
			return empty, sessionlaunch.ErrHeld
		}
		frontier := history.Watermark(pending.Intent.Frontier)
		if frontier != bound {
			census.frontier = frontier
		}
	}
	copy(census.digest[:], hash.Sum(nil))
	return census, ctx.Err()
}

func snajpagentEarlierPendingDirect(lead *snajpagentHistoryLead, bound history.Watermark, row inputdelivery.ManagedAttempt) bool {
	ref := lead.audience.handle.Conversation
	frontier := history.Watermark(row.Intent.Frontier)
	if row.Claim == nil || row.Retired || !row.InputIssued || row.Key.Kind != inputdelivery.ManagedDirect ||
		row.Key.Session != ref.Session || row.Key.Member != "lead" || row.Key.Conversation != ref.Incarnation ||
		row.Intent.BindingRevision != lead.originalBinding.Revision ||
		frontier != bound && (frontier.Sequence >= bound.Sequence || frontier.End >= bound.End || frontier.SHA256 == bound.SHA256) ||
		!queueClientMessageIDPattern.MatchString(row.Key.ExternalID) || !validSnajpagentOrdinaryText(row.Intent.Wire) ||
		!reflect.DeepEqual(row.InputProof, inputdelivery.ManagedInputProof{}) {
		return false
	}
	request, receipt, err := snajpagentPublicDirectReceipt(lead, row)
	return err == nil && request.PrivateInputSHA256 == "" && receipt == (sessionview.DirectReceipt{})
}
