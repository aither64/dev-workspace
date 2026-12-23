//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func (s *Server) isSnajpagentLeadRenewalWriter(app string) bool {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckOperator == nil || !installed.earlierHistoryWriter(app) {
		return false
	}
	// Use the original H slot and its checked writer capabilities. The D
	// slot has Earlier but no readmission, and N has no Earlier.
	writer := installed.SavedPrimaryWriter
	if writer == nil {
		writer = installed.PairedWriter
	}
	return writer != nil && writer.PackageRoot == app && writer.AllowsDirectReadmission && writer.Check != nil
}

type snajpagentLeadRenewal struct {
	selector string
	check    func(context.Context) error
	close    func()
	files    snajpagentPublicAttachments
	inputs   map[uint64]snajpagentPublicInput
}

// A named mismatch only excludes public display. Protected turns still have
// to prove the whole exact cut under the original writer and ordinary masks.
func (s *Server) bindSnajpagentLeadRenewal(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, writer, reader string,
) (snajpagentLeadRenewal, error) {
	var empty snajpagentLeadRenewal
	custody, installed := lead.custody, s.config.SnajpagentNew
	services := s.snajpagentHistory.services.protected
	witness, err := s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, nil, snajpagentEarlierHistoryStartup)
	if err != nil {
		return empty, nil
	}
	launch, err := readSnajpagentPublicLaunch(lead, writer, services.authDirectory)
	if err != nil {
		return empty, nil
	}
	files, err := sampleSnajpagentPublicLaunchFiles(launch, services.authDirectory, pinned.authDirectory)
	if err != nil {
		return empty, nil
	}
	login := files.login
	if !witness.startup.NamedAuthRevisionChanged(ownerlaunch.JournalFileID{Device: login.device, Inode: login.inode}, login.ctime) {
		return empty, nil
	}
	candidate := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	if grant.publicReader.Load() != nil || installed.CheckOperator(ctx) != nil ||
		s.snajpagentPairedWriter(custody.Spec.Descriptor.AppStorePath).Check(ctx) != nil ||
		s.verifySnajpagentPublicStartup(ctx, grant, lead, pinned, candidate) != nil {
		return empty, sessionlaunch.ErrHeld
	}
	index, err := history.SampleProtectedHistoryIndex(pinned.idlePin)
	if err != nil {
		return empty, err
	}
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		return empty, err
	}
	closeStore := func() { _ = store.Close(context.WithoutCancel(ctx)) }
	census, inputs, attached, err := readSnajpagentLeadRenewalDeliveries(ctx, lead, pinned.bound, store)
	if err != nil {
		closeStore()
		return empty, err
	}
	attachments, err := s.openSnajpagentPublicAttachments(ctx, grant, lead, store, inputs, attached)
	if err != nil {
		closeStore()
		return empty, err
	}
	check := func(ctx context.Context) error {
		if installed.CheckOperator(ctx) != nil || !files.unchanged() {
			return sessionlaunch.ErrHeld
		}
		state, err := pinned.observe(ctx)
		if err != nil || state.Active || state.ActiveTurnID != "" || state.AuthDirectory != pinned.authDirectory ||
			(history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != pinned.bound {
			return sessionlaunch.ErrHeld
		}
		current, err := pinned.readManagedStartupWitness(custody.Input.Sequence)
		currentIndex, indexErr := history.SampleProtectedHistoryIndex(pinned.idlePin)
		currentCensus, _, _, censusErr := readSnajpagentLeadRenewalDeliveries(ctx, lead, pinned.bound, store)
		if err != nil || current != witness.startup || indexErr != nil || currentIndex != index ||
			censusErr != nil || currentCensus != census || attachments.check != nil && attachments.check(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	fileScope := func(file snajpagentPublicHistoryFile) []any {
		return []any{file.device, file.inode, file.size, file.mode, file.mtime, file.ctime}
	}
	selector := inputdelivery.Digest([]any{grant.scope, grant.audience.handle, grant.audience.receiptSHA256,
		custody.Worker, reader, pinned.snapshot, index, witness.OwnerSHA256, witness.startup.Startup,
		witness.startup.SourceFiles(), witness.AuthRevisionSHA256, files.configPath, files.gatewayPath,
		files.authPath, files.loginName, files.directory, fileScope(files.config), fileScope(files.gateway),
		fileScope(files.gatewayLink), fileScope(files.login), census, attachments.rows})
	return snajpagentLeadRenewal{selector: selector, check: check, close: closeStore, files: attachments, inputs: inputs}, nil
}

func readSnajpagentLeadRenewalDeliveries(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore,
) ([32]byte, map[uint64]snajpagentPublicInput, map[uint64]inputdelivery.ManagedAttempt, error) {
	var digest [32]byte
	hash := sha256.New()
	encode := json.NewEncoder(hash)
	ref := lead.audience.handle.Conversation
	inputs := make(map[uint64]snajpagentPublicInput)
	attached := make(map[uint64]inputdelivery.ManagedAttempt)
	inScope := func(row inputdelivery.ManagedAttempt) bool {
		return row.Key.Member == ref.Member && row.Key.Conversation == ref.Incarnation
	}
	settled := func(row inputdelivery.ManagedAttempt) bool {
		if !row.InputIssued {
			return row.Retired && encode.Encode(row) == nil
		}
		// Check each receipt, including an unresolved issuance at F=W. The
		// Earlier discovery frontier can be zero even in that pending case.
		return (row.InputProof.State == inputdelivery.ManagedProofAccepted || row.InputProof.State == inputdelivery.ManagedProofRefused) &&
			snajpagentClippedHistorySettledInput(lead, bound, row) && encode.Encode(row) == nil
	}
	if err := store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !inScope(row) {
			return true
		}
		if !settled(row) {
			return false
		}
		if !row.InputIssued {
			return true
		}
		if _, ordinary, err := snajpagentPublicOrdinaryReceipt(lead, row); ordinary || err != nil {
			return err == nil
		}
		_, receipt, err := snajpagentPublicDirectReceipt(lead, row)
		if !errors.Is(err, errSnajpagentPublicHistoryDelivery) {
			return err == nil
		}
		seq := receipt.Sequence
		var detail snajpagentDirectIntentDetail
		if receipt.Status != sessionview.Committed || seq <= lead.custody.Input.Sequence || seq > bound.Sequence ||
			seq != row.Intent.Frontier.Sequence+1 || attached[seq].Claim != nil ||
			json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.Files == nil {
			return false
		}
		input := snajpagentPublicPlainDirectInput(row)
		input.privateSHA256 = detail.Files.PrivateInputSHA256
		inputs[seq], attached[seq] = input, row
		return true
	}); err != nil {
		return digest, nil, nil, err
	}
	if err := store.ReadComposer(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !inScope(row) {
			return true
		}
		if !settled(row) {
			return false
		}
		if !row.InputIssued {
			return true
		}
		var detail snajpagentComposerDetail
		owner := lead.custody.Owner
		if json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.Schema != 1 ||
			detail.ReceiptID != lead.receipt.ReceiptID || detail.ReceiptSHA256 != lead.audience.receiptSHA256 ||
			detail.Boot != owner.BootID || detail.PID != owner.PID || detail.Start != owner.StartTicks ||
			!snajpagentComposerProofDetail(row.InputProof.Detail) {
			return false
		}
		if row.InputProof.State == inputdelivery.ManagedProofAccepted && row.Intent.ComposerAction == inputdelivery.ComposerSteer {
			_, err := snajpagentPublicSteerInput(lead, row)
			return err == nil
		}
		return true
	}); err != nil {
		return digest, nil, nil, err
	}
	limit, err := readSnajpagentOrdinaryHistoryLimit(ctx, lead, bound, store, &snajpagentPublicInputRecovery{})
	if err != nil || limit.bound != bound || limit.pending {
		return digest, nil, nil, sessionlaunch.ErrHeld
	}
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation}
	if outstanding, err := store.HasRecipientIntakeWork(ctx, key); err != nil || outstanding {
		return digest, nil, nil, sessionlaunch.ErrHeld
	}
	copy(digest[:], hash.Sum(nil))
	return digest, inputs, attached, ctx.Err()
}

