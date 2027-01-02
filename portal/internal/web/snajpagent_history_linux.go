package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"github.com/google/uuid"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"golang.org/x/sys/unix"
)

// SnajpagentHistoryServices supplies the candidate's trusted live observation
// and redaction admission. The server derives all native paths from custody
// and startup configuration. By default the observer verifies the exact
// current writer, executable and full owner on its passive SV/1 connection,
// including while a CLI controller is attached.
type SnajpagentHistoryServices struct {
	HostStateRoot string
	Redaction     func(context.Context, agentbackend.ExecutionHandle) (SnajpagentHistoryRedaction, error)
	protected     *snajpagentProtectedHistoryServices
	observeOwner  func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner) (sessionview.State, error)
	roomLanding   *snajpagentRoomLandingServices
}

// SnajpagentHistoryRedaction authorizes one immutable revision for the exact
// lead generation through response publication. Release ends that admission.
// An explicit empty Literals slice represents an authorized empty snapshot.
type SnajpagentHistoryRedaction struct {
	Target   agentbackend.ExecutionHandle
	Revision string
	Literals []string
	Release  func()
}

type snajpagentHistoryRuntime struct {
	services SnajpagentHistoryServices
	helpers  *history.HelperPool
	provider http.Handler
	key      [32]byte

	memberReady snajpagentMemberReadyGuard

	providerLocks sync.Map // per-lead serialization of busy selection and retry
	grantChange   sync.Mutex
	publication   sync.RWMutex
	grants        map[SnajpagentReceiptScope]*snajpagentHistoryGrant
	nextGrant     uint64
	closed        bool
}

func snajpagentHistoryServices(config Config) *SnajpagentHistoryServices {
	installed := config.SnajpagentNew
	if installed == nil {
		return config.SnajpagentHistory
	}
	if installed.CheckHistoryPair == nil || config.SnajpagentHistory != nil {
		return nil
	}
	protected := &snajpagentProtectedHistoryServices{
		hostHelper: installed.HostHelper, authDirectory: installed.AuthDirectory, previewAuthority: config.AuthorityDir,
		checkPair: installed.CheckHistoryPair, requireCommittedLead: true,
		openReader: installed.OpenHistoryReader, activityReader: installed.SupportsHistoryActivity,
		readStepReader:      installed.SupportsHistoryReadSteps,
		sessionTimingReader: installed.SupportsHistorySessionTiming,
		resources:           &snajpagentResourceReader{},
	}
	if installed.SelectionMenu != nil {
		if installed.GatewayTurns == "" {
			return nil
		}
		menu := installed.SelectionMenu.Clone()
		protected.selectionMenu = &menu
	}
	if installed.GatewayTurns != "" {
		if installed.GatewayTurns != GatewayTurnsRead && installed.GatewayTurns != GatewayTurnsWrite ||
			installed.GatewayTextV1 || config.AuthorityDir == "" || config.CheckSnajpagentColdAdmission == nil {
			return nil
		}
		protected.gatewayTurns = installed.GatewayTurns
		protected.paging = true
		protected.turns = installed.ManagedSessionV1
		protected.storeVersion = installed.deliveryStoreVersion()
		protected.lookupSend = true
		protected.direct = &snajpagentDirectNative{}
		gateway := installed.GatewayProvider
		admit := func(check func(context.Context) error) func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error {
			if check == nil || gateway == "" {
				return nil
			}
			return func(ctx context.Context, _ SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
				if !admittedTeamDirect(lead, selection) &&
					(selection.HostProvider != gateway || selection.Provider != string(providerconfig.Gateway)) {
					return sessionlaunch.ErrHeld
				}
				return check(ctx)
			}
		}
		protected.checkFileRecovery = installed.CheckAttachmentRecovery
		protected.checkFileDownload = installed.CheckAttachmentDownload
		protected.admitStopRecovery = admit(installed.CheckStopRecovery)
		if installed.GatewayTurns == GatewayTurnsWrite {
			protected.checkUpload = installed.CheckAttachmentUpload
			protected.admitStop = admit(installed.CheckStop)
			if fork := admit(installed.CheckForkTransfer); fork != nil {
				protected.admitForkTransfer = func(ctx context.Context, scope SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
					if lead.Spec.Worker.NativeDirect {
						return sessionlaunch.ErrHeld
					}
					return fork(ctx, scope, lead, selection)
				}
			}
			check := installed.CheckAuthority
			if check == nil || gateway == "" {
				return nil
			}
			protected.admitSend = func(ctx context.Context, _ SnajpagentReceiptScope, lead sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
				selectable := installed.selectableSubscription(lead.Spec.Worker, selection)
				if !selectable && !admittedTeamDirect(lead, selection) && (selection.HostProvider != gateway || selection.Provider != string(providerconfig.Gateway)) {
					return sessionlaunch.ErrHeld
				}
				return check(ctx)
			}
		}
	}
	return &SnajpagentHistoryServices{HostStateRoot: installed.HostStateRoot, protected: protected}
}

func newSnajpagentHistoryRuntime(services *SnajpagentHistoryServices) *snajpagentHistoryRuntime {
	if services == nil || (services.Redaction == nil) == (services.protected == nil) ||
		services.HostStateRoot == "/" || !filepath.IsAbs(services.HostStateRoot) ||
		filepath.Clean(services.HostStateRoot) != services.HostStateRoot {
		return nil
	}
	runtime := &snajpagentHistoryRuntime{
		services: *services, grants: make(map[SnajpagentReceiptScope]*snajpagentHistoryGrant),
	}
	if runtime.services.observeOwner == nil {
		runtime.services.observeOwner = ownerlaunch.ObserveState
	}
	if services.protected == nil {
		runtime.helpers = history.NewHelperPool()
	} else {
		protected := *services.protected
		if protected.host == nil {
			host, err := hostcontroller.New(services.HostStateRoot, protected.hostHelper)
			if err != nil {
				return nil
			}
			protected.host = host
		}
		if protected.open == nil {
			protected.open = openSnajpagentProtectedSource
		}
		if protected.openPublicDisplaySource == nil {
			protected.openPublicDisplaySource = (*history.HelperPool).PublicDisplaySource
		}
		if protected.resources != nil && protected.resources.host == nil {
			host, ok := protected.host.(snajpagentResourceHost)
			if !ok {
				return nil
			}
			reader := newSnajpagentResourceReader(host, services.HostStateRoot)
			protected.resources = &reader
		}
		runtime.services.protected = &protected
	}
	if _, err := rand.Read(runtime.key[:]); err != nil {
		return nil
	}
	return runtime
}

func (s *Server) snajpagentHistoryHandler() (http.Handler, error) {
	if s.snajpagentHistory == nil {
		return nil, nil
	}
	options := conversation.BackendOptions{
		Resolver:       conversation.BackendResolverFunc(s.resolveSnajpagentHistory),
		AllowedOrigins: s.trustedOrigins, BasePath: "/codex", Shutdown: s.stopping, Logger: s.config.Logger,
		MaxBodyBytes: session.MaxJSONRequestBodyBytes, MaxMessageBytes: session.MaxMessageBytes,
	}
	handler, err := conversation.NewBackendHandler(options)
	if err != nil {
		return nil, err
	}
	if s.snajpagentHistory.services.protected != nil {
		if s.snajpagentHistory.services.protected.selectionMenu != nil ||
			(s.config.SnajpagentNew != nil && s.config.SnajpagentNew.ManagedSessionV1) {
			s.snajpagentHistory.provider, err = conversation.NewBackendHandler(conversation.BackendOptions{
				Resolver:       conversation.BackendResolverFunc(s.resolveSnajpagentProvider),
				AllowedOrigins: s.trustedOrigins, BasePath: "/codex", Shutdown: s.stopping, Logger: s.config.Logger,
				MaxBodyBytes: session.MaxJSONRequestBodyBytes,
			})
			if err != nil {
				return nil, err
			}
		}
		options.OperationTimeout = 2 * stop.SelectedOperationTimeout
		selectedStop, err := conversation.NewBackendHandler(options)
		if err != nil {
			return nil, err
		}
		return s.snajpagentHistory.protectedHandler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			staged, _ := ctx.Value(snajpagentWebStopKey{}).(bool)
			selector, _ := ctx.Value(snajpagentStopSelectorKey{}).(string)
			ingress, _ := ctx.Value(snajpagentStopIngressKey{}).(time.Time)
			if staged && selector != "" && !ingress.IsZero() {
				parent, cancel := context.WithDeadline(ctx, ingress.Add(2*stop.SelectedOperationTimeout))
				defer cancel()
				selectedStop.ServeHTTP(w, req.WithContext(parent))
				return
			}
			handler.ServeHTTP(w, req)
		})), nil
	}
	return handler, nil
}

func (s *Server) resolveSnajpagentHistory(ctx context.Context, request conversation.ResolveRequest) (target conversation.BackendTarget, err error) {
	defer readStage(ctx, "resolve")()
	runtime := s.snajpagentHistory
	slug, member, valid := parseTeamConversationID(request.ID)
	if runtime == nil || !valid || s.config.TransitionLock == "" {
		return target, sessionlaunch.ErrHeld
	}
	if member != "" {
		if selected, ok := ctx.Value(snajpagentMemberDirectRequest{}).(snajpagentMemberDirectRequest); ok &&
			request.Method == http.MethodPost && request.Mutation && request.Operation == "message" {
			return s.resolveSnajpagentMemberDirect(ctx, slug, member, selected)
		}
		return target, sessionlaunch.ErrHeld
	}
	if isSnajpagentDurableSendOperation(request.Operation) {
		return s.resolveSnajpagentDurableSend(ctx, slug, request.Mutation)
	}
	if request.Method == http.MethodPost && request.Mutation &&
		(request.Operation == "message" && s.snajpagentProtectedDirect() ||
			request.Operation == "queue/mutate" && s.snajpagentProtectedComposer()) {
		return s.resolveSnajpagentWebDirect(ctx, slug)
	}
	if request.Operation == "activity" && request.Method == http.MethodGet && !request.Mutation && s.snajpagentLiveActivity() {
		return s.resolveSnajpagentStopActivity(ctx, slug)
	}
	if request.Operation == "queue" && request.Method == http.MethodGet && !request.Mutation && s.snajpagentProtectedComposer() {
		return s.resolveSnajpagentQueueView(ctx, slug)
	}
	if request.Operation == "interrupt" && request.Method == http.MethodPost && request.Mutation && runtime.services.protected != nil {
		return s.resolveSnajpagentWebStop(ctx, slug)
	}
	if request.Operation == "goal" && runtime.services.protected != nil {
		if request.Method == http.MethodGet && !request.Mutation {
			return s.resolveSnajpagentProtectedGoals(ctx, slug, false, request.ReadStep, request.ReadStepQuery)
		}
		if request.Method == http.MethodPost && request.Mutation {
			return s.resolveSnajpagentProtectedGoals(ctx, slug, true, "", "")
		}
	}
	if request.Mutation || request.Method != http.MethodGet || request.Operation != "thread/page" {
		return target, sessionlaunch.ErrHeld
	}
	if runtime.services.protected != nil {
		earlier, _ := ctx.Value(snajpagentEarlierHistoryKey{}).(bool)
		return s.resolveSnajpagentProtectedHistory(ctx, slug, request.ReadStep, request.ReadStepQuery, earlier)
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.operationContext, cancel)
	var releaseRuntime, releaseRedaction func()
	release := func() {
		if releaseRedaction != nil {
			releaseRedaction()
		}
		if releaseRuntime != nil {
			releaseRuntime()
		}
		stop()
		cancel()
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	// An unrelated or unready slug must not take a destination lock. The shared
	// runtime lock excludes creation and lifecycle changes. OpenLead rereads the
	// binding under that lock before use.
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	binding, err := store.LoadRetained(slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" || len(binding.Conversations) != 1 {
		return target, sessionlaunch.ErrHeld
	}
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return target, err
	}
	lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		unlock()
		return target, err
	}
	releaseRuntime = func() {
		_ = lock.Close()
		unlock()
	}

	custody, err := s.openSnajpagentHistoryLead(ctx, transition, store, binding)
	if err != nil {
		return target, err
	}
	instance := filepath.Join(runtime.services.HostStateRoot, "instances", custody.Spec.Descriptor.InstanceID)
	if custody.Spec.InstanceDirectory != instance || s.requireSnajpagentWriter(ctx, custody.Spec.Descriptor.AppStorePath) != nil ||
		custody.Spec.Worker.WorkingDirectory != filepath.Join(binding.Workspace, "work", slug) ||
		custody.Spec.WorkspaceUID != uint32(os.Geteuid()) {
		return target, sessionlaunch.ErrConflict
	}
	dotdir := filepath.Join(instance, "members", "lead", "dotdir")
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: binding.Workspace, Slug: slug, Incarnation: binding.SessionIncarnation},
		Backend: binding.Backend, Member: "lead", Incarnation: custody.Spec.LeadIncarnation, NativeID: custody.Owner.SessionID,
	}
	handle := agentbackend.ExecutionHandle{Conversation: ref, Generation: custody.Owner.InstanceID}
	redaction, err := runtime.services.Redaction(ctx, handle)
	releaseRedaction = redaction.Release
	if ctx.Err() != nil {
		return target, ctx.Err()
	}
	if err != nil || redaction.Target != handle || redaction.Literals == nil || redaction.Revision == "" || releaseRedaction == nil {
		return target, errors.New("snajpagent history redaction is unavailable")
	}
	source, err := runtime.helpers.Source(history.HelperAdmission{
		Conversation: ref, Executable: executable, Dotdir: dotdir, LiveOwner: handle.Generation,
		RedactionRevision: redaction.Revision, Redactions: redaction.Literals,
	})
	if err != nil {
		return target, err
	}
	state, err := runtime.services.observeOwner(ctx, dotdir, executable, custody.Owner)
	if ctx.Err() != nil {
		return target, ctx.Err()
	}
	if err != nil || state.Sequence < custody.Input.Sequence || state.End == 0 {
		return target, errors.New("snajpagent history live owner observation is unavailable")
	}
	status := "idle"
	if state.Active {
		status = "active"
	}
	// Retire old cursors on a redaction revision change even after the
	// replacement helper has served a newest page for the same lead.
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: ref.Session.Incarnation + ":" + redaction.Revision,
		ConversationID: ref.NativeID, Directory: custody.Spec.Worker.WorkingDirectory, Generation: handle.Generation}
	reader, err := history.NewReader(history.View{
		Identity: id, Conversation: ref, Status: status,
		Watermark: history.Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
	}, source, runtime.key)
	if err != nil {
		return target, err
	}
	return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: reader, Page: reader},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

