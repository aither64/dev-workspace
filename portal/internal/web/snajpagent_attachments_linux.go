package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/google/uuid"
)

type snajpagentDirectFiles struct {
	CaptionSHA256      string   `json:"caption_sha256"`
	IDs                []string `json:"ids"`
	PrivateInputSHA256 string   `json:"private_input_sha256,omitempty"`
	Scope              string   `json:"scope"`
}

type snajpagentPreparedSendFiles struct {
	claim   uploads.SendClaim
	files   snajpagentDirectFiles
	private *sessionview.PrivateInput
}

func snajpagentUploadThread(ref agentbackend.ConversationRef) string {
	return "snajpagent:" + ref.Session.Incarnation + "/" + ref.Incarnation + "/" + ref.NativeID
}

// Only an active typed lead on the exact paired writer may stage
// or issue new files. Callers hold and recheck the protected lead custody.
func (s *Server) checkPairedSnajpagentDirectFiles(ctx context.Context, lead *snajpagentHistoryLead) error {
	installed := s.config.SnajpagentNew
	if installed == nil || (installed.PairedWriter == nil && installed.RetainedPairedWriter == nil) {
		return ctx.Err()
	}
	pair := s.pairedSnajpagentFileWriter(lead)
	if pair == nil || lead.audience.archived || !lead.audience.lookupSend || pair.CheckFileContinuity == nil {
		return sessionlaunch.ErrHeld
	}
	spec := lead.custody.Spec
	if spec.Worker.Member != "lead" || spec.Worker.ManagedNewV1 == "" ||
		spec.Worker.AllowPrimarySelection && (lead.receipt.Request.Team != nil || !pair.AllowsFreshDurableComposer) {
		return sessionlaunch.ErrHeld
	}
	if lead.receipt.Request.Team != nil {
		if !lead.teamHeld || lead.team == nil {
			return sessionlaunch.ErrHeld
		}
	} else if len(lead.binding.Conversations) != 1 {
		return sessionlaunch.ErrHeld
	}
	return pair.CheckFileContinuity(ctx)
}

type snajpagentDirectFileChecks struct {
	upload, recovery, download func(context.Context) error
}

func (s *Server) pairedSnajpagentFileWriter(lead *snajpagentHistoryLead) *SnajpagentPairedWriter {
	if lead == nil {
		return nil
	}
	return s.snajpagentPairedWriter(lead.custody.Spec.Descriptor.AppStorePath)
}

func (s *Server) snajpagentDirectFileChecks(lead *snajpagentHistoryLead, services *snajpagentProtectedHistoryServices) snajpagentDirectFileChecks {
	if pair := s.pairedSnajpagentFileWriter(lead); pair != nil {
		if lead.audience.archived || !lead.audience.lookupSend {
			return snajpagentDirectFileChecks{}
		}
		return snajpagentDirectFileChecks{pair.CheckDirectUpload, pair.CheckFileRecovery, pair.CheckFileDownload}
	}
	if installed := s.config.SnajpagentNew; installed != nil && installed.RetainedPairedWriter != nil &&
		(lead == nil || lead.custody.Spec.Descriptor.AppStorePath != s.config.PackageRoot) {
		return snajpagentDirectFileChecks{}
	}
	return snajpagentDirectFileChecks{services.checkUpload, services.checkFileRecovery, services.checkFileDownload}
}

func (op *snajpagentWebDirect) checkUpload(ctx context.Context) error {
	check := op.server.snajpagentDirectFileChecks(op.lead, op.runtime.services.protected).upload
	if check == nil || op.server.uploadStore == nil {
		return sessionlaunch.ErrHeld
	}
	if err := check(ctx); err != nil {
		return err
	}
	return op.server.checkPairedSnajpagentDirectFiles(ctx, op.lead)
}

func (op *snajpagentWebDirect) checkFileRecovery(ctx context.Context) error {
	check := op.server.snajpagentDirectFileChecks(op.lead, op.runtime.services.protected).recovery
	if check == nil {
		return sessionlaunch.ErrHeld
	}
	return check(ctx)
}

func (op *snajpagentWebDirect) closeAttachmentStore(ctx context.Context) error {
	store := op.store
	op.store = nil
	if store == nil {
		return nil
	}
	return errors.Join(store.Close(context.WithoutCancel(ctx)), op.recheck(ctx))
}

