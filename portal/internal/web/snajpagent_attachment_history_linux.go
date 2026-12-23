package web

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
)

type snajpagentAttachmentHistorySource struct {
	history.Source
	initial history.ProtectedTurnInput
	rows    []history.Row
}

func (s *snajpagentAttachmentHistorySource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err != nil {
		return page, err
	}
	if s.initial.PrivateInputSHA256 != "" {
		id := fmt.Sprintf("event/%d/input_received", s.initial.Sequence)
		for _, row := range page.Rows {
			// A qualified turns reader cannot project an attached New
			// as an unannotated clean pair.
			if (row.ID == id || row.Input.Sequence == s.initial.Sequence ||
				row.Input.Request == s.initial.Request) && row.Input != s.initial {
				return history.NativePage{}, history.ErrInvalidPage
			}
		}
	}
	s.rows = page.Rows
	return page, nil
}

func (s *Server) snajpagentHistoryAttachments(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	continuity *history.ProtectedContinuity, rows []history.Row, page *backend.TranscriptPage,
) {
	if len(rows) != len(page.Entries) {
		return
	}
	ref := grant.audience.handle.Conversation
	check := s.snajpagentDirectFileChecks(lead, s.snajpagentHistory.services.protected).download
	if check == nil || s.uploadStore == nil || lead.transition == nil {
		return
	}
	var indexes []int
	for i, row := range rows {
		if row.Input.PrivateInputSHA256 != "" && row.Role == "user" && page.Entries[i].ItemID == row.ID {
			indexes = append(indexes, i)
		}
	}
	if len(indexes) == 0 || check(ctx) != nil {
		return
	}
	// The catalog and Direct store are only read while the original request's
	// transition and runtime SH are held. Claims are immutable once issued.
	var store *inputdelivery.ManagedStore
	var storeTried bool
	claims := make([]uploads.HistoryClaim, len(indexes))
	for n, i := range indexes {
		input := rows[i].Input
		if input.Sequence == lead.custody.Input.Sequence {
			claims[n] = s.snajpagentInitialHistoryClaim(lead, input)
			continue
		}
		if !storeTried {
			storeTried = true
			store, _ = inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
				WorkspaceName: s.config.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: s.snajpagentHistory.services.protected.storeVersion,
			}, func(_ context.Context, run func() error) error { return run() })
		}
		if store != nil {
			issuer := continuity.Issuer(input.Sequence, lead.custody.Owner)
			claims[n] = snajpagentDirectHistoryClaim(ctx, store, lead, issuer, rows[i])
		}
	}
	if store != nil && store.Close(context.WithoutCancel(ctx)) != nil {
		return
	}
	if err := ctx.Err(); err != nil {
		return
	}
	var any bool
	for _, claim := range claims {
		any = any || claim.ScopeID != ""
	}
	if !any {
		return
	}
	catalog := uploads.Backend{Store: s.uploadStore, BaseURL: "/uploads/s-" + ref.Session.Slug, ConversationScope: grant.scope}
	files, err := catalog.ReadHistoryClaims(ctx, ref.Session.Slug, snajpagentUploadThread(ref), grant.audience.deletionEpoch, claims)
	if err != nil {
		return
	}
	var added bool
	for n, i := range indexes {
		if len(files[n].Files) == 0 {
			continue
		}
		_, digest, err := snajpagentAttachmentProjection(claims[n].Wire, files[n].Projection)
		if err == nil && digest == rows[i].Input.PrivateInputSHA256 {
			page.Entries[i].Attachments = files[n].Files
			added = true
		}
	}
	if !added {
		return
	}
	// The published page keeps the existing byte budget. File metadata is
	// optional and can be dropped without changing the historical cut.
	data, err := json.Marshal(page)
	if err != nil || len(data)+1 > history.MaxPageBytes {
		clearSnajpagentHistoryAttachments(page)
	}
}

