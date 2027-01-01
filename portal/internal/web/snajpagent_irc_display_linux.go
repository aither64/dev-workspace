//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func useSnajpagentPublicRoom(err error, automatic bool, route sessionview.IRCObservation, endpoint string) bool {
	return err == sessionview.ErrIRCHistoryUnavailable && automatic && isSnajpagentRoomOperatorRoute(route, endpoint)
}

// Pick a reader using the creation already opened under the Team guard.
// The display grant must independently prove the handoff on each read.
func snajpagentUpdateRoomDisplay(worker supervisor.WorkerRequest, receipt snajpagentCreationReceipt) bool {
	request := receipt.Request
	return request.Kind == "new" && request.WholeFork == nil && len(request.InitialInput.AttachmentIDs) == 0 &&
		request.InitialInput.PrivateInputSHA256 == "" && !worker.PrimaryDaybreak && snajpagentFixedGatewayFallback(worker, receipt)
}

type snajpagentRoomReadStep struct {
	grant  *snajpagentHistoryGrant
	reader string
	step   *history.ReadStep
}

func (s *Server) snajpagentRoomHistoryGrant(op *SnajpagentTeamScope) (*snajpagentHistoryGrant, agentbackend.ConversationRef) {
	runtime := s.snajpagentHistoryIssuer()
	scope, caller := op.config.Scope, op.leadCaller()
	ref := agentbackend.ConversationRef{Session: caller.Session, Member: caller.Member, Incarnation: caller.Incarnation,
		Backend: snajpagentNewBackend, NativeID: caller.Owner.SessionID}
	if runtime == nil || runtime.services.protected.openReader == nil || scope != s.snajpagentHistoryScope(scope.Slug) {
		return nil, ref
	}
	grant := runtime.memberHistoryGrant(scope, caller.Session, caller.Owner.InstanceID, false)
	if grant == nil || grant.audience.handle.Conversation != ref || grant.helpers == nil {
		return nil, ref
	}
	return grant, ref
}

func (s *Server) beginSnajpagentRoomReadStep(ctx context.Context, op *SnajpagentTeamScope, executable string,
	request teamIRCRequest, handle string,
) (context.Context, *snajpagentRoomReadStep, error) {
	grant, _ := s.snajpagentRoomHistoryGrant(op)
	if grant == nil {
		return ctx, nil, teamruntime.ErrSnajpagentTeamHeld
	}
	services := s.snajpagentHistory.services.protected
	if !services.paging || !services.turns {
		return ctx, nil, teamruntime.ErrSnajpagentTeamHeld
	}
	reader, err := services.openReader(ctx, executable)
	if err != nil || !services.historyReadSteps(reader) {
		return ctx, nil, teamruntime.ErrSnajpagentTeamHeld
	}
	selector, err := json.Marshal(request)
	if err != nil {
		return ctx, nil, err
	}
	ctx, step, err := beginSnajpagentReadStep(ctx, grant, handle, "lead-room", string(selector), true)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, &snajpagentRoomReadStep{grant: grant, reader: reader, step: step}, nil
}

func (s *Server) checkSnajpagentRoomStepReader(ctx context.Context, executable string, step *snajpagentRoomReadStep) error {
	services := s.snajpagentHistory.services.protected
	reader, err := services.openReader(ctx, executable)
	if err != nil || reader != step.reader || !services.historyReadSteps(reader) || step.grant.ctx.Err() != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	return ctx.Err()
}