func (s *Server) resolveSnajpagentProtectedGoals(ctx context.Context, slug string, write bool, readStep, selector string) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	scope := s.snajpagentHistoryScope(slug)
	if grant == nil || transport == nil || grant.audience.receipt != scope {
		return target, sessionlaunch.ErrHeld
	}
	if grant.audience.archived {
		return target, sessionlaunch.ErrHeld
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var lead *snajpagentHistoryLead
	var unlockDelivery, closeFieldProof func()
	var checkFieldProof func(context.Context) error
	var step *history.ReadStep
	var pendingProgress *history.ReadProgress
	publicationLocked := false
	stageDetails := false
	retire := false
	withdrawThrough := uint64(0)
	release := func() {
		defer func() {
			if publicationLocked {
				runtime.publication.RUnlock()
			}
			if pendingProgress != nil && transport.stepProgress != pendingProgress {
				pendingProgress.Discard()
			}
			if step != nil {
				step.Discard()
			}
			if closeFieldProof != nil {
				closeFieldProof()
			}
			if unlockDelivery != nil {
				unlockDelivery()
			}
			if lead != nil {
				lead.release()
			}
			stopGrant()
			stopServer()
			cancel()
			if withdrawThrough != 0 {
				runtime.clearHistoryGrants(withdrawThrough, false)
			} else if retire {
				runtime.retireHistoryGrant(grant)
			}
		}()
		if publicationLocked {
			transport.finish()
		}
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	lead, err = s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		retire = ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy)
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			withdrawThrough = runtime.nextGrant
		}
		return target, sessionlaunch.ErrHeld
	}
	audience := grant.audience
	if audience != lead.audience {
		retire = true
		return target, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	ref := audience.handle.Conversation
	installed := s.config.SnajpagentNew
	managed := custody.Spec.Worker.GoalPolicyV1
	qualified := func(ctx context.Context) bool {
		return managed && (lead.receipt.Request.Team == nil || installed.checkNativeTeamGoals(ctx) == nil)
	}
	if write {
		if !qualified(ctx) || s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalWrite == nil {
			return target, sessionlaunch.ErrHeld
		}
		unlockDelivery, err = lead.lockDeliveryDestination(ctx, s, ref)
		if err != nil {
			return target, err
		}
	}
	services := runtime.services.protected
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	connect := ownerlaunch.ConnectView
	if services.direct != nil && services.direct.connect != nil {
		connect = services.direct.connect
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: audience.handle.Generation}
	read := func(ctx context.Context, got backend.Identity) error {
		if got != id || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		runtime.publication.RLock()
		current := runtime.grants[scope] == grant
		runtime.publication.RUnlock()
		if !current {
			return sessionlaunch.ErrHeld
		}
		if _, err := lead.admit(ctx, scope); err != nil {
			return err
		}
		// The locked lead admission already checked the same serving pair.
		if write && services.checkPair != nil && services.checkPair(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	directory := snajpagentGoalDirectory{
		identity: id, ref: ref,
		owner:    sessionview.Identity{SessionID: custody.Owner.SessionID, InstanceID: custody.Owner.InstanceID},
		audience: grant.scope, grant: grant.policyRevision, key: runtime.key, read: read, managed: managed,
		connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
			return connect(ctx,
				filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir"),
				filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), custody.Owner, group)
		},
	}
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	var stepReader string
	if readStep != "" {
		if write || installed == nil || !qualified(ctx) || !custody.Spec.Worker.FixedPrimarySelection ||
			installed.CheckGoalField == nil || installed.SupportsHistoryGoalField == nil ||
			services.openReader == nil || !services.turns || !s.snajpagentProtectedPaging() {
			return target, sessionlaunch.ErrHeld
		}
		stepReader, err = services.openReader(ctx, executable)
		if err != nil || !installed.SupportsHistoryGoalField(stepReader) {
			return target, sessionlaunch.ErrHeld
		}
		ctx, step, err = beginSnajpagentReadStep(ctx, grant, readStep, "lead-goals", selector, services.historyReadSteps(stepReader))
		if err != nil {
			return target, err
		}
		directory.step, directory.stepContext = step, ctx
		directory.checkStepState = func(ctx context.Context, read snajpagentGoalRead) error {
			dotdir := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
			fresh, err := runtime.services.observeOwner(ctx, dotdir, executable, custody.Owner)
			if err != nil {
				return backend.ErrGoalUnavailable
			}
			if !sameSnajpagentGoalObjectiveScope(read.state, fresh, read.native) {
				return backend.ErrGoalStale
			}
			return ctx.Err()
		}
	}
	stepResult := func(err error) error {
		if err == nil {
			return nil
		}
		var advance *history.ReadProgress
		if errors.As(err, &advance) {
			pendingProgress = advance
			return &backend.ReadProgress{Continuation: advance.Continuation}
		}
		if errors.Is(err, backend.ErrGoalStale) {
			return backend.ErrGoalStale
		}
		return backend.ErrGoalUnavailable
	}
	if managed && installed != nil && installed.CheckGoalField != nil {
		directory.field = func(ctx context.Context, got backend.Identity, _ backend.GoalDirectoryScope,
			_ string, _ backend.GoalDirectoryField,
		) error {
			if got != id || s.config.SnajpagentNew != installed || !qualified(ctx) {
				return sessionlaunch.ErrHeld
			}
			return installed.CheckGoalField(ctx)
		}
		directory.guardObjective = func(check func(context.Context) error) {
			transport.stageBody = true
			// A retained literal proof already checks the same field right.
			if checkFieldProof == nil {
				checkFieldProof = check
			}
		}
		directory.guardDetails = func(check func(context.Context) error, close func()) {
			stageDetails = true
			transport.stageBody = true
			checkFieldProof, closeFieldProof = check, close
		}
		if custody.Spec.Worker.FixedPrimarySelection && services.openReader != nil && installed.SupportsHistoryGoalField != nil {
			directory.openOptionalReader = func(ctx context.Context) (string, error) {
				if step != nil {
					return stepReader, ctx.Err()
				}
				reader, err := services.openReader(ctx, executable)
				if err != nil || reader == "" || !installed.SupportsHistoryGoalField(reader) {
					return "", sessionlaunch.ErrHeld
				}
				return reader, nil
			}
		}
		directory.fallback = func(ctx context.Context, read snajpagentGoalRead, row sessionview.GoalRow,
			field backend.GoalDirectoryField, reader string,
		) (snajpagentGoalFieldProof, error) {
			fieldRight := func(ctx context.Context) error {
				return directory.field(ctx, id, read.scope, row.ID, field)
			}
			if step != nil {
				reader = stepReader
			}
			native, err := s.openSnajpagentProtectedGoalRead(ctx, grant, lead, group, read, reader, step, fieldRight)
			if err != nil {
				return snajpagentGoalFieldProof{}, stepResult(err)
			}
			value, err := grant.helpers.ReadPublicGoalField(ctx, native.admission, native.frozen, read.native, row,
				sessionview.GoalField(field), native.recheck)
			err = native.retain(ctx, err)
			proof := snajpagentGoalFieldProof{value: value, check: native.check, close: native.close}
			if err != nil {
				var advance *history.ReadProgress
				if !errors.As(err, &advance) {
					return snajpagentGoalFieldProof{}, stepResult(err)
				}
			}
			if !write {
				checkFieldProof, closeFieldProof = native.check, native.close
				proof.close = nil // The resolver keeps the read proof through publication.
			}
			return proof, stepResult(err)
		}
		if step != nil {
			directory.fallbackDetails = func(ctx context.Context, read snajpagentGoalRead,
				fields []snajpagentGoalFieldSelection,
			) (snajpagentGoalDetailsProof, error) {
				rights := func(ctx context.Context) error {
					for _, selection := range fields {
						if err := directory.field(ctx, id, read.scope, selection.row.ID, selection.field); err != nil {
							return err
						}
					}
					return ctx.Err()
				}
				native, err := s.openSnajpagentProtectedGoalRead(ctx, grant, lead, group, read, stepReader, step, rights)
				if err != nil {
					return snajpagentGoalDetailsProof{}, stepResult(err)
				}
				var values []*string
				if len(fields) == 1 && fields[0].row.Status != sessionview.GoalBlocked {
					selection := fields[0]
					var value *string
					value, err = grant.helpers.ReadPublicGoalField(ctx, native.admission, native.frozen, read.native,
						selection.row, sessionview.GoalField(selection.field), native.recheck)
					values = []*string{value}
				} else {
					selections := make([]history.PublicGoalFieldSelection, len(fields))
					for i, field := range fields {
						selections[i] = history.PublicGoalFieldSelection{Row: field.row, Field: sessionview.GoalField(field.field)}
					}
					values, err = grant.helpers.ReadPublicGoalFields(ctx, native.admission, native.frozen, read.native, selections, native.recheck)
				}
				err = native.retain(ctx, err)
				var advance *history.ReadProgress
				if err != nil && !errors.As(err, &advance) {
					return snajpagentGoalDetailsProof{}, stepResult(err)
				}
				return snajpagentGoalDetailsProof{values: values, check: native.check, close: native.close}, stepResult(err)
			}
		}
	}
	if write {
		directory.checkOriginalIdle = s.snajpagentOrdinarySendScope(lead)
		directory.write = func(ctx context.Context, got backend.Identity, state sessionview.State, action backend.GoalAction) error {
			if got != id || s.config.SnajpagentNew != installed ||
				!qualified(ctx) || s.verifySnajpagentGoalOperator(ctx) != nil || installed.CheckGoalWrite(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			if action == backend.GoalPause {
				return nil
			}
			if action == backend.GoalEdit && (installed.CheckGoalPolicy == nil || installed.CheckGoalPolicy(ctx) != nil) {
				return sessionlaunch.ErrHeld
			}
			return s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, state)
		}
	}
	directory.publish = func(ctx context.Context, got backend.Identity) error {
		if got != id || publicationLocked || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		runtime.publication.RLock()
		keep := false
		defer func() {
			if !keep {
				runtime.publication.RUnlock()
			}
		}()
		checkRoute := func(ctx context.Context, verifyHost bool) error {
			current, err := lead.reopen(ctx, scope)
			if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, custody) {
				retire = ctx.Err() == nil
				if lead.authorityLost {
					withdrawThrough = runtime.nextGrant
				}
				return sessionlaunch.ErrHeld
			}
			if verifyHost {
				currentGroup, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
				if err != nil || currentGroup != group {
					return sessionlaunch.ErrHeld
				}
			}
			if services.checkPair != nil && services.checkPair(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			if step != nil {
				reader, err := services.openReader(ctx, executable)
				if err != nil || reader != stepReader || !services.historyReadSteps(reader) ||
					!installed.SupportsHistoryGoalField(reader) {
					return sessionlaunch.ErrHeld
				}
			}
			return ctx.Err()
		}
		// Terminal details are private through SDK presentation. Delay only
		// this host round until the mandatory proof before the first write.
		deferHost := pendingProgress == nil && step != nil && stageDetails && checkFieldProof != nil
		previous := transport.checkPublication
		check := func(ctx context.Context) error {
			if previous != nil && previous(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			if pendingProgress == nil && transport.stageBody && transport.status != 0 && transport.status != http.StatusOK {
				// A combined refusal carries no field. With staged details
				// its deferred route check still precedes the first write.
				if deferHost && transport.firstWriteCtx != nil {
					return checkRoute(ctx, true)
				}
				return nil
			}
			if step != nil {
				if err := checkRoute(ctx, true); err != nil {
					return err
				}
			}
			if checkFieldProof != nil {
				return checkFieldProof(ctx)
			}
			return ctx.Err()
		}
		if pendingProgress != nil {
			if checkFieldProof == nil {
				return sessionlaunch.ErrHeld
			}
			if err := transport.bindReadProgress(ctx, pendingProgress, check); err != nil {
				return err
			}
		} else {
			if checkRoute(ctx, !deferHost) != nil {
				return sessionlaunch.ErrHeld
			}
			if stageDetails {
				// Keep the request context through presentation and the first
				// publication check. Start the socket clock at the first write.
				transport.firstWriteCtx = ctx
				transport.detailsTerminal = deferHost
				transport.single = true
			} else if transport.boundJSON(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			if checkFieldProof != nil || step != nil {
				transport.checkPublication = check
			}
		}
		publicationLocked = true
		keep = true
		return nil
	}
	operations := backend.Operations{Verify: directory, GoalDirectory: directory}
	if write {
		operations.GoalDirectoryWrite = directory
	}
	target = conversation.BackendTarget{Identity: id, Operations: operations,
		Capabilities: conversation.Capabilities{GoalRead: true, GoalWrite: write, ReadSteps: step != nil}, Release: release}
	if write {
		// The resolver already holds the conversation lease through Release.
		target.MutationLock = conversation.NewMutationLock()
	}
	if directory.field != nil {
		target.PresentGoalField = func(ctx context.Context, got backend.Identity, scope backend.GoalDirectoryScope,
			goal string, field backend.GoalDirectoryField, value *string,
		) (*string, error) {
			if !field.Valid(value) || directory.field(ctx, got, scope, goal, field) != nil {
				return nil, backend.ErrGoalUnavailable
			}
			return value, nil
		}
	}
	return target, nil
}

func (s *Server) openSnajpagentHistoryLead(ctx context.Context, transition *os.File, store session.BackendBindingStore, binding session.BackendBinding) (sessionlaunch.LeadCustody, error) {
	slug := binding.Slug
	tracking, err := session.FindSnajpagentTracking(store.Workspace, slug)
	if err != nil || !snajpagentLiveWork(tracking) || tracking.ForkedFrom != "" ||
		tracking.Creation.State != "ready" || tracking.Backend.SessionIncarnation != binding.SessionIncarnation {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	receipt, _, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil || receipt.ReceiptID != binding.CreationReceiptID || receipt.Request.Sensitive != tracking.Sensitive {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	ids := receipt.Snajpagent
	controller := snajpagentContinuityController(SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: store.Workspace, UserStateRoot: store.Root, Slug: slug,
	})
	custody, err := controller.OpenLead(ctx, sessionlaunch.CreationRef{
		Session:   agentbackend.SessionRef{Workspace: store.Workspace, Slug: slug, Incarnation: ids.SessionIncarnation},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation,
		HostInstanceID: ids.HostInstanceID, HostRequestID: ids.HostRequestID, WorkerRequestID: ids.WorkerRequestID,
		ConfigDigest: ids.ConfigDigest, InitialOperationID: receipt.Request.InitialInput.OperationID,
	}, binding, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
		if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
			return sessionlaunch.ErrHeld
		}
		if err := s.requireCurrentHostProfile(); err != nil {
			return err
		}
		if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != s.config.PackageRoot {
			return sessionlaunch.ErrHeld
		}
		scope := SnajpagentReceiptScope{WorkspaceName: s.config.WorkspaceName, Workspace: store.Workspace,
			UserStateRoot: store.Root, Slug: slug}
		if requireNoSnajpagentUpdate(scope) != nil {
			return sessionlaunch.ErrHeld
		}
		if operation, err := session.PendingLifecycle(store.Workspace, slug); err != nil || operation != "" {
			return sessionlaunch.ErrHeld
		}
		return nil
	})
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	if !matchesSnajpagentLeadCommitment(custody, receipt) {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return custody, nil
}

const snajpagentHistoryWriteTimeout = 5 * time.Second

type snajpagentHistoryHost interface {
	Inspect(context.Context, hostcontroller.RequestRef) (hostcontroller.HostObservation, error)
	ObserveReady(context.Context, supervisor.Descriptor, hostcontroller.HostObservation, string, uint32) (supervisor.Observation, error)
	ExchangeWorker(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.WorkerOperation, supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error)
}

type snajpagentProtectedHistoryServices struct {
	hostHelper, authDirectory, previewAuthority string
	host                                        snajpagentHistoryHost
	selectionMenu                               *providerconfig.LaunchMenu
	gatewayTurns                                GatewayTurnsMode
	storeVersion                                int
	// An installed issuer needs an independent recheck of the qualified
	// app and native executable. Private test callers can supply a grant
	// directly without enabling a browser issuer.
	checkPair            func(context.Context) error
	openReader           func(context.Context, string) (string, error)
	activityReader       func(string) bool
	readStepReader       func(string) bool
	sessionTimingReader  func(string) bool
	requireCommittedLead bool
	resources            *snajpagentResourceReader
	open                 func(context.Context, *history.HelperPool, snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error)
	paging               bool
	turns                bool
	lookupSend           bool
	checkUpload          func(context.Context) error
	checkFileRecovery    func(context.Context) error
	checkFileDownload    func(context.Context) error
	admitSend            func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error
	admitStop            func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error
	admitStopRecovery    func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error
	admitForkTransfer    func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error
	direct               *snajpagentDirectNative
	// selectedDirectBound is set only when the caller has independently
	// proved the immutable selectable launch binding. An observed native
	// offer or capability alone is insufficient.
	selectedDirectBound bool

	openPublicDisplaySource func(*history.HelperPool, history.PublicDisplayAdmission) (history.Source, error)
}

type snajpagentProtectedSourceRequest struct {
	dotdir, executable, cgroup string
	reader                     string
	owner                      ownerlaunch.Owner
	ref                        agentbackend.ConversationRef
	policyRevision, initialID  string
	initialSequence            uint64
	startup                    sessionview.StartupAnchor
	paging                     bool
	turns                      bool
	fork                       *history.ForkPageOrigin
	continuity                 *history.ProtectedContinuity
	publicWriters              *sessionlaunch.WriterContinuity
	memberDirect               func(context.Context, uint64) (*history.MemberDirectInputs, error)
	memberCaption              *snajpagentMemberCaption
}

const responseFailureHeader = "X-Workspace-History-Response-Failures"

// This optional display hint belongs to the validated Newest page. It
// cannot change native rows, receipt matching, paging or Send authority.
func responseFailureHint(snapshot ownerlaunch.JournalSnapshot) string {
	if failures := ownerlaunch.RecentResponseFailures(snapshot); len(failures) > 0 {
		data, _ := json.Marshal(failures)
		return string(data)
	}
	return ""
}

type snajpagentPinnedHistory struct {
	source        history.Source
	bound         history.Watermark
	snapshot      ownerlaunch.JournalSnapshot
	state         sessionview.State
	recheck       func(context.Context) error
	observe       func(context.Context) (sessionview.State, error)
	readTail      func(context.Context) (sessionview.DirectTail, bool, error)
	close         func()
	active        bool
	idlePin       *ownerlaunch.JournalPin
	activePin     *ownerlaunch.ActiveJournalPin
	authDirectory sessionview.ManagedAuthDirectory
	observedAt    time.Time
}

func openSnajpagentProtectedSource(ctx context.Context, pool *history.HelperPool, request snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
	var pin *ownerlaunch.JournalPin
	var active *ownerlaunch.ActiveJournalPin
	var state sessionview.State
	var err error
	roleFork := snajpagentHistoryForkRoleSHA256(request.fork) != ""
	liveTurns := request.reader != "" && request.paging && request.turns && !roleFork
	observedAt := time.Now().Truncate(time.Millisecond)
	if liveTurns {
		pin, active, state, err = ownerlaunch.PinHistoryJournal(ctx, request.dotdir, request.executable, request.owner, request.cgroup)
	} else {
		pin, err = ownerlaunch.PinJournal(ctx, request.dotdir, request.executable, request.owner, request.cgroup)
	}
	if err != nil {
		return snajpagentPinnedHistory{}, err
	}
	var selected interface {
		Snapshot() (ownerlaunch.JournalSnapshot, error)
		Recheck(context.Context) error
		Close()
	} = pin
	if active != nil {
		selected = active
	}
	snapshot, err := selected.Snapshot()
	if err != nil {
		selected.Close()
		return snajpagentPinnedHistory{}, err
	}
	pinned := snajpagentPinnedHistory{
		bound:    history.Watermark{Sequence: snapshot.Sequence, End: snapshot.End, SHA256: snapshot.SHA256},
		snapshot: snapshot, state: state, recheck: selected.Recheck, close: selected.Close, active: active != nil,
		idlePin: pin, activePin: active, authDirectory: state.AuthDirectory, observedAt: observedAt,
	}
	if active == nil {
		pinned.observe = pin.RecheckState
	} else {
		pinned.observe = active.RecheckState
		pinned.readTail = active.ReadDirectTail
	}
	admission := history.ProtectedAdmission{
		Conversation: request.ref, Pin: pin, PolicyRevision: request.policyRevision,
		InitialSequence: request.initialSequence, InitialID: request.initialID, Startup: request.startup,
		Continuity: request.continuity,
	}
	if request.memberDirect != nil {
		admission.MemberDirect, err = request.memberDirect(ctx, snapshot.Sequence)
		if err != nil {
			pinned.close()
			return snajpagentPinnedHistory{}, err
		}
	}
	open := pool.ProtectedSource
	if request.fork != nil {
		if request.initialSequence != 0 || request.initialID != "" ||
			(!roleFork && request.startup != (sessionview.StartupAnchor{})) ||
			(roleFork && (!request.turns || !request.paging)) {
			pinned.close()
			return snajpagentPinnedHistory{}, history.ErrSourceLost
		}
		forkAdmission := history.ForkProtectedAdmission{
			Conversation: request.ref, Pin: pin, PolicyRevision: request.policyRevision, Continuity: request.continuity,
			Startup: request.startup, MemberDirect: admission.MemberDirect,
		}
		openFork := pool.ProtectedForkPagingSource
		if request.turns {
			openFork = pool.ProtectedForkTurnsSource
		}
		if liveTurns || roleFork && request.reader != "" {
			openFork = func(admission history.ForkProtectedAdmission, origin history.ForkPageOrigin) (*history.ProtectedSource, error) {
				return pool.ProtectedLiveForkTurnsSource(admission, origin, active, request.reader)
			}
		}
		source, err := openFork(forkAdmission, *request.fork)
		if err != nil {
			pinned.close()
			return snajpagentPinnedHistory{}, err
		}
		pinned.source = source
		return pinned, nil
	}
	if liveTurns {
		open = func(admission history.ProtectedAdmission) (*history.ProtectedSource, error) {
			return pool.ProtectedLiveTurnsSource(admission, active, request.reader)
		}
	} else if request.turns {
		open = pool.ProtectedTurnsSource
	} else if request.paging {
		open = pool.ProtectedPagingSource
	}
	source, err := open(admission)
	if err != nil {
		pinned.close()
		return snajpagentPinnedHistory{}, err
	}
	pinned.source = source
	return pinned, nil
}

const maxSnajpagentHistoryGrants = 8 // One protected lead per warm helper slot.

type snajpagentHistoryAudience struct {
	receipt        SnajpagentReceiptScope
	handle         agentbackend.ExecutionHandle
	sensitive      bool
	archived       bool
	receiptSHA256  string
	deletionEpoch  string
	policyRevision string
	lookupSend     bool
	recovered      bool
}

type snajpagentHistoryGrant struct {
	audience        snajpagentHistoryAudience
	scope           string
	policyRevision  string
	order           uint64
	ctx             context.Context
	cancel          context.CancelFunc
	helpers         *history.HelperPool
	resources       *snajpagentResourceGrant
	publicReader    atomic.Pointer[snajpagentPublicHistoryReader]
	coldStartup     atomic.Pointer[snajpagentColdStartup]
	directTimerWait atomic.Pointer[history.Watermark]
	recent          recentWindow
	timing          atomic.Pointer[snajpagentHistoryTiming]
	memberTiming    snajpagentMemberHistoryTiming
	teamTiming      snajpagentTeamTimingCache
}

type snajpagentHistoryGrantKey struct{}
type snajpagentHistoryWriteKey struct{}

// The caller supplies an admitted audience. Keep the same scope across tabs
// and wait for an evicted pool to stop before handing out a new slot.
func (r *snajpagentHistoryRuntime) replaceHistoryGrant(audience *snajpagentHistoryAudience) *snajpagentHistoryGrant {
	if r.services.protected == nil {
		return nil
	}
	if audience == nil {
		r.clearHistoryGrants(0, false)
		return nil
	}
	ref := audience.handle.Conversation
	if !audience.receipt.valid() || audience.policyRevision == "" ||
		ref.Backend != snajpagentNewBackend || ref.Member != "lead" ||
		ref.Session.Workspace != audience.receipt.Workspace || ref.Session.Slug != audience.receipt.Slug ||
		!messageDigestPattern.MatchString(ref.Session.Incarnation) || !messageDigestPattern.MatchString(ref.Incarnation) {
		return nil
	}

	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	if r.closed {
		r.publication.Unlock()
		return nil
	}
	old := r.grants[audience.receipt]
	if old != nil && old.audience == *audience {
		r.publication.Unlock()
		return old
	}
	if old == nil && len(r.grants) >= maxSnajpagentHistoryGrants {
		for _, grant := range r.grants {
			if old == nil || grant.order < old.order {
				old = grant
			}
		}
	}
	if old != nil {
		delete(r.grants, old.audience.receipt)
	}
	r.publication.Unlock()
	closeSnajpagentHistoryGrant(old)

	ctx, cancel := context.WithCancel(context.Background())
	r.publication.Lock()
	r.nextGrant++
	grant := &snajpagentHistoryGrant{
		audience: *audience, scope: planDigest(rand.Text()), policyRevision: planDigest(rand.Text()),
		order: r.nextGrant, ctx: ctx, cancel: cancel, helpers: history.NewHelperPool(),
	}
	grant.recent.slot = recentSlot(r.services.protected.previewAuthority, *audience)
	if r.services.protected.resources != nil {
		grant.resources = &snajpagentResourceGrant{}
	}
	r.grants[audience.receipt] = grant
	r.publication.Unlock()
	return grant
}

func closeSnajpagentHistoryGrant(grant *snajpagentHistoryGrant) {
	if grant != nil {
		grant.cancel()
		if grant.resources != nil {
			grant.resources.close()
		}
		grant.helpers.Close()
	}
}

// An old request can withdraw only the entry it observed. Remove entries
// under publication, then cancel and join outside that lock.
func (r *snajpagentHistoryRuntime) retireHistoryGrant(observed *snajpagentHistoryGrant) {
	if observed == nil {
		return
	}
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	if r.grants[observed.audience.receipt] != observed {
		r.publication.Unlock()
		return
	}
	delete(r.grants, observed.audience.receipt)
	r.publication.Unlock()
	closeSnajpagentHistoryGrant(observed)
}

// A failed shared authority recheck withdraws grants through its observed revision.
// A newer grant has its own admission and is outside that observation.
func (r *snajpagentHistoryRuntime) clearHistoryGrants(through uint64, closing bool) {
	r.grantChange.Lock()
	defer r.grantChange.Unlock()
	r.publication.Lock()
	var retired []*snajpagentHistoryGrant
	for scope, grant := range r.grants {
		if through == 0 || grant.order <= through {
			retired = append(retired, grant)
			delete(r.grants, scope)
		}
	}
	r.closed = r.closed || closing
	r.publication.Unlock()
	for _, grant := range retired {
		closeSnajpagentHistoryGrant(grant)
	}
}

func (r *snajpagentHistoryRuntime) close() {
	r.clearHistoryGrants(0, true)
	if r.helpers != nil {
		r.helpers.Close()
	}
}

func (r *snajpagentHistoryRuntime) currentHistoryGrant(ctx context.Context) *snajpagentHistoryGrant {
	grant, _ := ctx.Value(snajpagentHistoryGrantKey{}).(*snajpagentHistoryGrant)
	r.publication.RLock()
	defer r.publication.RUnlock()
	if ctx.Err() != nil || grant == nil || grant != r.grants[grant.audience.receipt] {
		return nil
	}
	return grant
}

const snajpagentConversationScopeHeader = "X-Workspace-Conversation-Scope"

func (s *Server) snajpagentProtectedPaging() bool {
	runtime := s.snajpagentHistoryIssuer()
	return runtime != nil && runtime.services.protected.paging
}

func (s *Server) snajpagentProtectedDirect() bool {
	runtime := s.snajpagentHistoryIssuer()
	return runtime != nil && runtime.services.protected.paging &&
		runtime.services.protected.lookupSend && runtime.services.protected.direct != nil
}

func (s *Server) snajpagentHistoryIssuer() *snajpagentHistoryRuntime {
	runtime := s.snajpagentHistory
	if runtime == nil || runtime.services.protected == nil || runtime.services.protected.checkPair == nil {
		return nil
	}
	return runtime
}

func (s *Server) snajpagentCanonicalHost(req *http.Request) bool {
	canonical, err := url.Parse(s.config.BaseURL)
	return err == nil && canonical.Scheme == "https" && req.Host == canonical.Host
}

func (s *Server) snajpagentHistoryIngress(req *http.Request) bool {
	if !s.snajpagentCanonicalHost(req) || req.Method != http.MethodGet || req.ContentLength != 0 ||
		len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
		return false
	}
	origins := req.Header.Values("Origin")
	return len(origins) == 0 || (len(origins) == 1 && s.validMutation(req))
}

func (s *Server) dispatchSnajpagentHistory(w http.ResponseWriter, req *http.Request, handler http.Handler, slug, member, operation string) bool {
	values := req.Header.Values(snajpagentConversationScopeHeader)
	managed := false
	for _, value := range values {
		if messageDigestPattern.MatchString(value) {
			managed = true
			break
		}
	}
	message := req.Method == http.MethodPost && operation == "message"
	send := message && s.snajpagentProtectedDirect()
	durableSend := isSnajpagentDurableSendOperation(operation) && s.snajpagentDurableSendConfigured()
	stop := req.Method == http.MethodPost && operation == "interrupt"
	activity := req.Method == http.MethodGet && operation == "activity" && req.URL.RawQuery == "" && s.snajpagentLiveActivity()
	queue := req.Method == http.MethodGet && operation == "queue" && req.URL.RawQuery == "" && s.snajpagentProtectedComposer()
	queueMutation := req.Method == http.MethodPost && operation == "queue/mutate" && s.snajpagentProtectedComposer()
	if stop && !managed {
		runtime := s.snajpagentHistoryIssuer()
		if runtime == nil {
			return false
		}
		// An unscoped interrupt belongs to the ordinary dispatcher only
		// when there is no protected audience for this destination.
		if grant, _ := runtime.observedHistoryGrant(s.snajpagentHistoryScope(slug)); grant == nil {
			return false
		}
	}
	provider := operation == "worker-provider" || operation == "worker-provider/models" || operation == "worker-provider/operation"
	if provider && len(values) == 0 {
		// Ordinary Codex workers use the same routes without a native scope.
		// Let their dispatcher and resolver recheck the backend and worker.
		summary, err := session.Find(s.config.Workspace, slug)
		if err == nil && !summary.Archived && summary.Codex.ThreadID != "" && summary.Manifest.Backend == nil {
			return false
		}
	}
	goalRead := operation == "goal" && req.Method == http.MethodGet
	goalWrite := operation == "goal" && req.Method == http.MethodPost && req.URL.RawQuery == "view=directory"
	goalPolicy := operation == "goal-policy" && req.URL.RawQuery == "" &&
		(req.Method == http.MethodGet || req.Method == http.MethodPost)
	goalPolicyWrite := goalPolicy && req.Method == http.MethodPost
	if !managed && !stop && !provider && !(message && len(req.Header.Values(snajpagentSendFrontierHeader)) != 0) {
		if !send {
			return false
		}
		// A live managed audience does not fall through to ordinary Send
		// when its browser forgot the exact grant.
		if grant, _ := s.snajpagentHistory.observedHistoryGrant(s.snajpagentHistoryScope(slug)); grant == nil {
			return false
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if member != "" {
		s.dispatchSnajpagentMemberDirect(w, req, handler, slug, member, operation)
		return true
	}
	if handler == nil || s.snajpagentHistory.services.protected == nil ||
		len(values) != 1 || req.URL.ForceQuery ||
		req.URL.EscapedPath() != "/codex/conversations/"+slug+"/"+operation ||
		(!send && !stop && !provider && !activity && !goalRead && !goalWrite && !goalPolicy && !queue && !queueMutation && !durableSend &&
			(operation != "thread/page" || req.Method != http.MethodGet ||
				req.URL.RawQuery != "" && !s.snajpagentProtectedPaging())) {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return true
	}
	if runtime := s.snajpagentHistoryIssuer(); runtime != nil {
		if !send && !stop && !provider && !goalWrite && !goalPolicyWrite && !queueMutation && !durableSend && !s.snajpagentHistoryIngress(req) {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return true
		}
		scope := s.snajpagentHistoryScope(slug)
		runtime.publication.RLock()
		grant := runtime.grants[scope]
		runtime.publication.RUnlock()
		if grant == nil || grant.scope != values[0] {
			refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
				s.writeJSON(w, http.StatusNotFound, map[string]string{
					"code": "conversation_scope_retired", "error": "Conversation backend is unavailable.",
				})
			})
			return true
		}
		if grant.audience.archived && (operation != "thread/page" || req.Method != http.MethodGet) {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return true
		}
		req = req.WithContext(context.WithValue(req.Context(), snajpagentHistoryGrantKey{}, grant))
		if activity && snajpagentWantsSessionTiming(req) {
			req = req.WithContext(context.WithValue(req.Context(), snajpagentSessionTimingKey{}, true))
		}
	}
	if durableSend && !s.stageSnajpagentDurableSend(w, req) {
		return true
	}
	if provider {
		s.serveSnajpagentProvider(w, req, slug, operation)
		return true
	}
	if (send || queueMutation) && !s.stageSnajpagentWebDirect(w, req, queueMutation) || stop && !s.stageSnajpagentWebStop(w, req) {
		return true
	}
	if (goalWrite || goalPolicyWrite) && !s.stageSnajpagentGoalWrite(w, req) {
		return true
	}
	if goalPolicy {
		s.serveSnajpagentGoalPolicy(w, req, slug)
		return true
	}
	handler.ServeHTTP(w, req)
	return true
}

func (s *Server) stageSnajpagentWebDirect(w http.ResponseWriter, req *http.Request, queueMutation bool) bool {
	origins := req.Header.Values("Origin")
	frontiers := req.Header.Values(snajpagentSendFrontierHeader)
	ordinary := req.Header.Values(snajpagentOrdinarySendHeader)
	transport := newSnajpagentHistoryTransport(w)
	selection := ""
	if len(ordinary) != 0 && (queueMutation || len(ordinary) != 1 || ordinary[0] != "1") {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return false
	}
	if queueMutation && len(frontiers) != 0 || !queueMutation && (len(frontiers) != 1 || !messageDigestPattern.MatchString(frontiers[0])) {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return false
	}
	if !queueMutation {
		selection = frontiers[0]
	}
	if !s.snajpagentCanonicalHost(req) || len(origins) != 1 || origins[0] != s.config.BaseURL ||
		req.URL.RawQuery != "" || !snajpagentPrivateHTTP1(req) ||
		len(req.TransferEncoding) != 0 || req.Body == nil || req.ContentLength <= 0 ||
		transport == nil {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return false
	}
	body, status := stageSnajpagentHTTPBody(req.Context(), req, transport)
	if status != 0 {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		})
		return false
	}
	ctx := context.WithValue(req.Context(), snajpagentWebDirectKey{}, selection)
	ctx = context.WithValue(ctx, snajpagentWebQueueMutationKey{}, queueMutation)
	retry, fields := snajpagentStagedDirectFields(body, queueMutation)
	if len(ordinary) == 1 {
		if !snajpagentStagedOrdinaryFields(fields) {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return false
		}
		ctx = context.WithValue(ctx, snajpagentWebOrdinarySendKey{}, true)
	}
	ctx = context.WithValue(ctx, snajpagentWebDirectRetryKey{}, retry)
	if !queueMutation && snajpagentStagedFileLookup(fields) {
		ctx = context.WithValue(ctx, snajpagentWebDirectFileLookupKey{}, true)
	}
	if snajpagentStagedTextDelivery(fields, queueMutation) {
		ctx = context.WithValue(ctx, snajpagentWebTextDeliveryKey{}, true)
		if !queueMutation && len(ordinary) == 0 {
			// The text stage has already validated both JSON fields.
			var delivery, text string
			_ = json.Unmarshal(fields["delivery"], &delivery)
			_ = json.Unmarshal(fields["message"], &text)
			if (delivery == "" || delivery == "steer") && validSnajpagentOrdinaryText(text) {
				renewal := req.Header.Values(snajpagentSendRenewalHeader)
				if retry && len(renewal) == 1 && renewal[0] == "1" {
					ctx = context.WithValue(ctx, snajpagentWebSendLookupRenewalKey{}, true)
				}
				if !retry {
					ctx = context.WithValue(ctx, snajpagentWebPlainSendKey{}, true)
					if delivery == "" {
						ctx = context.WithValue(ctx, snajpagentWebPlainDirectKey{}, true)
					}
				}
			}
		}
	}
	*req = *req.WithContext(ctx)
	return true
}