// A file Send may arrive before History. Match the same destination,
// policy and settings as the text inbox, under Direct's destination lock.
// The caller has already checked the live idle snapshot and file grant.
func (op *snajpagentWebDirect) idleFileSelection(ctx context.Context, current snajpagentFrontierSelection, stopID string) bool {
	s := op.server
	if op.store == nil || !s.snajpagentDurableSendConfigured() || s.snajpagentDurableDirectWriter(op.lead) == nil || s.config.SnajpagentNew.CheckOperator(ctx) != nil {
		return false
	}
	inbox := snajpagentDurableSendRequest{server: s, grant: op.grant, lead: op.lead, store: op.store}
	dest, err := inbox.destination(ctx)
	if err != nil {
		return false
	}
	settings, policy, expected, err := s.snajpagentDurableLeadFingerprints(ctx, op.lead, op.store)
	if err != nil || current.HostProvider != expected.HostProvider || current.Provider != expected.Provider || current.Model != expected.Model || current.Effort != expected.Effort {
		return false
	}
	dest.SettingsSHA256, dest.PolicySHA256, dest.StopOperationID = settings, policy, stopID
	return op.selection == snajpagentDurableSendSelection(dest)
}

// Prepare runs under the same request-local destination lock as Send. A
// preexisting delivery key always wins over a fresh upload claim.
func (op *snajpagentWebDirect) Prepare(ctx context.Context, kind, attempt, caption string, ids []string) (string, error) {
	if kind != "send" || !op.held || op.prepared != nil {
		return "", sessionlaunch.ErrHeld
	}
	if len(ids) == 0 {
		return caption, nil
	}
	if !snajpagentPlainDirectCaption(caption) || op.checkUpload(ctx) != nil || op.checkAction(ctx) != nil || op.recheck(ctx) != nil {
		return "", sessionlaunch.ErrHeld
	}
	ref := op.grant.audience.handle.Conversation
	if op.store == nil {
		var err error
		op.store, err = inputdelivery.OpenProvisionedManaged(ctx, op.server.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
			WorkspaceName: op.server.config.WorkspaceName, Workspace: ref.Session.Workspace, StoreVersion: op.runtime.services.protected.storeVersion,
		}, func(_ context.Context, run func() error) error { return run() })
		if err != nil {
			return "", err
		}
	}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: attempt}
	if err := requireSnajpagentComposerKeyMiss(ctx, op.store, key); err != nil {
		return "", err
	}
	row, err := op.store.Load(ctx, key)
	selected := snajpagentDirectFiles{CaptionSHA256: planDigest(caption), IDs: slices.Clone(ids)}
	claim := uploads.SendClaim{Attempt: attempt, Slug: ref.Session.Slug, Thread: snajpagentUploadThread(ref),
		Epoch: op.grant.audience.deletionEpoch, Text: caption, FileIDs: selected.IDs}
	var private *sessionview.PrivateInput
	switch {
	case err == nil:
		if row.Retired || row.Intent.Selection != op.selection || row.Claim == nil ||
			!matchSnajpagentDirectFiles(row, &selected) || op.recheck(ctx) != nil {
			return "", sessionlaunch.ErrConflict
		}
		claim.ScopeID, claim.Wire = selected.Scope, row.Intent.Wire
	case errors.Is(err, inputdelivery.ErrNotFound):
		if op.checkUpload(ctx) != nil || op.checkAction(ctx) != nil || op.recheck(ctx) != nil {
			return "", sessionlaunch.ErrHeld
		}
		scope, err := op.server.uploadStore.ExistingSessionScope(ctx, claim.Slug, claim.Thread, claim.Epoch)
		if err != nil {
			return "", err
		}
		claim.ScopeID, selected.Scope = scope.ID, scope.ID
		if op.checkUpload(ctx) != nil || op.recheck(ctx) != nil {
			return "", sessionlaunch.ErrHeld
		}
		var projection uploads.PromptProjection
		claim.Wire, projection, err = op.server.uploadStore.ClaimSend(ctx, claim)
		if err != nil {
			return "", err
		}
		private, selected.PrivateInputSHA256, err = snajpagentAttachmentProjection(claim.Wire, projection)
		if err != nil {
			return "", err
		}
	default:
		return "", err
	}
	op.prepared = &snajpagentPreparedSendFiles{claim: claim, files: selected, private: private}
	return claim.Wire, nil
}

