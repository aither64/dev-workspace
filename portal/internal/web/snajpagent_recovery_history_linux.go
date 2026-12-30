package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strconv"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
)

const snajpagentRecoveryHistoryVersion = "interval-v1"

type snajpagentRecoveryHistoryAcceptKey struct{}

func acceptsSnajpagentRecoveryHistory(header http.Header) bool {
	values := header.Values(snajpagentEarlierAcceptHeader)
	return len(values) == 1 && values[0] == snajpagentRecoveryHistoryVersion
}

// SnajpagentRecoveryHistorySeat identifies the already admitted current seat.
// A nil Ready denotes the lead. The producer uses the existing locks and
// recovery records to distinguish the ordinary path from an exact successor.
type SnajpagentRecoveryHistorySeat struct {
	Scope        SnajpagentReceiptScope
	Lead         sessionlaunch.LeadCustody
	Conversation agentbackend.ConversationRef
	Ready        *teamruntime.SnajpagentReadyMember
	recovered    bool
	released     snajpagentReleasedHistoryWriter
	check        func(context.Context) error
}

// SnajpagentRecoveryHistoryProjection is returned only after completed cohort
// release and fresh authenticated native release for this exact seat. Recheck
// retains that proof and the checked operation, seat and owner. The portal
// independently checks its reader, read grant, masks and delivery census.
// Close releases the projection's borrowed pin, not the caller's authority.
type SnajpagentRecoveryHistoryProjection struct {
	Admission     history.ProtectedIntervalAdmission
	Writers       sessionlaunch.WriterContinuity
	ReceiptSHA256 string
	Recheck       func(context.Context) error
	Close         func()
}

// SnajpagentRecoveryHistoryOpen returns nil with no error only for a proved
// ordinary seat. An incomplete, held or uncertain recovery must return an
// error, including when there is no usable successor projection yet.
type SnajpagentRecoveryHistoryOpen func(context.Context, SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error)

func (s *Server) openSnajpagentRecoveryHistory(ctx context.Context, seat SnajpagentRecoveryHistorySeat, accept bool) (*SnajpagentRecoveryHistoryProjection, error) {
	installed := s.config.SnajpagentNew
	var projection *SnajpagentRecoveryHistoryProjection
	var err error
	if seat.recovered && (!accept || installed == nil || installed.OpenRecoveryHistory == nil || installed.OpenRecoveryIntervalReader == nil) {
		return nil, sessionlaunch.ErrHeld
	}
	if installed != nil && installed.OpenRecoveryHistory != nil {
		projection, err = installed.OpenRecoveryHistory(ctx, seat)
	}
	if err != nil || (projection != nil) != accept || ctx.Err() != nil {
		if projection != nil && projection.Close != nil {
			projection.Close()
		}
		return nil, sessionlaunch.ErrHeld
	}
	return projection, nil
}

type snajpagentRecoveryHistoryCensus struct {
	digest string
	direct history.MemberDirectInputs
	files  map[uint64]history.ProtectedTurnInput
}

type snajpagentRecoveryCensusIssuer struct {
	owner          ownerlaunch.Owner
	start, through history.Watermark
}

func snajpagentRecoveryCensusIssuers(admission history.ProtectedIntervalAdmission,
	bound history.Watermark,
) map[string]snajpagentRecoveryCensusIssuer {
	issuers := make(map[string]snajpagentRecoveryCensusIssuer)
	start := admission.Boundary
	if admission.Chain != nil {
		for _, seal := range admission.Chain.Seals {
			through := history.Watermark{Sequence: seal.Sequence, End: seal.End, SHA256: seal.SHA256}
			issuers[seal.Owner.InstanceID] = snajpagentRecoveryCensusIssuer{seal.Owner, start, through}
			start = through
		}
	}
	issuers[admission.Owner.InstanceID] = snajpagentRecoveryCensusIssuer{admission.Owner, start, bound}
	return issuers
}