type snajpagentWebStopKey struct{}
type snajpagentStopIngressKey struct{}
type snajpagentWebDirectRetryKey struct{}
type snajpagentWebSendLookupRenewalKey struct{}
type snajpagentWebTextDeliveryKey struct{}
type snajpagentWebPlainSendKey struct{}
type snajpagentWebPlainDirectKey struct{}
type snajpagentWebDirectFileLookupKey struct{}
type snajpagentWebQueueMutationKey struct{}

func (s *Server) stageSnajpagentWebStop(w http.ResponseWriter, req *http.Request) bool {
	ingress := time.Now()
	origins := req.Header.Values("Origin")
	frontier := req.Header.Values(snajpagentStopFrontierHeader)
	transport := newSnajpagentHistoryTransport(w)
	if !s.snajpagentCanonicalHost(req) || len(origins) != 1 || origins[0] != s.config.BaseURL ||
		req.URL.RawQuery != "" || !snajpagentPrivateHTTP1(req) || len(req.TransferEncoding) != 0 ||
		req.Body == nil || req.ContentLength <= 0 || transport == nil ||
		s.snajpagentSelectedStop() && (len(frontier) != 1 || !snajpagentNativeID.MatchString(frontier[0])) {
		refuseSnajpagentHTTP(w, req, http.NotFound)
		return false
	}
	_, status := stageSnajpagentHTTPBody(req.Context(), req, transport)
	if status != 0 {
		refuseSnajpagentHTTP(w, req, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, http.StatusText(status), status)
		})
		return false
	}
	ctx := context.WithValue(req.Context(), snajpagentWebStopKey{}, true)
	if s.snajpagentSelectedStop() {
		ctx = context.WithValue(ctx, snajpagentStopSelectorKey{}, frontier[0])
		ctx = context.WithValue(ctx, snajpagentStopIngressKey{}, ingress)
	}
	*req = *req.WithContext(ctx)
	return true
}

func (r *snajpagentHistoryRuntime) observedHistoryGrant(scope SnajpagentReceiptScope) (*snajpagentHistoryGrant, uint64) {
	r.publication.RLock()
	defer r.publication.RUnlock()
	return r.grants[scope], r.nextGrant
}

func (s *Server) snajpagentHistoryLanding(w http.ResponseWriter, req *http.Request, slug string) bool {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil {
		return false
	}
	tracking, trackingErr := session.FindSnajpagentTracking(s.config.Workspace, slug)
	if trackingErr != nil && !errors.Is(trackingErr, session.ErrIncompleteSnajpagentTracking) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	transport := snajpagentHistoryRequestTransport(w, req)
	member := snajpagentNavigationMember(req.URL.RawQuery)
	if !s.snajpagentHistoryIngress(req) || req.URL.EscapedPath() != "/"+slug+"/" ||
		req.URL.RawQuery != "" && member == "" && !validSnajpagentNavigationQuery(req.URL.RawQuery) ||
		req.URL.ForceQuery || transport == nil {
		http.NotFound(w, req)
		return true
	}
	if progress, err := session.PendingLifecycleProgress(s.config.Workspace, slug); err == nil && progress != nil &&
		(progress.ManagedDrain || progress.ManagedRevive != nil) {
		if member != "" {
			http.NotFound(w, req)
			return true
		}
		data := pageData{ProtectedLead: true, LifecycleOnly: true, PendingLifecycle: progress.Operation,
			SessionBackend: string(snajpagentNewBackend)}
		if s.setSnajpagentLifecyclePage(req.Context(), &data, tracking) {
			if transport.boundWrite(req.Context()) != nil {
				return true
			}
			defer transport.abortUnfinished()
			s.render(transport, "session", data)
			transport.finish()
			return true
		}
	}
	installed := s.config.SnajpagentNew
	restartUpdateAvailable := false
	if trackingErr == nil && tracking != nil && !tracking.Archived {
		accepted, exists, _ := s.captureLifecycleOperation(slug)
		unresolved := exists && restartUpdateUnresolved(accepted)
		if unresolved && s.managedLifecycleOperator(req.Context()) &&
			accepted.Options.SessionTargetID == s.restartUpdateSessionTarget(slug) {
			// An open tab needs a conversation landing. The temporary
			// update page has no conversation and would retire it.
			if req.Header.Get("Sec-Fetch-Dest") == "empty" {
				s.writeError(w, req, http.StatusConflict, "Session update in progress.")
				return true
			}
			if member != "" {
				http.NotFound(w, req)
				return true
			}
			data := pageData{ProtectedLead: true, ProtectedLifecycle: true, LifecycleOnly: true,
				PendingLifecycle: restartUpdateKind, SessionBackend: string(snajpagentNewBackend),
				LifecycleTargetID: accepted.Options.SessionTargetID, Session: &session.Summary{
					Manifest: session.Manifest{Slug: slug, Sensitive: tracking.Sensitive}, Lifecycle: tracking.Lifecycle,
				},
			}
			if transport.boundWrite(req.Context()) == nil {
				defer transport.abortUnfinished()
				s.render(transport, "session", data)
				transport.finish()
			}
			return true
		}
		restartUpdateAvailable = member == "" && installed != nil && installed.UpdateWriter != nil &&
			installed.CheckUpdate != nil && (!exists || accepted.State == "complete" ||
			accepted.Kind == restartUpdateKind && !unresolved) && s.managedLifecycleOperator(req.Context())
	}
	if tracking != nil && tracking.Archived {
		return s.snajpagentArchivedHistoryLanding(w, req, transport, slug, member)
	}
	scope := s.snajpagentHistoryScope(slug)
	old, observed := runtime.observedHistoryGrant(scope)
	ctx := req.Context()
	hold := func() { s.writeError(w, req, http.StatusConflict, "Conversation backend is unavailable.") }
	var loadRoom snajpagentRoomLandingLoad
	if room := runtime.services.roomLanding; room != nil && room.read != nil && s.checkSnajpagentTeamOperator(ctx, req) == nil {
		loadRoom = room.load
	}
	lead, err := s.openProtectedHistoryLeadWithRoom(ctx, scope, loadRoom, true)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryAuthority) && observed != 0 {
			runtime.clearHistoryGrants(observed, false)
		} else if ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy) {
			runtime.retireHistoryGrant(old)
		}
		hold()
		return true
	}
	defer lead.release()
	if restartUpdateAvailable {
		// Check the selected pair here. The offer itself samples live eligibility
		// outside the History custody locks.
		source, target := lead.custody.Spec.Descriptor.AppStorePath, installed.UpdateWriter.PackageRoot
		restartUpdateAvailable = source != target && snajpagentRestartShape(lead.receipt, lead.custody, lead.receipt.Request.Team != nil)
		if restartUpdateAvailable {
			pairCheck, cancelPairCheck := context.WithTimeout(ctx, 250*time.Millisecond)
			restartUpdateAvailable = installed.CheckUpdate(pairCheck, source, target) == nil
			cancelPairCheck()
		}
	}
	allowComposer := s.snajpagentProtectedComposer() && s.config.SnajpagentNew.CheckOperator(ctx) == nil
	directKey := ""
	if lead.audience.lookupSend {
		ref := lead.audience.handle.Conversation
		directKey = planDigest("snajpagent-direct-v1\x00" + ref.Session.Incarnation + ref.Incarnation + lead.audience.receiptSHA256)
	}
	planGateway := ""
	planRecovery := !lead.custody.Spec.Worker.NativeDirect && runtime.services.protected.turns && s.checkSnajpagentPlan(ctx, "recover") == nil
	if planRecovery && s.snajpagentWebCanRead() {
		planGateway = s.config.snajpagentWebNew.gateway
	}
	summary, trackingErr := readySnajpagentNavigationTracking(lead)
	if trackingErr != nil {
		summary = &session.Summary{Manifest: session.Manifest{Slug: slug, Sensitive: lead.audience.sensitive}}
	}
	managedGoals := lead.custody.Spec.Worker.GoalPolicyV1
	managedGoals = managedGoals && (lead.receipt.Request.Team == nil || installed.checkNativeTeamGoals(ctx) == nil)
	operator := managedGoals && s.verifySnajpagentGoalOperator(ctx) == nil
	var providerSettings, settingsModel, settingsEffort string
	request := lead.receipt.Request
	selectable := runtime.provider != nil && snajpagentCanSelectPrimary(lead.custody.Spec.Worker)
	fixed := !snajpagentCanSelectPrimary(lead.custody.Spec.Worker) && request.Model != "" && request.Effort != ""
	if (selectable || fixed) && s.checkSnajpagentProviderOperator(ctx, false) == nil {
		if selectable {
			ref := lead.audience.handle.Conversation
			providerSettings = planDigest("snajpagent-provider-v1\x00" + ref.Session.Incarnation +
				ref.Incarnation + lead.audience.handle.Generation + lead.audience.receiptSHA256)
		} else {
			settingsModel, settingsEffort = request.Model, request.Effort
		}
	}
	goalField := managedGoals && installed != nil && installed.CheckGoalField != nil && installed.CheckGoalField(ctx) == nil
	upload := s.snajpagentDirectFileChecks(lead, runtime.services.protected).upload
	allowAttachments := upload != nil && upload(ctx) == nil && s.checkPairedSnajpagentDirectFiles(ctx, lead) == nil
	fork := runtime.services.protected.admitForkTransfer
	forkAvailable := fork != nil && lead.forkSourceExecutable() != "" &&
		fork(ctx, scope, lead.custody, lead.selection) == nil
	wholeFork := s.wholeForkSourceEligible(ctx, lead)
	forkNotifications := lead.receipt.Request.BrowserNotificationsEnabled
	data := pageData{
		ProtectedLead: true, ProtectedNavigation: trackingErr == nil, ProtectedPaging: s.snajpagentProtectedPaging(), ProtectedDirectKey: directKey,
		ProtectedTurns:             s.snajpagentProtectedPaging() && runtime.services.protected.turns,
		ProtectedReadSteps:         s.snajpagentLandingReadSteps(ctx, runtime.services.protected, lead),
		ProtectedStop:              s.snajpagentSelectedStop(),
		ProtectedPlan:              planRecovery && (planGateway != "" || directKey != ""),
		ProtectedPlanGateway:       planGateway,
		ProtectedComposer:          directKey != "" && allowComposer,
		ProtectedActivity:          s.snajpagentLiveActivity(),
		ProtectedSend:              directKey != "" && runtime.services.protected.admitSend != nil,
		ProtectedAttachments:       directKey != "" && allowAttachments,
		GoalReadSupported:          true,
		GoalWriteSupported:         operator && installed.CheckGoalWrite != nil && installed.CheckGoalWrite(ctx) == nil,
		GoalPolicySupported:        operator && installed.CheckGoalPolicy != nil && installed.CheckGoalPolicy(ctx) == nil,
		ProtectedGoalField:         goalField,
		ProtectedGoalAccounting:    managedGoals,
		ProtectedGoalObjectiveAuto: goalField,
		ProtectedProviderSettings:  providerSettings,
		ProtectedSettingsModel:     settingsModel,
		ProtectedSettingsEffort:    settingsEffort,
		ProtectedProviderWrite:     providerSettings != "" && s.checkSnajpagentProviderOperator(ctx, true) == nil,
		ForkAvailable:              forkAvailable || wholeFork,
		ForkInheritsSettings:       forkAvailable || wholeFork,
		ForkWholeSession:           wholeFork,
		ForkNotificationsDisabled:  wholeFork && forkNotifications != nil && !*forkNotifications,
		MaxMessageBytes:            session.MaxMessageBytes, SessionBackend: string(snajpagentNewBackend),
		Session:      summary,
		BaseURL:      s.config.BaseURL,
		CreationDate: time.Now().Format(time.DateOnly),
	}
	if installed != nil {
		data.ProtectedAttachCLI = installed.AttachCLI
		data.ProtectedAttachWorkspace = s.config.WorkspaceName
	}
	if lead.recovered {
		lead.recoveredLanding, err = s.openSnajpagentRecoveredRoomLanding(ctx, lead)
		if err != nil {
			hold()
			return true
		}
		data.ProtectedAttachCLI = installed.RecoveredAttachCLI
		data.ProtectedRecoveryInterval = true
		data.ProtectedReadSteps = true
	}
	room, err := s.setSnajpagentTeamPage(ctx, req, &data, lead)
	if err != nil {
		hold()
		return true
	}
	if room != nil && room.release != nil {
		defer room.release()
	}
	if !admitsSnajpagentNavigationMember(member, data.TeamView) {
		http.NotFound(w, req)
		return true
	}
	grant := runtime.replaceHistoryGrant(&lead.audience)
	if grant == nil {
		hold()
		return true
	}
	runtime.publication.RLock()
	current, err := lead.reopenHistoryPage(ctx, scope)
	if runtime.grants[scope] != grant || err != nil || !reflect.DeepEqual(current, lead.custody) {
		through := runtime.nextGrant
		runtime.publication.RUnlock()
		if lead.authorityLost {
			runtime.clearHistoryGrants(through, false)
		} else if ctx.Err() == nil {
			runtime.retireHistoryGrant(grant)
		}
		hold()
		return true
	}
	defer runtime.publication.RUnlock()
	if transport.boundWrite(ctx) != nil {
		hold()
		return true
	}
	defer transport.abortUnfinished()
	data.ConversationScope = grant.scope
	data.ProtectedMonitors = s.supportsManagedMonitors(lead)
	data.ProtectedResources = grant.resources != nil && lead.custody.Spec.Worker.ManagedNewV1 != ""
	if member == "" && !summary.Terminal && s.snajpagentTeamPackageAvailable() {
		data.CommunicationScope = PiConversationScope(lead.audience.handle.Conversation)
	}
	if trackingErr == nil {
		s.loadSnajpagentRepositoryPage(ctx, &data)
		s.setSnajpagentLifecyclePage(ctx, &data, summary)
		data.RestartUpdateAvailable = !summary.Terminal && data.ProtectedLifecycle && restartUpdateAvailable
	}
	data.ProtectedOriginalPrevious = directKey != "" && originalSnajpagentPreviousPrimary(installed, lead.custody)
	data.ProtectedSendLookupRenewal = member == "" && data.ProtectedComposer && data.ProtectedSend &&
		s.snajpagentSendRenewalWriter(lead) && installed.CheckOperator(ctx) == nil &&
		s.checkSnajpagentLeadSend(ctx, scope, lead) == nil
	if member == "" {
		s.setSnajpagentDurableSendLanding(ctx, &data, grant, lead)
	}
	data.ProtectedContinuity = snajpagentLandingContinuity(grant.audience, &data)
	if room != nil {
		data.RoomLanding.Continuity = snajpagentRoomLandingContinuity(grant.audience, &data, lead.binding, *lead.roomRoster)
		transport.checkPublication = func(ctx context.Context) error {
			if err := s.checkSnajpagentTeamOperator(ctx, req); err != nil {
				return err
			}
			return room.check(ctx)
		}
	}
	if member == "" && req.Header.Get("Sec-Fetch-Dest") == "document" && data.ProtectedTurns &&
		data.ProtectedTeam && data.ProtectedContinuity != "" && s.checkSnajpagentTeamOperator(ctx, req) == nil {
		grant.restoreRecent(func() (string, snajpagentPublicHistoryFiles, error) { return s.recentLaunch(ctx, lead) })
		data.RecentMessages = grant.bindRecentMessages(transport)
	}
	s.render(transport, "session", data)
	transport.finish()
	return true
}

