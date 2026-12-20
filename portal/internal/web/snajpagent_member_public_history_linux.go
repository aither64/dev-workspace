//go:build linux

package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type snajpagentMemberStartupSource struct {
	admission  history.PublicDisplayAdmission
	startup    ownerlaunch.ManagedStartupWitness
	files      snajpagentPublicHistoryFiles
	checkFiles func() error
}

var errSnajpagentMemberDirectIssued = errors.New("selected member has issued Direct input")

// Primary display requires a separately declared writer alongside the retained writer.
func (installed *SnajpagentNewServices) isPrimaryHistoryWriter(app string) bool {
	return installed.isPrimaryPairedWriter(app) && installed.RetainedPairedWriter != nil &&
		app != installed.RetainedPairedWriter.PackageRoot
}

func (s *Server) prefersSnajpagentPrimaryMemberDisplay(op *SnajpagentTeamScope, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest,
) bool {
	app := op.Custody.Spec.Descriptor.AppStorePath
	return s.config.SnajpagentNew.isPrimaryHistoryWriter(app) && op.config.PackageRoot == app &&
		request.startup.Valid() && request.reader != "" && request.fork == nil && request.continuity == nil &&
		snajpagentMemberDirectRoom(op, ready) != nil
}

func (s *Server) qualifiedSnajpagentMemberStartup(op *SnajpagentTeamScope, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory, primaryDisplay bool,
) (teamruntime.SnajpagentRosterMember, bool) {
	installed := s.config.SnajpagentNew
	lead := op.Custody.Spec.Worker
	member, found := op.member(request.ref.Member)
	retained := installed.isRetainedPairedWriter(op.Custody.Spec.Descriptor.AppStorePath)
	primary := primaryDisplay && s.prefersSnajpagentPrimaryMemberDisplay(op, ready, request) && member.PackageRoot == op.config.PackageRoot
	if (!retained && !primary) || !found || member.Ready == nil || member.Ready.Startup == nil || ready.Startup == nil ||
		*member.Ready.Startup != request.startup || *ready.Startup != request.startup ||
		ready.Worker.Owner != request.owner || ready.Worker.PreviousOwner != (ownerlaunch.Owner{}) ||
		member.Ready.InstanceID != request.owner.InstanceID || member.Ready.SessionID != request.owner.SessionID ||
		request.continuity != nil || request.reader == "" || pinned.observe == nil ||
		pinned.state.Startup != request.startup || lead.Action != supervisor.WorkerStart || !lead.Fork.IsZero() ||
		!lead.NativeTeamFallback || !lead.FixedPrimarySelection || lead.NativeDirect || lead.AllowPrimarySelection || lead.PrimaryDaybreak {
		return teamruntime.SnajpagentRosterMember{}, false
	}
	return member, true
}