func (op *snajpagentWebDirect) QueueDeleted(context.Context, string) error {
	return sessionlaunch.ErrHeld
}

func (op *snajpagentWebDirect) lookupFiles(ctx context.Context, id backend.Identity, request backend.SendRequest, ids []string) (backend.SendResult, error) {
	if !request.Retry || len(ids) == 0 || op.checkFileRecovery(ctx) != nil {
		return backend.SendResult{Outcome: backend.Unknown}, sessionlaunch.ErrHeld
	}
	return op.send(ctx, id, request, &snajpagentDirectFiles{CaptionSHA256: planDigest(request.Message), IDs: slices.Clone(ids)})
}

// Match the request to the original immutable selection before reading its
// wire. Retry bodies cannot supply or reconstruct that wire.
func matchSnajpagentDirectFiles(row inputdelivery.ManagedAttempt, files *snajpagentDirectFiles) bool {
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.Files == nil || detail.Files.Scope == "" ||
		detail.Files.PrivateInputSHA256 != "" && !messageDigestPattern.MatchString(detail.Files.PrivateInputSHA256) ||
		files.CaptionSHA256 != detail.Files.CaptionSHA256 || !slices.Equal(files.IDs, detail.Files.IDs) ||
		(files.Scope != "" && files.Scope != detail.Files.Scope) {
		return false
	}
	files.Scope, files.PrivateInputSHA256 = detail.Files.Scope, detail.Files.PrivateInputSHA256
	return true
}

func snajpagentPlainDirectCaption(text string) bool {
	first := strings.TrimLeft(text, " \t\r\n\v\f")
	return (text == "" || validCreationRequestText(text, session.MaxMessageBytes)) &&
		(!strings.HasPrefix(first, "/") || strings.HasPrefix(first, "//"))
}

func snajpagentAttachmentProjection(wire string, projection uploads.PromptProjection) (*sessionview.PrivateInput, string, error) {
	input := &sessionview.PrivateInput{VisibleBytes: projection.VisibleBytes, Literals: projection.Literals}
	digest, err := input.Digest(wire)
	if err != nil {
		return nil, "", err
	}
	return input, digest, nil
}

func checkSnajpagentAttachmentVisibility(ctx context.Context, owner ownerlaunch.Owner, proof *uploads.UploadClaimProof, live func(context.Context) error) error {
	if proof == nil {
		return sessionlaunch.ErrHeld
	}
	if err := proof.Recheck(ctx); err != nil {
		return err
	}
	files := make([]ownerlaunch.AttachmentFile, len(proof.Files))
	for i, file := range proof.Files {
		files[i] = ownerlaunch.AttachmentFile(file)
	}
	return ownerlaunch.VerifyAttachmentVisibility(ctx, owner, files, live)
}

// A terminal receipt can be recovered after payload loss. Catalog cleanup
// only touches the original pending claim and cannot downgrade that receipt.
func (d snajpagentDirectDelivery) settleFiles(ctx context.Context, item string) error {
	files := d.intent.Files
	if files == nil || d.uploads == nil {
		return sessionlaunch.ErrHeld
	}
	if err := d.checkRead(ctx); err != nil {
		return err
	}
	ref := d.intent.Recipient
	return d.uploads.SettleSendClaim(ctx, uploads.SendClaim{
		ScopeID: files.Scope, Attempt: d.intent.BrowserID, Slug: ref.Session.Slug,
		Thread: snajpagentUploadThread(ref), Epoch: d.admission.DeletionHistorySHA256,
		Text: d.intent.Caption, Wire: d.intent.Text, FileIDs: files.IDs,
	}, item)
}

const snajpagentSendAttachmentsHeader = "X-Workspace-Send-Attachments"

var errSnajpagentLegacyFileHeadRefused = errors.New("unissued legacy Direct file claim released")

// Only an exact, pre-issue other-head conflict reaches here. A reservation
// written by this request must first be retired by its exact CAS.
func (d snajpagentDirectDelivery) releaseFilesBlockedByIntake(ctx context.Context, issue *snajpagentDirectIssue, reserved *inputdelivery.ManagedAttempt) error {
	if err := issue.action(ctx, d.intent); err != nil {
		return err
	}
	if reserved != nil {
		retired := *reserved
		retired.Retired = true
		if err := d.save(ctx, reserved, retired); err != nil {
			return err
		}
	}
	if err := d.settleFiles(ctx, ""); err != nil {
		return err
	}
	return errSnajpagentLegacyFileHeadRefused
}

