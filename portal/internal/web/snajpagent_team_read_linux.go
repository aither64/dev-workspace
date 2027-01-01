//go:build linux

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const snajpagentTeamReadTimeout = 8 * time.Second
const snajpagentTeamPublishReserve = 150 * time.Millisecond
const snajpagentMemberStateTimeout = time.Second
const snajpagentMemberOfferRefreshReserve = 400 * time.Millisecond

func (s *Server) publishSnajpagentTeamJSON(ctx context.Context, w http.ResponseWriter, value any, rechecks ...func(context.Context) error) bool {
	return s.publishSnajpagentTeamJSONStatus(ctx, w, http.StatusOK, value, rechecks...)
}

func (s *Server) publishSnajpagentTeamJSONStatus(ctx context.Context, w http.ResponseWriter, status int, value any, rechecks ...func(context.Context) error) bool {
	var check func(context.Context) error
	if len(rechecks) != 0 {
		check = rechecks[0]
	}
	return s.publishSnajpagentPreparedTeamJSON(ctx, w, status, value, check, nil, nil)
}

func (s *Server) publishSnajpagentPreparedTeamJSON(ctx context.Context, w http.ResponseWriter, status int, value any,
	check func(context.Context) error, prepare, rememberTiming func(),
) bool {
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil || transport.boundJSON(ctx) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return false
	}
	transport.checkPublication = check
	transport.rememberTiming = rememberTiming
	defer transport.abortUnfinished()
	if prepare != nil {
		prepare()
	}
	s.writeJSON(transport, status, value)
	transport.finish()
	return true
}

func (s *Server) publishSnajpagentTeamReadProgress(ctx context.Context, w http.ResponseWriter, grant *snajpagentHistoryGrant,
	progress *history.ReadProgress, check func(context.Context) error,
) error {
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil || runtime.grants[grant.audience.receipt] != grant || grant.ctx.Err() != nil {
		progress.Discard()
		return sessionlaunch.ErrHeld
	}
	defer transport.abortUnfinished()
	if err := transport.bindReadProgress(ctx, progress, check); err != nil {
		return err
	}
	if err := transport.writeReadProgress(); err != nil {
		return err
	}
	transport.finish()
	return nil
}