// Communication keys use the native session ID. Their steering records
// identify a turn instead of a frontier, but still prove a bounded effect.
func snajpagentRecoveryCensusRow(row inputdelivery.ManagedAttempt, ref agentbackend.ConversationRef,
	admission history.ProtectedIntervalAdmission, issuers map[string]snajpagentRecoveryCensusIssuer,
) (ownerlaunch.Owner, bool) {
	var zero ownerlaunch.Owner
	conversation := ref.Incarnation
	if row.Key.Kind == inputdelivery.ManagedCommunication {
		conversation = ref.NativeID
	}
	if row.Key.Conversation != conversation || row.Intent.Incarnation != ref.Incarnation ||
		row.Claim == nil || row.Claim.SessionID != ref.NativeID {
		return zero, false
	}
	frontier, effect := row.Intent.Frontier.Sequence, row.InputProof.Sequence
	issuer, ok := issuers[row.Claim.InstanceID]
	if !ok {
		return zero, frontier < admission.Boundary.Sequence && effect <= admission.Cut.Sequence
	}
	steering := row.Key.Kind == inputdelivery.ManagedCommunication && row.Intent.TurnID != "" && frontier == 0
	frontierWithin := frontier >= issuer.start.Sequence && frontier <= issuer.through.Sequence
	if frontierWithin && admission.Chain != nil {
		observed := history.Watermark(row.Intent.Frontier)
		frontierWithin = (observed == issuer.start || observed.Sequence > issuer.start.Sequence && observed.End > issuer.start.End) &&
			(observed == issuer.through || observed.Sequence < issuer.through.Sequence && observed.End < issuer.through.End) &&
			messageDigestPattern.MatchString(observed.SHA256)
	}
	return issuer.owner, (steering || frontierWithin) &&
		(effect == 0 || effect > issuer.start.Sequence && effect <= issuer.through.Sequence) &&
		(!row.InputIssued || row.Retired || row.InputProof.State == inputdelivery.ManagedProofAccepted ||
			row.InputProof.State == inputdelivery.ManagedProofRefused)
}