func (s *Server) snajpagentInitialHistoryClaim(lead *snajpagentHistoryLead, input history.ProtectedTurnInput) uploads.HistoryClaim {
	receipt := lead.receipt
	original := receipt.Request.InitialInput
	if input.Request != lead.custody.Input.RequestID || input.Request != original.OperationID ||
		input.PrivateInputSHA256 != original.PrivateInputSHA256 || original.PrivateInputSHA256 == "" {
		return uploads.HistoryClaim{}
	}
	record, err := s.readManagedPreparation(receipt.Request.PreparationID)
	if err != nil || !record.managedReceipt().sameRequest(receipt) {
		return uploads.HistoryClaim{}
	}
	claim := managedNewFileClaim(record)
	return uploads.HistoryClaim{
		ScopeID: claim.ScopeID, Kind: "initial", Attempt: "preparation:" + claim.RequestID,
		TextSHA256: planDigest(claim.OriginalText), Wire: claim.Wire, FileIDs: claim.FileIDs,
	}
}

func snajpagentDirectHistoryClaim(ctx context.Context, store *inputdelivery.ManagedStore, lead *snajpagentHistoryLead,
	owner ownerlaunch.Owner, proved history.Row,
) uploads.HistoryClaim {
	claim := inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: proved.Input.Request}
	row, err := store.Claimed(ctx, claim)
	if err != nil {
		return uploads.HistoryClaim{}
	}
	return snajpagentDirectHistoryClaimOf(lead, owner, proved, claim, row)
}

func snajpagentDirectHistoryClaimOf(lead *snajpagentHistoryLead, owner ownerlaunch.Owner, proved history.Row,
	claim inputdelivery.ManagedClaim, row inputdelivery.ManagedAttempt,
) uploads.HistoryClaim {
	ref, input := lead.audience.handle.Conversation, proved.Input
	if row.Claim == nil || *row.Claim != claim || row.Retired || !row.InputIssued ||
		row.Key.Kind != inputdelivery.ManagedDirect || row.Key.Session != ref.Session ||
		row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation ||
		input.Sequence == 0 || row.Intent.Frontier.Sequence != input.Sequence-1 {
		return uploads.HistoryClaim{}
	}
	switch row.InputProof.State {
	case "", inputdelivery.ManagedProofPending, inputdelivery.ManagedProofUnknown:
	case inputdelivery.ManagedProofAccepted:
		if row.InputProof.RequestID != input.Request || row.InputProof.Sequence != input.Sequence || row.InputProof.Event != "input_received" {
			return uploads.HistoryClaim{}
		}
	default:
		return uploads.HistoryClaim{}
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.Files == nil ||
		detail.Files.PrivateInputSHA256 != input.PrivateInputSHA256 ||
		!messageDigestPattern.MatchString(detail.Files.CaptionSHA256) {
		return uploads.HistoryClaim{}
	}
	expected := snajpagentDirectDelivery{
		key: row.Key,
		intent: snajpagentDirectIntent{
			Recipient: ref, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
			Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier),
			ProtectedDirectRevision: detail.ProtectedDirectRevision, Files: detail.Files,
		},
		access:    snajpagentDirectAccess{Owner: owner},
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID, ExpectedReceiptSHA256: lead.audience.receiptSHA256},
	}.reservation(input.Request, row.Intent.ControllerGeneration)
	if !reflect.DeepEqual(expected.Intent, row.Intent) || expected.Claim == nil || *expected.Claim != claim {
		return uploads.HistoryClaim{}
	}
	return uploads.HistoryClaim{
		ScopeID: detail.Files.Scope, Kind: "send", Attempt: row.Key.ExternalID, ItemID: proved.ID,
		TextSHA256: detail.Files.CaptionSHA256, Wire: row.Intent.Wire, FileIDs: detail.Files.IDs,
	}
}

type snajpagentPublicAttachments struct {
	setup []history.PublicDisplayPrivateInput
	rows  map[string][]backend.Attachment
	check func(context.Context) error
}