// Keep file proofs local to one lifecycle operation. Cold History continues
// to read only metadata and does not acquire file or mutation authority.
type snajpagentArchiveFiles struct {
	epoch        string
	storeVersion int
	proofs       []*uploads.UploadClaimProof
}

func (f *snajpagentArchiveFiles) admit(ctx context.Context, scope SnajpagentReceiptScope, ref agentbackend.ConversationRef,
	row inputdelivery.ManagedAttempt, files *snajpagentDirectFiles, sequence uint64) error {
	if f.epoch == "" {
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil {
			return err
		}
		f.epoch = epoch
	}
	store, err := uploads.New(filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace), "uploads"), scope.Workspace)
	if err != nil {
		return err
	}
	proof, err := store.VerifyRetainedSendClaim(ctx, scope.Slug, snajpagentUploadThread(ref), f.epoch, uploads.HistoryClaim{
		ScopeID: files.Scope, Kind: "send", Attempt: row.Key.ExternalID, ItemID: fmt.Sprintf("event/%d/input_received", sequence),
		TextSHA256: files.CaptionSHA256, Wire: row.Intent.Wire, FileIDs: files.IDs,
	})
	if err != nil {
		return err
	}
	_, digest, err := snajpagentAttachmentProjection(row.Intent.Wire, proof.Projection)
	if err != nil || digest != files.PrivateInputSHA256 {
		return sessionlaunch.ErrHeld
	}
	f.proofs = append(f.proofs, proof)
	return nil
}