// Resolve the original managed Startup source using the caller's existing pin.
// A caller still needs its own delivery and publication proofs.
func (s *Server) bindSnajpagentMemberStartupSource(ctx context.Context, op *SnajpagentTeamScope,
	ready teamruntime.SnajpagentReadyMember, request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory,
	receipt snajpagentCreationReceipt, member teamruntime.SnajpagentRosterMember,
) (snajpagentMemberStartupSource, error) {
	var zero snajpagentMemberStartupSource
	installed := s.config.SnajpagentNew
	authDirectory := s.snajpagentHistory.services.protected.authDirectory
	if !ownerlaunch.MatchesManagedAuthDirectory(authDirectory, pinned.authDirectory) {
		return zero, sessionlaunch.ErrHeld
	}
	if receipt.ReceiptID != op.Roster.RootCreationID || receipt.Request.Kind != "new" || receipt.Request.Team == nil || receipt.Request.Fork != nil ||
		receipt.Request.Profile != providerconfig.Gateway || len(receipt.Request.InitialInput.AttachmentIDs) != 0 ||
		receipt.Request.InitialInput.PrivateInputSHA256 != "" || !matchesSnajpagentLeadCommitment(op.Custody, receipt) {
		return zero, sessionlaunch.ErrHeld
	}
	role, addID, found := receipt.Request.Team.member(request.ref.Member)
	if !found || role != member.Selection || addID != member.AddID || request.startup.ContextSHA256 != member.HostContextSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{HostProvider: receipt.Request.HostProvider,
		Profile: receipt.Request.Profile, Model: role.Model, Effort: role.Effort})
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	expected, err := prepareSnajpagentFullRoleConfig(config, role.Address, receipt.Snajpagent, installed.providerMenu(receipt.Snajpagent))
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	launch, err := supervisor.ReadWorkerLaunch(op.Custody.Spec.InstanceDirectory, op.Custody.Supervisor,
		ready.WorkerRef, request.owner, request.executable, authDirectory)
	worker := launch.Request
	if err != nil || worker.Action != supervisor.WorkerStart || !worker.IRCStartupPeer ||
		!worker.NativeTeamFallback || worker.NativeDirect || worker.AllowPrimarySelection || worker.PrimaryDaybreak ||
		worker.HostContextSHA256 != request.startup.ContextSHA256 || worker.ConfigDigest != member.ConfigDigest ||
		launch.Native.Dotdir != request.dotdir || !bytes.Equal(launch.Config, expected) {
		return zero, sessionlaunch.ErrHeld
	}
	gateway, ok := providerconfig.ManagedGatewayKeyPath(launch.Config)
	if !ok {
		return zero, sessionlaunch.ErrHeld
	}
	files, err := sampleSnajpagentPublicHistoryFiles(launch.Native.ConfigPath, gateway, authDirectory, pinned.authDirectory)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}

	readStartup := pinned.idlePin.ReadManagedPeerStartupWitness
	if pinned.active {
		readStartup = pinned.activePin.ReadManagedPeerStartupWitness
	}
	startup, err := readStartup(request.startup)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}

	checkFiles := func() error {
		current, err := readStartup(request.startup)
		if err != nil || current != startup || !files.unchanged() {
			return history.ErrSourceLost
		}
		return nil
	}
	return snajpagentMemberStartupSource{admission: history.PublicDisplayAdmission{
		ProtectedAdmission: history.ProtectedAdmission{Conversation: request.ref, Pin: pinned.idlePin,
			PolicyRevision: request.policyRevision, Startup: request.startup},
		ActivePin: pinned.activePin, Reader: request.reader, Config: launch.Native.ConfigPath, ConfigSHA256: worker.ConfigDigest,
		AuthDir: authDirectory, AuthDirectory: ownerlaunch.JournalFileID{Device: pinned.authDirectory.Device, Inode: pinned.authDirectory.Inode},
		AuthRevisionSHA256: startup.AuthRevisionSHA256, InputSHA256: planDigest(""), StartupWitness: startup.Startup,
		MemberRoom: snajpagentTeamIRCEndpoint(*op.Roster),
	}, startup: startup, files: files, checkFiles: checkFiles}, nil
}

type snajpagentOpenedMemberPublicHistory struct {
	source  history.Source
	display snajpagentPublicHistoryReader
	files   snajpagentPublicHistoryFiles
	observe func(context.Context) (sessionview.State, error)
	close   func()
}