// The landing has already verified the retained receipt and original input.
// Only its original start on D can own an unmarked older browser draft.
func originalSnajpagentPreviousPrimary(installed *SnajpagentNewServices, custody sessionlaunch.LeadCustody) bool {
	if installed == nil || installed.PreviousPrimaryWriter == nil {
		return false
	}
	previous := installed.PreviousPrimaryWriter.PackageRoot
	return previous != "" && custody.Spec.Descriptor.AppStorePath == previous &&
		custody.Phase == sessionlaunch.InputProved && custody.Spec.Worker.Action == supervisor.WorkerStart &&
		custody.Spec.Worker.ManagedResume.IsZero() && custody.Spec.Descriptor.ReplacesRequestID == ""
}

// This marker compares two independently admitted landings. It is never
// accepted as a grant. In particular, keep the native owner generation in
// the comparison even if the stable browser send key has not changed.
func snajpagentLandingContinuity(audience snajpagentHistoryAudience, data *pageData) string {
	fields := []any{
		"snajpagent-landing-continuity-v1",
		audience.handle, audience.receiptSHA256, audience.deletionEpoch, audience.policyRevision, audience.sensitive, audience.archived,
		data.protectedTeamContinuity, data.TeamOperatorScope, data.TeamIRCGeneration, data.CommunicationScope,
		data.TeamIRCAutomatic,
		data.ProtectedDirectKey, data.ProtectedOriginalPrevious, data.ProtectedPaging, data.ProtectedTurns, data.ProtectedSend, data.ProtectedMemberSend,
		data.ProtectedLifecycle, data.ProtectedNavigation, data.ProtectedResources, data.ProtectedStop, data.ProtectedActivity,
		data.ProtectedComposer, data.ProtectedAttachments, data.ProtectedPlan, data.ProtectedPlanGateway,
		data.ProtectedProviderSettings, data.ProtectedProviderWrite, data.ProtectedSettingsModel, data.ProtectedSettingsEffort,
		data.GoalReadSupported, data.GoalWriteSupported, data.GoalPolicySupported, data.ProtectedGoalField, data.ProtectedGoalAccounting,
		data.ForkAvailable, data.ForkWholeSession, data.ForkNotificationsDisabled,
	}
	if data.ProtectedDurableDelivery && !audience.recovered {
		fields = append(fields, data.ProtectedDurableDelivery)
	}
	if data.ProtectedReadSteps {
		fields = append(fields, "protected-read-steps-v1")
	}
	return inputdelivery.Digest(fields)
}

func (s *Server) snajpagentArchivedHistoryLanding(w http.ResponseWriter, req *http.Request, transport *snajpagentHistoryTransport, slug, member string) bool {
	runtime := s.snajpagentHistory
	scope := s.snajpagentHistoryScope(slug)
	old, observed := runtime.observedHistoryGrant(scope)
	ctx := req.Context()
	hold := func() { s.writeError(w, req, http.StatusConflict, "Conversation backend is unavailable.") }
	archived, err := s.openSnajpagentArchivedHistory(ctx, scope)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryAuthority) && observed != 0 {
			runtime.clearHistoryGrants(observed, false)
		} else if ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy) {
			runtime.retireHistoryGrant(old)
		}
		hold()
		return true
	}
	defer archived.release()
	summary := archived.tracking
	data := pageData{
		ProtectedLead: true, ProtectedNavigation: true, ProtectedPaging: true,
		ProtectedTurns:  runtime.services.protected.turns,
		MaxMessageBytes: session.MaxMessageBytes, SessionBackend: string(snajpagentNewBackend),
		Session: &summary, BaseURL: s.config.BaseURL,
	}
	s.setSnajpagentArchivedTeamPage(ctx, req, &data, archived)
	if !admitsSnajpagentNavigationMember(member, data.TeamView) {
		http.NotFound(w, req)
		return true
	}
	grant := runtime.replaceHistoryGrant(&archived.audience)
	if grant == nil {
		hold()
		return true
	}
	runtime.publication.RLock()
	if runtime.grants[scope] != grant || archived.recheck(ctx) != nil || grant.audience != archived.audience {
		through := runtime.nextGrant
		runtime.publication.RUnlock()
		if archived.authorityLost {
			runtime.clearHistoryGrants(through, false)
		} else if ctx.Err() == nil {
			runtime.retireHistoryGrant(grant)
		}
		hold()
		return true
	}
	defer runtime.publication.RUnlock()
	if transport.boundWrite(ctx) != nil {
		hold()
		return true
	}
	defer transport.abortUnfinished()
	data.ConversationScope = grant.scope
	s.loadSnajpagentRepositoryPage(ctx, &data)
	s.setSnajpagentLifecyclePage(ctx, &data, &summary)
	data.ProtectedContinuity = snajpagentLandingContinuity(grant.audience, &data)
	s.render(transport, "session", data)
	transport.finish()
	return true
}

// Dashboard reads share discovery with the ordinary list and only keep
// request-local custody. They never install a grant or start a helper.
func (s *Server) withSnajpagentWorkLinks(w http.ResponseWriter, req *http.Request, archived bool, publish func(http.ResponseWriter, []string)) {
	runtime := s.snajpagentHistoryIssuer()
	if runtime == nil || !s.snajpagentHistoryIngress(req) {
		publish(w, nil)
		return
	}
	transport := snajpagentHistoryRequestTransport(w, req)
	if transport == nil {
		publish(w, nil)
		return
	}
	slugs := session.DiscoverSnajpagentNavigation(s.config.Workspace, archived)
	if len(slugs) == 0 || s.config.TransitionLock == "" {
		publish(w, nil)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 200*time.Millisecond)
	defer cancel()
	transition, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		publish(w, nil)
		return
	}
	type candidate struct {
		slug    string
		recheck func(context.Context) error
		release func()
	}
	admitted := make([]candidate, len(slugs))
	release := func() {
		for _, item := range admitted {
			if item.release != nil {
				item.release()
			}
		}
		admitted = nil
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}
	defer release()
	withhold := func() {
		release()
		publish(w, nil)
	}

	// Reserve separate time for exact per-lead rechecks and the final
	// common admission. Lock contention never waits or modifies grants.
	deadline, _ := ctx.Deadline()
	candidates, stopCandidates := context.WithDeadline(ctx, deadline.Add(-100*time.Millisecond))
	defer stopCandidates()
	checkAuthority := func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, !archived)
	}
	if checkAuthority(candidates) != nil {
		withhold()
		return
	}
	runPhase := func(ctx context.Context, count int, run func(int)) {
		if archived {
			for i := range count {
				if ctx.Err() != nil {
					return
				}
				run(i)
			}
			return
		}
		// Workers claim the next candidate so one slow read never blocks
		// the candidates behind it. Each slot has exactly one worker per phase.
		const workers = 4
		var next atomic.Int64
		var group sync.WaitGroup
		for range min(workers, count) {
			group.Add(1)
			go func() {
				defer group.Done()
				for ctx.Err() == nil {
					i := int(next.Add(1)) - 1
					if i >= count {
						return
					}
					run(i)
				}
			}()
		}
		group.Wait()
	}
	runPhase(candidates, len(slugs), func(i int) {
		slug := slugs[i]
		scope := s.snajpagentHistoryScope(slug)
		lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, slug)
		if err != nil {
			return
		}
		if archived {
			cold, err := s.openSnajpagentArchivedHistoryLocked(candidates, scope, transition, lock, checkAuthority)
			if err == nil {
				admitted[i] = candidate{slug, cold.recheck, cold.release}
			}
			return
		}
		lead, err := s.openProtectedHistoryLeadLocked(candidates, scope, lock, nil)
		if err == nil {
			admitted[i] = candidate{slug, func(ctx context.Context) error {
				current, err := lead.reopen(ctx, scope)
				if err != nil || !reflect.DeepEqual(current, lead.custody) {
					return sessionlaunch.ErrHeld
				}
				return nil
			}, lead.release}
		}
	})
	stopCandidates()
	ready := admitted[:0]
	for _, item := range admitted {
		if item.recheck != nil {
			ready = append(ready, item)
		}
	}
	admitted = ready
	rechecks, stopRechecks := context.WithDeadline(ctx, deadline.Add(-40*time.Millisecond))
	defer stopRechecks()
	eligible := make([]bool, len(admitted))
	runPhase(rechecks, len(admitted), func(i int) {
		item := admitted[i]
		eligible[i] = item.recheck(rechecks) == nil
	})
	var links []string
	for i, item := range admitted {
		if eligible[i] {
			links = append(links, item.slug)
		}
	}
	writeContext := req.Context()
	if archived {
		writeContext = ctx
	}
	if len(links) == 0 || checkAuthority(ctx) != nil ||
		transport.boundWrite(writeContext) != nil {
		withhold()
		return
	}
	defer transport.abortUnfinished()
	w.Header().Set("Cache-Control", "no-store")
	publish(transport, links)
	transport.finish()
}

func (r *snajpagentHistoryRuntime) protectedHandler(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		grant := r.currentHistoryGrant(req.Context())
		scope := req.Header.Values(snajpagentConversationScopeHeader)
		_, memberSend := req.Context().Value(snajpagentMemberDirectRequest{}).(snajpagentMemberDirectRequest)
		if !memberSend && (grant == nil || len(scope) != 1 || scope[0] != grant.scope) {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return
		}
		var transport *snajpagentHistoryTransport
		_, send := req.Context().Value(snajpagentWebDirectKey{}).(string)
		_, stop := req.Context().Value(snajpagentWebStopKey{}).(bool)
		_, goal := req.Context().Value(snajpagentWebGoalWriteKey{}).(bool)
		_, durableSend := req.Context().Value(snajpagentDurableSendKey{}).(bool)
		if (send || stop || goal || memberSend || durableSend) && snajpagentPrivateHTTP1(req) {
			transport = newSnajpagentHistoryTransport(w)
		} else {
			transport = snajpagentHistoryRequestTransport(w, req)
		}
		if transport == nil {
			refuseSnajpagentHTTP(w, req, http.NotFound)
			return
		}
		transport.refusal = req.Context()
		transport.readOnly = req.Method == http.MethodGet
		defer transport.abortUnfinished()
		ctx := context.WithValue(req.Context(), snajpagentHistoryWriteKey{}, transport)
		if accept := req.Header.Values(snajpagentEarlierAcceptHeader); len(accept) == 1 && accept[0] == snajpagentEarlierVersion {
			ctx = context.WithValue(ctx, snajpagentEarlierHistoryKey{}, true)
		}
		if acceptsSnajpagentRecoveryHistory(req.Header) {
			ctx = context.WithValue(ctx, snajpagentRecoveryHistoryAcceptKey{}, true)
		}
		handler.ServeHTTP(transport, req.WithContext(ctx))
		// An admitted result finishes in the shared handler's Release or
		// Unlock. An earlier shared error keeps its ordinary HTTP framing
		// and a finite write deadline through net/http completion.
		if !transport.finished && transport.deadline != nil {
			if transport.single || transport.deadline.end(false) != nil {
				transport.abort()
			}
			transport.finished = true
		}
	})
}

func snajpagentPrivateHTTP1(req *http.Request) bool {
	return req.ProtoMajor == 1 && req.ProtoMinor >= 0 && req.ProtoMinor <= 1 && len(req.Header.Values("Expect")) == 0
}

func snajpagentHistoryRequestTransport(w http.ResponseWriter, req *http.Request) *snajpagentHistoryTransport {
	if req.Method != http.MethodGet || !snajpagentPrivateHTTP1(req) ||
		req.ContentLength != 0 || len(req.TransferEncoding) != 0 || (req.Body != nil && req.Body != http.NoBody) {
		return nil
	}
	return newSnajpagentHistoryTransport(w)
}

// net/http can read an unfinished body during header emission or cleanup,
// including on a closing connection. Fence those reads before replying.
func refuseSnajpagentHTTP(w http.ResponseWriter, req *http.Request, reply http.HandlerFunc) {
	control := http.NewResponseController(w)
	w.Header().Set("Cache-Control", "no-store")
	fenceSnajpagentUnreadBody(w, req)
	deadline, err := snajpagentBoundHTTP(req.Context(), control.SetWriteDeadline)
	if err != nil {
		_ = control.SetWriteDeadline(time.Now())
		panic(http.ErrAbortHandler)
	}
	// Keep the finite write deadline for net/http's final flush.
	defer deadline.end(false)
	reply(w, req)
}

func fenceSnajpagentUnreadBody(w http.ResponseWriter, req *http.Request) {
	if req.Body == nil || req.Body == http.NoBody {
		return
	}
	control := http.NewResponseController(w)
	w.Header().Set("Connection", "close")
	if control.SetReadDeadline(time.Now()) != nil {
		_ = control.SetWriteDeadline(time.Now())
		panic(http.ErrAbortHandler)
	}
}

func stageSnajpagentHTTPBody(ctx context.Context, req *http.Request, transport *snajpagentHistoryTransport) ([]byte, int) {
	if req.ContentLength > session.MaxJSONRequestBodyBytes {
		return nil, http.StatusRequestEntityTooLarge
	}
	deadline, err := snajpagentBoundHTTP(ctx, transport.terminal.SetReadDeadline)
	if err != nil {
		return nil, http.StatusBadRequest
	}
	body := http.MaxBytesReader(transport.ResponseWriter, req.Body, session.MaxJSONRequestBodyBytes)
	data, err := io.ReadAll(body)
	if err != nil || int64(len(data)) != req.ContentLength || ctx.Err() != nil {
		deadline.abort()
		_ = body.Close()
		return nil, http.StatusBadRequest
	}
	if err := body.Close(); err != nil {
		deadline.abort()
		return nil, http.StatusBadRequest
	}
	if deadline.end(true) != nil {
		return nil, http.StatusBadRequest
	}
	req.Body = io.NopCloser(bytes.NewReader(data))
	return data, 0
}

// The retry flag conservatively restricts fresh Send. A positive staged body
// can select a wait budget. The shared decoder still owns dispatch.
func snajpagentStagedDirectFields(data []byte, queueMutation bool) (bool, map[string]json.RawMessage) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return true, nil
	}
	fields := make(map[string]json.RawMessage, 5)
	exact := true
	retry := false
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return true, nil
		}
		key, ok := name.(string)
		if !ok {
			return true, nil
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return true, nil
		}
		_, duplicate := fields[key]
		if key == "retry" && (duplicate || json.Unmarshal(value, &retry) != nil) {
			return true, nil
		}
		switch key {
		case "attachmentIds", "delivery":
			exact = exact && !queueMutation
		case "action", "queuedSubmissionId":
			exact = exact && queueMutation
		case "message", "clientUserMessageId":
		case "retry":
			exact = exact && (bytes.Equal(value, []byte("true")) || bytes.Equal(value, []byte("false")))
		default:
			exact = false
			continue
		}
		exact = exact && !duplicate
		fields[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return true, nil
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return true, nil
	}
	if !exact {
		return retry, nil
	}
	return retry, fields
}