func (s *Server) snajpagentTeamMemberScope(roster *teamruntime.SnajpagentRoster, member teamruntime.SnajpagentRosterMember, custody string) string {
	if member.Ready == nil || roster == nil || custody == "" {
		return ""
	}
	key := s.snajpagentHistory.key
	mac := hmac.New(sha256.New, key[:])
	for _, field := range []string{"team-member-v1", roster.Workspace, roster.Slug,
		roster.RootCreationID, strconv.FormatUint(roster.Revision, 10), member.AddID, member.Incarnation,
		member.Ready.SessionID, member.Ready.InstanceID, custody} {
		_, _ = mac.Write([]byte(field + "\x00"))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// Reuse the admitted session's helper pool across member pages. The grant
// owns the lane lifetime and the caller proves member access on every read.
func (runtime *snajpagentHistoryRuntime) memberHistoryGrant(scope SnajpagentReceiptScope, ref agentbackend.SessionRef,
	leadInstance string, stopped bool,
) *snajpagentHistoryGrant {
	grant, _ := runtime.observedHistoryGrant(scope)
	if grant == nil || grant.audience.archived != stopped || grant.audience.handle.Generation != leadInstance ||
		grant.audience.handle.Conversation.Session != ref {
		return nil
	}
	return grant
}

// Keep the verified source metadata with the published Newest sample.
// Public display also binds the selected reader's witness and mask files.
type snajpagentMemberHistoryProof struct {
	identity  backend.Identity
	reader    string
	cursorKey [32]byte
	snapshot  ownerlaunch.JournalSnapshot
	display   snajpagentPublicHistoryReader
	files     snajpagentPublicHistoryFiles
}

func (proof snajpagentMemberHistoryProof) matchesSelection(selected *snajpagentPublicHistoryReader) bool {
	if selected == nil {
		return proof.display == (snajpagentPublicHistoryReader{})
	}
	return proof.display == *selected && proof.files != (snajpagentPublicHistoryFiles{})
}

type snajpagentMemberHistorySample struct {
	timing  *snajpagentHistoryTiming
	proof   snajpagentMemberHistoryProof
	display *snajpagentPublicHistoryReader
	strict  bool
}

type snajpagentMemberHistoryTiming struct {
	mu       sync.Mutex
	revision uint64
	samples  map[string]snajpagentMemberHistorySample
}

func (timing *snajpagentMemberHistoryTiming) remember(revision uint64, scope string, sample snajpagentMemberHistorySample) {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	if !timing.acceptRevision(revision) {
		return
	}
	current := timing.samples[scope]
	if !sample.proof.matchesSelection(current.display) {
		return
	}
	prior := current.timing
	if prior != nil && current.display != nil {
		prior = prior.refreshWake(sample.timing)
		current.timing = prior
	}
	if prior != nil {
		prior = prior.refreshSessionTiming(sample.timing)
		current.timing = prior
	}
	if prior == nil || (sample.timing.owner == prior.owner && timingBoundAdvances(sample.timing.bound, prior.bound)) {
		if prior != nil && prior.session != sample.timing.session {
			updated := *sample.timing
			updated.session = prior.session
			sample.timing = &updated
		}
		sample.display = current.display
		sample.strict = current.strict
		timing.samples[scope] = sample
	} else if prior.owner == sample.timing.owner && prior.bound == sample.timing.bound &&
		current.display == nil && sample.proof.matchesSelection(nil) {
		current.timing = prior.refreshActiveCounts(sample.timing)
		timing.samples[scope] = current
	} else if prior.owner == sample.timing.owner && prior.bound == sample.timing.bound &&
		current.display != nil && sample.proof.matchesSelection(current.display) {
		if current.proof == sample.proof {
			current.timing = prior.enrichExactPublicTiming(sample.timing)
			timing.samples[scope] = current
			return
		}
		// The first public Newest can replace a strict page at the same cut.
		current.timing = prior.refreshActiveCounts(sample.timing)
		if current.timing == prior && !current.proof.matchesSelection(current.display) && prior.activeTurn != "" {
			strict := *prior
			strict.activeTurn = ""
			current.timing = &strict
		}
		current.proof = sample.proof
		completed := sample.timing.turn
		if prior.turn.CompletedAtMS == 0 && completed.CompletedAtMS > 0 &&
			(prior.turn.TurnID == "" || prior.turn.TurnID == completed.TurnID && prior.turn.StartedAtMS == completed.StartedAtMS) {
			enriched := *current.timing
			enriched.turn = completed
			current.timing = &enriched
		}
		timing.samples[scope] = current
	}
}

// Fill gaps in two published reads with the same exact source proof and cut.
func (prior *snajpagentHistoryTiming) enrichExactPublicTiming(current *snajpagentHistoryTiming) *snajpagentHistoryTiming {
	if prior.activeTurn != current.activeTurn {
		return prior
	}
	turn, incoming := prior.turn, current.turn
	if incoming.TurnID != "" {
		if turn.TurnID != "" && (turn.TurnID != incoming.TurnID || turn.StartedAtMS != incoming.StartedAtMS ||
			turn.CompletedAtMS != 0 && turn.CompletedAtMS != incoming.CompletedAtMS) {
			return prior
		}
		turn = incoming
	}
	if turn.TurnID != "" && (prior.activity.TurnID != "" && prior.activity.TurnID != turn.TurnID ||
		current.activity.TurnID != "" && current.activity.TurnID != turn.TurnID) {
		return prior
	}
	if prior.activity.TurnID != "" && current.activity.TurnID != "" && prior.activity != current.activity {
		return prior
	}
	updated := prior.refreshActiveCounts(current)
	enriched := *updated
	enriched.turn = turn
	if turn.CompletedAtMS > 0 && current.activeTurn == "" && enriched.activity.TurnID == "" && current.activity.TurnID == turn.TurnID {
		enriched.activity = current.activity
	}
	if prior.turn.TurnID == "" && prior.activity.TurnID == "" && turn.TurnID == current.activeTurn &&
		turn.TurnID != "" && turn.CompletedAtMS == 0 {
		enriched.observedAt = current.observedAt
	} else if turn != current.turn || enriched.activity != current.activity {
		// A partial reread cannot renew the age of fields it did not prove.
		enriched.observedAt = prior.observedAt
	}
	if enriched == *prior {
		return prior
	}
	return &enriched
}

func (timing *snajpagentMemberHistoryTiming) selectDisplay(revision uint64, scope string, display snajpagentPublicHistoryReader) bool {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	if !timing.acceptRevision(revision) {
		return false
	}
	current := timing.samples[scope]
	if current.strict {
		return false
	}
	if current.display != nil {
		return *current.display == display
	}
	current.display = &display
	timing.samples[scope] = current
	return true
}

func (timing *snajpagentMemberHistoryTiming) selectStrict(revision uint64, scope string, prior *snajpagentPublicHistoryReader) bool {
	return timing.selectStrictFrom(revision, scope, prior, false)
}

func (timing *snajpagentMemberHistoryTiming) selectStrictFrom(revision uint64, scope string,
	prior *snajpagentPublicHistoryReader, unselected bool,
) bool {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	if !timing.acceptRevision(revision) {
		return false
	}
	current := timing.samples[scope]
	if current.strict {
		return !unselected
	}
	if (current.display == nil) != (prior == nil) || prior != nil && *current.display != *prior {
		return false
	}
	timing.samples[scope] = snajpagentMemberHistorySample{strict: true}
	return true
}

// The caller holds timing.mu.
func (timing *snajpagentMemberHistoryTiming) acceptRevision(revision uint64) bool {
	if revision < timing.revision {
		return false
	}
	if timing.samples == nil || revision > timing.revision {
		timing.revision = revision
		timing.samples = make(map[string]snajpagentMemberHistorySample)
	}
	return true
}

func (timing *snajpagentMemberHistoryTiming) load(revision uint64, scope string) snajpagentMemberHistorySample {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	if revision != timing.revision {
		return snajpagentMemberHistorySample{}
	}
	return timing.samples[scope]
}

type snajpagentMemberProjection struct {
	failures   string
	revision   uint64
	reader     snajpagentPublicHistoryReader
	strict     bool
	prior      *snajpagentPublicHistoryReader
	unselected bool
}

func (s *Server) publishSnajpagentMemberPage(ctx context.Context, w http.ResponseWriter, grant *snajpagentHistoryGrant,
	address string, page backend.TranscriptPage, recheck func(context.Context) error,
	addCaption func(context.Context, *backend.TranscriptPage), rememberTiming func(), display *snajpagentMemberProjection,
) {
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	if runtime.grants[grant.audience.receipt] != grant || ctx.Err() != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if recheck(ctx) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if addCaption != nil {
		addCaption(ctx, &page)
	}
	s.presentSnajpagentHistory(&page)
	w.Header().Set(snajpagentHistoryMarkdownHeader, "1")
	value := map[string]any{"member": address, "transcript": page}
	if display != nil && display.unselected {
		transport := newSnajpagentHistoryTransport(w)
		if transport == nil || transport.boundJSON(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer transport.abortUnfinished()
		transport.stageBody, transport.checkBodyFirst = true, true
		transport.rememberTiming = rememberTiming
		// Recheck before any write and again before the staged body. A denied
		// or superseded read cannot select strict or expose the page rows.
		firstWrite := true
		transport.checkPublication = func(ctx context.Context) error {
			if err := recheck(ctx); err != nil {
				return err
			}
			if firstWrite {
				firstWrite = false
				current := grant.memberTiming.load(display.revision, page.ThreadID)
				if current.strict || current.display != nil {
					return history.ErrSourceLost
				}
			} else if !grant.memberTiming.selectStrictFrom(display.revision, page.ThreadID, nil, true) {
				return history.ErrSourceLost
			}
			return nil
		}
		w.Header().Set(snajpagentPublicHistoryHeader, snajpagentStrictHistoryVersion)
		s.writeJSON(transport, http.StatusOK, value)
		transport.finish()
		return
	}
	if display != nil {
		check := recheck
		recheck = func(ctx context.Context) error {
			if err := check(ctx); err != nil {
				return err
			}
			if display.failures != "" {
				w.Header().Set(responseFailureHeader, display.failures)
			}
			if display.strict {
				if !grant.memberTiming.selectStrict(display.revision, page.ThreadID, display.prior) {
					return history.ErrSourceLost
				}
				w.Header().Set(snajpagentPublicHistoryHeader, snajpagentStrictHistoryVersion)
			} else {
				if !grant.memberTiming.selectDisplay(display.revision, page.ThreadID, display.reader) {
					return history.ErrSourceLost
				}
				w.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
			}
			return nil
		}
	}
	s.publishSnajpagentPreparedTeamJSON(ctx, w, http.StatusOK, value, recheck, nil, rememberTiming)
}

func (s *Server) snajpagentTeamThreadAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	binding, ok := s.loadRetainedSnajpagentTeam(summary.Slug)
	if !ok {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	params, queryErr := url.ParseQuery(r.URL.RawQuery)
	address, cursors := params["member"], params["cursor"]
	handle, validStep := conversation.ParseReadStep(r.Header)
	if queryErr != nil || !s.snajpagentHistoryIngress(r) || r.URL.RawPath != "" || r.URL.ForceQuery ||
		len(address) != 1 || address[0] == "" || len(cursors) > 1 || len(params) > 2 || (len(params) == 2 && len(cursors) == 0) ||
		!validStep || handle != "" && (summary.Archived || r.Method != http.MethodGet) {
		http.NotFound(w, r)
		return true
	}
	var cursor backend.HistoryCursor
	if len(cursors) == 1 {
		cursor = backend.HistoryCursor(cursors[0])
	}
	ctx, cancel := snajpagentTeamThreadContext(r.Context(), summary.Archived, binding)
	defer cancel()
	if summary.Archived {
		s.serveSnajpagentArchivedMember(ctx, w, r, summary.Slug, address[0], cursor)
		return true
	}
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil {
		http.NotFound(w, r)
		return true
	}
	config := s.snajpagentTeamRetainedReadConfig(r, summary.Slug)
	config.historyRead = r.Method == http.MethodGet
	op, err := OpenSnajpagentTeamScope(ctx, config, false, false, "", nil)
	if errors.Is(err, errSnajpagentHistoryBusy) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer op.Close(ctx)
	member, exists := op.member(address[0])
	authority := r.Header.Values(snajpagentConversationScopeHeader)
	if !exists || member.Ready == nil || len(authority) != 1 || authority[0] != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
		http.NotFound(w, r)
		return true
	}
	var selected snajpagentReleasedHistoryWriter
	proof, err := runtime.verifyHistoryMember(ctx, op, address[0], &selected)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	identity := proof.Caller.Identity
	identity.ScopeKey = authority[0]
	ref := agentbackend.ConversationRef{Session: proof.Caller.Session, Backend: snajpagentNewBackend,
		Member: proof.Caller.Member, Incarnation: proof.Caller.Incarnation, NativeID: proof.Worker.Owner.SessionID}
	grant := runtime.memberHistoryGrant(op.config.Scope, ref.Session, op.Custody.Owner.InstanceID, false)
	if grant == nil {
		http.NotFound(w, r)
		return true
	}
	policy := planDigest(grant.policyRevision + "\x00" + identity.ScopeKey)
	identity.Generation = planDigest(policy + "\x00" + identity.Generation)
	seat := SnajpagentRecoveryHistorySeat{Scope: op.config.Scope, Lead: op.Custody, Conversation: ref, Ready: &proof,
		recovered: len(op.recovery.Recovery) != 0, released: selected, check: op.Check}
	projection, err := s.openSnajpagentRecoveryHistory(ctx, seat, acceptsSnajpagentRecoveryHistory(r.Header))
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	if projection != nil {
		s.serveSnajpagentRecoveryMemberHistory(ctx, w, r, op, seat, grant, projection, identity, cursor, handle)
		return true
	}
	var continuity *history.ProtectedContinuity
	var startup sessionview.StartupAnchor
	var memberDirect func(context.Context, uint64) (*history.MemberDirectInputs, error)
	var caption *snajpagentMemberCaption
	var writers sessionlaunch.WriterContinuity
	resumed := proof.Worker.PreviousOwner != (ownerlaunch.Owner{})
	if proof.Startup != nil || resumed {
		writers, err = op.memberWriterContinuity(ctx, address[0], proof)
		if err != nil {
			http.NotFound(w, r)
			return true
		}
	}
	if proof.Startup != nil {
		startup = *proof.Startup
		store, err := op.Delivery(ctx)
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		receipt := SnajpagentReceiptAdmission{ExpectedReceiptID: op.Roster.RootCreationID, ExpectedReceiptSHA256: grant.audience.receiptSHA256}
		var latest *snajpagentMemberDirectCommit
		if cursor == "" && runtime.services.protected.turns && s.canReadSnajpagentMemberCaption(op) {
			caption = &snajpagentMemberCaption{store: store}
			latest = &caption.commit
		}
		memberDirect = func(ctx context.Context, through uint64) (*history.MemberDirectInputs, error) {
			return readSnajpagentMemberDirectEvidence(ctx, store, ref, writers, through, receipt, latest)
		}
	}
	if resumed {
		if len(writers.Intervals) < 2 || writers.FirstOwner.SessionID != member.Ready.SessionID ||
			writers.FirstOwner.InstanceID != member.Ready.InstanceID || proof.FirstInput.RequestID != member.Ready.InputID {
			http.NotFound(w, r)
			return true
		}
		if startup.Valid() {
			continuity, err = snajpagentProtectedPeerContinuity(writers, proof.Worker.Owner, startup, nil)
		} else {
			continuity, err = snajpagentProtectedContinuity(writers, proof.Worker.Owner, proof.FirstInput.Sequence, proof.FirstInput.RequestID, nil)
		}
		if err != nil {
			http.NotFound(w, r)
			return true
		}
	}
	fork, err := readSnajpagentMemberHistoryFork(op.config.Scope, op.Roster.RootCreationID,
		grant.audience.receiptSHA256, address[0], proof.Worker.Owner, writers)
	leadRole, roleErr := op.Custody.ForkRole()
	if err != nil || (roleErr != nil && !errors.Is(roleErr, sessionlaunch.ErrHeld)) ||
		(roleErr == nil) != (fork != nil) || fork != nil && fork.Operation != leadRole.Operation {
		http.NotFound(w, r)
		return true
	}
	s.serveSnajpagentReadyMemberThread(ctx, w, r, op, grant, identity, snajpagentProtectedSourceRequest{
		dotdir: identity.Directory, executable: filepath.Join(op.config.PackageRoot, "bin", "snajpagent"),
		owner: proof.Worker.Owner, cgroup: op.Custody.Supervisor.ControlGroup, ref: ref,
		policyRevision: policy, initialID: proof.FirstInput.RequestID, initialSequence: proof.FirstInput.Sequence,
		paging: true, turns: runtime.services.protected.turns, startup: startup, fork: fork, continuity: continuity,
		memberDirect: memberDirect, memberCaption: caption, publicWriters: &writers,
	}, cursor, proof, handle)
	return true
}

func (s *Server) serveSnajpagentReadyMemberThread(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, grant *snajpagentHistoryGrant, identity backend.Identity, request snajpagentProtectedSourceRequest,
	cursor backend.HistoryCursor, ready teamruntime.SnajpagentReadyMember, handle string,
) {
	runtime := s.snajpagentHistory
	services := runtime.services.protected
	if request.turns && services.openReader != nil {
		reader, err := services.openReader(ctx, request.executable)
		if err != nil || reader == "" {
			http.NotFound(w, r)
			return
		}
		request.reader = reader
	}
	revision := op.Roster.Revision
	selection := grant.memberTiming.load(revision, identity.ScopeKey)
	var projectionKey string
	if selection.display != nil {
		key := snajpagentPublicHistoryCursorKey(runtime.key, *selection.display)
		projectionKey = hex.EncodeToString(key[:])
	}
	var step *history.ReadStep
	var err error
	checkScope := func(ctx context.Context) error {
		if err := op.Check(ctx); err != nil {
			return err
		}
		if request.reader != "" {
			current, err := services.openReader(ctx, request.executable)
			if err != nil || current != request.reader ||
				step != nil && (grant.ctx.Err() != nil || !services.historyReadSteps(current)) {
				return history.ErrSourceLost
			}
		}
		return nil
	}
	prefer := s.prefersSnajpagentPrimaryMemberDisplay(op, ready, request) && cursor == "" && !selection.strict
	selector := identity.ScopeKey + "\x00" + projectionKey + "\x00" + strconv.FormatBool(selection.strict) + "\x00" + r.URL.RawQuery
	publicRequest := request
	publicRequest.memberDirect = nil
	var publicPin snajpagentPinnedHistory
	var publicProof *snajpagentBoundMemberPublicHistory
	var publicErr error
	var recoveryCheck func(context.Context) error
	// A strict recovery continuation must match a newly admitted witness and cut.
	if s.canRecoverSnajpagentMemberStrict(op, request, prefer, selection) {
		publicPin, publicErr = services.open(ctx, grant.helpers, publicRequest)
		if publicPin.close != nil {
			defer publicPin.close()
		}
		if publicErr == nil && (publicPin.source == nil || publicPin.recheck == nil || publicPin.close == nil) {
			publicErr = history.ErrSourceLost
		}
		if publicErr == nil {
			bound, err := s.bindSnajpagentMemberPublicHistory(ctx, op, grant, ready, publicRequest, publicPin, nil)
			publicErr = err
			if err == nil {
				publicProof = &bound
				defer bound.close()
				scope, check, err := bound.strictRecovery(ctx, request, publicPin, checkScope, s.config.SnajpagentNew.CheckOperator)
				if err != nil {
					http.NotFound(w, r)
					return
				}
				if check != nil {
					recoveryCheck = check
					selector += "\x00" + scope + "\x00" + inputdelivery.Digest(ready.WorkerRef)
				}
			}
		}
	}
	ctx, step, err = beginSnajpagentReadStep(ctx, grant, handle, "member-history", selector,
		request.turns && services.paging && services.historyReadSteps(request.reader))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var lane history.ReadStepLane
	if step != nil {
		defer step.Discard()
		lane = step.Lane()
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		stopGrant := context.AfterFunc(grant.ctx, cancel)
		defer stopGrant()
	}
	if lane != 0 && lane != history.ReadStepStrict && lane != history.ReadStepDisplay {
		http.NotFound(w, r)
		return
	}
	// A strict continuation admitted with a selected display reader already
	// took the exact issued-input fallback. Its selector binds that reader.
	issued := lane == history.ReadStepStrict && selection.display != nil
	if recoveryCheck == nil && (lane == history.ReadStepDisplay || lane == 0 && (selection.display != nil || prefer)) {
		err := func() error {
			if publicErr != nil {
				return publicErr
			}
			pinned := publicPin
			if publicProof == nil {
				var err error
				pinned, err = services.open(ctx, grant.helpers, publicRequest)
				if err != nil || pinned.source == nil || pinned.recheck == nil || pinned.close == nil {
					return history.ErrSourceLost
				}
				defer pinned.close()
			}
			return s.serveSnajpagentMemberPublicHistory(ctx, w, r, op, grant, ready, identity,
				publicRequest, pinned, cursor, selection.display, checkScope, step, publicProof)
		}()
		if err == nil {
			return
		}
		if lane == history.ReadStepDisplay {
			http.NotFound(w, r)
			return
		}
		issued = prefer && errors.Is(err, errSnajpagentMemberDirectIssued)
		outside := prefer && selection.display == nil && (errors.Is(err, errSnajpagentPublicHistoryOutsideScope) ||
			errors.Is(err, history.ErrProtectedUnsupported))
		if !issued && !outside {
			http.NotFound(w, r)
			return
		}
	}
	pinned, err := services.open(ctx, grant.helpers, request)
	if err != nil || pinned.source == nil || pinned.recheck == nil || pinned.close == nil {
		http.NotFound(w, r)
		return
	}
	defer pinned.close()
	checkStrict := func(ctx context.Context) error {
		if recoveryCheck != nil {
			if err := recoveryCheck(ctx); err != nil {
				return err
			}
		} else if err := checkScope(ctx); err != nil {
			return err
		}
		return pinned.recheck(ctx)
	}
	if recoveryCheck != nil && (lane == history.ReadStepDisplay || pinned.active || pinned.state.Active || pinned.idlePin == nil ||
		pinned.snapshot != publicPin.snapshot || pinned.bound != publicPin.bound || pinned.authDirectory != publicPin.authDirectory ||
		pinned.state.Startup != request.startup || checkStrict(ctx) != nil) {
		http.NotFound(w, r)
		return
	}
	source := pinned.source
	var timing *snajpagentHistoryTiming
	roleSHA256 := snajpagentHistoryForkRoleSHA256(request.fork)
	sessionTiming := services.historySessionTiming(request.reader)
	if request.reader != "" && cursor == "" && (roleSHA256 == "" || sessionTiming) {
		source = snajpagentHistoryTimingSource{Source: source, owner: request.owner, sample: &timing,
			activity:      roleSHA256 == "" && services.historyActivity(request.reader),
			sessionTiming: sessionTiming, sessionOnly: roleSHA256 != "", reader: request.reader, fork: request.fork != nil,
			activeTurn: pinned.state.ActiveTurnID, observedAt: pinned.observedAt}
	}
	cursorKey := history.ProtectedPageCursorKey(runtime.key, request.fork, request.continuity)
	reader, err := history.NewReader(history.View{Identity: identity, Conversation: request.ref, Status: "unknown", Watermark: pinned.bound,
		ForkRoleSHA256: roleSHA256}, source, cursorKey)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	proof := snajpagentMemberHistoryProof{identity: identity, reader: request.reader, cursorKey: cursorKey, snapshot: pinned.snapshot}
	page, err := reader.ReadPage(ctx, identity, cursor)
	if recoveryCheck == nil && cursor == "" && !prefer && !selection.strict && errors.Is(err, history.ErrProtectedUnsupported) {
		publicStep := step
		if lane == history.ReadStepStrict {
			publicStep = step.PublicFallback()
			ctx = publicStep.Context(ctx)
		}
		if err := s.serveSnajpagentMemberPublicHistory(ctx, w, r, op, grant, ready, identity, request, pinned, cursor, nil, checkScope, publicStep, nil); err != nil {
			http.NotFound(w, r)
		}
		return
	}
	var progress *history.ReadProgress
	if step != nil && errors.As(err, &progress) {
		check := func(ctx context.Context) error {
			current := grant.memberTiming.load(revision, identity.ScopeKey)
			if current.strict != selection.strict || (current.display == nil) != (selection.display == nil) ||
				current.display != nil && *current.display != *selection.display {
				return history.ErrSourceLost
			}
			if recoveryCheck == nil {
				return errors.Join(checkScope(ctx), pinned.recheck(ctx))
			}
			return checkStrict(ctx)
		}
		if err := s.publishSnajpagentTeamReadProgress(ctx, w, grant, progress, check); err != nil {
			http.NotFound(w, r)
		}
		return
	}
	if err != nil {
		if recoveryCheck == nil && errors.Is(err, context.DeadlineExceeded) && pinned.observe != nil {
			observe := func(ctx context.Context) (sessionview.State, error) {
				if err := checkScope(ctx); err != nil {
					return sessionview.State{}, err
				}
				return pinned.observe(ctx)
			}
			if s.retrySnajpagentMemberPage(r.Context(), w, grant, revision, proof, pinned.bound, observe) {
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	page.ThreadID = identity.ScopeKey
	movingStep := step != nil && step.Cut() != (history.Watermark{}) && step.Cut() != pinned.bound
	if movingStep {
		timing = nil
	}
	var caption backend.TranscriptEntry
	if recoveryCheck == nil && cursor == "" && request.memberCaption != nil && request.reader != "" && !movingStep {
		sample, cancel := snajpagentOptionalMemberRead(ctx)
		caption = s.readSnajpagentMemberCaption(sample, op, grant, request, pinned, timing)
		cancel()
	}
	var observed sessionview.State
	captionAdded := false
	recheck := func(ctx context.Context) error {
		if current := grant.memberTiming.load(revision, identity.ScopeKey).display; current != nil &&
			(!issued || selection.display == nil || *current != *selection.display) {
			return history.ErrSourceLost
		}
		if caption.ItemID == "" {
			return checkStrict(ctx)
		}
		if err := checkScope(ctx); err != nil {
			return err
		}
		state, err := pinned.observe(ctx)
		if err != nil {
			return err
		}
		observed = state
		if captionAdded {
			return request.memberCaption.recheck(ctx, op, grant, state, pinned.state, timing)
		}
		return nil
	}
	var addCaption func(context.Context, *backend.TranscriptPage)
	if caption.ItemID != "" {
		addCaption = func(ctx context.Context, page *backend.TranscriptPage) {
			sample, cancel := snajpagentOptionalMemberRead(ctx)
			defer cancel()
			if request.memberCaption.recheck(sample, op, grant, observed, pinned.state, timing) == nil {
				captionAdded = appendSnajpagentMemberCaption(page, request.ref.Member, caption, timing.turn.TurnID)
			}
		}
	}
	var projection *snajpagentMemberProjection
	if cursor == "" && (issued || selection.strict || recoveryCheck != nil) {
		projection = &snajpagentMemberProjection{revision: revision, strict: true, prior: selection.display, unselected: recoveryCheck != nil}
		if recoveryCheck == nil && (step == nil || step.Cut() == (history.Watermark{}) || step.Cut() == pinned.bound) {
			projection.failures = responseFailureHint(pinned.snapshot)
		}
	}
	var rememberTiming func()
	if timing != nil {
		rememberTiming = func() {
			grant.memberTiming.remember(revision, identity.ScopeKey, snajpagentMemberHistorySample{timing: timing, proof: proof})
		}
	}
	s.publishSnajpagentMemberPage(ctx, w, grant, request.ref.Member, page, recheck, addCaption, rememberTiming, projection)
}

func snajpagentOptionalMemberRead(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-snajpagentTeamPublishReserve))
	}
	return context.WithCancel(ctx)
}

func (s *Server) retrySnajpagentMemberPage(parent context.Context, w http.ResponseWriter, grant *snajpagentHistoryGrant,
	revision uint64, proof snajpagentMemberHistoryProof, bound history.Watermark,
	observe func(context.Context) (sessionview.State, error),
) bool {
	if proof.reader == "" || proof.snapshot.Directory.Inode == 0 || proof.snapshot.Journal.Inode == 0 {
		return false
	}
	// The page deadline may have expired. Keep the same Team authority
	// and pin, and bound the refusal separately under the HTTP request.
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	check := func(ctx context.Context) error {
		current := grant.memberTiming.load(revision, proof.identity.ScopeKey)
		if ctx.Err() != nil || runtime.grants[grant.audience.receipt] != grant ||
			current.proof != proof || !proof.matchesSelection(current.display) {
			return history.ErrSourceLost
		}
		state, err := observe(ctx)
		if err != nil || (history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != bound {
			return history.ErrSourceLost
		}
		return ctx.Err()
	}
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil || check(ctx) != nil || transport.boundJSON(ctx) != nil {
		return false
	}
	defer transport.abortUnfinished()
	transport.checkPublication = check
	transport.Header().Set("X-Workspace-History-Retry", "1")
	s.writeJSON(transport, http.StatusServiceUnavailable, struct{}{})
	transport.finish()
	return true
}

func (s *Server) retainedSnajpagentTeam(slug string) bool {
	_, ok := s.loadRetainedSnajpagentTeam(slug)
	return ok
}

func (s *Server) loadRetainedSnajpagentTeam(slug string) (session.BackendBinding, bool) {
	binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(slug)
	return binding, err == nil && binding.Backend == snajpagentNewBackend
}

// SnajpagentSixWriterBinding sizes deadlines using an already validated
// retained binding. It grants no lifecycle or History authority.
func SnajpagentSixWriterBinding(binding session.BackendBinding) bool {
	if binding.Backend != snajpagentNewBackend || binding.State != "ready" || binding.Revision != 13 ||
		len(binding.Conversations) != 6 || binding.Conversations[0].Address != "lead" {
		return false
	}
	for _, row := range binding.Conversations {
		if row.State != "ready" {
			return false
		}
	}
	return true
}

func snajpagentTeamThreadContext(parent context.Context, archived bool, binding session.BackendBinding) (context.Context, context.CancelFunc) {
	if archived && SnajpagentSixWriterBinding(binding) {
		return context.WithTimeout(parent, 30*time.Second)
	}
	return context.WithTimeout(parent, snajpagentTeamReadTimeout)
}

// Ordinary roster polling publishes retained membership only. Selected
// activity and peer status have separate scoped reads.
func (s *Server) snajpagentTeamStatsAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	started := time.Now()
	if !s.retainedSnajpagentTeam(summary.Slug) {
		return false
	}
	params, queryErr := url.ParseQuery(r.URL.RawQuery)
	address, peers, roster := params["member"], params["peers"], params["roster"]
	memberRead := len(params) == 1 && len(address) == 1 && address[0] != ""
	peerRead := len(params) == 2 && len(peers) == 1 && peers[0] != "" && len(roster) == 1 && roster[0] != ""
	teamRead := len(params) == 1 && len(roster) == 1 && roster[0] != ""
	if queryErr != nil || !s.snajpagentHistoryIngress(r) || r.URL.RawPath != "" || r.URL.ForceQuery ||
		(r.URL.RawQuery != "" && !memberRead && !peerRead && !teamRead) {
		http.NotFound(w, r)
		return true
	}
	// Scope custody, optional samples and final admission share the Team
	// read window. Individual peer samples have their own shorter deadline.
	ctx, cancel := context.WithTimeout(r.Context(), snajpagentTeamReadTimeout)
	defer cancel()
	op, err := OpenSnajpagentTeamScope(ctx, s.snajpagentTeamRetainedReadConfig(r, summary.Slug), false, false, "", nil)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer op.Close(ctx)
	w.Header().Set("Cache-Control", "no-store")
	if peerRead {
		s.snajpagentPeerActivity(ctx, w, r, op, peers[0], roster[0])
		return true
	}
	if memberRead {
		// The mounted Activity request waits six seconds. Keep optional
		// work inside that existing window even when the server can read longer.
		s.snajpagentMemberActivity(ctx, w, r, op, address[0], started.Add(6*time.Second))
		return true
	}
	if teamRead {
		s.snajpagentTeamActivity(ctx, w, r, op, roster[0])
		return true
	}
	result := []teamActivity{{Address: "lead", Role: "lead", State: "ready"}}
	if op.Roster != nil {
		for _, member := range op.Roster.Members {
			result = append(result, snajpagentTeamActivityRow(member))
		}
	}
	if op.Check(ctx) != nil {
		http.NotFound(w, r)
		return true
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": result}, op.Check)
	return true
}

func snajpagentTeamActivityRow(member teamruntime.SnajpagentRosterMember) teamActivity {
	state := "creating"
	if member.Ready != nil {
		state = "ready"
	}
	return teamActivity{Address: member.Selection.Address, Role: member.Selection.Role,
		Access: member.Selection.Access, State: state}
}

func (s *Server) snajpagentMemberActivity(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, address string, offerDeadline time.Time,
) {
	member, exists := op.member(address)
	scopes := r.Header.Values(snajpagentConversationScopeHeader)
	if !exists || !s.snajpagentLiveActivity() || member.Ready == nil || len(scopes) != 1 ||
		scopes[0] != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
		http.NotFound(w, r)
		return
	}
	row := snajpagentTeamActivityRow(member)
	unavailable := func() {
		if op.Check(ctx) != nil {
			http.NotFound(w, r)
			return
		}
		row.Error = "Activity unavailable"
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": []teamActivity{row}}, op.Check)
	}
	var fresh hostcontroller.HostObservation
	verify := func(ctx context.Context) (teamruntime.SnajpagentReadyMember, error) {
		proof, running, err := op.verifyReadyMember(ctx, address, s.config.SnajpagentNew.HostHelper)
		if err != nil {
			return proof, err
		}
		fresh = running
		return proof, op.Check(ctx)
	}
	if err := withSnajpagentMemberActivitySample(ctx, verify, func(sample context.Context, proof teamruntime.SnajpagentReadyMember) error {
		dotdir, owner := proof.Caller.Identity.Directory, proof.Worker.Owner
		executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
		group := op.Custody.Supervisor.ControlGroup
		client, peer, err := ownerlaunch.ConnectView(sample, dotdir, executable, owner, group)
		if err != nil {
			return err
		}
		defer client.Close()
		snapshot, state, attached, err := readSnajpagentMemberActivity(sample, client, peer, dotdir, executable, owner, group, scopes[0])
		if err != nil {
			return err
		}
		if err := errors.Join(op.Check(sample), peer(sample)); err != nil {
			return err
		}
		var offer string
		var checkDirectory bool
		if attached == "0" && snapshot.CurrentState == "idle" {
			offerCtx, cancel := context.WithDeadline(ctx, offerDeadline)
			defer cancel()
			host, _ := s.snajpagentHistory.services.protected.host.(snajpagentMemberOfferHost)
			if host != nil {
				offer = snajpagentSampleMemberOffer(offerCtx, func(ctx context.Context) string {
					var selection string
					selection, checkDirectory = s.snajpagentMemberDirectOffer(ctx, host, op, proof, fresh, client, state, scopes[0])
					return selection
				})
			}
			if offer != "" {
				// Room and enrollment can outlive the first STATE window. Join
				// the result only to a new sample of the same selected owner.
				deadline, _ := offerCtx.Deadline()
				deadline = deadline.Add(-snajpagentTeamPublishReserve)
				if limit := time.Now().Add(snajpagentMemberStateTimeout); limit.Before(deadline) {
					deadline = limit
				}
				current, cancel := context.WithDeadline(offerCtx, deadline)
				defer cancel()
				view, checkPeer, err := ownerlaunch.ConnectView(current, dotdir, executable, owner, group)
				if err != nil {
					offer = ""
				} else {
					defer view.Close()
					latest, latestState, latestAttached, readErr := readSnajpagentMemberActivity(current, view, checkPeer, dotdir, executable, owner, group, scopes[0])
					if readErr != nil || checkPeer(current) != nil {
						offer = ""
					} else {
						if latestState != state || latestAttached != "0" || !view.Supports(sessionview.DirectSubmitCapability) ||
							!view.Supports("receipts") || op.config.Check(current, op.transition, true) != nil {
							offer = ""
						}
						snapshot, state, attached, peer = latest, latestState, latestAttached, checkPeer
					}
				}
				if offer == "" {
					readMemberOfferFailure(current, "fresh_state")
				}
			}
		}
		runtime := s.snajpagentHistory
		grant := runtime.memberHistoryGrant(op.config.Scope, proof.Caller.Session, op.Custody.Owner.InstanceID, false)
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		var counts string
		if grant != nil && runtime.grants[op.config.Scope] == grant {
			current := grant.memberTiming.load(op.Roster.Revision, scopes[0])
			selected := current.proof.matchesSelection(current.display)
			counts = current.timing.apply(&snapshot, owner, state, selected)
			if selected && snajpagentWantsSessionTiming(r) {
				current.timing.applySessionTiming(&snapshot, owner, state, runtime.services.protected)
			}
			snapshot.WaitUntilMS = grant.memberWake(op.Roster.Revision, scopes[0], row.Address, snapshot, owner, state, nil, "")
		}
		if member.Ready.Startup != nil && state.Startup == *member.Ready.Startup && state.Provider == teamWorkerProvider(op.Custody.Spec.Worker) {
			settings := memberSettings(state)
			s.observeMemberChange(op, member, &settings)
			row.Settings = &settings
		}
		row.Snapshot = &snapshot
		s.publishSnajpagentMemberActivity(ctx, w, row, attached, offer, counts,
			func(ctx context.Context) error { return errors.Join(op.Check(ctx), peer(ctx)) },
			func(ctx context.Context) bool {
				if checkDirectory && !ownerlaunch.MatchesManagedAuthDirectory(s.config.SnajpagentNew.AuthDirectory, state.AuthDirectory) {
					readMemberOfferFailure(ctx, "fresh_state")
					return false
				}
				return true
			})
		return nil
	}); err != nil {
		unavailable()
	}
}

func snajpagentSampleMemberOffer(ctx context.Context, read func(context.Context) string) string {
	deadline, ok := ctx.Deadline()
	if !ok {
		return ""
	}
	// Leave time for enrollment pipe cleanup, a fresh STATE if successful,
	// and publication even when the optional proof exhausts its own budget.
	deadline = deadline.Add(-snajpagentTeamPublishReserve - snajpagentMemberOfferRefreshReserve - 100*time.Millisecond)
	optional, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if optional.Err() != nil {
		return ""
	}
	offer := read(optional)
	if optional.Err() != nil {
		readMemberOfferFailure(optional, "budget")
		return ""
	}
	return offer
}

func (s *Server) publishSnajpagentMemberActivity(ctx context.Context, w http.ResponseWriter, row teamActivity,
	attached, offer, counts string, recheck func(context.Context) error, checkOffer func(context.Context) bool,
) {
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": []teamActivity{row}}, func(ctx context.Context) error {
		if err := recheck(ctx); err != nil {
			return err
		}
		if attached != "" {
			w.Header().Set(snajpagentControllerAttachedHeader, attached)
		}
		if offer != "" && (checkOffer == nil || checkOffer(ctx)) {
			w.Header().Set(snajpagentSendFrontierHeader, offer)
		}
		if counts != "" {
			w.Header().Set(snajpagentTurnCountsHeader, counts)
		}
		return nil
	})
}