func (f *snajpagentArchiveFiles) recheck(ctx context.Context) error {
	for _, proof := range f.proofs {
		if err := proof.Recheck(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (f *snajpagentArchiveFiles) verifyMount(ctx context.Context, owner ownerlaunch.Owner, recheck func(context.Context) error) error {
	for _, proof := range f.proofs {
		if err := checkSnajpagentAttachmentVisibility(ctx, owner, proof, recheck); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type snajpagentUploadRequestKey struct{}

type snajpagentUploadRequest struct {
	scope                             string
	content, collection, snapshotWait bool
}

// Scope travels in the same header as conversation requests. The existing
// authenticated content URL can carry it in the query, as browsers following
// download links cannot set the header.
func (s *Server) scopeSnajpagentUpload(r *http.Request, id string) (*http.Request, bool) {
	if !s.snajpagentCanonicalHost(r) || r.URL.RawPath != "" || r.URL.ForceQuery {
		return nil, false
	}
	base := "/uploads/s-" + id
	path := strings.TrimPrefix(r.URL.Path, base)
	content := (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasSuffix(path, "/content")
	origins := r.Header.Values("Origin")
	mutation := r.Method != http.MethodGet && r.Method != http.MethodHead
	if mutation && len(origins) != 1 || len(origins) != 0 && (len(origins) != 1 || origins[0] != s.config.BaseURL) {
		return nil, false
	}
	values := r.Header.Values(snajpagentConversationScopeHeader)
	if content && len(values) == 0 {
		query := r.URL.Query()
		values = query["conversationScope"]
		if len(query) != 1 {
			return nil, false
		}
	} else if r.URL.RawQuery != "" && !(r.Method == http.MethodDelete && r.URL.RawQuery == "confirmed=true") {
		return nil, false
	}
	if len(values) != 1 || values[0] == "" {
		return nil, false
	}
	itemPath := path
	if content {
		itemPath = strings.TrimSuffix(itemPath, "/content")
	}
	var snapshotWait bool
	if fileID, ok := strings.CutPrefix(itemPath, "/"); ok && (r.Method == http.MethodPost || content) {
		parsed, err := uuid.Parse(fileID)
		snapshotWait = err == nil && parsed.String() == fileID
	}
	return r.WithContext(context.WithValue(r.Context(), snajpagentUploadRequestKey{},
		snajpagentUploadRequest{scope: values[0], content: content,
			collection: r.Method == http.MethodGet && path == "", snapshotWait: snapshotWait})), true
}

func (s *Server) resolveSnajpagentUploads(ctx context.Context, slug string, mutation bool) (_ conversation.UploadTarget, resultErr error) {
	runtime := s.snajpagentHistoryIssuer()
	scope := s.snajpagentHistoryScope(slug)
	req, _ := ctx.Value(snajpagentUploadRequestKey{}).(snajpagentUploadRequest)
	if runtime == nil || req.scope == "" || s.uploadStore == nil {
		return conversation.UploadTarget{}, snajpagentFileUnavailable()
	}
	busy := func(lead *snajpagentHistoryLead) error {
		// A lock timeout proves no file state. Expose it only to the
		// current collection grant, never to an item read or a write.
		if req.collection && ctx.Err() == nil {
			grant, _ := runtime.observedHistoryGrant(scope)
			if grant != nil && grant.scope == req.scope && !grant.audience.archived && grant.ctx.Err() == nil &&
				(lead == nil || grant.audience == lead.audience) {
				return &conversation.UploadError{Status: http.StatusLocked, Message: "File is unavailable"}
			}
		}
		return snajpagentFileUnavailable()
	}
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryBusy) {
			return conversation.UploadTarget{}, busy(nil)
		}
		return conversation.UploadTarget{}, snajpagentFileUnavailable()
	}
	ref := lead.audience.handle.Conversation
	destinationWait := 200 * time.Millisecond
	if req.snapshotWait && !lead.audience.archived && lead.audience.lookupSend && s.pairedSnajpagentFileWriter(lead) != nil {
		// A normal Activity snapshot can still hold the destination.
		destinationWait = snajpagentSnapshotTimeout
	}
	wait, stopWaiting := context.WithTimeout(ctx, destinationWait)
	defer stopWaiting()
	unlock, err := lead.lockDeliveryDestination(wait, s, ref)
	if err != nil {
		lead.release()
		if errors.Is(err, context.DeadlineExceeded) {
			return conversation.UploadTarget{}, busy(lead)
		}
		return conversation.UploadTarget{}, snajpagentFileUnavailable()
	}
	release := func() { unlock(); lead.release() }
	defer func() {
		if resultErr != nil {
			release()
		}
	}()
	permissions := s.snajpagentDirectFileChecks(lead, runtime.services.protected)
	permission := permissions.upload
	if req.content {
		permission = permissions.download
	}
	if permission == nil {
		return conversation.UploadTarget{}, snajpagentFileUnavailable()
	}
	grant, _ := runtime.observedHistoryGrant(scope)
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || grant == nil || grant.scope != req.scope || grant.audience.archived ||
			grant.audience != lead.audience {
			return snajpagentFileUnavailable()
		}
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		current, err := lead.reopen(ctx, scope)
		if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, lead.custody) {
			return snajpagentFileUnavailable()
		}
		if permission(ctx) != nil || !req.content && s.checkPairedSnajpagentDirectFiles(ctx, lead) != nil {
			return snajpagentFileUnavailable()
		}
		return ctx.Err()
	}
	if err := check(ctx); err != nil {
		return conversation.UploadTarget{}, err
	}
	thread, epoch := snajpagentUploadThread(ref), lead.audience.deletionEpoch
	owner, err := s.uploadStore.ExistingSessionScope(ctx, slug, thread, epoch)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return conversation.UploadTarget{}, snajpagentFileUnavailable()
	}
	store := &snajpagentUploadBackend{
		Backend: &uploads.Backend{Store: s.uploadStore, ScopeID: owner.ID, BaseURL: "/uploads/s-" + slug,
			ConversationScope: grant.scope, ReadOnly: !mutation},
		check: check, checkDownload: permissions.download,
		createScope: func(ctx context.Context) (uploads.Scope, error) {
			return s.uploadStore.SessionScope(ctx, slug, thread, epoch)
		},
	}
	return conversation.UploadTarget{Store: store, Writable: mutation, Release: release}, nil
}

func snajpagentFileUnavailable() error {
	return &conversation.UploadError{Status: http.StatusNotFound, Message: "File is unavailable"}
}

type snajpagentUploadBackend struct {
	*uploads.Backend
	check         func(context.Context) error
	checkDownload func(context.Context) error
	createScope   func(context.Context) (uploads.Scope, error)
}

func (b *snajpagentUploadBackend) List(ctx context.Context) ([]conversation.Upload, error) {
	if err := b.check(ctx); err != nil || b.ScopeID == "" {
		return nil, err
	}
	files, err := b.Backend.List(ctx)
	if err != nil {
		return nil, err
	}
	if err := b.check(ctx); err != nil {
		return nil, err
	}
	if len(files) != 0 && !b.canDownload(ctx) {
		for i := range files {
			files[i].DownloadURL = ""
		}
	}
	return files, err
}

func (b *snajpagentUploadBackend) canDownload(ctx context.Context) bool {
	return b.checkDownload != nil && b.checkDownload(ctx) == nil
}

func (b *snajpagentUploadBackend) projectDownload(ctx context.Context, file conversation.Upload, err error) (conversation.Upload, error) {
	if err != nil {
		return file, err
	}
	if err := b.check(ctx); err != nil {
		return conversation.Upload{}, err
	}
	if file.DownloadURL != "" && !b.canDownload(ctx) {
		file.DownloadURL = ""
	}
	return file, nil
}

func (b *snajpagentUploadBackend) Status(ctx context.Context, id string) (conversation.Upload, error) {
	if err := b.check(ctx); err != nil {
		return conversation.Upload{}, err
	}
	file, err := b.Backend.Status(ctx, id)
	return b.projectDownload(ctx, file, err)
}

func (b *snajpagentUploadBackend) Create(ctx context.Context, req conversation.UploadRequest) (conversation.Upload, error) {
	if err := b.check(ctx); err != nil {
		return conversation.Upload{}, err
	}
	if b.ScopeID == "" {
		scope, err := b.createScope(ctx)
		if err != nil {
			return conversation.Upload{}, err
		}
		b.ScopeID = scope.ID
	}
	file, err := b.Backend.Create(ctx, req)
	return b.projectDownload(ctx, file, err)
}

func (b *snajpagentUploadBackend) Complete(ctx context.Context, id string) (conversation.Upload, error) {
	if err := b.check(ctx); err != nil {
		return conversation.Upload{}, err
	}
	file, err := b.Backend.Complete(ctx, id)
	return b.projectDownload(ctx, file, err)
}

func (b *snajpagentUploadBackend) Delete(ctx context.Context, id string, confirmed bool) error {
	if err := b.check(ctx); err != nil {
		return err
	}
	return b.Backend.Delete(ctx, id, confirmed)
}

func (b *snajpagentUploadBackend) Append(ctx context.Context, id string, offset int64, checksum string, data io.Reader) (conversation.Upload, error) {
	file, err := b.Backend.Append(ctx, id, offset, checksum, &snajpagentCheckedReader{Reader: data, check: func() error { return b.check(ctx) }})
	return b.projectDownload(ctx, file, err)
}

func (b *snajpagentUploadBackend) Open(ctx context.Context, id string) (conversation.UploadContent, error) {
	content, err := b.Backend.Open(ctx, id)
	if err != nil {
		return content, err
	}
	if err := b.check(ctx); err != nil {
		content.File.Close()
		return conversation.UploadContent{}, err
	}
	content.File = &snajpagentCheckedContent{ReadSeekCloser: content.File, check: func() error { return b.check(ctx) }}
	return content, nil
}

type snajpagentCheckedReader struct {
	io.Reader
	check func() error
}

func (r *snajpagentCheckedReader) Read(data []byte) (int, error) {
	n, err := r.Reader.Read(data)
	// A complete chunk ends at EOF. The shared store checks size and hash
	// before considering any catalog or file write.
	if errors.Is(err, io.EOF) {
		if checkErr := r.check(); checkErr != nil {
			return 0, checkErr
		}
	}
	return n, err
}

type snajpagentCheckedContent struct {
	io.ReadSeekCloser
	check func() error
}

func (f *snajpagentCheckedContent) Read(data []byte) (int, error) {
	if err := f.check(); err != nil {
		return 0, err
	}
	return f.ReadSeekCloser.Read(data)
}

func (f *snajpagentCheckedContent) Seek(offset int64, whence int) (int64, error) {
	if err := f.check(); err != nil {
		return 0, err
	}
	return f.ReadSeekCloser.Seek(offset, whence)
}

func (s *Server) checkSnajpagentNewUpload(ctx context.Context, app string) error {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.GatewayTurns != GatewayTurnsWrite || s.uploadStore == nil || app == "" {
		return sessionlaunch.ErrHeld
	}
	if app == s.config.PackageRoot && installed.CheckAttachmentUpload != nil {
		return installed.CheckAttachmentUpload(ctx)
	}
	pair := s.snajpagentPairedWriter(app)
	if pair == nil || pair.CheckDirectUpload == nil || pair.CheckFileRecovery == nil || pair.CheckFileContinuity == nil ||
		pair.CheckDirectUpload(ctx) != nil || pair.CheckFileRecovery(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	return pair.CheckFileContinuity(ctx)
}

func (s *Server) checkFreshSnajpagentNewUpload(ctx context.Context) error {
	app := s.config.PackageRoot
	if installed := s.config.SnajpagentNew; installed != nil && installed.PairedWriter != nil {
		app = installed.PairedWriter.PackageRoot
	}
	return s.checkSnajpagentNewUpload(ctx, app)
}

// The creation receipt identifies the input. Its reservation, not the
// current fresh intake setting, identifies the writer for each action.
func (s *Server) bindNewFilePolicy(runtime *snajpagentNewRuntime, app string) {
	policy := runtime.managedPolicy
	if policy == nil {
		return
	}
	runtime.managedPolicy = func(ctx context.Context, receipt snajpagentCreationReceipt) error {
		if len(receipt.Request.InitialInput.AttachmentIDs) != 0 {
			if err := s.checkSnajpagentNewUpload(ctx, app); err != nil {
				return err
			}
		}
		return policy(ctx, receipt)
	}
}

func managedNewFileClaim(record sessionPreparation) uploads.PreparationClaim {
	input := record.Snapshot.Input
	return uploads.PreparationClaim{RequestID: record.RequestID, ScopeID: input.UploadScope, Slug: record.Slug,
		Epoch: record.Epoch, OriginalText: input.RawPrompt, Wire: record.Snapshot.Goal, FileIDs: input.Attachments}
}

func (s *Server) bindManagedNewFiles(ctx context.Context, record sessionPreparation, admit func(context.Context) error) error {
	claim := managedNewFileClaim(record)
	check := func() error {
		if err := s.checkSnajpagentNewUpload(ctx, record.Managed.Package); err != nil {
			return err
		}
		return admit(ctx)
	}
	if err := check(); err != nil {
		return err
	}
	wire, err := s.uploadStore.ClaimPreparation(ctx, claim.RequestID, claim.ScopeID, claim.OriginalText, claim.FileIDs)
	if err != nil {
		return err
	}
	if wire != claim.Wire {
		return sessionlaunch.ErrConflict
	}
	if err := check(); err != nil {
		return err
	}
	if err := s.uploadStore.BindPreparation(ctx, claim.RequestID, claim.ScopeID, claim.Wire, claim.Slug, claim.Epoch); err != nil {
		return err
	}
	return check()
}

// A reservation predates the upload claim. Resume the missing receipt only
// with exact occupancy and only after revalidating its original action.
func (s *Server) resumeManagedFileReservation(ctx context.Context, transition *os.File, record sessionPreparation, runtime snajpagentNewRuntime) (sessionPreparation, *snajpagentProvisionGrant, error) {
	receipt := record.managedReceipt()
	admit := func(ctx context.Context) error {
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			return err
		}
		if runtime.retainedPolicy == nil {
			return sessionlaunch.ErrHeld
		}
		return runtime.retainedPolicy(ctx, transition)
	}
	if err := s.requireSnajpagentNewAction(ctx, receipt, runtime.managedPolicy, admit); err != nil {
		return record, nil, err
	}
	if err := s.checkSnajpagentNewDelivery(ctx, transition, runtime, admit); err != nil {
		return record, nil, err
	}
	if err := s.publishManagedPreparationWithFiles(ctx, record, true, func() error {
		return s.bindManagedNewFiles(ctx, record, admit)
	}); err != nil {
		return record, nil, err
	}
	if err := s.checkManagedNewReceipt(record); err != nil {
		return record, nil, err
	}
	if err := s.requireSnajpagentNewAction(ctx, receipt, runtime.managedPolicy, admit); err != nil {
		return record, nil, err
	}
	encoded, err := receipt.encode()
	if err != nil {
		return record, nil, err
	}
	record, err = s.finishManagedNewHandoffLocked(ctx, record)
	return record, &snajpagentProvisionGrant{server: s, receiptSHA: planDigest(string(encoded))}, err
}