// Retain the old scope's ledger fingerprint. Exact post-boundary receipts
// remain with their actual issuer across later cuts.
func (s *Server) snajpagentRecoveryCensus(ctx context.Context, grant *snajpagentHistoryGrant,
	seat SnajpagentRecoveryHistorySeat, admission history.ProtectedIntervalAdmission, bound history.Watermark,
) (result snajpagentRecoveryHistoryCensus, resultErr error) {
	var zero snajpagentRecoveryHistoryCensus
	ref := seat.Conversation
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		return zero, err
	}
	defer func() {
		if err := store.Close(context.WithoutCancel(ctx)); err != nil && resultErr == nil {
			result, resultErr = zero, err
		}
	}()
	census := snajpagentRecoveryHistoryCensus{direct: history.MemberDirectInputs{}, files: make(map[uint64]history.ProtectedTurnInput)}
	proof := SnajpagentReceiptAdmission{ExpectedReceiptID: seat.Lead.Binding.CreationReceiptID,
		ExpectedReceiptSHA256: grant.audience.receiptSHA256}
	digest := sha256.New()
	encode := json.NewEncoder(digest)
	var files []struct {
		claim       uploads.HistoryClaim
		inputSHA256 string
	}
	issuers := snajpagentRecoveryCensusIssuers(admission, bound)
	track := func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != ref.Member {
			return true
		}
		issuer, scoped := snajpagentRecoveryCensusRow(row, ref, admission, issuers)
		if !scoped || encode.Encode(row) != nil {
			return false
		}
		if issuer == (ownerlaunch.Owner{}) || row.Key.Kind != inputdelivery.ManagedDirect ||
			row.InputProof.State != inputdelivery.ManagedProofAccepted {
			return true
		}
		seq := row.InputProof.Sequence
		if seq <= row.Intent.Frontier.Sequence || row.InputProof.RequestID != row.Claim.RequestID {
			return false
		}
		if ref.Member != "lead" {
			receipt, err := snajpagentMemberDirectReceipt(row, ref, issuer, proof)
			if err != nil || receipt.Status != sessionview.Committed || receipt.Sequence != seq || census.direct[seq].Request != "" {
				return false
			}
			census.direct[seq] = history.MemberDirectInput{Request: receipt.Request.RequestID, Instance: issuer.InstanceID}
			return true
		}
		var details snajpagentDirectIntentDetail
		if json.Unmarshal(row.Intent.Detail, &details) != nil {
			return false
		}
		if details.Files != nil {
			if _, duplicate := census.files[seq]; duplicate {
				return false
			}
			input := history.ProtectedTurnInput{Sequence: seq, Request: row.Claim.RequestID, PrivateInputSHA256: details.Files.PrivateInputSHA256}
			lead := snajpagentHistoryLead{custody: seat.Lead, audience: grant.audience,
				receipt: snajpagentCreationReceipt{ReceiptID: proof.ExpectedReceiptID}}
			proved := history.Row{ID: "event/" + strconv.FormatUint(seq, 10) + "/input_received", Input: input}
			claim := snajpagentDirectHistoryClaimOf(&lead, issuer, proved, *row.Claim, row)
			if claim.ScopeID == "" {
				return false
			}
			files = append(files, struct {
				claim       uploads.HistoryClaim
				inputSHA256 string
			}{claim, input.PrivateInputSHA256})
			census.files[seq] = input
		}
		return true
	}
	if store.ReadDirect(ctx, ref.Session, track) != nil || store.ReadCommunication(ctx, ref.Session, track) != nil ||
		store.ReadComposer(ctx, ref.Session, track) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if s.uploadStore != nil {
		scope, err := s.uploadStore.ExistingSessionScope(ctx, ref.Session.Slug, snajpagentUploadThread(ref), grant.audience.deletionEpoch)
		if err != nil && !errors.Is(err, os.ErrNotExist) || encode.Encode(scope) != nil {
			return zero, sessionlaunch.ErrHeld
		}
		for _, expected := range files {
			file, err := s.uploadStore.VerifyRetainedSendClaim(ctx, ref.Session.Slug, snajpagentUploadThread(ref), grant.audience.deletionEpoch, expected.claim)
			if err != nil || file == nil || file.Recheck == nil || file.Recheck(ctx) != nil {
				return zero, sessionlaunch.ErrHeld
			}
			_, sha, err := snajpagentAttachmentProjection(expected.claim.Wire, file.Projection)
			if err != nil || sha != expected.inputSHA256 {
				return zero, sessionlaunch.ErrHeld
			}
		}
	} else if len(files) != 0 {
		return zero, sessionlaunch.ErrHeld
	}
	census.digest = hex.EncodeToString(digest.Sum(nil))
	return census, ctx.Err()
}

type snajpagentRecoveryHistorySource struct {
	history.Source
	files map[uint64]history.ProtectedTurnInput
}

func (s snajpagentRecoveryHistorySource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err != nil {
		return history.NativePage{}, err
	}
	for _, row := range page.Rows {
		input, present := s.files[row.Input.Sequence]
		if present && row.Input != input || !present && row.Input.PrivateInputSHA256 != "" {
			return history.NativePage{}, history.ErrSourceLost
		}
	}
	return page, nil
}

// Both Messages callers use the same cursor, continuation, and publication
// boundary. The native helper never sees permission or an old prefix cursor.
type snajpagentRecoveryHistoryPage struct {
	*history.Reader
	server    *Server
	ctx       context.Context
	step      *history.ReadStep
	check     func(context.Context) error
	runtime   *snajpagentHistoryRuntime
	grant     *snajpagentHistoryGrant
	transport *snajpagentHistoryTransport
	unlock    func()
}