// A file proof must match the private input carried by the strict page.
func (renewal snajpagentLeadRenewal) attach(rows []history.Row, page *backend.TranscriptPage) error {
	for _, row := range rows {
		if row.Role != "user" {
			continue
		}
		input, attached := renewal.inputs[row.Input.Sequence]
		if (row.Input.PrivateInputSHA256 != "") != attached ||
			attached && (input.claim.RequestID != row.Input.Request || input.privateSHA256 != row.Input.PrivateInputSHA256) {
			return sessionlaunch.ErrHeld
		}
	}
	return renewal.files.attach(page)
}

// Claim strict at the last authority check, while the opening brace is the
// only byte that may have left. A competing public choice can win before this
// point. After it, public selection cannot replace strict, even on an I/O error.
func bindSnajpagentLeadRenewalPublication(transport *snajpagentHistoryTransport, grant *snajpagentHistoryGrant,
	check func(context.Context) error,
) {
	transport.stageBody, transport.checkBodyFirst = true, true
	transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentStrictHistoryVersion)
	transport.checkPublication = func(ctx context.Context) error {
		if check(ctx) != nil || ctx.Err() != nil || transport.status != http.StatusOK {
			return sessionlaunch.ErrHeld
		}
		if transport.wrote && !grant.publicReader.CompareAndSwap(nil, snajpagentStrictHistorySelection) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
}
