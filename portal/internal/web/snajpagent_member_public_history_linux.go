//go:build linux

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"golang.org/x/sys/unix"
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
	_, updated := op.Custody.AdoptedUpdate()
	return s.config.SnajpagentNew.isPrimaryHistoryWriter(app) && op.config.PackageRoot == app &&
		request.startup.Valid() && request.reader != "" && request.fork == nil && (request.continuity == nil || updated && request.publicWriters != nil) &&
		snajpagentMemberDirectRoom(op, ready) != nil
}

func (s *Server) qualifiedSnajpagentMemberStartup(op *SnajpagentTeamScope, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory, primaryDisplay bool,
) (teamruntime.SnajpagentRosterMember, bool) {
	installed := s.config.SnajpagentNew
	lead := op.Custody.Spec.Worker
	member, found := op.member(request.ref.Member)
	retained := installed.isRetainedPairedWriter(op.Custody.Spec.Descriptor.AppStorePath)
	primary := primaryDisplay && s.prefersSnajpagentPrimaryMemberDisplay(op, ready, request) && member.PackageRoot == op.Custody.OriginalApp()
	original := request.continuity == nil && lead.Action == supervisor.WorkerStart && ready.Worker.PreviousOwner == (ownerlaunch.Owner{}) &&
		member.Ready != nil && member.Ready.InstanceID == request.owner.InstanceID
	updated := primary && request.continuity != nil && request.publicWriters != nil && request.publicWriters.Incoming != nil &&
		lead.Action == supervisor.WorkerResume && request.publicWriters.Incoming.Owner == ready.Worker.PreviousOwner &&
		member.Ready != nil && member.Ready.InstanceID == request.publicWriters.FirstOwner.InstanceID
	if (!retained && !primary) || !found || member.Ready == nil || member.Ready.Startup == nil || ready.Startup == nil ||
		*member.Ready.Startup != request.startup || *ready.Startup != request.startup ||
		ready.Worker.Owner != request.owner || !original && !updated || member.Ready.SessionID != request.owner.SessionID ||
		request.reader == "" || pinned.observe == nil ||
		pinned.state.Startup != request.startup || !lead.Fork.IsZero() ||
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
	team, err := receipt.Request.Team.withRoster(op.Roster)
	if err != nil {
		return zero, err
	}
	role, addID, found := team.member(request.ref.Member)
	if !found || role != member.Selection || addID != member.AddID || request.startup.ContextSHA256 != member.HostContextSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	config, err := s.installedSnajpagentSelection(snajpagentNewRequest{HostProvider: receipt.Request.HostProvider,
		Profile: receipt.Request.Profile, Model: role.Model, Effort: role.Effort})
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	expected, err := prepareSnajpagentFullRoleConfig(config, role.Address, receipt.Snajpagent, installed.receiptMenu(receipt))
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	launch, err := supervisor.ReadWorkerLaunch(op.Custody.Spec.InstanceDirectory, op.Custody.Supervisor,
		ready.WorkerRef, request.owner, request.executable, authDirectory)
	worker := launch.Request
	want := supervisor.WorkerStart
	if request.continuity != nil {
		want = supervisor.WorkerResume
	}
	if err != nil || worker.Action != want || !worker.IRCStartupPeer ||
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

	readStartup := func() (ownerlaunch.ManagedStartupWitness, error) {
		if request.continuity != nil {
			return pinned.resumeWitness(worker, request.publicWriters)
		}
		if pinned.active {
			return pinned.activePin.ReadManagedPeerStartupWitness(request.startup)
		}
		return pinned.idlePin.ReadManagedPeerStartupWitness(request.startup)
	}
	startup, err := readStartup()
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	displayStart := startup.Startup
	if request.continuity != nil {
		if err := s.verifyUpdateDisplay(ctx, op.Custody, pinned, request.publicWriters, startup); err != nil {
			return zero, err
		}
		// Native display checks context at the original Ready event. The
		// later login witness is at the separately verified handoff.
		displayStart = sessionview.DirectWatermark{Sequence: request.startup.Sequence, End: request.startup.End, SHA256: request.startup.SHA256}
	}

	checkFiles := func() error {
		current, err := readStartup()
		if err != nil || current != startup || !files.unchanged() {
			return history.ErrSourceLost
		}
		return nil
	}
	return snajpagentMemberStartupSource{admission: history.PublicDisplayAdmission{
		ProtectedAdmission: history.ProtectedAdmission{Conversation: request.ref, Pin: pinned.idlePin,
			PolicyRevision: request.policyRevision, Startup: request.startup},
		ActivePin: pinned.activePin, Reader: request.reader, Config: launch.Native.ConfigPath, ConfigSHA256: launch.Native.ConfigDigest,
		AuthDir: authDirectory, AuthDirectory: ownerlaunch.JournalFileID{Device: pinned.authDirectory.Device, Inode: pinned.authDirectory.Inode},
		AuthRevisionSHA256: startup.AuthRevisionSHA256, MaskRevisionSHA256: files.displayMaskRevision(startup.AuthRevisionSHA256), InputSHA256: planDigest(""), StartupWitness: displayStart,
		MemberRoom: snajpagentTeamIRCEndpoint(*op.Roster),
		TimerDue:   installed.SupportsHistoryTimerDue != nil && installed.SupportsHistoryTimerDue(request.reader),
	}, startup: startup, files: files, checkFiles: checkFiles}, nil
}