// Keep the verified Team witness and the native sample in the same request.
func withSnajpagentMemberActivitySample(ctx context.Context,
	verify func(context.Context) (teamruntime.SnajpagentReadyMember, error),
	sample func(context.Context, teamruntime.SnajpagentReadyMember) error,
) error {
	proof, err := verify(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	readCtx, cancel := context.WithTimeout(ctx, snajpagentMemberStateTimeout)
	defer cancel()
	return sample(readCtx, proof)
}

func readSnajpagentMemberActivity(ctx context.Context, client *sessionview.Client, peer func(context.Context) error,
	dotdir, executable string, owner ownerlaunch.Owner, group, scope string,
) (backend.ActivitySnapshot, sessionview.State, string, error) {
	state, err := client.NextState(ctx)
	snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), scope)
	if err != nil || !proved || peer == nil || client.Identity() != (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) {
		return backend.ActivitySnapshot{}, sessionview.State{}, "", sessionview.ErrIdentity
	}
	snapshot.TurnPhase = ownerlaunch.ActivityPhase(dotdir, owner, state)
	return snapshot, state, sampleSnajpagentController(ctx, dotdir, executable, owner, group), nil
}

// The protected lead already holds registered transition, runtime and Team
// read admission. Build this panel under that same custody through flush.
func (s *Server) setSnajpagentTeamPage(ctx context.Context, r *http.Request, data *pageData, lead *snajpagentHistoryLead) (*snajpagentRoomLanding, error) {
	if !s.snajpagentTeamPackageAvailable() || s.checkSnajpagentTeamOperator(ctx, r) != nil ||
		s.config.SnajpagentNew.CheckTeam(ctx) != nil {
		if lead.roomRoster != nil {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		return nil, nil
	}
	scope := lead.audience.receipt
	var room *snajpagentRoomLanding
	var roster teamruntime.SnajpagentRoster
	if lead.roomRoster != nil {
		roster = *lead.roomRoster
		if !matchesSnajpagentRoomLanding(lead, roster) {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		landing := lead.recoveredLanding
		if landing == nil {
			landing = s.snajpagentHistory.services.roomLanding
		}
		if landing == nil {
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
		var err error
		room, err = landing.read(ctx, lead, roster)
		if err != nil {
			return nil, err
		}
		if room == nil || !room.valid(roster.RoomIRC) {
			if room != nil && room.release != nil {
				room.release()
			}
			return nil, teamruntime.ErrSnajpagentTeamHeld
		}
	} else {
		teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
		if err != nil {
			return nil, nil
		}
		roster, err = teams.LoadSnajpagent(scope.Slug)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
	}
	writable := s.snajpagentGatewayTurns() == GatewayTurnsWrite && s.requireSnajpagentTeamAdmission(scope.Slug) == nil
	view := &teamManagementView{RosterRevision: roster.Revision, CanAdd: writable && !lead.custody.Spec.Worker.NativeDirect, Rows: []teamMemberView{{Address: "lead", Role: "lead", State: "ready", StateLabel: "ready", Stats: true,
		Model: data.ProtectedSettingsModel, Effort: data.ProtectedSettingsEffort}}}
	for _, member := range roster.Members {
		selection := member.Selection
		row := teamMemberView{Address: selection.Address, Role: selection.Role, State: "creating", StateLabel: "Awaiting first assignment",
			Model: selection.Model, Effort: selection.Effort, Access: selection.Access}
		if member.Ready != nil {
			row.State, row.StateLabel = "ready", "ready"
			row.Stats = true
			if !lead.recovered && teamWorkerSelectable(lead.custody.Spec.Descriptor.AppStorePath, lead.custody.Spec.Worker, member) {
				if view.WorkerModels == nil {
					view.WorkerModels = teamWorkerModels(s.config.SnajpagentNew.teamMenu(lead.custody.Spec.Descriptor.AppStorePath, lead.receipt), teamWorkerProvider(lead.custody.Spec.Worker))
					view.SettingsHelp = "The worker uses the new model and reasoning effort on its next request. Its provider stays the same."
				}
				row.CanSettings = writable && len(view.WorkerModels) > 0
				row.Model, row.Effort = "", ""
			} else if member.Ready.Startup != nil {
				row.SettingsReason = "This worker needs a newer runtime to change models."
			}
			row.Scope = s.snajpagentTeamMemberScope(&roster, member, lead.custody.Owner.InstanceID)
			row.ProtectedHistory = true
			if !lead.recovered && member.Ready.Startup != nil && roster.RoomIRC != nil && s.snajpagentProtectedDirect() {
				row.DirectKey = inputdelivery.Digest([]string{"member-direct-browser-v1", roster.SessionIncarnation, member.Incarnation})
				data.ProtectedMemberSend = true
			}
		}
		view.Rows = append(view.Rows, row)
	}
	data.TeamIRCAutomatic = lead.receipt.Request.Team != nil
	if data.TeamIRCAutomatic {
		view.CanAdd = writable && !lead.recovered && s.installedTeams != nil && s.installedTeams.Catalog != nil &&
			s.installedTeams.Catalog.CatalogDigest == lead.receipt.Request.Team.Preset.CatalogDigest &&
			canGrowRoom(lead.custody.Spec.Worker, lead.custody.Spec.Descriptor.AppStorePath, lead.receipt, &roster)
		view.RetryAddOnly = view.CanAdd && (len(roster.Members) >= s.installedTeams.Catalog.Capacity.RequiredNativeChildThreads ||
			roster.Members[len(roster.Members)-1].Ready == nil)
		if view.CanAdd && view.WorkerModels == nil {
			view.WorkerModels = teamWorkerModels(s.config.SnajpagentNew.teamMenu(lead.custody.Spec.Descriptor.AppStorePath, lead.receipt), teamWorkerProvider(lead.custody.Spec.Worker))
			view.CanAdd = len(view.WorkerModels) > 0
		}
		if room != nil {
			room.setPage(data)
		} else {
			setSnajpagentRoomPage(data, roster.RoomIRC, lead.custody)
		}
	} else if grant := roster.IRC; grant != nil && grant.LeadSession == lead.custody.Owner.SessionID &&
		grant.LeadInstance == lead.custody.Owner.InstanceID {
		data.TeamIRCLookupGeneration = grant.Generation
		for _, member := range roster.Members {
			if member.Selection.Address == grant.Member && member.Ready != nil &&
				member.Ready.SessionID == grant.MemberSession && member.Ready.InstanceID == grant.MemberInstance {
				data.TeamIRCLookupMember = grant.Member
				break
			}
		}
	}
	data.TeamCount = countSnapshot{Known: true, Value: len(view.Rows), ObservedAt: time.Now().UTC().Format(time.RFC3339)}
	data.TeamView, data.ProtectedTeam, data.TeamExecutionAccess = view, true, "full_access"
	data.TeamRoles = teamRoles(s.directTeamPresets())
	if data.TeamIRCAutomatic && view.CanAdd {
		data.TeamRoleDefaults = s.roleDefaults(&teamruntime.Roster{PresetID: lead.receipt.Request.Team.Preset.ID}, data.TeamRoles)
	}
	data.TeamOperatorScope = SnajpagentTeamScopeKey(lead.binding)
	data.protectedTeamContinuity = inputdelivery.Digest(roster)
	return room, nil
}

// The protected Team landing already holds the roster through publication.
func setSnajpagentRoomPage(data *pageData, room *teamruntime.SnajpagentIRCRoom, custody sessionlaunch.LeadCustody) {
	if room == nil || room.SupervisorSHA256 != inputdelivery.Digest(custody.Supervisor.WorkerHost()) {
		return
	}
	if len(room.Owners) > 0 && room.Owners[0].Session == custody.Owner.SessionID &&
		room.Owners[0].Instance == custody.Owner.InstanceID &&
		room.Owners[0].WorkerSHA256 == inputdelivery.Digest(custody.Worker) {
		data.TeamIRCLookupGeneration = room.Generation
		data.TeamIRCClosing = room.State == "closing"
	}
	if room.State == "enabled" {
		data.TeamIRCGeneration = room.Generation
	}
}

// dispatchSnajpagentArchivedTeamRead precedes ordinary session lookup. The
// archive-owned read is available only through the protected member scope.
func (s *Server) dispatchSnajpagentArchivedTeamRead(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) != 2 || parts[1] != "team-thread" || !s.retainedSnajpagentTeam(parts[0]) {
		return false
	}
	tracking, err := session.FindSnajpagentTracking(s.config.Workspace, parts[0])
	if err != nil || tracking == nil || !tracking.Archived {
		return false
	}
	if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/sessions/"+parts[0]+"/team-thread" || !s.snajpagentTeamThreadAPI(w, r, tracking) {
		http.NotFound(w, r)
	}
	return true
}

func (s *Server) serveSnajpagentArchivedMember(ctx context.Context, w http.ResponseWriter, r *http.Request, slug, address string,
	cursor backend.HistoryCursor,
) {
	runtime := s.snajpagentHistoryIssuer()
	if r.Method != http.MethodGet || s.checkSnajpagentTeamOperator(ctx, r) != nil || runtime == nil {
		http.NotFound(w, r)
		return
	}
	archived, err := s.openSnajpagentArchivedHistory(ctx, s.snajpagentHistoryScope(slug))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer archived.release()
	grant := runtime.memberHistoryGrant(archived.audience.receipt, archived.audience.handle.Conversation.Session,
		archived.audience.handle.Generation, true)
	if grant == nil || grant.audience != archived.audience {
		http.NotFound(w, r)
		return
	}
	roster, err := archivedTeamRoster(archived)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	for i, m := range roster.Members {
		if m.Selection.Address != address {
			continue
		}
		memberScope := s.snajpagentTeamMemberScope(&roster, m, archived.record.OperationID)
		authority := r.Header.Values(snajpagentConversationScopeHeader)
		seal := archived.record.Cohort.Members[i]
		if memberScope == "" || len(authority) != 1 || authority[0] != memberScope || m.Ready == nil || m.Ready.InputID != seal.FirstInput.RequestID ||
			!seal.matchesOrigin(seal.FirstInput, m.Ready.Startup) ||
			m.AddID != seal.Worker.Worker.AddID || m.Incarnation != seal.Worker.Worker.MemberIncarnation {
			break
		}
		cut := archived.record.Cohort.memberCut(i)
		if archived.memberContinuity == nil {
			break
		}
		writers, err := archived.memberContinuity(ctx, address)
		if err != nil || !seal.matchesOrigin(writers.FirstInput, writers.Startup) || writers.FirstOwner.SessionID != m.Ready.SessionID ||
			writers.FirstOwner.InstanceID != m.Ready.InstanceID {
			break
		}
		var continuity *history.ProtectedContinuity
		if seal.Startup.Valid() {
			continuity, err = snajpagentProtectedPeerContinuity(writers, cut.Owner, seal.Startup, &cut)
		} else {
			continuity, err = snajpagentProtectedContinuity(writers, cut.Owner, seal.FirstInput.Sequence, seal.FirstInput.RequestID, &cut)
		}
		if err != nil {
			break
		}
		ref := agentbackend.ConversationRef{Session: roster.Scope(), Backend: snajpagentNewBackend,
			Member: address, Incarnation: m.Incarnation, NativeID: cut.Owner.SessionID}
		policy := planDigest(grant.policyRevision + "\x00" + memberScope)
		id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: memberScope, ConversationID: cut.Owner.SessionID,
			Generation: planDigest(policy + "\x00" + cut.Owner.InstanceID), Directory: cut.Dotdir}
		admission := history.StoppedProtectedAdmission{Conversation: ref, Identity: id, Journal: cut,
			PolicyRevision: policy, InitialID: seal.FirstInput.RequestID, InitialSequence: seal.FirstInput.Sequence,
			Turns: s.snajpagentLiveActivity(), Continuity: continuity, Startup: seal.Startup}
		admission.Fork, err = readSnajpagentMemberHistoryFork(archived.audience.receipt, roster.RootCreationID,
			archived.record.LeadCut().ReceiptSHA256, address, cut.Owner, writers)
		leadRole := archived.leadContinuity.ForkOrigin.Role
		if err != nil || (!leadRole.IsZero()) != (admission.Fork != nil) ||
			admission.Fork != nil && admission.Fork.Operation != leadRole.Operation {
			break
		}
		if seal.Startup.Valid() {
			store, err := openSnajpagentArchiveDelivery(ctx, archived.audience.receipt, 2, archived.recheck)
			if err != nil {
				break
			}
			receipt := SnajpagentReceiptAdmission{ExpectedReceiptID: roster.RootCreationID, ExpectedReceiptSHA256: archived.record.LeadCut().ReceiptSHA256}
			admission.MemberDirect, err = readSnajpagentMemberDirectInputs(ctx, store, ref, writers, cut.Sequence, receipt)
			if errors.Join(err, store.Close(context.WithoutCancel(ctx))) != nil {
				break
			}
		}
		reader, err := grant.helpers.OpenStoppedProtectedReader(ctx, admission, runtime.key,
			func(ctx context.Context, current history.StoppedProtectedAdmission) error {
				if current != admission || archived.recheck(ctx) != nil || s.checkSnajpagentTeamOperator(ctx, r) != nil {
					return history.ErrSourceLost
				}
				return nil
			})
		if err != nil {
			break
		}
		defer reader.Close()
		page, err := reader.ReadPage(ctx, id, cursor)
		if err != nil || reader.Recheck(ctx) != nil || s.checkSnajpagentTeamOperator(ctx, r) != nil {
			break
		}
		page.ThreadID = memberScope
		s.publishSnajpagentMemberPage(ctx, w, grant, address, page, func(ctx context.Context) error {
			return errors.Join(reader.Recheck(ctx), s.checkSnajpagentTeamOperator(ctx, r))
		}, nil, nil, nil)
		return
	}
	http.NotFound(w, r)
}