func snajpagentStagedTextDelivery(fields map[string]json.RawMessage, queueMutation bool) bool {
	var attempt string
	if json.Unmarshal(fields["clientUserMessageId"], &attempt) != nil || !queueClientMessageIDPattern.MatchString(attempt) {
		return false
	}
	message := fields["message"]
	if queueMutation {
		var selector, action string
		if json.Unmarshal(fields["queuedSubmissionId"], &selector) != nil || !messageDigestPattern.MatchString(selector) ||
			json.Unmarshal(fields["action"], &action) != nil {
			return false
		}
		switch backend.QueueMutationAction(action) {
		case backend.QueueWithdraw:
			return message == nil
		case backend.QueueEdit:
		default:
			return false
		}
	} else {
		if raw := fields["attachmentIds"]; raw != nil {
			var ids []json.RawMessage
			if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) != 0 {
				return false
			}
		}
		if raw := fields["delivery"]; raw != nil {
			var delivery *string
			if json.Unmarshal(raw, &delivery) != nil || delivery == nil ||
				(*delivery != "" && *delivery != "followUp" && *delivery != "steer") {
				return false
			}
		}
	}
	var caption string
	if json.Unmarshal(message, &caption) != nil {
		return false
	}
	caption = strings.TrimSpace(caption)
	return caption != "" && snajpagentPlainDirectCaption(caption)
}