func (p *snajpagentRecoveryHistoryPage) ReadPage(_ context.Context, id backend.Identity, cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
	result, err := p.Reader.ReadPage(p.ctx, id, cursor)
	var progress *history.ReadProgress
	if err != nil && !errors.As(err, &progress) {
		return backend.TranscriptPage{}, err
	}
	p.runtime.publication.RLock()
	check := func(ctx context.Context) error {
		if p.grant.ctx.Err() != nil || p.runtime.grants[p.grant.audience.receipt] != p.grant {
			return sessionlaunch.ErrHeld
		}
		return p.check(ctx)
	}
	if progress != nil {
		if err := p.transport.bindReadProgress(p.ctx, progress, check); err != nil {
			p.runtime.publication.RUnlock()
			return backend.TranscriptPage{}, err
		}
		p.unlock = p.runtime.publication.RUnlock
		return backend.TranscriptPage{}, &backend.ReadProgress{Continuation: progress.Continuation}
	}
	if check(p.ctx) != nil || p.transport.boundJSON(p.ctx) != nil {
		p.runtime.publication.RUnlock()
		return backend.TranscriptPage{}, sessionlaunch.ErrHeld
	}
	p.unlock = p.runtime.publication.RUnlock
	p.transport.checkPublication = check
	p.transport.stageBody, p.transport.checkBodyFirst = true, true
	p.transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentRecoveryHistoryVersion)
	if p.server != nil {
		p.server.presentSteerFiles(p.ctx, p.grant, nil, &result)
	}
	return result, nil
}

func (p *snajpagentRecoveryHistoryPage) close() {
	if p.step != nil {
		defer p.step.Discard()
	}
	if p.unlock != nil {
		defer p.unlock()
		p.transport.finish()
	}
}