func archivedTeamRoster(archived *snajpagentArchivedHistory) (teamruntime.SnajpagentRoster, error) {
	var zero teamruntime.SnajpagentRoster
	c := archived.record.Cohort
	if c == nil || archived.record.Phase != "drained" {
		return zero, teamruntime.ErrSnajpagentTeamHeld
	}
	scope := archived.audience.receipt
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return zero, err
	}
	roster, err := teams.LoadSnajpagent(scope.Slug)
	if err != nil || len(roster.Members) != len(c.Members) || !c.matchesTerminalRoster(roster) {
		return zero, teamruntime.ErrSnajpagentTeamHeld
	}
	return roster, nil
}

func (s *Server) setSnajpagentArchivedTeamPage(ctx context.Context, r *http.Request, data *pageData, archived *snajpagentArchivedHistory) {
	if s.checkSnajpagentTeamOperator(ctx, r) != nil {
		return
	}
	roster, err := archivedTeamRoster(archived)
	if err != nil {
		return
	}
	view := &teamManagementView{Rows: []teamMemberView{{Address: "lead", State: "archived", StateLabel: "Archived"}}}
	for _, m := range roster.Members {
		if m.Ready == nil {
			return
		}
		view.Rows = append(view.Rows, teamMemberView{Address: m.Selection.Address, State: "archived", StateLabel: "Archived",
			Model: m.Selection.Model, Effort: m.Selection.Effort, Access: m.Selection.Access, ProtectedHistory: true,
			Scope: s.snajpagentTeamMemberScope(&roster, m, archived.record.OperationID)})
	}
	data.TeamCount = countSnapshot{Known: true, Value: len(view.Rows), ObservedAt: time.Now().UTC().Format(time.RFC3339)}
	data.TeamView, data.ProtectedTeam = view, true
	data.protectedTeamContinuity = inputdelivery.Digest(roster)
}