func (s *Server) openSnajpagentPublicAttachments(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	store *inputdelivery.ManagedStore, inputs map[uint64]snajpagentPublicInput, attached map[uint64]inputdelivery.ManagedAttempt,
) (snajpagentPublicAttachments, error) {
	if len(attached) == 0 {
		return snajpagentPublicAttachments{}, nil
	}
	download := s.snajpagentDirectFileChecks(lead, s.snajpagentHistory.services.protected).download
	installed := s.config.SnajpagentNew
	if download == nil || s.uploadStore == nil || lead.transition == nil || installed == nil || installed.CheckOperator == nil {
		return snajpagentPublicAttachments{}, errSnajpagentPublicHistoryDelivery
	}
	ref := grant.audience.handle.Conversation
	ordered := make([]uint64, 0, len(attached))
	for seq := range attached {
		ordered = append(ordered, seq)
	}
	slices.Sort(ordered)
	claims := make([]uploads.HistoryClaim, len(ordered))
	for i, seq := range ordered {
		input := inputs[seq]
		row := history.Row{ID: fmt.Sprintf("event/%d/input_received", seq), Input: history.ProtectedTurnInput{
			Sequence: seq, Request: input.claim.RequestID, PrivateInputSHA256: input.privateSHA256,
		}}
		claims[i] = snajpagentDirectHistoryClaimOf(lead, lead.custody.Owner, row, input.claim, attached[seq])
		if claims[i].ScopeID == "" {
			return snajpagentPublicAttachments{}, errSnajpagentPublicHistoryDelivery
		}
	}
	catalog := uploads.Backend{Store: s.uploadStore, BaseURL: "/uploads/s-" + ref.Session.Slug, ConversationScope: grant.scope}
	read := func(ctx context.Context) ([]uploads.HistoryAttachments, error) {
		if installed.CheckOperator(ctx) != nil || download(ctx) != nil {
			return nil, sessionlaunch.ErrHeld
		}
		return catalog.ReadHistoryClaims(ctx, ref.Session.Slug, snajpagentUploadThread(ref), grant.audience.deletionEpoch, claims)
	}
	sampled, err := read(ctx)
	if err != nil {
		return snajpagentPublicAttachments{}, errSnajpagentPublicHistoryDelivery
	}
	proof := snajpagentPublicAttachments{
		setup: make([]history.PublicDisplayPrivateInput, len(ordered)),
		rows:  make(map[string][]backend.Attachment, len(ordered)),
	}
	for i, seq := range ordered {
		private, digest, err := snajpagentAttachmentProjection(claims[i].Wire, sampled[i].Projection)
		if len(sampled[i].Files) == 0 || err != nil || digest != inputs[seq].privateSHA256 {
			return snajpagentPublicAttachments{}, errSnajpagentPublicHistoryDelivery
		}
		proof.setup[i] = history.PublicDisplayPrivateInput{Sequence: seq, PrivateInput: *private, SHA256: digest}
		proof.rows[claims[i].ItemID] = sampled[i].Files
	}
	proof.check = func(ctx context.Context) error {
		for _, seq := range ordered {
			input := inputs[seq]
			row, err := store.Claimed(ctx, input.claim)
			if err != nil || !reflect.DeepEqual(row, attached[seq]) {
				return sessionlaunch.ErrHeld
			}
		}
		current, err := read(ctx)
		if err != nil || !reflect.DeepEqual(current, sampled) {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return proof, nil
}

func (a snajpagentPublicAttachments) attach(page *backend.TranscriptPage) error {
	added := false
	for i := range page.Entries {
		entry := &page.Entries[i]
		if files := a.rows[entry.ItemID]; len(files) != 0 {
			if entry.Kind != "userMessage" || len(entry.Attachments) != 0 {
				return errSnajpagentPublicHistoryDelivery
			}
			entry.Attachments, added = files, true
		}
	}
	if added {
		data, err := json.Marshal(page)
		if err != nil || len(data)+1 > history.MaxPageBytes {
			return errSnajpagentPublicHistoryDelivery
		}
	}
	return nil
}

func clearSnajpagentHistoryAttachments(page *backend.TranscriptPage) {
	for i := range page.Entries {
		page.Entries[i].Attachments = nil
	}
}