func snajpagentStagedFileLookup(fields map[string]json.RawMessage) bool {
	if delivery := fields["delivery"]; delivery != nil && !bytes.Equal(delivery, []byte(`""`)) {
		return false
	}
	var caption string
	if message := fields["message"]; message != nil &&
		(json.Unmarshal(message, &caption) != nil || len(strings.TrimSpace(caption)) > session.MaxMessageBytes) {
		return false
	}
	var attempt string
	if json.Unmarshal(fields["clientUserMessageId"], &attempt) != nil || !queueClientMessageIDPattern.MatchString(attempt) {
		return false
	}
	var ids []string
	if json.Unmarshal(fields["attachmentIds"], &ids) != nil || len(ids) == 0 || len(ids) > uploads.DefaultPromptFiles {
		return false
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if _, duplicate := seen[id]; err != nil || parsed.String() != id || duplicate {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

type snajpagentHTTPDeadline struct {
	ctx  context.Context
	at   time.Time
	set  func(time.Time) error
	stop func() bool
	done chan struct{}
}

func snajpagentBoundHTTP(ctx context.Context, set func(time.Time) error) (*snajpagentHTTPDeadline, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	at := time.Now().Add(snajpagentHistoryWriteTimeout)
	if earlier, ok := ctx.Deadline(); ok && earlier.Before(at) {
		at = earlier
	}
	if err := set(at); err != nil {
		return nil, err
	}
	d := &snajpagentHTTPDeadline{ctx: ctx, at: at, set: set, done: make(chan struct{})}
	d.stop = context.AfterFunc(ctx, func() {
		_ = set(time.Now())
		close(d.done)
	})
	return d, nil
}

// Join any expiry callback before a reset. If cancellation raced a reset,
// restore the expired deadline before the caller can release custody.
func (d *snajpagentHTTPDeadline) end(reset bool) error {
	if d.stop != nil {
		if !d.stop() {
			<-d.done
		}
		d.stop = nil
	}
	err := d.ctx.Err()
	if reset && err == nil {
		err = d.set(time.Time{})
		if err == nil {
			err = d.ctx.Err()
		}
	}
	if err != nil {
		_ = d.set(time.Now())
	}
	return err
}

func (d *snajpagentHTTPDeadline) abort() {
	_ = d.set(time.Now())
	_ = d.end(false)
}

func (d *snajpagentHTTPDeadline) checkIO() error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(d.at) {
		return context.DeadlineExceeded
	}
	return nil
}

func (d *snajpagentHTTPDeadline) moveIO(at time.Time) error {
	if err := d.checkIO(); err != nil {
		return err
	}
	if err := d.set(at); err != nil {
		return err
	}
	// Refuse a deadline change that raced expiry or request cancellation.
	if err := d.checkIO(); err != nil {
		return err
	}
	d.at = at
	return d.checkIO()
}

type snajpagentHistoryTerminal interface {
	FlushError() error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

type snajpagentDetailsWriteBudget struct {
	parent    time.Time
	firstIO   time.Time
	remaining time.Duration
}

type snajpagentHistoryTransport struct {
	http.ResponseWriter
	terminal         snajpagentHistoryTerminal
	deadline         *snajpagentHTTPDeadline
	firstWriteCtx    context.Context
	refusal          context.Context
	readOnly         bool
	readLockBusy     bool
	checkPublication func(context.Context) error
	writePreview     func([]byte) error
	rememberTiming   func()
	stepProgress     *history.ReadProgress
	jsonEnd          [2]byte
	stagedBody       []byte
	detailsBudget    *snajpagentDetailsWriteBudget
	stageBody        bool
	checkBodyFirst   bool
	detailsTerminal  bool
	single           bool
	status           int
	wrote            bool
	started          bool
	finished         bool
}

func newSnajpagentHistoryTransport(w http.ResponseWriter) *snajpagentHistoryTransport {
	// This is the only transparent wrapper on the portal's HTTP path. A
	// bare Flusher or arbitrary wrapper cannot attest the terminal write.
	end := w
	if diagnostics, ok := end.(*readDiagnosticWriter); ok {
		end = diagnostics.Unwrap()
	}
	terminal, ok := end.(snajpagentHistoryTerminal)
	if !ok {
		return nil
	}
	return &snajpagentHistoryTransport{ResponseWriter: w, terminal: terminal}
}

func (w *snajpagentHistoryTransport) boundWrite(ctx context.Context) error {
	if w.deadline != nil || w.finished {
		return http.ErrAbortHandler
	}
	deadline, err := snajpagentBoundHTTP(ctx, w.terminal.SetWriteDeadline)
	w.deadline = deadline
	return err
}

func (w *snajpagentHistoryTransport) boundJSON(ctx context.Context) error {
	if err := w.boundWrite(ctx); err != nil {
		return err
	}
	w.single = true
	return nil
}

func (w *snajpagentHistoryTransport) checkWrite() {
	if w.firstWriteCtx != nil {
		if w.finished || w.firstWriteCtx.Err() != nil {
			w.abort()
		}
		return
	}
	if w.finished || w.deadline == nil && (w.refusal == nil || w.boundWrite(w.refusal) != nil) ||
		w.deadline.ctx.Err() != nil {
		w.abort()
	}
}

func (w *snajpagentHistoryTransport) WriteHeader(status int) {
	w.checkWrite()
	// The shared handler hides both resolver and verifier failures behind
	// 404. A lock timeout on a scoped GET did not revoke the conversation.
	if status == http.StatusNotFound && w.readLockBusy {
		status = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", "1")
	}
	if w.stepProgress != nil {
		if status != http.StatusAccepted {
			w.abort()
		}
		for name := range w.Header() {
			if strings.HasPrefix(http.CanonicalHeaderKey(name), "X-Workspace-") {
				delete(w.Header(), name)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
	}
	if status != http.StatusServiceUnavailable {
		w.Header().Del(snajpagentSendRenewalHeader)
	}
	if status != http.StatusAccepted {
		w.Header().Del(snajpagentOrdinaryEventHeader)
		w.Header().Del(snajpagentInputEventHeader)
	}
	if status != http.StatusOK {
		w.Header().Del(snajpagentPublicHistoryHeader)
		w.Header().Del(snajpagentEarlierBoundHeader)
		w.Header().Del(snajpagentHistoryQueueOriginsHeader)
		w.Header().Del(responseFailureHeader)
	}
	if !w.single {
		w.startPublication()
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status != 0 || status < 200 || status > 599 {
		w.abort()
	}
	w.status = status
	if status != http.StatusOK {
		w.rememberTiming = nil
	}
}

func (w *snajpagentHistoryTransport) Write(data []byte) (int, error) {
	w.checkWrite()
	size := len(data)
	if w.single {
		header := w.Header()
		if w.wrote || w.status == 0 || len(data) == 0 ||
			len(header.Values("Trailer")) != 0 || len(header.Values("Transfer-Encoding")) != 0 {
			w.abort()
		}
		for name := range header {
			if strings.HasPrefix(name, http.TrailerPrefix) {
				w.abort()
			}
		}
		if w.status != http.StatusOK {
			header.Del(snajpagentSendFrontierHeader)
			header.Del(snajpagentOrdinarySendHeader)
			header.Del(snajpagentPublicHistoryHeader)
		}
		if w.stepProgress != nil && !bytes.Equal(data, []byte(`{"continuation":"`+w.stepProgress.Continuation+`"}`+"\n")) {
			w.abort()
		}
		w.checkAdditionalPublication()
		// The shared JSON encoder supplies the complete response, including
		// the newline, in one Write. Encode reuses its buffer after return.
		if w.stepProgress != nil {
			// Let HTTP finish the frame after the guarded continuation is
			// published. A fixed length lets the upstream close during finish.
			header.Del("Content-Length")
		} else {
			header.Set("Content-Length", strconv.Itoa(size))
		}
		if (w.checkBodyFirst || w.rememberTiming != nil) && !bytes.HasSuffix(data, []byte("}\n")) {
			w.abort()
		}
		if w.rememberTiming != nil {
			// Leave the JSON incomplete until the final publication proof.
			end := size - len(w.jsonEnd)
			copy(w.jsonEnd[:], data[end:])
			data = data[:end]
		}
		if w.stageBody && w.status == http.StatusOK {
			// Start the response with only the opening brace. A large
			// objective could reach the peer during Write, before Flush.
			if len(data) == 0 || data[0] != '{' {
				w.abort()
			}
			w.stagedBody = bytes.Clone(data[1:])
			data = data[:1]
		}
		if ctx := w.firstWriteCtx; ctx != nil {
			w.firstWriteCtx = nil
			if parent, ok := ctx.Deadline(); ok && w.detailsTerminal && w.status == http.StatusOK {
				w.detailsBudget = &snajpagentDetailsWriteBudget{
					parent: parent, firstIO: time.Now(), remaining: snajpagentHistoryWriteTimeout,
				}
			}
			if w.boundWrite(ctx) != nil || ctx.Err() != nil {
				w.abort()
			}
		}
	} else {
		w.startPublication()
		// html/template has now escaped the entire attribute value.
		// A withdrawn preview leaves an empty attribute and normal loading.
		if write := w.writePreview; write != nil {
			w.writePreview = nil
			if err := write(data); err != nil {
				w.abort()
			}
			return size, nil
		}
	}
	if err := w.writeIO(true, func() error {
		if w.single {
			w.ResponseWriter.WriteHeader(w.status)
		}
		return w.writeBody(data)
	}); err != nil {
		w.abort()
	}
	return size, nil
}

func (w *snajpagentHistoryTransport) writeBody(data []byte) error {
	n, err := w.ResponseWriter.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	w.wrote = w.wrote || n > 0
	return w.deadline.ctx.Err()
}

func (w *snajpagentHistoryTransport) writeIO(more bool, write func() error) error {
	budget := w.detailsBudget
	if budget == nil {
		return write()
	}
	d := w.deadline
	start := budget.firstIO
	if start.IsZero() {
		start = time.Now()
		at := start.Add(budget.remaining)
		if budget.parent.Before(at) {
			at = budget.parent
		}
		if err := d.moveIO(at); err != nil {
			return err
		}
	}
	if err := d.checkIO(); err != nil {
		return err
	}
	if err := write(); err != nil {
		return err
	}
	if err := d.checkIO(); err != nil {
		return err
	}
	budget.remaining -= time.Since(start)
	if budget.remaining <= 0 {
		return context.DeadlineExceeded
	}
	budget.firstIO = time.Time{}
	if more {
		// During the next proof no socket operation is outstanding. Park
		// the socket at the immutable parent deadline without replenishing
		// the allowance or disabling cancellation.
		return d.moveIO(budget.parent)
	}
	return nil
}

// Finish the admitted result through both HTTP/1 buffers before releasing
// its authorities. A local flush does not prove client receipt.
func (w *snajpagentHistoryTransport) finish() {
	if !w.wrote && !w.started || w.finished || w.deadline == nil || w.deadline.ctx.Err() != nil {
		w.abort()
	}
	// A staged Earlier body can reach the peer during Write. Its last
	// authority check must run while only the opening brace is writable.
	w.checkAdditionalPublication()
	if w.stagedBody != nil {
		if err := w.writeIO(true, func() error { return w.writeBody(w.stagedBody) }); err != nil {
			w.abort()
		}
		if !w.checkBodyFirst {
			w.checkAdditionalPublication()
		}
	}
	if w.rememberTiming != nil {
		n, err := w.ResponseWriter.Write(w.jsonEnd[:])
		if err != nil || n != len(w.jsonEnd) || w.deadline.ctx.Err() != nil {
			w.abort()
		}
	}
	if w.writeIO(false, w.terminal.FlushError) != nil {
		w.abort()
	}
	if w.stepProgress != nil {
		w.checkAdditionalPublication()
	}
	if w.rememberTiming != nil && time.Now().Before(w.deadline.at) {
		// Completing the body can make the proxy close this connection.
		// Keep the verified timing after local flush even if cleanup aborts.
		w.rememberTiming()
	}
	if w.deadline.end(true) != nil {
		w.abort()
	}
	// Release a waiting continuation only after flush, the final authority
	// check and the write-deadline reset have all succeeded.
	if w.stepProgress != nil && w.stepProgress.FinishPublication() != nil {
		w.abort()
	}
	w.finished = true
}

func (w *snajpagentHistoryTransport) startPublication() {
	if w.checkPublication != nil && !w.started {
		w.checkAdditionalPublication()
		w.started = true
	}
}

func (w *snajpagentHistoryTransport) checkAdditionalPublication() {
	if w.checkPublication == nil {
		return
	}
	ctx := w.firstWriteCtx
	if ctx == nil {
		ctx = w.deadline.ctx
	}
	if w.checkPublication(ctx) != nil || ctx.Err() != nil {
		w.abort()
	}
}

func (w *snajpagentHistoryTransport) abortUnfinished() {
	if !w.finished && w.stepProgress != nil {
		w.stepProgress.Discard()
	}
	if !w.finished && w.deadline != nil {
		w.deadline.abort()
	}
}

func (w *snajpagentHistoryTransport) abort() {
	if w.stepProgress != nil {
		w.stepProgress.Discard()
	}
	if w.finished || w.deadline == nil {
		_ = w.terminal.SetWriteDeadline(time.Now())
	} else {
		w.deadline.abort()
	}
	panic(http.ErrAbortHandler)
}

var (
	errSnajpagentHistoryAuthority = errors.New("protected history authority changed")
	errSnajpagentHistoryBusy      = errors.New("protected history locks are busy")
)

type snajpagentHistoryLead struct {
	audience             snajpagentHistoryAudience
	binding              session.BackendBinding
	originalBinding      session.BackendBinding
	custody              sessionlaunch.LeadCustody
	receipt              snajpagentCreationReceipt
	selection            snajpagentFrontierSelection
	selectionLaunch      *primaryselection.SelectionLaunch
	publicLaunchConfig   []byte
	publicTeamProvider   bool
	publicWriters        *sessionlaunch.WriterContinuity
	fork                 *history.ForkPageOrigin
	automaticGoal        bool
	runtimeLock          *os.File
	transition           *os.File
	admit                SnajpagentReceiptAdmit
	team                 sessionlaunch.TeamBindingRead
	teamHeld             bool
	roomRoster           *teamruntime.SnajpagentRoster
	release              func()
	authorityLost        bool
	checkWriter          func(context.Context, string) error
	checkRecovery        SnajpagentReleasedRecoveryCheck
	checkRecoveryPackage func(context.Context, string) error
	recovered            bool
	recoveredLanding     *snajpagentRoomLandingServices
}

func (lead *snajpagentHistoryLead) reopen(ctx context.Context, scope SnajpagentReceiptScope) (sessionlaunch.LeadCustody, error) {
	return lead.reopenAdmitted(ctx, scope, lead.admit)
}

// A page holds transition, runtime and team read locks until flush.
// One custody read can walk the same receipt and resume chain many times.
// Bracket that read with live admission, keeping the result local to this
// call. The initial open, each publication check and all writes stay separate.
func (lead *snajpagentHistoryLead) reopenHistoryPage(ctx context.Context, scope SnajpagentReceiptScope) (sessionlaunch.LeadCustody, error) {
	if lead.transition == nil || !lead.teamHeld || lead.team == nil {
		return lead.reopen(ctx, scope)
	}
	return lead.reopenLockedPage(ctx, scope)
}

func (lead *snajpagentHistoryLead) reopenLockedPage(ctx context.Context, scope SnajpagentReceiptScope) (sessionlaunch.LeadCustody, error) {
	first, err := checkSnajpagentReceiptAdmission(ctx, scope, lead.admit)
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	current, err := lead.reopenAdmitted(ctx, scope, func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return first, ctx.Err()
	})
	if err != nil || recheckSnajpagentReceiptAdmission(ctx, scope, lead.admit, first) != nil {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return current, nil
}

func (lead *snajpagentHistoryLead) reopenAdmitted(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (sessionlaunch.LeadCustody, error) {
	var custody sessionlaunch.LeadCustody
	var err error
	if lead.team != nil {
		custody, _, err = openSnajpagentLeadCustodyWithResume(ctx, scope, lead.binding, admit, false, lead.team, nil,
			snajpagentForkPeerStartup{}, lead.checkRecovery)
	} else {
		custody, err = OpenSnajpagentReadyLead(ctx, scope, lead.binding, admit)
	}
	if err == nil && lead.checkWriter != nil {
		var packages SnajpagentRecoveryPackages
		packages, err = checkSnajpagentRetainedPackage(ctx, scope, custody, admit, lead.checkRecovery, lead.checkWriter, lead.checkRecoveryPackage)
		if err == nil {
			recovered := len(packages.Recovery) != 0
			if lead.custody.Spec.Descriptor.AppStorePath == "" {
				lead.recovered = recovered
			} else if lead.recovered != recovered {
				return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
			}
		}
	}
	return custody, err
}

// Retained writer claims use the proved initial lead revision.
func (lead *snajpagentHistoryLead) writerCustody() sessionlaunch.LeadCustody {
	custody := lead.custody
	custody.Binding = lead.originalBinding
	return custody
}

func (s *Server) snajpagentHistoryScope(slug string) SnajpagentReceiptScope {
	return SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: slug,
	}
}

func (s *Server) checkSnajpagentHistoryAuthority(ctx context.Context, transition *os.File, work bool) error {
	services := s.snajpagentHistory.services.protected
	held := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if services.checkPair != nil {
			return errSnajpagentHistoryAuthority
		}
		return sessionlaunch.ErrHeld
	}
	if s.requireRegisteredWorkspace(ctx, transition) != nil || s.requireCurrentHostProfileIdentity() != nil {
		return held()
	}
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil || selected != s.config.PackageRoot {
		return held()
	}
	if services.checkPair != nil {
		var err error
		if work {
			err = maintenance.RequireWorkReadAdmission(ctx, s.config.UserStateRoot, s.config.HostProfile)
		} else {
			err = s.requireMaintenanceAdmission()
		}
		if err != nil || ctx.Err() != nil || services.checkPair(ctx) != nil {
			return held()
		}
	}
	return ctx.Err()
}

// Open the same historical receipt and ready lead for landing and for the
// protected page. No probe, native helper or grant creation occurs here.
func (s *Server) openProtectedHistoryLead(ctx context.Context, scope SnajpagentReceiptScope) (*snajpagentHistoryLead, error) {
	return s.openProtectedHistoryLeadWithRoom(ctx, scope, nil, false)
}

func (s *Server) openProtectedHistoryLeadWithRoom(ctx context.Context, scope SnajpagentReceiptScope,
	loadRoom snajpagentRoomLandingLoad, readRecovery bool,
) (*snajpagentHistoryLead, error) {
	if !scope.valid() || s.config.TransitionLock == "" {
		return nil, sessionlaunch.ErrHeld
	}
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	read := transport != nil && transport.readOnly
	wait := 200 * time.Millisecond
	if read {
		wait = time.Second
	}
	lockError := func(err error) error {
		if !errors.Is(err, context.DeadlineExceeded) {
			return sessionlaunch.ErrHeld
		}
		if read {
			transport.readLockBusy = true
		}
		return errSnajpagentHistoryBusy
	}
	transitionWait, stopTransitionWait := context.WithTimeout(ctx, wait)
	transition, unlock, err := s.acquireTransitionContext(transitionWait, unix.LOCK_SH)
	stopTransitionWait()
	if err != nil {
		return nil, lockError(err)
	}
	keepTransition := false
	defer func() {
		if !keepTransition {
			unlock()
		}
	}()
	check := func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	lockRead := session.LockRuntimeSharedContext
	if s.snajpagentHistoryIssuer() != nil {
		lockRead = session.LockExistingRuntimeSharedContext
	}
	// Authority checks use the request budget. Start the runtime lock wait
	// only when those checks have passed.
	runtimeWait, stopRuntimeWait := context.WithTimeout(ctx, wait)
	lock, err := lockRead(runtimeWait, s.config.AuthorityDir, scope.Slug)
	stopRuntimeWait()
	if err != nil {
		return nil, lockError(err)
	}
	lead, err := s.openProtectedHistoryLeadLockedWithRoom(ctx, scope, lock, check, loadRoom, readRecovery)
	if err != nil {
		if read && errors.Is(err, errSnajpagentHistoryBusy) {
			transport.readLockBusy = true
		}
		return nil, err
	}
	lead.transition = transition
	closeRuntime := lead.release
	lead.release = func() {
		closeRuntime()
		unlock()
	}
	keepTransition = true
	return lead, nil
}

// The caller owns transition SH. A nil check is used only when Work owns
// common admission for the whole batch. This function takes the runtime lock.
func (s *Server) openProtectedHistoryLeadLocked(ctx context.Context, scope SnajpagentReceiptScope, lock *session.RuntimeLock, check func(context.Context) error) (*snajpagentHistoryLead, error) {
	return s.openProtectedHistoryLeadLockedWithRoom(ctx, scope, lock, check, nil, false)
}

func (s *Server) openProtectedHistoryLeadLockedWithRoom(ctx context.Context, scope SnajpagentReceiptScope,
	lock *session.RuntimeLock, check func(context.Context) error, loadRoom snajpagentRoomLandingLoad, readRecovery bool,
) (*snajpagentHistoryLead, error) {
	file, err := lock.DuplicateForChild()
	if err != nil {
		_ = lock.Close()
		return nil, sessionlaunch.ErrHeld
	}
	return s.openProtectedHistoryLeadFD(ctx, scope, file, check, loadRoom, readRecovery, func() {
		_ = file.Close()
		_ = lock.Close()
	})
}

// The command path borrows the runtime descriptor from its Ruby parent.
func (s *Server) openProtectedHistoryLeadFD(ctx context.Context, scope SnajpagentReceiptScope,
	lockFile *os.File, check func(context.Context) error, loadRoom snajpagentRoomLandingLoad, readRecovery bool, release func(),
) (result *snajpagentHistoryLead, err error) {
	var unlockTeam func()
	closeRuntime := func() {
		if unlockTeam != nil {
			unlockTeam()
		}
		release()
	}
	defer func() {
		if result == nil {
			closeRuntime()
		}
	}()
	if !scope.valid() || ctx.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	currentLock := filepath.Join(s.config.AuthorityDir, scope.Slug+".lock")
	if !sameSnajpagentHistoryLock(lockFile, currentLock) {
		return nil, sessionlaunch.ErrHeld
	}
	store := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := store.LoadRetained(scope.Slug)
	if err != nil || binding.Backend != snajpagentNewBackend || binding.State != "ready" {
		return nil, sessionlaunch.ErrHeld
	}
	lead := &snajpagentHistoryLead{binding: binding, release: closeRuntime, runtimeLock: lockFile, checkWriter: s.requireSnajpagentWriter}
	if installed := s.config.SnajpagentNew; readRecovery && installed != nil && installed.CheckRecoveryCommandPackage != nil {
		lead.checkRecovery = installed.CheckReleasedRecovery
		lead.checkRecoveryPackage = installed.CheckRecoveryCommandPackage
	}
	var verifyTeam sessionlaunch.TeamBindingRead
	if s.snajpagentTeamPackageAvailable() || check != nil && s.snajpagentHistoryIssuer() != nil {
		unlockTeam, verifyTeam, lead.roomRoster, err = s.admitSnajpagentLeadTeam(ctx, scope, binding, check != nil, loadRoom)
		if err != nil {
			return nil, err
		}
		lead.teamHeld = true
	} else if binding.Revision != 3 || len(binding.Conversations) != 1 {
		return nil, sessionlaunch.ErrHeld
	}
	if verifyTeam == nil {
		lead.originalBinding = binding
	} else {
		lead.team = func(ctx context.Context, original, current session.BackendBinding) error {
			if err := verifyTeam(ctx, original, current); err != nil {
				return err
			}
			if lead.originalBinding.Revision == 0 {
				// Only the initial open sets this value. Subsequent callers
				// compare the proved prefix through the same Team SH guard.
				lead.originalBinding = original
			} else if !reflect.DeepEqual(original, lead.originalBinding) {
				return sessionlaunch.ErrHeld
			}
			return nil
		}
	}
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: binding.CreationReceiptID}
	lead.admit = func(ctx context.Context, requested SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if requested != scope || ctx.Err() != nil || !sameSnajpagentHistoryLock(lockFile, currentLock) {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if check != nil {
			if err := check(ctx); err != nil {
				lead.authorityLost = errors.Is(err, errSnajpagentHistoryAuthority)
				return SnajpagentReceiptAdmission{}, err
			}
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
			requireNoSnajpagentUpdate(scope) != nil || session.RequireNoPendingRemoval(scope.Workspace, scope.Slug, scope.UserStateRoot) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		epoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
		if err != nil || (admission.DeletionHistorySHA256 != "" && admission.DeletionHistorySHA256 != epoch) {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		current := admission
		current.DeletionHistorySHA256 = epoch
		return current, nil
	}

	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, lead.admit)
	if err != nil {
		if lead.authorityLost {
			return nil, errSnajpagentHistoryAuthority
		}
		return nil, sessionlaunch.ErrHeld
	}
	_ = retained.directory.Close()
	forkRequest, wholeFork := retained.receipt.Request.Fork, retained.receipt.Request.WholeFork
	if forkRequest == nil && wholeFork == nil {
		input := retained.receipt.Request.InitialInput
		if len(input.AttachmentIDs) != 0 {
			if input.PrivateInputSHA256 == "" || !s.snajpagentProtectedPaging() || !s.snajpagentHistory.services.protected.turns {
				return nil, sessionlaunch.ErrHeld
			}
		} else if input.Text == "" {
			return nil, sessionlaunch.ErrHeld
		}
	}
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	admission.DeletionHistorySHA256 = retained.facts.DeletionHistorySHA256
	// A mounted GET already holds transition, runtime and team locks here.
	// Use the same admission bracket as final publication. Keep the two
	// samples independent and leave command and mutation paths unchanged.
	open := lead.reopen
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	if transport != nil && transport.readOnly && check != nil && lead.teamHeld && lead.team != nil {
		open = lead.reopenLockedPage
	}
	custody, err := open(ctx, scope)
	if err != nil {
		if lead.authorityLost {
			return nil, errSnajpagentHistoryAuthority
		}
		return nil, sessionlaunch.ErrHeld
	}
	if s.snajpagentHistory.services.protected.requireCommittedLead && custody.Spec.Worker.ManagedNewV1 == "" {
		return nil, sessionlaunch.ErrHeld
	}
	instance := filepath.Join(s.snajpagentHistory.services.HostStateRoot, "instances", custody.Spec.Descriptor.InstanceID)
	if custody.Spec.InstanceDirectory != instance ||
		custody.Spec.Worker.WorkingDirectory != filepath.Join(scope.Workspace, "work", scope.Slug) ||
		custody.Spec.WorkspaceUID == 0 || custody.Spec.WorkspaceUID != uint32(os.Geteuid()) {
		return nil, sessionlaunch.ErrHeld
	}
	if retained.receipt.Snajpagent.NativeDirect {
		installed := s.config.SnajpagentNew
		if installed == nil || installed.CheckNativeDirect == nil || installed.CheckNativeDirect(ctx) != nil {
			return nil, sessionlaunch.ErrHeld
		}
	}
	lead.custody = custody
	lead.receipt = retained.receipt
	if wholeFork != nil {
		ref, err := custody.ForkRole()
		if err != nil || !s.snajpagentProtectedPaging() || !s.snajpagentHistory.services.protected.turns ||
			wholeFork.DestinationApp != custody.OriginalApp() {
			return nil, sessionlaunch.ErrHeld
		}
		lead.fork, err = snajpagentHistoryForkRoleOrigin(retained.receipt, ref)
		if err != nil {
			return nil, err
		}
	}
	policyRevision := "protected-initial-v2"
	if s.snajpagentProtectedPaging() {
		s.bindSnajpagentInitialSelection(lead)
		policyRevision = "protected-pairs-v1"
		if wholeFork != nil {
			policyRevision = "protected-fork-v3"
		} else if forkRequest != nil {
			origin, err := snajpagentForkPageOrigin(*forkRequest)
			if err != nil {
				return nil, sessionlaunch.ErrHeld
			}
			lead.fork = &origin
			policyRevision = "protected-fork-v1"
			if origin.SeedSHA256 != "" {
				policyRevision = "protected-fork-v2"
			}
		}
		if s.snajpagentHistory.services.protected.turns {
			policyRevision += "/turns:1"
		}
	}
	lead.audience = snajpagentHistoryAudience{
		receipt: scope, sensitive: retained.facts.Sensitive, receiptSHA256: retained.facts.ReceiptSHA256,
		deletionEpoch: retained.facts.DeletionHistorySHA256, policyRevision: policyRevision,
		lookupSend: !lead.recovered && s.snajpagentProtectedDirect() && custody.Spec.Worker.ManagedNewV1 != "",
		recovered:  lead.recovered,
		handle: agentbackend.ExecutionHandle{
			Conversation: agentbackend.ConversationRef{
				Session: retained.facts.Creation.Session, Backend: binding.Backend, Member: "lead",
				Incarnation: custody.Spec.LeadIncarnation, NativeID: custody.Owner.SessionID,
			},
			Generation: custody.Owner.InstanceID,
		},
	}
	return lead, nil
}

func (s *Server) resolveSnajpagentProtectedHistory(ctx context.Context, slug, readStep, selector string, acceptEarlier bool) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	grant := runtime.currentHistoryGrant(ctx)
	transport, _ := ctx.Value(snajpagentHistoryWriteKey{}).(*snajpagentHistoryTransport)
	scope := s.snajpagentHistoryScope(slug)
	if grant == nil || transport == nil || grant.audience.receipt != scope {
		return target, sessionlaunch.ErrHeld
	}
	if grant.audience.archived {
		if readStep != "" {
			return target, sessionlaunch.ErrHeld
		}
		return s.resolveSnajpagentArchivedHistory(ctx, scope, grant, transport)
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var releasePage func()
	var lead *snajpagentHistoryLead
	var unpin, unlockPublication, unlockDestination, closePublicStore, closeEarlierStore func()
	var renewal snajpagentLeadRenewal
	var publicProjection, publicClipped bool
	var publicReader snajpagentPublicHistoryReader
	var publicFiles snajpagentPublicHistoryFiles
	var checkPublicInputs, checkPublicAttachments, checkPublicSend func(context.Context) error
	var openPublicDirectOffer func(context.Context) (snajpagentPublicDirectOffer, error)
	var timing *snajpagentHistoryTiming
	readerExecutable := ""
	var step *history.ReadStep
	var retire bool
	var withdrawThrough uint64
	mounted := runtime.services.protected.checkPair != nil
	runtime.publication.RLock()
	observedOrder := runtime.nextGrant
	runtime.publication.RUnlock()
	release := func() {
		defer func() {
			if step != nil {
				step.Discard()
			}
			if unlockPublication != nil {
				unlockPublication()
			}
			if closePublicStore != nil {
				closePublicStore()
			}
			if closeEarlierStore != nil {
				closeEarlierStore()
			}
			if renewal.close != nil {
				renewal.close()
			}
			if unlockDestination != nil {
				unlockDestination()
			}
			if unpin != nil {
				unpin()
			}
			if lead != nil {
				lead.release()
			}
			if releasePage != nil {
				releasePage()
			}
			stopGrant()
			stopServer()
			cancel()
			if mounted && withdrawThrough != 0 {
				runtime.clearHistoryGrants(withdrawThrough, false)
			} else if mounted && retire {
				runtime.retireHistoryGrant(grant)
			}
		}()
		if unlockPublication != nil {
			transport.finish()
		}
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	if grant.helpers != nil {
		releasePage, err = grant.helpers.StartLeadPage(ctx, readStep)
		if err != nil {
			return target, err
		}
	}
	lead, err = s.openProtectedHistoryLeadWithRoom(ctx, scope, nil, true)
	if err != nil {
		retire = ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy)
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			withdrawThrough = observedOrder
		}
		return target, sessionlaunch.ErrHeld
	}
	audience := grant.audience
	if audience.handle != lead.audience.handle || audience.sensitive != lead.audience.sensitive ||
		(mounted && audience != lead.audience) {
		retire = true
		return target, sessionlaunch.ErrHeld
	}
	custody := lead.custody
	ref := audience.handle.Conversation
	instance := custody.Spec.InstanceDirectory
	services := runtime.services.protected
	paging := s.snajpagentProtectedPaging()
	roleSHA256 := snajpagentHistoryForkRoleSHA256(lead.fork)
	group, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	acceptInterval, _ := ctx.Value(snajpagentRecoveryHistoryAcceptKey{}).(bool)
	seat := SnajpagentRecoveryHistorySeat{Scope: scope, Lead: custody, Conversation: ref,
		recovered: lead.recovered, check: func(ctx context.Context) error {
			current, err := lead.reopenHistoryPage(ctx, scope)
			if err != nil || !reflect.DeepEqual(current, custody) {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}}
	projection, err := s.openSnajpagentRecoveryHistory(ctx, seat, acceptInterval)
	if err != nil {
		return target, err
	}
	if projection != nil {
		id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
			Directory: custody.Spec.Worker.WorkingDirectory, Generation: audience.handle.Generation}
		page, err := s.bindSnajpagentRecoveryHistory(ctx, seat, grant, projection, id, transport, readStep, selector, seat.check)
		if err != nil {
			if projection.Close != nil {
				projection.Close()
			}
			return target, err
		}
		return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: page, Page: page},
			Capabilities: conversation.Capabilities{Read: true, ReadSteps: true}, Release: func() {
				defer release()
				defer projection.Close()
				page.close()
			}}, nil
	}
	writerContinuity, continuity, err := lead.historyWriterContinuity(ctx, group)
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	lead.bindUpdateDisplay(writerContinuity)
	executable := filepath.Join(custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	if paging && services.turns && services.openReader != nil {
		if _, _, err := custody.Origin(); err != nil {
			return target, sessionlaunch.ErrHeld
		}
		readerExecutable, err = services.openReader(ctx, executable)
		if err != nil || readerExecutable == "" {
			return target, sessionlaunch.ErrHeld
		}
	}
	pinned, err := services.open(ctx, grant.helpers, snajpagentProtectedSourceRequest{
		dotdir: filepath.Join(instance, "members", "lead", "dotdir"), executable: executable, reader: readerExecutable,
		cgroup: group, owner: custody.Owner, ref: ref, policyRevision: grant.policyRevision,
		initialID: custody.Input.RequestID, initialSequence: custody.Input.Sequence,
		paging: paging, turns: paging && services.turns, fork: lead.fork, continuity: continuity,
	})
	unpin = pinned.close
	if err != nil || pinned.source == nil || pinned.close == nil || pinned.recheck == nil {
		return target, sessionlaunch.ErrHeld
	}
	if pinned.active && readerExecutable == "" {
		return target, sessionlaunch.ErrHeld
	}
	readSteps := mounted && paging && services.turns && services.historyReadSteps(readerExecutable)
	earlierCtx := ctx
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: custody.Spec.Worker.WorkingDirectory, Generation: audience.handle.Generation}
	source := pinned.source
	status := "idle"
	var planPage *snajpagentPlanPageSource
	if pinned.active {
		status = "active"
	} else {
		planPage = s.snajpagentPlanHistory(pinned)
	}
	if planPage != nil {
		source = planPage
	}
	selectedReader := grant.publicReader.Load()
	canRecover := readSteps && readStep != "" && selector == "" && selectedReader == nil &&
		!pinned.active && !pinned.state.Active && pinned.state.ActiveTurnID == "" && pinned.idlePin != nil &&
		pinned.observe != nil && continuity == nil && lead.fork == nil &&
		s.prefersSnajpagentPrimaryLeadDisplay(lead, planPage) &&
		s.isSnajpagentLeadRenewalWriter(custody.Spec.Descriptor.AppStorePath)
	beginRenewal := func() (context.Context, *history.ReadStep, error) {
		proof, err := s.bindSnajpagentLeadRenewal(earlierCtx, grant, lead, pinned, executable, readerExecutable)
		if err != nil || proof.check == nil {
			return earlierCtx, nil, err
		}
		renewal = proof
		return beginSnajpagentReadStep(earlierCtx, grant, readStep, "lead-history-renewal",
			proof.selector+strconv.FormatBool(acceptEarlier), true)
	}
	ctx, step, err = beginSnajpagentReadStep(earlierCtx, grant, readStep, "lead-history", selector, readSteps)
	if err != nil {
		if !canRecover || !errors.Is(err, history.ErrReadStepDenied) {
			return target, err
		}
		// A renewal continuation has its own private scope. Re-admit it
		// against the same witness and cut before resuming the strict child.
		ctx, step, err = beginRenewal()
		if err != nil || step == nil || step.Lane() != history.ReadStepStrict {
			return target, sessionlaunch.ErrHeld
		}
	}
	var annotated *snajpagentAttachmentHistorySource
	if paging && services.turns {
		annotated = &snajpagentAttachmentHistorySource{Source: source, initial: history.ProtectedTurnInput{
			Sequence: custody.Input.Sequence, Request: custody.Input.RequestID,
			PrivateInputSHA256: lead.receipt.Request.InitialInput.PrivateInputSHA256,
		}}
		source = annotated
	}
	withTiming := func(source history.Source) history.Source {
		sessionTiming := services.historySessionTiming(readerExecutable)
		if !mounted || readerExecutable == "" || (roleSHA256 != "" && !sessionTiming) {
			return source
		}
		return snajpagentHistoryTimingSource{Source: source, owner: custody.Owner, sample: &timing,
			activity:      roleSHA256 == "" && services.historyActivity(readerExecutable),
			sessionTiming: sessionTiming, sessionOnly: roleSHA256 != "", reader: readerExecutable, fork: lead.fork != nil,
			activeTurn: pinned.state.ActiveTurnID, observedAt: pinned.observedAt}
	}
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: status, Watermark: pinned.bound,
		ForkRoleSHA256: roleSHA256},
		withTiming(source), history.ProtectedPageCursorKey(runtime.key, lead.fork, continuity))
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}

	historyPage := &snajpagentProtectedHistoryPage{Reader: reader, ctx: ctx, paging: paging, turns: paging && services.turns, step: step,
		present: func(page *backend.TranscriptPage) {
			s.presentSnajpagentHistory(page)
			transport.Header().Set(snajpagentHistoryMarkdownHeader, "1")
		}}
	if canRecover && readStep == "1" {
		historyPage.beginRenewal = func() error {
			recoveryCtx, recoveryStep, err := beginRenewal()
			if err == nil && recoveryStep != nil {
				ctx, step = recoveryCtx, recoveryStep
				historyPage.ctx, historyPage.step, historyPage.strictRenewal = ctx, step, true
			}
			return err
		}
	}
	historyPage.strictRenewal = renewal.check != nil
	if acceptEarlier && mounted && paging && services.turns && continuity == nil &&
		(step == nil || step.Lane() == 0 || step.Lane() == history.ReadStepEarlier) {
		historyPage.readEarlier = func(cursor backend.HistoryCursor) (backend.TranscriptPage, bool, error) {
			return s.readSnajpagentEarlierHistory(earlierCtx, grant, lead, pinned, id, executable, readerExecutable,
				group, selectedReader, cursor, step, transport, &unlockPublication, &closeEarlierStore)
		}
	}
	if roleSHA256 == "" && selectedReader != snajpagentStrictHistorySelection && (readerExecutable != "" || selectedReader != nil) {
		historyPage.preferPublic = selectedReader != nil
		historyPage.tryPublicNewest = pinned.active || mounted && (continuity == nil || lead.publicWriters != nil) &&
			s.prefersSnajpagentPrimaryLeadDisplay(lead, planPage)
		readPublic := func(ctx context.Context, cursor backend.HistoryCursor, publicStep *history.ReadStep, receiptOnly bool) (backend.TranscriptPage, error) {
			var candidate snajpagentPublicHistoryReader
			selectReader := func() (snajpagentPublicHistoryReader, error) {
				witness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, selectedReader)
				candidate = snajpagentPublicHistoryReader{executable: readerExecutable, witness: witness}
				if selectedReader != nil && (err != nil || candidate != *selectedReader) {
					return snajpagentPublicHistoryReader{}, sessionlaunch.ErrHeld
				}
				return candidate, err
			}
			display, err := s.openSnajpagentPublicHistory(ctx, grant, lead, pinned, id, status, executable, receiptOnly, publicStep, selectReader, withTiming)
			receiptHold := errors.Is(err, errSnajpagentPublicHistoryFilePending) || errors.Is(err, errSnajpagentPublicHistoryOrdinaryPending)
			if err != nil && !receiptHold && (!errors.Is(err, errSnajpagentPublicHistoryLookupTimeout) || display.checkInputs == nil) {
				return backend.TranscriptPage{}, err
			}
			if publicStep == nil && display.checkInputs == nil && display.attached.check == nil {
				defer display.close()
			} else {
				closePublicStore = display.close
			}
			checkPublicInputs = display.checkInputs
			checkPublicSend = display.checkSend
			var result backend.TranscriptPage
			if err == nil {
				result, err = display.reader.ReadPage(ctx, id, cursor)
			}
			if !display.clipped && display.attached.check != nil && (errors.Is(err, history.ErrProtectedCoverage) ||
				errors.Is(err, history.ErrHelperLimit) || errors.Is(err, history.ErrSourceLost)) {
				err = errSnajpagentPublicHistoryDelivery
			}
			if err == nil {
				err = display.attached.attach(&result)
			}
			if display.clipped && (errors.Is(err, history.ErrProtectedCoverage) ||
				errors.Is(err, errSnajpagentPublicHistoryDelivery) ||
				selectedReader == nil && errors.Is(err, history.ErrHelperUnavailable)) {
				return backend.TranscriptPage{}, sessionlaunch.ErrHeld
			}
			var progress *history.ReadProgress
			if err == nil || errors.As(err, &progress) {
				publicProjection, publicClipped, publicReader, publicFiles = true, display.clipped, candidate, display.files
				openPublicDirectOffer = display.openDirectOffer
				if display.attached.check != nil {
					checkPublicAttachments = func(ctx context.Context) error {
						current, err := lead.reopenHistoryPage(ctx, scope)
						resolved, readerErr := services.openReader(ctx, executable)
						if err != nil || !reflect.DeepEqual(current, custody) || readerErr != nil || resolved != candidate.executable {
							return sessionlaunch.ErrHeld
						}
						return display.attached.check(ctx)
					}
				}
			} else if receiptHold || selectedReader != nil && (errors.Is(err, history.ErrHelperUnavailable) || errors.Is(err, context.DeadlineExceeded) ||
				errors.Is(err, errSnajpagentPublicHistoryLookupTimeout)) {
				// Bind a retry response to the same authority as a public page.
				// A generic refusal carries no indication about retained rows.
				runtime.publication.RLock()
				check := func(ctx context.Context) error {
					selected := grant.publicReader.Load()
					installed := s.config.SnajpagentNew
					if (selected == nil && selectedReader != nil) || (selected != nil && *selected != candidate) {
						return sessionlaunch.ErrHeld
					}
					if ctx.Err() != nil || runtime.grants[scope] != grant || grant.audience != audience ||
						installed == nil || installed.CheckOperator == nil ||
						installed.CheckOperator(ctx) != nil {
						return sessionlaunch.ErrHeld
					}
					current, err := lead.reopenHistoryPage(ctx, scope)
					if err != nil || !reflect.DeepEqual(current, custody) || pinned.recheck(ctx) != nil {
						return sessionlaunch.ErrHeld
					}
					currentReader, err := services.openReader(ctx, executable)
					currentWitness, witnessErr := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, selected)
					if err != nil || currentReader != candidate.executable || witnessErr != nil ||
						currentWitness != candidate.witness || !display.files.unchanged() ||
						(checkPublicInputs != nil && checkPublicInputs(ctx) != nil) ||
						(display.attached.check != nil && display.attached.check(ctx) != nil) {
						return sessionlaunch.ErrHeld
					}
					return ctx.Err()
				}
				if check(ctx) == nil && transport.boundJSON(ctx) == nil {
					unlockPublication = runtime.publication.RUnlock
					transport.checkPublication = check
					transport.Header().Set("X-Workspace-History-Retry", "1")
				} else {
					runtime.publication.RUnlock()
				}
			}
			return result, err
		}
		historyPage.readPublic = func(ctx context.Context, cursor backend.HistoryCursor, step *history.ReadStep) (backend.TranscriptPage, error) {
			return readPublic(ctx, cursor, step, false)
		}
		if selectedReader == nil && !pinned.active && s.snajpagentOrdinarySendScope(lead) {
			// Check for a retained receipt before an idle reload can adopt a
			// strict page. A normal cut does not start the public helper here.
			historyPage.readOrdinaryHold = func() (backend.TranscriptPage, error) {
				return readPublic(ctx, "", step, true)
			}
		}
	}
	checkReadStep := func(ctx context.Context) error {
		if ctx.Err() != nil || runtime.grants[scope] != grant || services.checkPair(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		current, err := lead.reopenHistoryPage(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, custody) {
			return sessionlaunch.ErrHeld
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
		if err != nil || currentGroup != group || renewal.check == nil && pinned.recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		reader, err := services.openReader(ctx, executable)
		if err != nil || reader != readerExecutable || !services.historyReadSteps(reader) {
			return sessionlaunch.ErrHeld
		}
		selected := grant.publicReader.Load()
		if renewal.check != nil {
			if selected != nil {
				return sessionlaunch.ErrHeld
			}
			return renewal.check(ctx)
		}
		if !publicProjection {
			if selected != selectedReader && selected != snajpagentStrictHistorySelection {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		if selected != nil && *selected != publicReader || !publicFiles.unchanged() ||
			checkPublicInputs != nil && checkPublicInputs(ctx) != nil ||
			checkPublicAttachments != nil && checkPublicAttachments(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		witness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, &publicReader)
		if err != nil || witness != publicReader.witness {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	historyPage.publishProgress = func(progress *history.ReadProgress) error {
		runtime.publication.RLock()
		if err := transport.bindReadProgress(ctx, progress, checkReadStep); err != nil {
			runtime.publication.RUnlock()
			return err
		}
		unlockPublication = runtime.publication.RUnlock
		return &backend.ReadProgress{Continuation: progress.Continuation}
	}
	historyPage.publish = func(newest bool, page *backend.TranscriptPage) error {
		if renewal.check != nil {
			runtime.publication.RLock()
			if !newest || checkReadStep(ctx) != nil || renewal.attach(annotated.rows, page) != nil || transport.boundJSON(ctx) != nil {
				runtime.publication.RUnlock()
				return sessionlaunch.ErrHeld
			}
			unlockPublication = runtime.publication.RUnlock
			bindSnajpagentLeadRenewalPublication(transport, grant, checkReadStep)
			return nil
		}
		lagged := step != nil && step.Cut() != (history.Watermark{}) && step.Cut() != pinned.bound
		var failures string
		if newest && !lagged && !publicClipped && mounted && paging && lead.fork == nil && pinned.observe != nil {
			failures = responseFailureHint(pinned.snapshot)
		}
		var queueOrigins string
		if annotated != nil && !publicProjection {
			s.snajpagentHistoryAttachments(ctx, grant, lead, continuity, annotated.rows, page)
			if mounted && !lagged {
				queueOrigins = s.snajpagentHistoryQueueOrigins(ctx, grant, lead, writerContinuity, pinned, page)
			}
		}

		s.presentSteerFiles(ctx, grant, lead, page)
		var stopCut stop.Settled
		var checkStop bool
		stopTarget := stop.Target{
			Execution: audience.handle, OriginalRoot: custody.Owner.SessionID, BindingRevision: lead.originalBinding.Revision, Owner: custody.Owner,
		}
		readStop := func(ctx context.Context, state sessionview.State) error {
			var err error
			stopCut, err = s.readSnajpagentHistoryStop(ctx, stopTarget, writerContinuity, pinned.snapshot, group, state,
				func(ctx context.Context) error {
					_, err := lead.admit(ctx, scope)
					return err
				})
			return err
		}
		sendEligible := !lagged && !pinned.active && paging && newest && custody.Spec.Worker.ManagedNewV1 != "" &&
			pinned.observe != nil && services.admitSend != nil
		if sendEligible {
			unlockDestination, sendEligible = s.checkSnajpagentHistorySendOffer(ctx, lead, checkPublicSend, openPublicDirectOffer, func(ctx context.Context) error {
				state, err := pinned.observe(ctx)
				if err != nil {
					return err
				}
				return readStop(ctx, state)
			})
			checkStop = unlockDestination != nil
		}

		runtime.publication.RLock()
		publish := false
		defer func() {
			if !publish {
				runtime.publication.RUnlock()
			}
		}()
		if runtime.grants[scope] != grant || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		current, err := lead.reopenHistoryPage(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, custody) {
			retire = ctx.Err() == nil
			if lead.authorityLost {
				withdrawThrough = runtime.nextGrant
			}
			return sessionlaunch.ErrHeld
		}
		currentGroup, err := verifySnajpagentHistoryOwner(ctx, services.host, custody)
		if err != nil || currentGroup != group {
			return sessionlaunch.ErrHeld
		}
		var initialPrompt backend.TranscriptEntry
		var checkOperator func(context.Context) error
		if mounted && !lagged && newest && pinned.active && !publicProjection && pinned.observe != nil && s.config.SnajpagentNew != nil {
			initialPrompt = snajpagentWorkingInitialPrompt(lead, page, timing, pinned.bound)
			checkOperator = s.config.SnajpagentNew.CheckOperator
		}
		var state sessionview.State
		selection := lead.selection
		planReady := !lagged && !publicProjection && !custody.Spec.Worker.NativeDirect && newest &&
			planPage != nil && planPage.answer != nil && pinned.observe != nil
		if sendEligible && (custody.Spec.Worker.FixedPrimarySelection ||
			!custody.Spec.Worker.NativeDirect && lead.receipt.Request.Team == nil && services.selectionMenu != nil) &&
			s.bindSnajpagentDeliverySelection(ctx, lead) != nil {
			sendEligible = false
		}
		if sendEligible || planReady {
			// Use the checked state from this pin's final recheck.
			state, err = pinned.observe(ctx)
			if err != nil {
				if sendEligible {
					return sessionlaunch.ErrHeld
				}
				planReady = false
			}
			selection = lead.selection
			if sendEligible && (custody.Spec.Worker.FixedPrimarySelection || selection.Selectable && services.selectionMenu != nil) {
				selection, err = observedSnajpagentSelection(lead, state)
				if err != nil {
					return sessionlaunch.ErrHeld
				}
				sendEligible = custody.Spec.Worker.FixedPrimarySelection || state.ProtectedDirectRevision != ""
			}
		} else if initialPrompt.ItemID != "" && checkOperator != nil {
			state, err = pinned.observe(ctx)
			if err != nil {
				return sessionlaunch.ErrHeld
			}
			if state.Active && state.ActiveTurnID == timing.turn.TurnID && checkOperator(ctx) == nil {
				page.Entries = append([]backend.TranscriptEntry{initialPrompt}, page.Entries...)
				transport.checkPublication = checkOperator
			}
		} else if pinned.recheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		if ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		if sendEligible && checkStop {
			sendEligible = readStop(ctx, state) == nil
		}
		var frontier string
		if sendEligible && (services.direct == nil || s.installedTeams != nil && (lead.teamHeld || !s.installedTeams.Managed)) &&
			services.admitSend(ctx, scope, custody, selection) == nil &&
			s.checkSnajpagentFixedProvider(ctx, lead) == nil &&
			s.checkSnajpagentEffectiveGoalPolicy(ctx, lead, state) == nil {
			frontier = snajpagentSendFrontier(runtime.key, grant, custody.Owner, pinned, selection, state, stopCut.OperationID, lead.binding.Revision)
		}
		if frontier != "" && s.holdSnajpagentTimerOffer(ctx, grant, lead, pinned, state, group) {
			frontier = ""
		}
		var ordinaryFrontier string
		// Ordinary recovery still requires a complete inventory at the live cut.
		if !lagged && !publicClipped && mounted && services.direct != nil && readerExecutable != "" {
			ordinaryFrontier = s.snajpagentOrdinaryHistoryOffer(ctx, grant, lead, pinned, frontier, state, timing, page)
		}
		var planRow, planSame, planTransfer string
		if planReady {
			proposal, planErr := s.snajpagentPlanProposalAt(ctx, lead, planPage.answer, pinned.bound, state)
			if planErr == nil {
				planRow = proposal.answer.RowID
				if frontier != "" && ordinaryFrontier == "" && messageDigestPattern.MatchString(proposal.revision) && s.checkSnajpagentPlan(ctx, "same") == nil {
					same := proposal
					same.stopOperation = stopCut.OperationID
					planSame = same.seal(runtime.key, grant, lead, "same")
				}
				if !state.Active && validCreationRequestText(planCreationGoal(scope.Slug, proposal.answer.Text), session.MaxMessageBytes) &&
					s.checkSnajpagentPlan(ctx, "new") == nil {
					planTransfer = proposal.seal(runtime.key, grant, lead, "new")
				}
			}
		}
		// Send admission may block independently. Re-read the exact protected
		// lead and installed pair after it, then bind the response while the
		// original publication slot is still held.
		if !publicProjection {
			download := s.snajpagentDirectFileChecks(lead, services).download
			for i := range page.Entries {
				if len(page.Entries[i].Attachments) == 0 {
					continue
				}
				if download == nil || download(ctx) != nil {
					clearSnajpagentHistoryAttachments(page)
				} else {
					transport.checkPublication = download
				}
				break
			}
		}
		current, err = lead.reopenHistoryPage(ctx, scope)
		if runtime.grants[scope] != grant || grant.audience != audience || err != nil ||
			!reflect.DeepEqual(current, custody) || ctx.Err() != nil {
			if err != nil && ctx.Err() == nil {
				retire = true
			}
			return sessionlaunch.ErrHeld
		}
		if mounted && services.checkPair(ctx) != nil {
			if ctx.Err() == nil {
				withdrawThrough = runtime.nextGrant
			}
			return sessionlaunch.ErrHeld
		}
		if readerExecutable != "" {
			currentReader, err := services.openReader(ctx, executable)
			if err != nil || currentReader != readerExecutable {
				return sessionlaunch.ErrHeld
			}
		}
		if transport.boundJSON(ctx) != nil || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		if newest && (historyPage.strictFallback || selectedReader == snajpagentStrictHistorySelection) {
			transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentStrictHistoryVersion)
			previousCheck := transport.checkPublication
			transport.checkPublication = func(ctx context.Context) error {
				if (previousCheck != nil && previousCheck(ctx) != nil) || ctx.Err() != nil {
					return sessionlaunch.ErrHeld
				}
				if historyPage.strictFallback && selectedReader != nil {
					witness, err := s.snajpagentPublicHistoryWitness(ctx, lead, pinned, selectedReader)
					if err != nil || witness != selectedReader.witness {
						return sessionlaunch.ErrHeld
					}
				}
				if !transport.wrote && transport.status == http.StatusOK {
					grant.selectStrictHistory()
				}
				return nil
			}
		}
		if publicProjection {
			checkPublicReceipts := func(ctx context.Context) error {
				if checkPublicInputs != nil && checkPublicInputs(ctx) != nil ||
					checkPublicAttachments != nil && checkPublicAttachments(ctx) != nil ||
					publicClipped && pinned.recheck(ctx) != nil {
					return sessionlaunch.ErrHeld
				}
				return nil
			}
			if checkPublicInputs != nil && checkPublicInputs(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			s.bindSnajpagentPublicHistoryPublication(transport, grant, publicReader, publicFiles,
				func(ctx context.Context) (snajpagentPublicHistoryWitness, error) {
					if checkPublicReceipts(ctx) != nil {
						return snajpagentPublicHistoryWitness{}, sessionlaunch.ErrHeld
					}
					return s.snajpagentPublicHistoryWitness(ctx, lead, pinned, &publicReader)
				})
		}
		if ordinaryFrontier != "" {
			checkOperator := s.config.SnajpagentNew.CheckOperator
			bindSnajpagentOrdinaryHistoryOffer(transport, ordinaryFrontier, func(ctx context.Context) error {
				if checkOperator(ctx) != nil || services.admitSend(ctx, scope, custody, selection) != nil {
					return sessionlaunch.ErrHeld
				}
				return pinned.recheck(ctx)
			})
		} else if frontier != "" {
			transport.Header().Set(snajpagentSendFrontierHeader, frontier)
		}
		if planSame != "" || planTransfer != "" {
			transport.Header().Set(snajpagentPlanRowHeader, planRow)
			if planSame != "" {
				transport.Header().Set(snajpagentPlanSameHeader, planSame)
			}
			if planTransfer != "" {
				transport.Header().Set(snajpagentPlanTransferHeader, planTransfer)
			}
			previousCheck := transport.checkPublication
			transport.checkPublication = func(ctx context.Context) error {
				if previousCheck != nil && previousCheck(ctx) != nil {
					return sessionlaunch.ErrHeld
				}
				if planSame != "" && s.checkSnajpagentPlan(ctx, "same") != nil {
					if transport.wrote {
						return sessionlaunch.ErrHeld
					}
					planSame = ""
					transport.Header().Del(snajpagentPlanSameHeader)
				}
				if planTransfer != "" && s.checkSnajpagentPlan(ctx, "new") != nil {
					if transport.wrote {
						return sessionlaunch.ErrHeld
					}
					planTransfer = ""
					transport.Header().Del(snajpagentPlanTransferHeader)
				}
				if planSame == "" && planTransfer == "" && !transport.wrote {
					transport.Header().Del(snajpagentPlanRowHeader)
				}
				_, err := lead.admit(ctx, scope)
				return err
			}
		}
		if failures != "" {
			transport.Header().Set(responseFailureHeader, failures)
		}
		if queueOrigins != "" {
			bindSnajpagentHistoryQueueOrigins(transport, queueOrigins, s.config.SnajpagentNew.CheckOperator)
		}
		if newest && !lagged && timing != nil {
			transport.rememberTiming = func() {
				if publicProjection && !publicClipped {
					timing.wake.reader, timing.wake.observedAt = publicReader, timing.observedAt
				}
				timing.session.selection = grant.publicReader.Load()
				grant.rememberHistoryTiming(timing)
			}
		} else if newest && lagged && timing != nil && timing.session.activeTurn != "" &&
			timing.session.activeTurn == pinned.state.ActiveTurnID && pinned.active {
			frozen := &snajpagentHistoryTiming{owner: custody.Owner, session: timing.session}
			transport.rememberTiming = func() {
				age := time.Since(frozen.session.observedAt)
				if age < 0 || age > snajpagentTurnCountsMaxAge {
					return
				}
				frozen.session.selection = grant.publicReader.Load()
				grant.rememberHistoryTiming(frozen)
			}
		} else if newest && publicProjection && publicClipped {
			transport.rememberTiming = func() {
				grant.clearSessionTiming(custody.Owner, pinned.bound, pinned.observedAt)
			}
		}
		if newest && mounted && publicProjection && !publicClipped && publicReader.witness.startup.AuthRevisionSHA256 != "" {
			bound := pinned.bound
			if lagged {
				bound = step.Cut()
			}
			previous := transport.rememberTiming
			transport.rememberTiming = func() {
				if previous != nil {
					previous()
				}
				grant.recent.remember(bound, publicReader, publicFiles, page.Entries)
				grant.saveRecent()
			}
		}
		if step != nil {
			previous := transport.checkPublication
			transport.checkPublication = func(ctx context.Context) error {
				if previous != nil && previous(ctx) != nil {
					return sessionlaunch.ErrHeld
				}
				return checkReadStep(ctx)
			}
		}
		unlockPublication = runtime.publication.RUnlock
		publish = true
		return nil
	}
	return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: reader, Page: historyPage},
		Capabilities: conversation.Capabilities{Read: true, ReadSteps: readSteps}, Release: release}, nil
}

// Take destination exclusion before the publication read lock. The ordinary
// retained-Stop path keeps its existing lock through publication. The issued
// Direct exception only needs the locked observation. Send recomputes the
// frontier, Stop barrier and claim admission before it can submit.
func (s *Server) checkSnajpagentHistorySendOffer(ctx context.Context, lead *snajpagentHistoryLead,
	checkDisplay func(context.Context) error,
	openDirectOffer func(context.Context) (snajpagentPublicDirectOffer, error),
	proveStop func(context.Context) error,
) (func(), bool) {
	needsProof := checkDisplay != nil && checkDisplay(ctx) != nil
	direct := s.snajpagentHistory.services.protected.direct
	if needsProof && (openDirectOffer == nil || direct == nil) {
		return nil, false
	}
	if direct == nil {
		return nil, true
	}
	root, ref := lead.audience.receipt.UserStateRoot, lead.audience.handle.Conversation
	directory, err := (stop.Store{Root: root}).RetainedDirectory(ref)
	if err != nil {
		return nil, false
	}
	// Without a Stop or an issued row to recheck, Send itself proves the slot
	// under destination exclusion.
	if !needsProof && emptySnajpagentClaimDirectory(root, directory) {
		return nil, true
	}
	var offer snajpagentPublicDirectOffer
	if needsProof {
		// Native hello can span several idle poll visits. It is passive
		// and adds no work to the time spent fencing Stop.
		helloCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		offer, err = openDirectOffer(helloCtx)
		cancel()
		if err != nil {
			return nil, false
		}
		defer offer.close()
	}
	wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	unlock, err := lead.lockDeliveryDestination(wait, s, ref)
	cancel()
	if err != nil {
		return nil, false
	}
	if needsProof {
		defer unlock()
		// Bound everything added under exclusion, including retained Stop.
		// Publication may do slow fresh reads after we release this lock.
		proofCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if offer.check(proofCtx) != nil ||
			!emptySnajpagentClaimDirectory(root, directory) && (proveStop == nil || proveStop(proofCtx) != nil) {
			return nil, false
		}
		return nil, proofCtx.Err() == nil
	}
	return unlock, true
}

func (s *Server) resolveSnajpagentArchivedHistory(ctx context.Context, scope SnajpagentReceiptScope,
	grant *snajpagentHistoryGrant, transport *snajpagentHistoryTransport,
) (target conversation.BackendTarget, err error) {
	runtime := s.snajpagentHistory
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	var archived *snajpagentArchivedHistory
	var reader *history.StoppedProtectedReader
	var unlockPublication func()
	var retire bool
	var withdrawThrough uint64
	runtime.publication.RLock()
	observedOrder := runtime.nextGrant
	runtime.publication.RUnlock()
	release := func() {
		defer func() {
			if unlockPublication != nil {
				unlockPublication()
			}
			if reader != nil {
				reader.Close()
			}
			if archived != nil {
				archived.release()
			}
			stopGrant()
			stopServer()
			cancel()
			if withdrawThrough != 0 {
				runtime.clearHistoryGrants(withdrawThrough, false)
			} else if retire {
				runtime.retireHistoryGrant(grant)
			}
		}()
		if unlockPublication != nil {
			transport.finish()
		}
	}
	defer func() {
		if target.Release == nil {
			release()
		}
	}()

	archived, err = s.openSnajpagentArchivedHistory(ctx, scope)
	if err != nil {
		retire = ctx.Err() == nil && !errors.Is(err, errSnajpagentHistoryBusy)
		if errors.Is(err, errSnajpagentHistoryAuthority) {
			withdrawThrough = observedOrder
		}
		return target, sessionlaunch.ErrHeld
	}
	if grant.audience != archived.audience {
		retire = true
		return target, sessionlaunch.ErrHeld
	}
	ref := archived.audience.handle.Conversation
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: filepath.Join(scope.Workspace, "work", scope.Slug), Generation: archived.audience.handle.Generation}
	cut := archived.record.LeadCut()
	admission := history.StoppedProtectedAdmission{Conversation: ref, Identity: id,
		Journal: cut.Journal, PolicyRevision: grant.policyRevision,
		Turns: runtime.services.protected.turns, Fork: archived.leadFork}
	if admission.Fork != nil {
		fork := archived.leadContinuity.ForkOrigin
		if cut.InitialSequence != 2 || cut.InitialRequestID != admission.Fork.Operation || fork.Operation != admission.Fork.Operation ||
			fork.Role != admission.Fork.RoleRef() ||
			admission.Fork.SeedSHA256 != "" && fork.SeedSHA256 != admission.Fork.SeedSHA256 {
			return target, sessionlaunch.ErrHeld
		}
		admission.Continuity, err = snajpagentProtectedForkContinuity(archived.leadContinuity, cut.Owner, &cut.Journal)
	} else {
		admission.InitialSequence, admission.InitialID = cut.InitialSequence, cut.InitialRequestID
		admission.Continuity, err = snajpagentProtectedContinuity(archived.leadContinuity, cut.Owner, cut.InitialSequence, cut.InitialRequestID, &cut.Journal)
	}
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	reader, err = grant.helpers.OpenStoppedProtectedReader(ctx, admission, runtime.key,
		func(ctx context.Context, supplied history.StoppedProtectedAdmission) error {
			if supplied != admission || archived.recheck(ctx) != nil {
				return history.ErrSourceLost
			}
			return nil
		})
	if err != nil {
		return target, sessionlaunch.ErrHeld
	}
	page := &snajpagentProtectedHistoryPage{Reader: reader.Reader, ctx: ctx, paging: true, turns: admission.Turns,
		present: func(page *backend.TranscriptPage) {
			s.presentSteerFiles(ctx, grant, nil, page)
			s.presentSnajpagentHistory(page)
			transport.Header().Set(snajpagentHistoryMarkdownHeader, "1")
		}}
	page.publish = func(bool, *backend.TranscriptPage) error {
		runtime.publication.RLock()
		publish := false
		defer func() {
			if !publish {
				runtime.publication.RUnlock()
			}
		}()
		if runtime.grants[scope] != grant || grant.audience != archived.audience || ctx.Err() != nil ||
			reader.Recheck(ctx) != nil || archived.recheck(ctx) != nil {
			retire = ctx.Err() == nil
			if archived.authorityLost {
				withdrawThrough = runtime.nextGrant
			}
			return sessionlaunch.ErrHeld
		}
		if transport.boundJSON(ctx) != nil || ctx.Err() != nil {
			return sessionlaunch.ErrHeld
		}
		unlockPublication = runtime.publication.RUnlock
		publish = true
		return nil
	}
	return conversation.BackendTarget{Identity: id, Operations: backend.Operations{Verify: reader, Page: page},
		Capabilities: conversation.Capabilities{Read: true}, Release: release}, nil
}

func sameSnajpagentHistoryLock(file *os.File, path string) bool {
	var held, named unix.Stat_t
	return unix.Fstat(int(file.Fd()), &held) == nil && held.Mode&unix.S_IFMT == unix.S_IFREG &&
		held.Mode&0o777 == 0o600 && held.Uid == uint32(os.Geteuid()) &&
		unix.Lstat(path, &named) == nil && held.Dev == named.Dev && held.Ino == named.Ino
}

func verifySnajpagentHistoryOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody) (string, error) {
	fresh, _, _, err := observeSnajpagentHistoryOwner(ctx, host, lead)
	if err != nil {
		return "", err
	}
	return fresh.ControlGroup, nil
}

func observeSnajpagentHistoryOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody) (
	hostcontroller.HostObservation, supervisor.Observation, supervisor.WorkerWireReply, error,
) {
	fresh, err := inspectSnajpagentHistoryHost(ctx, host, lead)
	if err != nil {
		return hostcontroller.HostObservation{}, supervisor.Observation{}, supervisor.WorkerWireReply{}, err
	}
	ready, reply, err := observeSnajpagentRunningOwner(ctx, host, lead, fresh)
	return fresh, ready, reply, err
}