type snajpagentBoundMemberPublicHistory struct {
	admission    history.PublicDisplayAdmission
	display      snajpagentPublicHistoryReader
	files        snajpagentPublicHistoryFiles
	store        *inputdelivery.ManagedStore
	checkStartup func(context.Context, func(context.Context) error) (sessionview.State, error)
	close        func()
}

type snajpagentOpenedMemberPublicHistory struct {
	snajpagentBoundMemberPublicHistory
	source  history.Source
	observe func(context.Context) (sessionview.State, error)
}

// Bind the original public source before constructing or exchanging with a helper.
func (s *Server) bindSnajpagentMemberPublicHistory(ctx context.Context, op *SnajpagentTeamScope,
	grant *snajpagentHistoryGrant, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory,
	selected *snajpagentPublicHistoryReader,
) (snajpagentBoundMemberPublicHistory, error) {
	var result snajpagentBoundMemberPublicHistory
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
	checkStartup := func(ctx context.Context, checkScope func(context.Context) error) (sessionview.State, error) {
		if err := checkScope(ctx); err != nil {
			return sessionview.State{}, err
		}
		currentReceipt, err := readAdmittedSnajpagentReceipt(ctx, op.config.Scope, op.admit, retained.admission, retained.directory)
		if err != nil || currentReceipt.facts != retained.facts {
			return sessionview.State{}, history.ErrSourceLost
		}
		current, err := teamruntime.CurrentSnajpagentReadyMember(ctx, store, request.ref.Session, member, op.Custody)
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
		return state, nil
	}
	keep = true
	return snajpagentBoundMemberPublicHistory{admission: bound.admission, display: display, files: files,
		store: store, checkStartup: checkStartup, close: func() { _ = retained.directory.Close() }}, nil
}

func (bound snajpagentBoundMemberPublicHistory) open(pool *history.HelperPool, request snajpagentProtectedSourceRequest,
	checkScope func(context.Context) error, readSteps bool,
) (snajpagentOpenedMemberPublicHistory, error) {
	admission := bound.admission
	admission.ReadSteps = readSteps
	source, err := pool.PublicDisplaySource(admission)
	if err != nil {
		return snajpagentOpenedMemberPublicHistory{}, history.ErrSourceLost
	}
	return snajpagentOpenedMemberPublicHistory{snajpagentBoundMemberPublicHistory: bound, source: source,
		observe: func(ctx context.Context) (sessionview.State, error) {
			state, err := bound.checkStartup(ctx, checkScope)
			if err != nil {
				return state, err
			}
			return state, requireSnajpagentMemberPublicInputs(ctx, bound.store, request)
		}}, nil
}