// The Team operation owns transition, runtime and roster exclusion. The
// mounted grant lends only the already admitted lead's passive helper pool.
func (s *Server) publishSnajpagentPublicRoom(ctx context.Context, w http.ResponseWriter, op *SnajpagentTeamScope,
	pin *ownerlaunch.ExactHistoryJournalPin, executable string, route sessionview.IRCObservation, boundary string, before uint64,
	checkTeam func(context.Context) error, step func(string), readStep *snajpagentRoomReadStep,
) error {
	step("paired_grant")
	runtime := s.snajpagentHistory
	scope, custody, caller := op.config.Scope, op.Custody, op.leadCaller()
	grant, ref := s.snajpagentRoomHistoryGrant(op)
	if grant == nil || readStep != nil && grant != readStep.grant {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	ctx, cancel := context.WithTimeout(ctx, snajpagentTeamReadTimeout)
	defer cancel()
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	defer stopGrant()
	recheckRoom := func(ctx context.Context) error { return pin.RecheckRoomPrefix(ctx, route) }
	checkAuthority := func(ctx context.Context) error {
		if grant.ctx.Err() != nil || checkTeam(ctx) != nil ||
			s.checkSnajpagentHistoryAuthority(ctx, op.transition, true) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return ctx.Err()
	}
	check := func(ctx context.Context) error {
		if err := checkAuthority(ctx); err != nil {
			return err
		}
		return recheckRoom(ctx)
	}
	// Both direct selection and native fallback recheck the pinned prefix
	// under the display grant at the helper and at publication.
	if err := checkAuthority(ctx); err != nil {
		return err
	}
	step("paired_receipt")
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, op.admit)
	if err != nil {
		return err
	}
	defer retained.directory.Close()
	if retained.facts.ReceiptSHA256 != grant.audience.receiptSHA256 ||
		retained.facts.DeletionHistorySHA256 != grant.audience.deletionEpoch ||
		retained.receipt.Request.Sensitive != grant.audience.sensitive ||
		!matchesSnajpagentLeadCommitment(custody, retained.receipt) {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	lead := &snajpagentHistoryLead{audience: grant.audience, binding: custody.Binding, custody: custody, originalBinding: op.Original, receipt: retained.receipt}
	if _, adopted := custody.AdoptedUpdate(); adopted {
		writers, _, err := lead.historyWriterContinuity(ctx, custody.Supervisor.ControlGroup)
		if err != nil {
			return err
		}
		lead.bindUpdateDisplay(writers)
	}
	snapshot := pin.Idle.Snapshot
	if pin.Active != nil {
		snapshot = pin.Active.Snapshot
	}
	journal, err := snapshot()
	if err != nil || journal.Owner != custody.Owner || journal.Executable != executable {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	pinned := snajpagentPinnedHistory{bound: history.Watermark{Sequence: journal.Sequence, End: journal.End, SHA256: journal.SHA256},
		snapshot: journal, state: pin.State, authDirectory: pin.State.AuthDirectory, recheck: recheckRoom,
		idlePin: pin.Idle, activePin: pin.Active, active: pin.Active != nil}
	services := runtime.services.protected
	step("paired_reader")
	var reader string
	if readStep != nil {
		reader = readStep.reader
	} else {
		reader, err = services.openReader(ctx, executable)
	}
	if err != nil {
		return err
	}
	if reader == "" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	step("paired_witness")
	readWitness := func(ctx context.Context) (snajpagentPublicHistoryWitness, error) {
		return s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, nil, snajpagentPublicRoomStartup)
	}
	witness, err := readWitness(ctx)
	if err != nil {
		return err
	}
	if witness.startup.AuthRevisionSHA256 == "" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	step("paired_startup")
	launch, err := readSnajpagentPublicLaunch(lead, executable, services.authDirectory)
	if err != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	selected := snajpagentPublicHistoryReader{executable: reader, witness: witness}
	if err := s.verifySnajpagentDisplayStartup(ctx, grant, lead, pinned, selected); err != nil {
		return err
	}
	step("paired_masks")
	gatewayPath, ok := providerconfig.ManagedGatewayKeyPath(launch.Config)
	if !ok {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	files, err := sampleSnajpagentPublicHistoryFiles(launch.Native.ConfigPath, gatewayPath, services.authDirectory, pinned.authDirectory)
	if err != nil {
		return err
	}
	step("paired_input")
	store, err := inputdelivery.OpenProvisionedManaged(ctx, scope.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: services.storeVersion,
	}, func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		return err
	}
	defer store.Close(context.WithoutCancel(ctx))
	inputBound := pinned.bound
	if readStep != nil && readStep.step.Lane() == history.ReadStepRoom {
		inputBound = readStep.step.Cut()
	}
	inputs, inputSHA, err := readSnajpagentPublicInputs(ctx, lead, inputBound, store, nil)
	if err != nil {
		return err
	}
	step("paired_page")
	page, err := grant.helpers.ReadPublicRoom(ctx, history.PublicDisplayAdmission{
		ProtectedAdmission: history.ProtectedAdmission{Conversation: ref, Pin: pin.Idle, PolicyRevision: grant.policyRevision,
			InitialSequence: custody.Input.Sequence, InitialID: custody.Input.RequestID},
		ActivePin: pin.Active, Reader: reader, Config: launch.Native.ConfigPath, ConfigSHA256: launch.Native.ConfigDigest,
		AuthDir: services.authDirectory, AuthDirectory: ownerlaunch.JournalFileID(pinned.authDirectory),
		AuthRevisionSHA256: witness.AuthRevisionSHA256, MaskRevisionSHA256: files.displayMaskRevision(witness.AuthRevisionSHA256), InputSHA256: inputSHA,
		TimerWakes:   s.snajpagentTimerDisplayScope(lead, reader),
		ReadSteps:    readStep != nil,
		ManagedPlain: s.snajpagentPublicManagedPlain(lead, reader, inputs),
	}, caller.Owner, route, before, pin)
	recheck := func(ctx context.Context) error {
		current, readerErr := services.openReader(ctx, executable)
		currentWitness, witnessErr := readWitness(ctx)
		currentFiles, filesErr := sampleSnajpagentPublicHistoryFiles(files.configPath, files.gatewayPath, files.authPath, files.directory)
		receipt, receiptErr := readAdmittedSnajpagentReceipt(ctx, scope, op.admit, retained.admission, retained.directory)
		if readerErr != nil || current != reader || readStep != nil && !services.historyReadSteps(current) ||
			witnessErr != nil || currentWitness != witness || filesErr != nil || currentFiles != files ||
			receiptErr != nil || receipt.facts != retained.facts {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		return check(ctx)
	}
	var progress *history.ReadProgress
	if err != nil && (readStep == nil || !errors.As(err, &progress)) {
		return s.snajpagentRoomReadResult(ctx, w, boundary, checkAuthority, err)
	}
	if progress == nil {
		pin.SetRoomTimestamps(ctx, page.Rows)
	}
	step("paired_publication")
	return s.publishSnajpagentRoomReadResult(ctx, w, grant, page, boundary, lead.publicWriters != nil, progress, recheck)
}

func (s *Server) publishSnajpagentRoomReadResult(ctx context.Context, w http.ResponseWriter, grant *snajpagentHistoryGrant,
	page sessionview.IRCPage, boundary string, journalOrder bool, progress *history.ReadProgress, recheck func(context.Context) error,
) error {
	if progress != nil {
		return s.publishSnajpagentTeamReadProgress(ctx, w, grant, progress, recheck)
	}
	runtime := s.snajpagentHistory
	runtime.publication.RLock()
	defer runtime.publication.RUnlock()
	if runtime.grants[grant.audience.receipt] != grant || grant.ctx.Err() != nil || ctx.Err() != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	result := snajpagentLiveIRCPage(page, boundary, true)
	if journalOrder {
		result["journalOrder"] = true
	}
	s.publishSnajpagentTeamJSON(ctx, w, result, recheck)
	return nil
}
