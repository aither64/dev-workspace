package web

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
)

// Native Steer accepts text only. Keep the references in the original
// targeted input, without submitting a second prompt or a future turn.
func (s *Server) steerFileClaim(ctx context.Context, lead *snajpagentHistoryLead, id string, request *inputdelivery.ManagedIntakeRequest) (uploads.SendClaim, error) {
	var claim uploads.SendClaim
	if request.Mode != inputdelivery.ManagedIntakeSteer || len(request.AttachmentIDs) == 0 || s.uploadStore == nil ||
		request.Message != strings.TrimSpace(request.Message) || strings.HasPrefix(request.Message, "/") ||
		s.checkSteerUpload(ctx, lead) != nil {
		return claim, sessionlaunch.ErrHeld
	}
	ref := lead.audience.handle.Conversation
	claim = uploads.SendClaim{Slug: ref.Session.Slug, Thread: snajpagentUploadThread(ref), Epoch: lead.audience.deletionEpoch, Attempt: id, Text: request.Message, FileIDs: request.AttachmentIDs}
	scope, err := s.uploadStore.ExistingSessionScope(ctx, claim.Slug, claim.Thread, claim.Epoch)
	if err != nil {
		return claim, err
	}
	claim.ScopeID = scope.ID
	return claim, nil
}