func (s *Server) openSnajpagentMemberPublicHistory(ctx context.Context, op *SnajpagentTeamScope,
	grant *snajpagentHistoryGrant, pool *history.HelperPool, ready teamruntime.SnajpagentReadyMember,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory,
	selected *snajpagentPublicHistoryReader, checkScope func(context.Context) error, readSteps bool,
) (snajpagentOpenedMemberPublicHistory, error) {
	bound, err := s.bindSnajpagentMemberPublicHistory(ctx, op, grant, ready, request, pinned, selected)
	if err != nil {
		return snajpagentOpenedMemberPublicHistory{}, err
	}
	opened, err := bound.open(pool, request, checkScope, readSteps)
	if err != nil {
		bound.close()
	}
	return opened, err
}

// Recovery is available only on a fresh public-first Newest for an original D/H peer.
func (s *Server) canRecoverSnajpagentMemberStrict(op *SnajpagentTeamScope, request snajpagentProtectedSourceRequest,
	prefer bool, selection snajpagentMemberHistorySample,
) bool {
	return prefer && request.continuity == nil && selection.display == nil && request.turns && request.paging && request.memberDirect != nil &&
		s.config.SnajpagentNew != nil && s.config.SnajpagentNew.CheckOperator != nil &&
		s.config.SnajpagentNew.earlierHistoryWriter(op.Custody.Spec.Descriptor.AppStorePath)
}

func (bound snajpagentBoundMemberPublicHistory) strictRecovery(ctx context.Context, request snajpagentProtectedSourceRequest,
	pinned snajpagentPinnedHistory, checkScope, operator func(context.Context) error,
) (string, func(context.Context) error, error) {
	startup, login := bound.display.witness.startup, bound.files.login
	if pinned.active || pinned.state.Active || pinned.idlePin == nil ||
		!startup.NamedAuthRevisionChanged(ownerlaunch.JournalFileID{Device: login.device, Inode: login.inode}, login.ctime) {
		return "", nil, nil
	}
	index, err := history.SampleProtectedHistoryIndex(pinned.idlePin)
	if err != nil {
		return "", nil, err
	}
	scope, check, err := bound.bindStrictRecovery(ctx, request, pinned, index, checkScope, operator)
	if err != nil {
		return "", nil, err
	}
	return scope, func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		current, err := history.SampleProtectedHistoryIndex(pinned.idlePin)
		if err != nil || current != index {
			return history.ErrSourceLost
		}
		return nil
	}, nil
}