func (s *Server) openSnajpagentMemberPublicHistory(ctx context.Context, op *SnajpagentTeamScope,
	grant *snajpagentHistoryGrant, pool *history.HelperPool, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory,
	selected *snajpagentPublicHistoryReader, checkScope func(context.Context) error,
) (snajpagentOpenedMemberPublicHistory, error) {
	var result snajpagentOpenedMemberPublicHistory
	member, qualified := s.qualifiedSnajpagentMemberStartup(op, ready, request, pinned, true)
	if !qualified {
		if s.prefersSnajpagentPrimaryMemberDisplay(op, ready, request) && pinned.state.Startup != request.startup {
			return result, history.ErrSourceLost
		}
		return result, errSnajpagentPublicHistoryOutsideScope
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit)
	if err != nil {
		return result, history.ErrSourceLost
	}
	keep := false
	defer func() {
		if !keep {
			_ = retained.directory.Close()
		}
	}()
	if retained.facts.ReceiptSHA256 != grant.audience.receiptSHA256 {
		return result, history.ErrSourceLost
	}
	bound, err := s.bindSnajpagentMemberStartupSource(ctx, op, ready, request, pinned, retained.receipt, member)
	if err != nil {
		return result, history.ErrSourceLost
	}
	startup, files := bound.startup, bound.files
	ownerKey := snajpagentPublicHistoryOwnerKey(request.ref, grant.audience.receiptSHA256, request.owner,
		bound.admission.ConfigSHA256, bound.admission.AuthDir, pinned.authDirectory)
	// Ready and the later named startup witness both participate in cursor selection.
	witness := snajpagentPublicHistoryWitness{Schema: 1, startup: startup, AuthRevisionSHA256: startup.AuthRevisionSHA256,
		OwnerSHA256: planDigest(ownerKey + "\x00" + inputdelivery.Digest(request.startup))}
	display := snajpagentPublicHistoryReader{executable: request.reader, witness: witness}
	if selected != nil && *selected != display {
		return result, history.ErrSourceLost
	}

	store, err := op.Delivery(ctx)
	if err != nil {
		return result, err
	}
	if err := requireSnajpagentMemberPublicInputs(ctx, store, request); err != nil {
		return result, err
	}
	source, err := pool.PublicDisplaySource(bound.admission)
	if err != nil {
		return result, history.ErrSourceLost
	}
	observe := func(ctx context.Context) (sessionview.State, error) {
		if err := checkScope(ctx); err != nil {
			return sessionview.State{}, err
		}
		currentReceipt, err := readAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit, retained.admission, retained.directory)
		if err != nil || currentReceipt.facts != retained.facts {
			return sessionview.State{}, history.ErrSourceLost
		}
		current, err := teamruntime.ReadSnajpagentReadyMember(ctx, store, request.ref.Session, member)
		if err != nil || current.Startup == nil || *current.Startup != request.startup ||
			current.Caller != ready.Caller || current.WorkerRef != ready.WorkerRef || current.Worker != ready.Worker {
			return sessionview.State{}, history.ErrSourceLost
		}
		state, err := pinned.observe(ctx)
		if err != nil || state.Startup != request.startup || state.AuthDirectory != pinned.authDirectory {
			return sessionview.State{}, history.ErrSourceLost
		}
		if err := bound.checkFiles(); err != nil {
			return sessionview.State{}, err
		}
		return state, requireSnajpagentMemberPublicInputs(ctx, store, request)
	}
	keep = true
	return snajpagentOpenedMemberPublicHistory{source: source, display: display, files: files,
		observe: observe, close: func() { _ = retained.directory.Close() }}, nil
}