func (s *Server) checkSteerUpload(ctx context.Context, lead *snajpagentHistoryLead) error {
	checks := s.snajpagentDirectFileChecks(lead, s.snajpagentHistory.services.protected)
	if checks.upload == nil || checks.recovery == nil || checks.upload(ctx) != nil || checks.recovery(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return s.checkPairedSnajpagentDirectFiles(ctx, lead)
}

func (s *Server) previewSteerFiles(ctx context.Context, lead *snajpagentHistoryLead, id string, request *inputdelivery.ManagedIntakeRequest) error {
	claim, err := s.steerFileClaim(ctx, lead, id, request)
	if err != nil {
		return err
	}
	claim.Wire, err = s.uploadStore.PreviewSend(ctx, claim)
	if err != nil {
		return err
	}
	wire := uploads.SteerPrompt(claim)
	if !validCreationRequestText(wire, session.MaxMessageBytes) || len(wire) > 256<<10 {
		return sessionlaunch.ErrHeld
	}
	request.UploadClaimSHA256 = inputdelivery.Digest(claim)
	request.WireSHA256 = inputdelivery.ManagedTextSHA256(wire)
	return nil
}

func (s *Server) openSteerFiles(ctx context.Context, lead *snajpagentHistoryLead, row inputdelivery.ManagedIntake) (string, func(context.Context) error, error) {
	claim, err := s.steerFileClaim(ctx, lead, row.Key.ID, row.Request)
	if err != nil {
		return "", nil, err
	}
	claim.Wire, err = s.uploadStore.PreviewSend(ctx, claim)
	if err != nil {
		return "", nil, err
	}
	wire := uploads.SteerPrompt(claim)
	if row.Request.UploadClaimSHA256 != inputdelivery.Digest(claim) || row.Request.WireSHA256 != inputdelivery.ManagedTextSHA256(wire) {
		return "", nil, sessionlaunch.ErrConflict
	}
	// Only the winner of IssueIntake can acquire a pending file claim.
	check := func(ctx context.Context) error {
		if err := s.checkSteerUpload(ctx, lead); err != nil {
			return err
		}
		submitted, _, err := s.uploadStore.ClaimSend(ctx, claim)
		if err != nil {
			return err
		}
		if submitted != claim.Wire {
			return sessionlaunch.ErrConflict
		}
		proof, err := s.uploadStore.VerifySendClaim(ctx, claim)
		if err != nil {
			return err
		}
		return checkSnajpagentAttachmentVisibility(ctx, lead.custody.Owner, proof, func(ctx context.Context) error { return s.checkSteerUpload(ctx, lead) })
	}
	return wire, check, nil
}

// Terminal receipt recovery requires no running writer or payload access.
func (s *Server) settleSteerFiles(ctx context.Context, row inputdelivery.ManagedIntake, attempt inputdelivery.ManagedAttempt) error {
	proof := attempt.InputProof
	if row.Request == nil || row.Request.Mode != inputdelivery.ManagedIntakeSteer || len(row.Request.AttachmentIDs) == 0 ||
		proof.State != inputdelivery.ManagedProofAccepted && proof.State != inputdelivery.ManagedProofRefused {
		return nil
	}
	ref := row.Destination.Handle.Conversation
	caption, saved, ok := uploads.ParseSteerPrompt(attempt.Intent.Wire)
	claim := uploads.SendClaim{Slug: ref.Session.Slug, Thread: snajpagentUploadThread(ref), Epoch: row.Destination.DeletionEpoch, Attempt: row.Key.ID, Text: caption, FileIDs: row.Request.AttachmentIDs, ScopeID: saved.ScopeID, Wire: saved.Wire}
	if !ok || s.uploadStore == nil || row.Request.UploadClaimSHA256 != inputdelivery.Digest(claim) || attempt.Intent.Wire != uploads.SteerPrompt(claim) {
		return sessionlaunch.ErrConflict
	}
	item := ""
	if proof.State == inputdelivery.ManagedProofAccepted {
		item = fmt.Sprintf("event/%d/steering_added", proof.Sequence)
	}
	return s.uploadStore.SettleSteerClaim(ctx, claim, item)
}

// Strip generated references even if the payload or download grant is gone.
func (s *Server) presentSteerFiles(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead, page *backend.TranscriptPage) {
	var store *inputdelivery.ManagedStore
	ref := grant.audience.handle.Conversation
	var claims []uploads.HistoryClaim
	var indexes []int
	for i := range page.Entries {
		entry := &page.Entries[i]
		if entry.Kind != "userMessage" || !strings.HasSuffix(entry.ItemID, "/steering_added") {
			continue
		}
		caption, claim, ok := uploads.ParseSteerPrompt(entry.Text)
		if !ok {
			continue
		}
		// Do not interpret text pasted into an unrelated message as metadata.
		// Read only the original request and its linked native event.
		if store == nil {
			var err error
			store, err = s.openSnajpagentDisplayStore(ctx, grant)
			if err == nil {
				defer store.Close(context.WithoutCancel(ctx))
			}
		}
		if store != nil {
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: claim.Attempt}
			row, err := store.LoadIntake(ctx, key)
			if errors.Is(err, inputdelivery.ErrNotFound) {
				continue
			}
			if err == nil {
				if row.Request == nil || row.Request.Mode != inputdelivery.ManagedIntakeSteer || row.Request.WireSHA256 != inputdelivery.ManagedTextSHA256(entry.Text) {
					continue
				}
				attempt, err := store.LoadIntakeAttempt(ctx, row)
				if err == nil && attempt.InputProof.State == inputdelivery.ManagedProofAccepted {
					if entry.ItemID != fmt.Sprintf("event/%d/steering_added", attempt.InputProof.Sequence) {
						continue
					}
					claim.ItemID = entry.ItemID
					indexes = append(indexes, i)
					claims = append(claims, claim)
				}
			}
		}
		if len(indexes) == 0 || indexes[len(indexes)-1] != i {
			// A temporarily unreadable receipt is not evidence that arbitrary
			// user prose is an attachment. Only mask this store's private footer.
			if s.uploadStore == nil || s.uploadStore.ReferencesInitialUploads(entry.Text) {
				entry.Text = "[Attachment]"
			}
			continue
		}
		entry.Text = caption
		if caption == "" {
			entry.Text = "[Attachment]"
		}
	}
	if lead == nil || len(claims) == 0 || s.uploadStore == nil {
		return
	}
	check := s.snajpagentDirectFileChecks(lead, s.snajpagentHistory.services.protected).download
	if check == nil || check(ctx) != nil {
		return
	}

	catalog := uploads.Backend{Store: s.uploadStore, BaseURL: "/uploads/s-" + ref.Session.Slug, ConversationScope: grant.scope}
	files, err := catalog.ReadHistoryClaims(ctx, ref.Session.Slug, snajpagentUploadThread(ref), grant.audience.deletionEpoch, claims)
	if err != nil || check(ctx) != nil {
		return
	}
	for i, index := range indexes {
		page.Entries[index].Attachments = files[i].Files
	}
}