func inspectSnajpagentHistoryHost(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody) (hostcontroller.HostObservation, error) {
	snajpagentDurableOwnerCheck(ctx, "inspect")
	inspect := host.Inspect
	if pass := snajpagentPlainSendPassFrom(ctx); pass != nil {
		inspect = func(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
			return pass.inspect(ctx, host, ref)
		}
	}
	fresh, err := inspect(ctx, lead.Host)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return hostcontroller.HostObservation{}, context.DeadlineExceeded
		}
		return hostcontroller.HostObservation{}, sessionlaunch.ErrHeld
	}
	return fresh, nil
}

func verifySnajpagentRunningOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody,
	fresh hostcontroller.HostObservation,
) (string, error) {
	_, _, err := observeSnajpagentRunningOwner(ctx, host, lead, fresh)
	if err != nil {
		return "", err
	}
	return fresh.ControlGroup, nil
}

func observeSnajpagentRunningOwner(ctx context.Context, host snajpagentHistoryHost, lead sessionlaunch.LeadCustody,
	fresh hostcontroller.HostObservation,
) (supervisor.Observation, supervisor.WorkerWireReply, error) {
	if fresh.Outcome != hostcontroller.Running || fresh.RequestRef != lead.Host || fresh.InvocationRef != lead.Running.InvocationRef ||
		fresh.MainPID <= 0 || fresh.MainPID != lead.Running.MainPID {
		return supervisor.Observation{}, supervisor.WorkerWireReply{}, sessionlaunch.ErrHeld
	}
	spec := lead.Spec
	snajpagentDurableOwnerCheck(ctx, "ready")
	ready, err := host.ObserveReady(ctx, spec.Descriptor, fresh, filepath.Join(spec.InstanceDirectory, "control.sock"), spec.WorkspaceUID)
	if errors.Is(err, context.DeadlineExceeded) {
		return supervisor.Observation{}, supervisor.WorkerWireReply{}, context.DeadlineExceeded
	}
	if err != nil || ready != lead.Supervisor {
		return supervisor.Observation{}, supervisor.WorkerWireReply{}, sessionlaunch.ErrHeld
	}
	snajpagentDurableOwnerCheck(ctx, "worker")
	reply, err := host.ExchangeWorker(ctx, fresh, ready, spec.WorkspaceUID, supervisor.WorkerWireInspect, lead.Worker)
	if errors.Is(err, context.DeadlineExceeded) {
		return supervisor.Observation{}, supervisor.WorkerWireReply{}, context.DeadlineExceeded
	}
	if err != nil || !sessionlaunch.MatchesLeadWorkerInspect(lead, ready, reply) {
		return supervisor.Observation{}, supervisor.WorkerWireReply{}, sessionlaunch.ErrHeld
	}
	snajpagentDurableOwnerCheck(ctx, "none")
	return ready, reply, nil
}