func (bound snajpagentBoundMemberPublicHistory) bindStrictRecovery(ctx context.Context, request snajpagentProtectedSourceRequest,
	pinned snajpagentPinnedHistory, index unix.Stat_t, checkScope, operator func(context.Context) error,
) (string, func(context.Context) error, error) {
	census, eligible, err := snajpagentMemberStrictInputs(ctx, bound.store, request)
	if err != nil || !eligible || operator(ctx) != nil {
		return "", nil, history.ErrSourceLost
	}
	check := func(ctx context.Context) error {
		if operator(ctx) != nil {
			return history.ErrSourceLost
		}
		state, err := bound.checkStartup(ctx, checkScope)
		if err != nil || state.Active || state.ActiveTurnID != "" ||
			(history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != pinned.bound {
			return history.ErrSourceLost
		}
		current, eligible, err := snajpagentMemberStrictInputs(ctx, bound.store, request)
		if err != nil || !eligible || current != census {
			return history.ErrSourceLost
		}
		return nil
	}
	// The step scope is private to the grant and binds every sampled source file.
	witness, files := bound.display.witness, bound.files
	fileScope := func(file snajpagentPublicHistoryFile) []any {
		return []any{file.device, file.inode, file.size, file.mode, file.mtime, file.ctime}
	}
	scope := inputdelivery.Digest([]any{"member-strict-renewal", request.reader, pinned.snapshot, index,
		witness.OwnerSHA256, witness.startup.Startup, witness.startup.SourceFiles(), witness.AuthRevisionSHA256,
		files.configPath, files.gatewayPath, files.authPath, files.loginName, files.directory,
		fileScope(files.config), fileScope(files.gateway), fileScope(files.gatewayLink), fileScope(files.login), census})
	return scope, check, nil
}

func snajpagentMemberStrictInputs(ctx context.Context, store *inputdelivery.ManagedStore,
	request snajpagentProtectedSourceRequest,
) ([32]byte, bool, error) {
	hash := sha256.New()
	encode := json.NewEncoder(hash)
	eligible := true
	observe := func(row inputdelivery.ManagedAttempt) bool {
		if row.Key.Member != request.ref.Member {
			return true
		}
		if row.Key.Conversation != request.ref.Incarnation || !row.Retired || row.InputIssued {
			eligible = false
			return true
		}
		return encode.Encode(row.Key) == nil
	}
	var census [32]byte
	if err := store.ReadDirect(ctx, request.ref.Session, observe); err != nil {
		return census, false, err
	}
	if err := store.ReadComposer(ctx, request.ref.Session, observe); err != nil {
		return census, false, err
	}
	copy(census[:], hash.Sum(nil))
	return census, eligible, nil
}

func (s *Server) serveSnajpagentMemberPublicHistory(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, grant *snajpagentHistoryGrant, ready teamruntime.SnajpagentReadyMember, identity backend.Identity,
	request snajpagentProtectedSourceRequest, pinned snajpagentPinnedHistory, cursor backend.HistoryCursor,
	selected *snajpagentPublicHistoryReader, checkScope func(context.Context) error, step *history.ReadStep,
	prepared *snajpagentBoundMemberPublicHistory,
) error {
	var opened snajpagentOpenedMemberPublicHistory
	var err error
	if prepared != nil {
		opened, err = prepared.open(grant.helpers, request, checkScope, step != nil)
	} else {
		opened, err = s.openSnajpagentMemberPublicHistory(ctx, op, grant, grant.helpers, ready, request, pinned, selected, checkScope, step != nil)
		if err == nil {
			defer opened.close()
		}
	}
	if err != nil {
		return err
	}
	source, display, files, observe := opened.source, opened.display, opened.files, opened.observe
	var timing *snajpagentHistoryTiming
	if cursor == "" {
		services := s.snajpagentHistory.services.protected
		source = snajpagentHistoryTimingSource{Source: source, owner: request.owner, sample: &timing,
			activity:      services.historyActivity(request.reader),
			sessionTiming: services.historySessionTiming(request.reader), reader: request.reader,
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
	recheck := func(ctx context.Context) error {
		_, err := observe(ctx)
		return err
	}
	var progress *history.ReadProgress
	if step != nil && errors.As(err, &progress) {
		check := func(ctx context.Context) error {
			selection := grant.memberTiming.load(revision, identity.ScopeKey)
			if selection.strict || (selection.display == nil) != (selected == nil) ||
				selected != nil && *selection.display != *selected {
				return history.ErrSourceLost
			}
			return recheck(ctx)
		}
		return s.publishSnajpagentTeamReadProgress(ctx, w, grant, progress, check)
	}
	if err != nil {
		if selected != nil && errors.Is(err, context.DeadlineExceeded) &&
			s.retrySnajpagentMemberPage(r.Context(), w, grant, revision, proof, pinned.bound, observe) {
			return nil
		}
		return err
	}
	page.ThreadID = identity.ScopeKey
	if step != nil && step.Cut() != (history.Watermark{}) && step.Cut() != pinned.bound {
		timing = nil
	}
	var rememberTiming func()
	if timing != nil {
		rememberTiming = func() {
			timing.wake.reader, timing.wake.observedAt = display, timing.observedAt
			grant.memberTiming.remember(revision, identity.ScopeKey, snajpagentMemberHistorySample{timing: timing, proof: proof})
		}
	}
	projection := &snajpagentMemberProjection{revision: revision, reader: display}
	if cursor == "" && (step == nil || step.Cut() == (history.Watermark{}) || step.Cut() == pinned.bound) {
		projection.failures = responseFailureHint(pinned.snapshot)
	}
	s.publishSnajpagentMemberPage(ctx, w, grant, request.ref.Member, page, recheck, nil, rememberTiming, projection)
	return nil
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
			if issuer := snajpagentMemberDirectIssuer(row); issuer != request.owner {
				// A sealed Direct still requires the strict reader. It checks
				// the full receipt against this member's issuer intervals.
				if request.continuity == nil || request.publicWriters == nil || request.publicWriters.Owner != request.owner {
					return false
				}
				prior, ok := request.publicWriters.Issuer(issuer)
				if !ok || prior.Outgoing == nil {
					return false
				}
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