// Bind the current masked reader to the exact admitted launch and named
// credential revision. Only file identities and metadata enter the cursor key.
func snajpagentRecoveryHistoryMasks(ctx context.Context, seat SnajpagentRecoveryHistorySeat,
	admission history.ProtectedIntervalAdmission, executable, authDirectory string,
) (snajpagentPublicHistoryFiles, error) {
	pin, ok := admission.Pin.(interface {
		RecheckState(context.Context) (sessionview.State, error)
	})
	if !ok {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	state, err := pin.RecheckState(ctx)
	if err != nil || state.Active || state.AuthDirectory.Inode == 0 {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	worker := seat.Lead.Worker
	if seat.Ready != nil {
		worker = seat.Ready.WorkerRef
	}
	launch, err := supervisor.ReadWorkerLaunch(seat.Lead.Spec.InstanceDirectory, seat.Lead.Supervisor,
		worker, admission.Owner, executable, authDirectory)
	if err != nil || launch.Native.ConfigDigest != admission.ConfigSHA256 {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	return sampleSnajpagentPublicLaunchFiles(launch, authDirectory, state.AuthDirectory)
}

func (s *Server) bindSnajpagentRecoveryHistory(ctx context.Context, seat SnajpagentRecoveryHistorySeat,
	grant *snajpagentHistoryGrant, projection *SnajpagentRecoveryHistoryProjection, id backend.Identity,
	transport *snajpagentHistoryTransport, handle, selector string, scopeCheck func(context.Context) error,
) (*snajpagentRecoveryHistoryPage, error) {
	runtime, installed := s.snajpagentHistory, s.config.SnajpagentNew
	services := runtime.services.protected
	admission := projection.Admission
	if transport == nil || installed == nil || installed.OpenRecoveryIntervalReader == nil || services.checkPair == nil ||
		installed.CheckOperator == nil || projection.Close == nil || projection.Recheck == nil || admission.Pin == nil ||
		projection.ReceiptSHA256 != grant.audience.receiptSHA256 ||
		admission.Conversation != seat.Conversation || admission.Owner.SessionID != seat.Conversation.NativeID ||
		seat.Ready == nil && (admission.Owner != seat.Lead.Owner || admission.Startup.Valid() ||
			admission.InitialSeq != seat.Lead.Input.Sequence || admission.InitialID != seat.Lead.Input.RequestID) ||
		seat.Ready != nil && (seat.Ready.Startup == nil || admission.Startup != *seat.Ready.Startup ||
			admission.Owner != seat.Ready.Worker.Owner) {
		return nil, sessionlaunch.ErrHeld
	}
	snapshot, err := admission.Pin.Snapshot()
	if err != nil || snapshot.Owner != admission.Owner {
		return nil, sessionlaunch.ErrHeld
	}
	app := seat.Lead.Spec.Descriptor.AppStorePath
	reader, err := installed.OpenRecoveryIntervalReader(ctx, app, snapshot.Executable)
	if err != nil || reader == "" {
		return nil, sessionlaunch.ErrHeld
	}
	files, err := snajpagentRecoveryHistoryMasks(ctx, seat, admission, snapshot.Executable, services.authDirectory)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	admission.Reader = reader
	check := func(ctx context.Context) error {
		if ctx.Err() != nil || grant.ctx.Err() != nil || scopeCheck(ctx) != nil ||
			installed.CheckOperator(ctx) != nil || services.checkPair(ctx) != nil ||
			projection.Recheck(ctx) != nil || !files.unchanged() {
			return sessionlaunch.ErrHeld
		}
		current, err := installed.OpenRecoveryIntervalReader(ctx, app, snapshot.Executable)
		if err != nil || current != reader {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if check(ctx) != nil || admission.Pin.Recheck(ctx) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	bound := history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256}
	census, err := s.snajpagentRecoveryCensus(ctx, grant, seat, admission, bound)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	admission.Check = check
	admission.MemberDirect = &census.direct
	admission.Policy = planDigest(grant.policyRevision + "\x00" + grant.scope + "\x00" + id.ScopeKey + "\x00" +
		grant.audience.receiptSHA256 + "\x00" + grant.audience.deletionEpoch + "\x00" +
		fmt.Sprintf("%#v", files) + "\x00" + census.digest)
	source, err := grant.helpers.ProtectedIntervalSource(admission)
	if err != nil {
		return nil, err
	}
	key := source.CursorKey(runtime.key)
	status := "idle"
	if seat.Ready != nil {
		status = "unknown"
	}
	view := history.View{Identity: id, Conversation: seat.Conversation, Watermark: bound, Status: status}
	page, err := history.NewReader(view, snajpagentRecoveryHistorySource{Source: source, files: census.files}, key)
	if err != nil {
		return nil, err
	}
	ctx, step, err := beginSnajpagentReadStep(ctx, grant, handle, snajpagentRecoveryHistoryVersion,
		hex.EncodeToString(key[:])+"\x00"+selector, true)
	if err != nil {
		return nil, err
	}
	return &snajpagentRecoveryHistoryPage{Reader: page, server: s, ctx: ctx, step: step, runtime: runtime, grant: grant, transport: transport,
		check: func(ctx context.Context) error {
			if check(ctx) != nil || admission.Pin.Recheck(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			current, err := s.snajpagentRecoveryCensus(ctx, grant, seat, admission, bound)
			if err != nil || current.digest != census.digest {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}}, nil
}

func (s *Server) serveSnajpagentRecoveryMemberHistory(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, seat SnajpagentRecoveryHistorySeat, grant *snajpagentHistoryGrant,
	projection *SnajpagentRecoveryHistoryProjection, id backend.Identity, cursor backend.HistoryCursor, handle string,
) {
	if projection.Close != nil {
		defer projection.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	defer stopGrant()
	transport := snajpagentHistoryRequestTransport(w, r)
	if transport == nil {
		http.NotFound(w, r)
		return
	}
	defer transport.abortUnfinished()
	page, err := s.bindSnajpagentRecoveryHistory(ctx, seat, grant, projection, id, transport, handle,
		id.ScopeKey+"\x00"+r.URL.RawQuery, func(ctx context.Context) error {
			current, err := op.currentReadyMember(ctx, seat.Conversation.Member)
			if err != nil || !reflect.DeepEqual(current, *seat.Ready) || op.Check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer page.close()
	result, err := page.ReadPage(ctx, id, cursor)
	var progress *backend.ReadProgress
	if errors.As(err, &progress) {
		if transport.writeReadProgress() != nil {
			transport.abort()
		}
		return
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.presentSnajpagentHistory(&result)
	transport.Header().Set(snajpagentHistoryMarkdownHeader, "1")
	s.writeJSON(transport, http.StatusOK, map[string]any{"member": seat.Conversation.Member, "transcript": result})
}