func (s *Server) serveSnajpagentMemberPublicHistory(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, grant *snajpagentHistoryGrant, ready teamruntime.SnajpagentReadyMember, identity backend.Identity,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory, cursor backend.HistoryCursor,
	selected *snajpagentPublicHistoryReader, checkScope func(context.Context) error,
) error {
	var diagnostic *snajpagentTimingReadOutcome
	if cursor == "" {
		result := snajpagentTimingReadOutcome{stage: "prepare", outcome: "hold", metadata: "unread"}
		diagnostic = &result
		defer func() {
			s.logSnajpagentTimingReads("selected", &s.readDiagnostics.lastMemberTimingLog, []snajpagentTimingReadOutcome{result})
		}()
	}
	opened, err := s.openSnajpagentMemberPublicHistory(ctx, op, grant, grant.helpers, ready, request, pinned, selected, checkScope)
	if err != nil {
		if diagnostic != nil {
			diagnostic.fail(ctx, "prepare", err)
		}
		return err
	}
	defer opened.close()
	source, display, files, observe := opened.source, opened.display, opened.files, opened.observe
	var timing *snajpagentHistoryTiming
	if cursor == "" {
		source = snajpagentHistoryTimingSource{Source: source, owner: request.owner, sample: &timing,
			activity:   s.snajpagentHistory.services.protected.historyActivity(request.reader),
			activeTurn: pinned.state.ActiveTurnID, observedAt: pinned.observedAt}
	}
	cursorKey := snajpagentPublicHistoryCursorKey(s.snajpagentHistory.key, display)
	reader, err := history.NewReader(history.View{Identity: identity, Conversation: request.ref, Status: "unknown", Watermark: pinned.bound},
		source, cursorKey)
	if err != nil {
		return history.ErrSourceLost
	}
	proof := snajpagentMemberHistoryProof{
		identity: identity, reader: request.reader, cursorKey: cursorKey, snapshot: pinned.snapshot,
		display: display, files: files,
	}
	revision := op.Roster.Revision
	page, err := reader.ReadPage(ctx, identity, cursor)
	if diagnostic != nil && timing != nil {
		diagnostic.metadata = snajpagentTimingMetadata(timing.turn, timing.activity)
	}
	if err != nil {
		if diagnostic != nil {
			diagnostic.fail(ctx, "page", err)
		}
		if selected != nil && errors.Is(err, context.DeadlineExceeded) &&
			s.retrySnajpagentMemberPage(r.Context(), w, grant, revision, proof, pinned.bound, observe) {
			return nil
		}
		return err
	}
	if diagnostic != nil {
		diagnostic.stage, diagnostic.outcome = "publication", "incomplete"
	}
	page.ThreadID = identity.ScopeKey
	recheck := func(ctx context.Context) error {
		_, err := observe(ctx)
		return err
	}
	s.publishSnajpagentMemberPage(ctx, w, grant, request.ref.Member, page, recheck, nil, func() {
		if timing != nil {
			recordSnajpagentFlushedMemberTiming(grant, revision, identity.ScopeKey, timing, proof, diagnostic)
		}
	}, &snajpagentMemberProjection{revision: revision, reader: display, outcome: diagnostic})
	return nil
}

func recordSnajpagentFlushedMemberTiming(grant *snajpagentHistoryGrant, revision uint64, scope string,
	timing *snajpagentHistoryTiming, proof snajpagentMemberHistoryProof, diagnostic *snajpagentTimingReadOutcome,
) {
	grant.memberTiming.remember(revision, scope, snajpagentMemberHistorySample{timing: timing, proof: proof})
	// This observes the existing cache after flush. It cannot grant authority
	// or reopen the source, and a concurrent replacement can miss the match.
	diagnostic.stage, diagnostic.outcome = "cache", "miss"
	cached := grant.memberTiming.load(revision, scope)
	if cached.timing != nil && cached.proof == proof && cached.proof.matchesSelection(cached.display) &&
		cached.timing.owner == timing.owner && cached.timing.bound == timing.bound &&
		(timing.turn.TurnID == "" || cached.timing.turn == timing.turn) &&
		(timing.activity.TurnID == "" || cached.timing.activity == timing.activity) {
		diagnostic.outcome = "matched"
	}
}

func requireSnajpagentMemberPublicInputs(ctx context.Context, store *inputdelivery.ManagedStore, request snajpagentProtectedSourceRequest) error {
	issued := false
	err := store.ReadDirect(ctx, request.ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != request.ref.Member {
			return true
		}
		if row.Key.Conversation != request.ref.Incarnation {
			return false
		}
		if row.InputIssued {
			if snajpagentMemberDirectIssuer(row) != request.owner {
				return false
			}
			issued = true
		}
		return true
	})
	if err != nil {
		return err
	}
	if issued {
		return errSnajpagentMemberDirectIssued
	}
	return nil
}