// Only the first live strict page can carry the already accepted New caption.
// A live prefix with no sealed rows proves the original input sequence.
// Timing ties that prefix to the turn checked again at publication.
func snajpagentWorkingInitialPrompt(lead *snajpagentHistoryLead, page *backend.TranscriptPage,
	timing *snajpagentHistoryTiming, bound history.Watermark,
) backend.TranscriptEntry {
	var empty backend.TranscriptEntry
	request, custody := lead.receipt.Request, lead.custody
	if page.Status != "active" || len(page.Entries) >= history.MaxEntries || page.HasOlder || page.OlderCursor != nil ||
		timing == nil || timing.owner != custody.Owner || timing.bound != bound ||
		!snajpagentNativeID.MatchString(timing.turn.TurnID) || timing.turn.StartedAtMS <= 0 || timing.turn.CompletedAtMS != 0 ||
		request.Kind != "new" || request.Team == nil || request.Fork != nil || request.Plan != nil ||
		custody.Spec.Worker.Action != supervisor.WorkerStart || custody.Spec.Worker.ManagedNewV1 == "" {
		return empty
	}
	for _, entry := range page.Entries {
		if entry.Kind != "tool" || entry.TurnID != timing.turn.TurnID || entry.TurnStatus != "" {
			return empty
		}
	}
	input := request.InitialInput
	seq, id, err := custody.Origin()
	if err != nil || seq >= bound.Sequence || id != input.OperationID ||
		len(input.AttachmentIDs) != 0 || input.PrivateInputSHA256 != "" ||
		!validCreationRequestText(input.Text, session.MaxMessageBytes) || normalizedCreationGoal(input.Text) != input.Text ||
		planDigest(input.Text) != input.WireSHA256 {
		return empty
	}
	return backend.TranscriptEntry{ItemID: "event/" + strconv.FormatUint(seq, 10) + "/input_received", Kind: "userMessage", Text: input.Text}
}

type snajpagentProtectedHistoryPage struct {
	*history.Reader
	ctx             context.Context
	paging          bool
	turns           bool
	publish         func(newest bool, page *backend.TranscriptPage) error
	step            *history.ReadStep
	publishProgress func(*history.ReadProgress) error
	present         func(*backend.TranscriptPage)

	readPublic       func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error)
	readEarlier      func(backend.HistoryCursor) (backend.TranscriptPage, bool, error)
	readOrdinaryHold func() (backend.TranscriptPage, error)
	preferPublic     bool
	tryPublicNewest  bool
	strictFallback   bool
	beginRenewal     func() error
	strictRenewal    bool
}

func (p *snajpagentProtectedHistoryPage) ReadPage(ctx context.Context, id backend.Identity, cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
	if !p.paging && cursor != "" {
		return backend.TranscriptPage{}, &backend.CursorError{Code: "transcript_reset_required"}
	}
	if err := p.Reader.Verify(ctx, id); err != nil {
		return backend.TranscriptPage{}, err
	}
	earlierCursor := strings.HasPrefix(string(cursor), snajpagentEarlierCursorPrefix)
	if cursor == snajpagentEarlierCursorPrefix {
		return backend.TranscriptPage{}, &backend.CursorError{Code: "transcript_cursor_invalid"}
	}
	if p.readEarlier != nil && (cursor == "" || earlierCursor) {
		page, handled, err := p.readEarlier(cursor)
		// A typed discovery refusal can fall through on a fresh Newest
		// with no public selection. Strict still has to verify at W.
		mayReadStrict := cursor == "" && (p.step == nil || p.step.Lane() == 0) && !p.preferPublic &&
			errors.Is(err, errSnajpagentEarlierDiscoveryUnsupported)
		if handled && !mayReadStrict {
			return page, err
		}
	}
	if earlierCursor {
		return backend.TranscriptPage{}, &backend.CursorError{Code: "transcript_reset_required"}
	}
	if p.step != nil && p.step.Lane() == history.ReadStepEarlier {
		return backend.TranscriptPage{}, history.ErrReadStepDenied
	}
	if cursor == "" && p.beginRenewal != nil {
		if err := p.beginRenewal(); err != nil {
			return backend.TranscriptPage{}, err
		}
	}
	var page backend.TranscriptPage
	var err error
	var lane history.ReadStepLane
	if p.step != nil {
		lane = p.step.Lane()
	}
	switch {
	case p.strictRenewal:
		if cursor != "" || lane != 0 && lane != history.ReadStepStrict {
			return backend.TranscriptPage{}, history.ErrReadStepDenied
		}
		page, err = p.Reader.ReadPage(p.ctx, id, "")
	case lane == history.ReadStepDisplay:
		if p.readPublic == nil {
			return backend.TranscriptPage{}, history.ErrReadStepDenied
		}
		page, err = p.readPublic(p.ctx, cursor, p.step)
	case lane == history.ReadStepStrict:
		page, err = p.Reader.ReadPage(p.ctx, id, cursor)
		if p.readPublic != nil && cursor == "" && errors.Is(err, history.ErrProtectedCoverage) {
			fallback := p.step.PublicFallback()
			public, publicErr := p.readPublic(fallback.Context(p.ctx), cursor, fallback)
			if !errors.Is(publicErr, errSnajpagentPublicHistoryOutsideScope) && !errors.Is(publicErr, errSnajpagentPublicHistoryDelivery) {
				page, err = public, publicErr
			}
		}
	case lane != 0:
		return backend.TranscriptPage{}, history.ErrReadStepDenied
	case p.preferPublic || p.tryPublicNewest && cursor == "":
		page, err = p.readPublic(p.ctx, cursor, p.step)
		p.strictFallback = cursor == "" && errors.Is(err, errSnajpagentPublicHistoryDelivery)
		if p.strictFallback || !p.preferPublic && (errors.Is(err, errSnajpagentPublicHistoryOutsideScope) ||
			errors.Is(err, history.ErrProtectedCoverage) || p.step == nil && errors.Is(err, history.ErrHelperUnavailable)) {
			page, err = p.Reader.ReadPage(p.ctx, id, cursor)
		}
	default:
		if cursor == "" && p.readOrdinaryHold != nil {
			page, err = p.readOrdinaryHold()
			if !errors.Is(err, errSnajpagentPublicHistoryOutsideScope) {
				break
			}
		}
		page, err = p.Reader.ReadPage(p.ctx, id, cursor)
		if p.readPublic != nil && cursor == "" && errors.Is(err, history.ErrProtectedCoverage) {
			public, publicErr := p.readPublic(p.ctx, cursor, p.step)
			if !errors.Is(publicErr, errSnajpagentPublicHistoryOutsideScope) && !errors.Is(publicErr, errSnajpagentPublicHistoryDelivery) {
				page, err = public, publicErr
			}
		}
	}
	var progress *history.ReadProgress
	if errors.As(err, &progress) {
		if p.step == nil || p.publishProgress == nil {
			progress.Discard()
			return backend.TranscriptPage{}, sessionlaunch.ErrHeld
		}
		return backend.TranscriptPage{}, p.publishProgress(progress)
	}
	if err != nil {
		return backend.TranscriptPage{}, err
	}
	if !p.paging && (page.HasOlder || page.OlderCursor != nil || len(page.Entries) != 2) ||
		p.paging && (page.HasOlder != (page.OlderCursor != nil) ||
			!p.turns && (len(page.Entries) == 0 || len(page.Entries)%2 != 0)) {
		return backend.TranscriptPage{}, history.ErrInvalidPage
	}
	if err := p.publish(cursor == "", &page); err != nil {
		return backend.TranscriptPage{}, err
	}
	if p.present != nil {
		p.present(&page)
	}
	return page, nil
}

const snajpagentHistoryMarkdownHeader = "X-Workspace-History-Markdown"

var snajpagentCitation = regexp.MustCompile("\ue200cite(?:\ue202turn[0-9]+[a-z]+[0-9]+)+\ue201")

// The display reader has no web reference to URL mapping. Use the shared
// unavailable label in the presentation copy, including plain text and Copy.
func snajpagentDisplayText(entry backend.TranscriptEntry) (plain, markdown string) {
	if entry.Kind != "agentMessage" || !strings.Contains(entry.Text, "\ue200cite") {
		return entry.Text, entry.Text
	}
	source := []byte(entry.Text)
	doc := goldmark.New().Parser().Parse(text.NewReader(source))
	var display, escaped strings.Builder
	last := 0
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && node.Kind() == ast.KindCodeSpan {
			return ast.WalkSkipChildren, nil
		}
		if t, ok := node.(*ast.Text); entering && ok {
			for _, match := range snajpagentCitation.FindAllIndex(t.Segment.Value(source), -1) {
				before := entry.Text[last : t.Segment.Start+match[0]]
				display.WriteString(before)
				escaped.WriteString(before)
				display.WriteString("[source unavailable]")
				// A reference definition in the answer must not turn the label into a link.
				escaped.WriteString(`\[source unavailable\]`)
				last = t.Segment.Start + match[1]
			}
		}
		return ast.WalkContinue, nil
	})
	if last == 0 {
		return entry.Text, entry.Text
	}
	display.WriteString(entry.Text[last:])
	escaped.WriteString(entry.Text[last:])
	return display.String(), escaped.String()
}

func (s *Server) presentSnajpagentHistory(page *backend.TranscriptPage) {
	rendered := false
	for i := range page.Entries {
		entry := &page.Entries[i]
		presentBackendMonitorTranscriptEntry(entry)
		if entry.Activity != nil && entry.Activity.Action == "monitorOutcome" {
			continue
		}
		if entry.Text != "" && (entry.Kind == "userMessage" || entry.Kind == "agentMessage") {
			plain, markdown := snajpagentDisplayText(*entry)
			entry.Text = plain
			entry.HTML = string(s.renderMarkdown(markdown, false))
			rendered = true
		}
	}
	if !rendered {
		return
	}
	// Keep the verified rows and files when the optional HTML would overflow the page.
	if data, err := json.Marshal(page); err != nil || len(data)+1 > history.MaxPageBytes {
		for i := range page.Entries {
			page.Entries[i].HTML = ""
		}
	}
}

func (s *Server) bindSnajpagentInitialSelection(lead *snajpagentHistoryLead) {
	request, custody := lead.receipt.Request, lead.custody
	lead.automaticGoal = request.AutomaticGoal
	lead.selection = snajpagentFrontierSelection{
		HostProvider: request.HostProvider, Provider: string(request.Profile),
		Model: request.Model, Effort: request.Effort, ConfigDigest: custody.Spec.Worker.ConfigDigest,
		Selectable:   !lead.receipt.Snajpagent.NativeDirect && s.snajpagentHistory.services.protected.selectedDirectBound,
		NativeDirect: lead.receipt.Snajpagent.NativeDirect, PrimaryDaybreak: lead.receipt.Snajpagent.PrimaryDaybreak,
	}
}
