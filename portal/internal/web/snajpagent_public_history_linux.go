//go:build linux

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const snajpagentPublicHistoryHeader = "X-Workspace-History-Projection"
const snajpagentPublicHistoryVersion = "public-v1"
const snajpagentStrictHistoryVersion = "strict-v1"

var errSnajpagentPublicHistoryOutsideScope = errors.New("outside protected public history scope")
var errSnajpagentPublicHistoryDelivery = errors.New("delivery outside protected public history coverage")
var errSnajpagentPublicHistoryOrdinaryPending = errors.New("protected public history is waiting for the ordinary receipt")
var errSnajpagentPublicHistoryFilePending = errors.New("protected public history is waiting for the file receipt")
var errSnajpagentPublicHistoryLookupTimeout = errors.New("protected public history receipt lookup timed out")

const snajpagentPublicHistoryWitnessName = "snajpagent-display.witness"

type snajpagentPublicHistoryWitness struct {
	Schema             uint8  `json:"schema"`
	OwnerSHA256        string `json:"owner_sha256"`
	AuthRevisionSHA256 string `json:"auth_revision_sha256"`
	startup            ownerlaunch.ManagedStartupWitness
}

type snajpagentPublicHistoryReader struct {
	executable string
	witness    snajpagentPublicHistoryWitness
}

// Keep the grant on strict History after a verified page has replaced a
// projection that cannot cover an issued delivery.
var snajpagentStrictHistorySelection = &snajpagentPublicHistoryReader{}

func readSnajpagentPublicHistoryWitness(directory, ownerSHA256 string) (snajpagentPublicHistoryWitness, error) {
	var witness snajpagentPublicHistoryWitness
	file, err := os.OpenFile(filepath.Join(directory, snajpagentPublicHistoryWitnessName), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return witness, errSnajpagentPublicHistoryOutsideScope
	}
	defer file.Close()
	data, err := readSnajpagentPrivateRecord(file, 256)
	if err != nil || json.Unmarshal(data, &witness) != nil || witness.Schema != 1 ||
		!messageDigestPattern.MatchString(ownerSHA256) || witness.OwnerSHA256 != ownerSHA256 ||
		!messageDigestPattern.MatchString(witness.AuthRevisionSHA256) {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	canonical, err := json.Marshal(witness)
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	return witness, nil
}

func snajpagentPublicHistoryOwnerKey(ref agentbackend.ConversationRef, receiptSHA256 string, owner ownerlaunch.Owner,
	configSHA256, authDir string, directory sessionview.ManagedAuthDirectory,
) string {
	return planDigest(strings.Join([]string{
		"snajpagent-display-v1", ref.Session.Workspace, ref.Session.Slug, ref.Session.Incarnation, ref.Incarnation,
		receiptSHA256, owner.SessionID, owner.InstanceID, strconv.FormatInt(int64(owner.PID), 10),
		strconv.FormatUint(owner.StartTicks, 10), owner.BootID, configSHA256, authDir,
		strconv.FormatUint(directory.Device, 10), strconv.FormatUint(directory.Inode, 10),
	}, "\x00"))
}

type snajpagentPublicWitnessKind uint8

const (
	snajpagentPublicHistoryStartup snajpagentPublicWitnessKind = iota
	snajpagentPublicRoomStartup
	snajpagentPublicObjectiveStartup
	snajpagentEarlierHistoryStartup
)

func (s *Server) prefersSnajpagentPrimaryLeadDisplay(lead *snajpagentHistoryLead, plan *snajpagentPlanPageSource) bool {
	installed := s.config.SnajpagentNew
	worker, request := lead.custody.Spec.Worker, lead.receipt.Request
	return installed.isPrimaryHistoryWriter(lead.custody.Spec.Descriptor.AppStorePath) &&
		(plan == nil || installed.CheckPlanSame == nil && installed.CheckPlanTransfer == nil) &&
		request.Kind == "new" && request.WholeFork == nil && len(request.InitialInput.AttachmentIDs) == 0 &&
		request.InitialInput.PrivateInputSHA256 == "" && !worker.PrimaryDaybreak &&
		(worker.Action == supervisor.WorkerStart && worker.ManagedResume.IsZero() || lead.publicWriters != nil) &&
		snajpagentFixedGatewayFallback(worker, lead.receipt)
}

func (s *Server) snajpagentPublicHistoryWitness(ctx context.Context, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, selected *snajpagentPublicHistoryReader,
) (snajpagentPublicHistoryWitness, error) {
	return s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, selected, snajpagentPublicHistoryStartup)
}

func (s *Server) readSnajpagentPublicHistoryWitness(ctx context.Context, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, selected *snajpagentPublicHistoryReader, kind snajpagentPublicWitnessKind,
) (snajpagentPublicHistoryWitness, error) {
	worker := lead.custody.Spec.Worker
	authDirectory := s.snajpagentHistory.services.protected.authDirectory
	if s.config.AuthorityDir == "" || lead.receipt.Request.Team == nil || lead.receipt.Request.Kind != "new" ||
		lead.receipt.Request.Profile != providerconfig.Gateway || worker.ManagedNewV1 == "" ||
		worker.Action != supervisor.WorkerStart && lead.publicWriters == nil || !worker.NativeTeamFallback || worker.NativeDirect ||
		worker.AllowPrimarySelection || len(lead.receipt.Request.InitialInput.AttachmentIDs) != 0 ||
		lead.receipt.Request.InitialInput.PrivateInputSHA256 != "" ||
		!ownerlaunch.MatchesManagedAuthDirectory(authDirectory, pinned.authDirectory) {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	ownerSHA256 := snajpagentPublicHistoryOwnerKey(lead.audience.handle.Conversation, lead.audience.receiptSHA256,
		lead.custody.Owner, worker.ConfigDigest, authDirectory, pinned.authDirectory)
	if lead.publicWriters == nil && kind == snajpagentPublicHistoryStartup && (selected == nil || selected.witness.startup.AuthRevisionSHA256 == "") {
		legacy, err := readSnajpagentPublicHistoryWitness(s.config.AuthorityDir, ownerSHA256)
		if err == nil || selected != nil {
			return legacy, err
		}
	}
	installed := s.config.SnajpagentNew
	sequence, _, err := lead.custody.Origin()
	if err != nil || !lead.hasPublicStartup(kind, pinned.state, sequence) || !worker.FixedPrimarySelection ||
		installed == nil || installed.CheckOperator == nil ||
		installed.CheckOperator(ctx) != nil {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	var startup ownerlaunch.ManagedStartupWitness
	if lead.publicWriters != nil {
		startup, err = pinned.resumeWitness(worker, lead.publicWriters)
	} else {
		startup, err = pinned.readManagedStartupWitness(sequence)
	}
	if err != nil {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	return snajpagentPublicHistoryWitness{Schema: 1, OwnerSHA256: ownerSHA256,
		AuthRevisionSHA256: startup.AuthRevisionSHA256, startup: startup}, nil
}

func (lead *snajpagentHistoryLead) hasPublicStartup(kind snajpagentPublicWitnessKind, state sessionview.State, initial uint64) bool {
	if writers := lead.publicWriters; writers != nil {
		// LastCompleted describes the current process. The adopted writer
		// has no such observation until its first new turn completes.
		return writers.Incoming != nil && writers.FirstInput.Sequence == initial && writers.Incoming.Sequence > initial
	}
	return kind == snajpagentPublicObjectiveStartup || state.LastCompleted.Sequence > initial
}

func (p snajpagentPinnedHistory) readManagedStartupWitness(sequence uint64) (ownerlaunch.ManagedStartupWitness, error) {
	if p.active {
		return p.activePin.ReadManagedStartupWitness(sequence)
	}
	return p.idlePin.ReadManagedStartupWitness(sequence)
}

// snajpagentPublicHistoryFile retains only identity and modification metadata.
// The native reader alone opens and authenticates the login contents.
type snajpagentPublicHistoryFile struct {
	device, inode uint64
	size          int64
	mode          uint32
	mtime, ctime  unix.Timespec
}

func snajpagentPublicHistoryFileOf(st unix.Stat_t) snajpagentPublicHistoryFile {
	return snajpagentPublicHistoryFile{device: uint64(st.Dev), inode: st.Ino, size: st.Size,
		mode: st.Mode, mtime: st.Mtim, ctime: st.Ctim}
}

type snajpagentPublicHistoryFiles struct {
	configPath, gatewayPath, authPath, loginName string
	directory                                    sessionview.ManagedAuthDirectory
	config, gateway, gatewayLink, login          snajpagentPublicHistoryFile
}

func sampleSnajpagentPublicHistoryFiles(configPath, gatewayPath, authPath string, directory sessionview.ManagedAuthDirectory) (snajpagentPublicHistoryFiles, error) {
	var config, gateway, auth, login unix.Stat_t
	if unix.Lstat(configPath, &config) != nil || config.Mode&unix.S_IFMT != unix.S_IFREG ||
		unix.Lstat(gatewayPath, &gateway) != nil {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	var gatewayLink snajpagentPublicHistoryFile
	if gateway.Mode&unix.S_IFMT == unix.S_IFLNK {
		// The native key loader follows links. Bind the name and the file it selects.
		gatewayLink = snajpagentPublicHistoryFileOf(gateway)
		if unix.Stat(gatewayPath, &gateway) != nil {
			return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
		}
	}
	if gateway.Mode&unix.S_IFMT != unix.S_IFREG {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	fd, err := unix.Open(authPath, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	defer unix.Close(fd)
	if unix.Fstat(fd, &auth) != nil || auth.Ino != directory.Inode || uint64(auth.Dev) != directory.Device {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	name := "codex.chatgpt.json"
	err = unix.Fstatat(fd, name, &login, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		name = "codex.json"
		err = unix.Fstatat(fd, name, &login, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err != nil || login.Mode&unix.S_IFMT != unix.S_IFREG || login.Mode&0077 != 0 ||
		login.Uid != uint32(os.Geteuid()) || login.Nlink != 1 {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	return snajpagentPublicHistoryFiles{configPath: configPath, gatewayPath: gatewayPath, authPath: authPath, loginName: name, directory: directory,
		config: snajpagentPublicHistoryFileOf(config), gateway: snajpagentPublicHistoryFileOf(gateway),
		gatewayLink: gatewayLink, login: snajpagentPublicHistoryFileOf(login)}, nil
}

func (files snajpagentPublicHistoryFiles) unchanged() bool {
	current, err := sampleSnajpagentPublicHistoryFiles(files.configPath, files.gatewayPath, files.authPath, files.directory)
	return err == nil && current == files
}

func (s *Server) bindSnajpagentPublicHistoryPublication(transport *snajpagentHistoryTransport, grant *snajpagentHistoryGrant,
	reader snajpagentPublicHistoryReader, files snajpagentPublicHistoryFiles,
	readWitness func(context.Context) (snajpagentPublicHistoryWitness, error),
) {
	transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
	previousCheck := transport.checkPublication
	transport.checkPublication = func(ctx context.Context) error {
		if previousCheck != nil && previousCheck(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		witness, witnessErr := readWitness(ctx)
		currentProof := witnessErr == nil && witness == reader.witness && files.unchanged() && ctx.Err() == nil
		if currentProof && !transport.wrote && transport.status == http.StatusOK {
			// An older in-flight page cannot reselect public History after strict Newest.
			grant.recent.publication.Lock()
			grant.publicReader.CompareAndSwap(nil, &reader)
			grant.recent.publication.Unlock()
		}
		selected := grant.publicReader.Load()
		if !currentProof || selected != nil && *selected != reader {
			if !transport.wrote {
				transport.Header().Del(snajpagentPublicHistoryHeader)
				transport.Header().Del(snajpagentSendFrontierHeader)
				transport.Header().Del(snajpagentOrdinarySendHeader)
			}
			return sessionlaunch.ErrHeld
		}
		return nil
	}
}

type snajpagentOpenedPublicHistory struct {
	reader          *history.Reader
	files           snajpagentPublicHistoryFiles
	close           func()
	checkInputs     func(context.Context) error
	checkLiveInputs func(context.Context) error
	openDirectOffer func(context.Context) (snajpagentPublicDirectOffer, error)
	attached        snajpagentPublicAttachments
	clipped         bool
}

type snajpagentPublicDirectOffer struct {
	check func(context.Context) error
	close func() error
}

func (display snajpagentOpenedPublicHistory) checkSend(ctx context.Context) error {
	if display.clipped && display.checkLiveInputs != nil {
		return display.checkLiveInputs(ctx)
	}
	if display.clipped || display.checkInputs != nil {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

type snajpagentPublicDisplayProof struct {
	admission history.PublicDisplayAdmission
	files     snajpagentPublicHistoryFiles
	store     *inputdelivery.ManagedStore
	close     func()
}

func (s *Server) openSnajpagentPublicDisplay(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, executable string, selected snajpagentPublicHistoryReader,
) (snajpagentPublicDisplayProof, error) {
	proof, err := s.prepareSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, selected, false)
	if err != nil {
		return snajpagentPublicDisplayProof{}, err
	}
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		return snajpagentPublicDisplayProof{}, err
	}
	proof.store = store
	proof.close = func() { _ = store.Close(context.WithoutCancel(ctx)) }
	return proof, nil
}

func (s *Server) openSnajpagentDisplayStore(ctx context.Context, grant *snajpagentHistoryGrant) (*inputdelivery.ManagedStore, error) {
	return inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: grant.audience.receipt.Workspace,
		StoreVersion: s.snajpagentHistory.services.protected.storeVersion,
	}, func(_ context.Context, run func() error) error { return run() })
}

func (s *Server) prepareSnajpagentPublicDisplay(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, executable string, selected snajpagentPublicHistoryReader, shareStartup bool,
) (snajpagentPublicDisplayProof, error) {
	authDirectory := s.snajpagentHistory.services.protected.authDirectory
	launch, err := readSnajpagentPublicLaunch(lead, executable, authDirectory)
	if err != nil {
		return snajpagentPublicDisplayProof{}, sessionlaunch.ErrHeld
	}
	verify := s.verifySnajpagentPublicStartup
	if shareStartup {
		verify = s.verifySnajpagentDisplayStartup
	}
	if selected.witness.startup.AuthRevisionSHA256 != "" &&
		verify(ctx, grant, lead, pinned, selected) != nil {
		return snajpagentPublicDisplayProof{}, errSnajpagentPublicHistoryOutsideScope
	}
	files, err := sampleSnajpagentPublicLaunchFiles(launch, authDirectory, pinned.authDirectory)
	if err != nil {
		return snajpagentPublicDisplayProof{}, err
	}
	origin := lead.custody.Input
	ref := grant.audience.handle.Conversation
	admission := history.PublicDisplayAdmission{
		ProtectedAdmission: history.ProtectedAdmission{
			Conversation: ref, Pin: pinned.idlePin, PolicyRevision: grant.policyRevision,
			InitialSequence: origin.Sequence, InitialID: origin.RequestID,
		},
		ActivePin: pinned.activePin, Reader: selected.executable,
		Config: launch.Native.ConfigPath, ConfigSHA256: launch.Native.ConfigDigest, AuthDir: authDirectory,
		AuthDirectory:      ownerlaunch.JournalFileID{Device: pinned.authDirectory.Device, Inode: pinned.authDirectory.Inode},
		AuthRevisionSHA256: selected.witness.AuthRevisionSHA256, MaskRevisionSHA256: files.displayMaskRevision(selected.witness.AuthRevisionSHA256),
	}
	return snajpagentPublicDisplayProof{admission: admission, files: files}, nil
}

func readSnajpagentPublicLaunch(lead *snajpagentHistoryLead, executable, authDirectory string) (supervisor.WorkerLaunchProjection, error) {
	custody := lead.custody
	launch, err := supervisor.ReadWorkerLaunch(custody.Spec.InstanceDirectory, custody.Supervisor,
		custody.Worker, custody.Owner, executable, authDirectory)
	if err != nil || launch.Request != custody.Spec.Worker || launch.Request.ConfigDigest != lead.receipt.Snajpagent.ConfigDigest {
		return supervisor.WorkerLaunchProjection{}, sessionlaunch.ErrHeld
	}
	if custody.Spec.Worker.FixedPrimarySelection && custody.Spec.Worker.NativeTeamFallback {
		lead.publicTeamProvider, err = supervisor.ReadTeamProviderMarker(custody.Spec.Descriptor.AppStorePath)
		if err != nil {
			return supervisor.WorkerLaunchProjection{}, sessionlaunch.ErrHeld
		}
	}
	lead.publicLaunchConfig = launch.NativeConfig
	return launch, nil
}

func sampleSnajpagentPublicLaunchFiles(launch supervisor.WorkerLaunchProjection, authDirectory string, pinned sessionview.ManagedAuthDirectory) (snajpagentPublicHistoryFiles, error) {
	gatewayPath, ok := providerconfig.ManagedGatewayKeyPath(launch.Config)
	if !ok {
		return snajpagentPublicHistoryFiles{}, sessionlaunch.ErrHeld
	}
	return sampleSnajpagentPublicHistoryFiles(launch.Native.ConfigPath, gatewayPath, authDirectory, pinned)
}

func (s *Server) openSnajpagentPublicHistory(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, id backend.Identity, status, executable string, receiptOnly bool, step *history.ReadStep,
	selectReader func() (snajpagentPublicHistoryReader, error), wrap func(history.Source) history.Source,
) (snajpagentOpenedPublicHistory, error) {
	ordinaryScope := s.snajpagentOrdinarySendScope(lead)
	var selected snajpagentPublicHistoryReader
	var err error
	if !ordinaryScope {
		// Outside retained ordinary scope, select the witness before opening the
		// ledger so absent public authority can still take the strict path.
		selected, err = selectReader()
		if err != nil {
			return snajpagentOpenedPublicHistory{}, err
		}
	}
	store, err := s.openSnajpagentDisplayStore(ctx, grant)
	if err != nil {
		if receiptOnly {
			return snajpagentOpenedPublicHistory{}, errSnajpagentPublicHistoryOutsideScope
		}
		return snajpagentOpenedPublicHistory{}, err
	}
	closeStore := func() { _ = store.Close(context.WithoutCancel(ctx)) }
	keepStore := false
	defer func() {
		if !keepStore {
			closeStore()
		}
	}()
	recovery := snajpagentPublicInputRecovery{
		connect: func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
			installed := s.config.SnajpagentNew
			if installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
				return nil, nil, sessionlaunch.ErrHeld
			}
			client, peer, _, err := s.connectSnajpagentProtectedOwner(ctx, lead.custody)
			return client, peer, err
		},
	}
	limit := snajpagentOrdinaryHistoryLimit{bound: pinned.bound}
	if ordinaryScope {
		limit, err = readSnajpagentOrdinaryHistoryLimit(ctx, lead, pinned.bound, store, &recovery)
		if err != nil {
			return snajpagentOpenedPublicHistory{}, err
		}
	}
	clipped := limit.bound != pinned.bound
	proofBound := limit.bound
	if step != nil && step.Cut() != (history.Watermark{}) {
		cut := step.Cut()
		if cut != proofBound && (cut.Sequence >= proofBound.Sequence || cut.End >= proofBound.End) {
			return snajpagentOpenedPublicHistory{}, history.ErrReadStepDenied
		}
		proofBound = cut
	}
	if receiptOnly && !clipped {
		return snajpagentOpenedPublicHistory{}, errSnajpagentPublicHistoryOutsideScope
	}
	if ordinaryScope {
		selected, err = selectReader()
		if err != nil {
			if clipped {
				return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
			}
			return snajpagentOpenedPublicHistory{}, err
		}
	}
	proof, err := s.prepareSnajpagentPublicDisplay(ctx, grant, lead, pinned, executable, selected, true)
	if err != nil {
		if clipped {
			return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
		}
		return snajpagentOpenedPublicHistory{}, err
	}
	display := snajpagentOpenedPublicHistory{files: proof.files, close: closeStore, clipped: clipped}
	attached := make(map[uint64]inputdelivery.ManagedAttempt)
	readRecovery := &recovery
	if clipped || proofBound != limit.bound {
		// Use only durable inputs for the verified prefix. No suffix receipt
		// or native lookup can be used to complete its independent proof.
		readRecovery = nil
	}
	inputs, inputSHA, err := readSnajpagentPublicInputsWithFiles(ctx, lead, proofBound, store, readRecovery, attached, step != nil)
	s.bindSnajpagentPublicInputChecks(&display, grant, lead, pinned, store, recovery.proofs)
	if err != nil {
		if clipped {
			return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
		}
		if errors.Is(err, errSnajpagentPublicHistoryFilePending) ||
			errors.Is(err, errSnajpagentPublicHistoryLookupTimeout) && display.checkInputs != nil {
			keepStore = true
			return display, err
		}
		return snajpagentOpenedPublicHistory{}, err
	}
	display.attached, err = s.openSnajpagentPublicAttachments(ctx, grant, lead, store, inputs, attached)
	if err != nil {
		if clipped {
			return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
		}
		return snajpagentOpenedPublicHistory{}, err
	}
	if limit.pending {
		keepStore = true
		return display, errSnajpagentPublicHistoryOrdinaryPending
	}
	proof.admission.InputSHA256 = inputSHA
	proof.admission.ReadSteps = step != nil
	proof.admission.PrivateInputs = display.attached.setup
	proof.admission.TimerWakes = s.snajpagentTimerDisplayScope(lead, selected.executable)
	timerDue := s.config.SnajpagentNew.SupportsHistoryTimerDue
	proof.admission.TimerDue = !clipped && proof.admission.TimerWakes && timerDue != nil && timerDue(selected.executable)
	proof.admission.ManagedPlain = s.snajpagentPublicManagedPlain(lead, selected.executable, inputs)
	if clipped {
		proof.admission.DisplayCeiling = limit.bound
	}
	source, err := s.snajpagentHistory.services.protected.openPublicDisplaySource(grant.helpers, proof.admission)
	if err != nil {
		if clipped {
			return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
		}
		if len(attached) != 0 && errors.Is(err, history.ErrSourceLost) {
			return snajpagentOpenedPublicHistory{}, errSnajpagentPublicHistoryDelivery
		}
		return snajpagentOpenedPublicHistory{}, err
	}
	origin := lead.custody.Input
	ref := grant.audience.handle.Conversation
	var pageSource history.Source = snajpagentPublicHistorySource{Source: source, store: store, inputs: inputs,
		initialSequence: origin.Sequence, lead: lead, recovered: recovery.proofs, nativePlain: proof.admission.ManagedPlain != nil}
	if !clipped {
		pageSource = wrap(pageSource)
	}
	// Keep the existing public cursor key. Clipping assumes neither strict
	// coverage for the suffix nor a new cursor for an unchanged prefix.
	publicKey := snajpagentPublicHistoryCursorKey(s.snajpagentHistory.key, selected)
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: status, Watermark: limit.bound}, pageSource, publicKey)
	if err != nil {
		return snajpagentOpenedPublicHistory{}, err
	}
	display.reader = reader
	if clipped {
		display.checkLiveInputs = func(ctx context.Context) error {
			return checkSnajpagentClippedHistorySend(ctx, lead, pinned.bound, store)
		}
	}
	keepStore = true
	return display, nil
}

func (s *Server) bindSnajpagentPublicInputChecks(display *snajpagentOpenedPublicHistory, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, store *inputdelivery.ManagedStore,
	proofs map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput,
) {
	if len(proofs) == 0 {
		return
	}
	display.checkInputs = func(ctx context.Context) error {
		installed := s.config.SnajpagentNew
		if installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		for claim, proof := range proofs {
			row, err := store.Claimed(ctx, claim)
			if err != nil || !proof.matches(row) {
				return sessionlaunch.ErrHeld
			}
		}
		return ctx.Err()
	}
	if !display.clipped && !pinned.active && grant.audience.lookupSend && s.snajpagentSendRenewalWriter(lead) &&
		s.config.SnajpagentNew.allowsDirectReadmission(lead.custody.Spec.Descriptor.AppStorePath) {
		display.openDirectOffer = func(ctx context.Context) (snajpagentPublicDirectOffer, error) {
			// History already inspected this exact supervisor, and checks it
			// again before publishing. The locked proof still attests the peer.
			group := lead.custody.Supervisor.ControlGroup
			client, peer, err := s.connectSnajpagentProvedOwner(ctx, lead.custody, group)
			if err != nil {
				return snajpagentPublicDirectOffer{}, err
			}
			return snajpagentPublicDirectOffer{
				close: client.Close,
				check: func(ctx context.Context) error {
					return s.proveSnajpagentPublicDirectOffer(ctx, lead, pinned.bound, store, proofs, client, peer)
				},
			}, nil
		}
	}
}

// The caller holds destination exclusion while proving the miss. A proved miss
// removes only the display-side veto on the ordinary idle Direct offer. The
// original attempt can be recovered only by its own scoped Send admission.
func (s *Server) proveSnajpagentPublicDirectOffer(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore, proofs map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput,
	client *sessionview.Client, peer func(context.Context) error,
) error {
	checkOperator := s.config.SnajpagentNew.CheckOperator
	if checkOperator == nil || checkOperator(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	var empty inputdelivery.ManagedInputProof
	ref, custody := lead.audience.handle.Conversation, lead.custody
	rows := make([]inputdelivery.ManagedAttempt, 0, len(proofs))
	for claim, proof := range proofs {
		original := proof.original
		frontier := history.Watermark(original.Intent.Frontier)
		if original.Claim == nil || *original.Claim != claim || original.Retired || !original.InputIssued ||
			original.Key.Kind != inputdelivery.ManagedDirect || original.Key.Session != ref.Session ||
			original.Key.Member != "lead" || original.Key.Conversation != ref.Incarnation ||
			original.Intent.BindingRevision != lead.originalBinding.Revision ||
			!queueClientMessageIDPattern.MatchString(original.Key.ExternalID) || !validSnajpagentOrdinaryText(original.Intent.Wire) ||
			!reflect.DeepEqual(original.InputProof, empty) || !reflect.DeepEqual(proof.observed, empty) ||
			frontier != bound && (frontier.Sequence >= bound.Sequence || frontier.End >= bound.End) {
			return sessionlaunch.ErrHeld
		}
		// Reuse the public inventory's canonical plain Direct and exact owner
		// validation, including the saved selector, native ID, wire and cut.
		request, receipt, err := snajpagentPublicDirectReceipt(lead, original)
		if err != nil || request.PrivateInputSHA256 != "" || receipt != (sessionview.DirectReceipt{}) {
			return sessionlaunch.ErrHeld
		}
		current, err := store.Claimed(ctx, claim)
		if err != nil || !reflect.DeepEqual(current, original) || requireSnajpagentComposerKeyMiss(ctx, store, original.Key) != nil {
			return sessionlaunch.ErrHeld
		}
		rows = append(rows, current)
	}
	delivery := snajpagentDirectDelivery{
		intent: snajpagentDirectIntent{Recipient: ref}, access: snajpagentDirectAccess{Client: client},
	}
	native := s.snajpagentHistory.services.protected.direct
	status := func(ctx context.Context) (bool, error) {
		return native.controllerAttached(ctx, custody, custody.Supervisor.ControlGroup)
	}
	for _, row := range rows {
		adapter, id, _, err := delivery.bind(row)
		if err != nil {
			return err
		}
		if _, absent, err := adapter.LookupClientBeforeAdmission(ctx, id, client, status, peer); err != nil || !absent {
			return sessionlaunch.ErrHeld
		}
	}
	return ctx.Err()
}

// Chat and Room can both request the same startup prefix several times
// before the first page publishes a reader. Keep one proof per grant, only
// for that exact pinned snapshot. It never selects a reader or proves input.
type snajpagentColdStartup struct {
	reader   snajpagentPublicHistoryReader
	snapshot ownerlaunch.JournalSnapshot
	done     chan struct{}
	verified bool // read only after done closes
}

func (s *Server) verifySnajpagentDisplayStartup(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, selected snajpagentPublicHistoryReader,
) error {
	return grant.verifyColdStartup(ctx, selected, pinned.snapshot, func() error {
		return s.verifySnajpagentPublicStartup(ctx, grant, lead, pinned, selected)
	})
}

func (g *snajpagentHistoryGrant) verifyColdStartup(ctx context.Context, reader snajpagentPublicHistoryReader,
	snapshot ownerlaunch.JournalSnapshot, verify func() error,
) error {
	for g.publicReader.Load() == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		prior := g.coldStartup.Load()
		if prior != nil && prior.reader == reader && prior.snapshot == snapshot {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-prior.done:
				// A failed verifier removes its entry before waking waiters.
				if prior.verified && g.publicReader.Load() == nil {
					return ctx.Err()
				}
				continue
			}
		}
		next := &snajpagentColdStartup{reader: reader, snapshot: snapshot, done: make(chan struct{})}
		if !g.coldStartup.CompareAndSwap(prior, next) {
			continue
		}
		defer func() {
			if !next.verified {
				g.coldStartup.CompareAndSwap(next, nil)
			}
			close(next.done)
		}()
		err := verify()
		if err == nil {
			err = ctx.Err()
		}
		next.verified = err == nil
		return err
	}
	return verify()
}

func (s *Server) verifySnajpagentPublicStartup(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, selected snajpagentPublicHistoryReader,
) error {
	// Publishing the reader remembers its exact proved startup. Each later
	// read still checks the named witness and verifies its own journal cut.
	if prior := grant.publicReader.Load(); prior != nil && *prior == selected {
		return ctx.Err()
	}
	if lead.publicWriters != nil {
		return s.verifyUpdateDisplay(ctx, lead.custody, pinned, lead.publicWriters, selected.witness.startup)
	}
	files := pinned.idlePin.EvidenceFiles
	if pinned.active {
		files = pinned.activePin.EvidenceFiles
	}
	target := stop.Target{Execution: grant.audience.handle, OriginalRoot: lead.custody.Owner.SessionID,
		BindingRevision: lead.originalBinding.Revision, Owner: lead.custody.Owner}
	reader := stop.EvidenceReader{
		Admit: func(ctx context.Context, requested stop.Target) (stop.EvidenceSource, error) {
			if requested != target || ctx.Err() != nil {
				return stop.EvidenceSource{}, stop.ErrHeld
			}
			dir, journal, err := files()
			return stop.EvidenceSource{Target: target, Dotdir: pinned.snapshot.Dotdir,
				Executable: pinned.snapshot.Executable, Directory: dir, Journal: journal, Live: &pinned.state,
				Recheck: pinned.recheck}, err
		},
		VerifyHelper: func(ctx context.Context, executable string) error {
			app := lead.custody.Spec.Descriptor.AppStorePath
			if executable != filepath.Join(app, "bin", "snajpagent") {
				return stop.ErrHeld
			}
			return s.requireSnajpagentWriter(ctx, app)
		},
	}
	startup := stop.Bound(selected.witness.startup.Startup)
	return reader.VerifyChain(ctx, target, startup, startup)
}

func snajpagentPublicHistoryCursorKey(key [32]byte, reader snajpagentPublicHistoryReader) [32]byte {
	parts := []string{snajpagentPublicHistoryVersion, reader.executable,
		reader.witness.OwnerSHA256, reader.witness.AuthRevisionSHA256}
	if startup := reader.witness.startup.Startup; startup.Sequence != 0 {
		parts = append(parts, strconv.FormatUint(startup.Sequence, 10), strconv.FormatUint(startup.End, 10), startup.SHA256)
	}
	return sha256.Sum256(append(key[:], strings.Join(parts, "\x00")...))
}

type snajpagentPublicInput struct {
	claim         inputdelivery.ManagedClaim
	predecessor   inputdelivery.ManagedFrontier
	textSHA256    string
	steerTurn     string
	privateSHA256 string
	ordinary      bool
}

type snajpagentPublicRecoveredInput struct {
	original        inputdelivery.ManagedAttempt
	observed        inputdelivery.ManagedInputProof
	ordinaryPending bool
}

func (proof snajpagentPublicRecoveredInput) matches(row inputdelivery.ManagedAttempt) bool {
	if reflect.DeepEqual(row, proof.original) {
		return true
	}
	if proof.ordinaryPending {
		// Check delivery may settle the same row while the retry is in flight.
		// A typed refinement can keep the hold, but does not publish an input.
		_, ordinary, err := snajpagentSavedOrdinaryReceipt(row)
		if err != nil || !ordinary || row.InputProof.State == "" {
			return false
		}
	} else if proof.observed.State == "" || !reflect.DeepEqual(row.InputProof, proof.observed) {
		return false
	}
	row.InputProof = proof.original.InputProof
	return reflect.DeepEqual(row, proof.original)
}

type snajpagentPublicPendingInput struct {
	row    inputdelivery.ManagedAttempt
	direct sessionview.DirectRequest
	steer  snajpagentComposerDetail
}

type snajpagentPublicInputRecovery struct {
	connect func(context.Context) (*sessionview.Client, func(context.Context) error, error)
	proofs  map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput
}

func (recovery *snajpagentPublicInputRecovery) rememberOrdinary(row inputdelivery.ManagedAttempt, pending int, allowSettlement bool) bool {
	if len(recovery.proofs)+pending >= 8 {
		return false
	}
	if recovery.proofs == nil {
		recovery.proofs = make(map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput)
	}
	recovery.proofs[*row.Claim] = snajpagentPublicRecoveredInput{original: row, ordinaryPending: allowSettlement}
	return true
}

func (recovery *snajpagentPublicInputRecovery) read(ctx context.Context, pending []snajpagentPublicPendingInput,
	lead *snajpagentHistoryLead, initial, bound uint64, inputs map[uint64]snajpagentPublicInput,
) error {
	// Use one bounded passive connection after both indexed scans have closed.
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, peer, err := recovery.connect(wait)
	if err != nil {
		return err
	}
	defer client.Close()
	if recovery.proofs == nil {
		recovery.proofs = make(map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput, len(pending))
	}
	for _, attempt := range pending {
		if err := peer(wait); err != nil {
			return err
		}
		row := attempt.row
		if _, duplicate := recovery.proofs[*row.Claim]; duplicate {
			return sessionlaunch.ErrHeld
		}
		proof, err := attempt.lookup(wait, client)
		if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) {
			// Prove the same peer with the live request context. No receipt
			// was observed, so only the unchanged original claim can recheck.
			if err := peer(ctx); err != nil {
				return err
			}
			recovery.proofs[*row.Claim] = snajpagentPublicRecoveredInput{original: row}
			return errSnajpagentPublicHistoryLookupTimeout
		}
		if err := errors.Join(err, peer(wait)); err != nil {
			return err
		}
		recovery.proofs[*row.Claim] = snajpagentPublicRecoveredInput{original: row, observed: proof}
		if proof.State != inputdelivery.ManagedProofAccepted {
			// The reader must still prove the entire cut with no row from this attempt.
			continue
		}
		row.InputProof = proof
		var input snajpagentPublicInput
		if row.Key.Kind == inputdelivery.ManagedDirect {
			input = snajpagentPublicPlainDirectInput(row)
		} else {
			input, err = snajpagentPublicSteerInput(lead, row)
		}
		seq := proof.Sequence
		if _, duplicate := inputs[seq]; err != nil || duplicate || seq <= initial {
			return sessionlaunch.ErrHeld
		}
		if seq <= bound {
			inputs[seq] = input
		}
	}
	return wait.Err()
}

func (attempt snajpagentPublicPendingInput) lookup(ctx context.Context, client *sessionview.Client) (inputdelivery.ManagedInputProof, error) {
	row := attempt.row
	var zero inputdelivery.ManagedInputProof
	if row.Key.Kind == inputdelivery.ManagedDirect {
		got, err := client.LookupDirectReceipt(ctx, attempt.direct)
		if err != nil || !got.Scoped {
			// A bare miss supplies no evidence. Digest validation still requires
			// that no unmatched input appears at this cut.
			return zero, err
		}
		return snajpagentDirectProof(got, attempt.direct)
	}
	exchange, err := bindSnajpagentComposerNative(client, row, attempt.steer)
	if err != nil {
		return zero, err
	}
	got, err := exchange.lookup(ctx)
	if err != nil {
		return zero, err
	}
	observed, err := snajpagentComposerProof(row, got)
	if err == nil && row.InputProof.State == "" && got.Status == sessionview.Unknown {
		// A reply can be lost before Pending was saved. The full native
		// digest still has to prove this cut without the unobserved input.
		return zero, nil
	}
	_, publish, compareErr := snajpagentComposerCompare(row.InputProof, observed)
	if err != nil || compareErr != nil || !publish || observed.State == inputdelivery.ManagedProofRefused {
		return zero, sessionlaunch.ErrHeld
	}
	return observed, nil
}

type snajpagentPublicHistorySource struct {
	history.Source
	store           *inputdelivery.ManagedStore
	inputs          map[uint64]snajpagentPublicInput
	initialSequence uint64
	lead            *snajpagentHistoryLead
	recovered       map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredInput
	nativePlain     bool
}

func (s snajpagentPublicHistorySource) ReadHistoryPage(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
	page, err := s.Source.ReadHistoryPage(ctx, req)
	if err != nil {
		return history.NativePage{}, err
	}
	for _, row := range page.Rows {
		if row.Role != "user" {
			continue
		}
		seq := row.Input.Sequence
		eventPrefix := "event/" + strconv.FormatUint(seq, 10) + "/"
		if !row.Input.NativePlain && seq == s.initialSequence && row.ID == eventPrefix+"input_received" {
			continue
		}
		input, ok := s.inputs[seq]
		if row.Input.NativePlain {
			if !s.nativePlain || ok || seq <= s.initialSequence || row.ID != eventPrefix+"input_received" ||
				row.Input.Request != "" || row.Input.PrivateInputSHA256 != "" {
				return history.NativePage{}, sessionlaunch.ErrHeld
			}
			continue
		}
		if !ok {
			return history.NativePage{}, sessionlaunch.ErrHeld
		}
		delivery, err := s.store.Claimed(ctx, input.claim)
		if err != nil {
			return history.NativePage{}, sessionlaunch.ErrHeld
		}
		if proof, ok := s.recovered[input.claim]; ok {
			if !proof.matches(delivery) {
				return history.NativePage{}, sessionlaunch.ErrHeld
			}
			delivery.InputProof = proof.observed
		}
		if delivery.InputProof.State != inputdelivery.ManagedProofAccepted ||
			delivery.InputProof.Sequence != seq || row.ID != eventPrefix+delivery.InputProof.Event {
			return history.NativePage{}, sessionlaunch.ErrHeld
		}
		if input.ordinary {
			receipt, ordinary, err := snajpagentPublicOrdinaryReceipt(s.lead, delivery)
			if err != nil || !ordinary || receipt.Status != sessionview.Committed ||
				receipt.Sequence != seq || receipt.Event != "input_received" || snajpagentPublicOrdinaryInput(delivery) != input {
				return history.NativePage{}, sessionlaunch.ErrHeld
			}
		} else if input.steerTurn != "" {
			current, err := snajpagentPublicSteerInput(s.lead, delivery)
			if err != nil || current != input {
				return history.NativePage{}, sessionlaunch.ErrHeld
			}
		} else if delivery.Key.Kind != inputdelivery.ManagedDirect || delivery.InputProof.Event != "input_received" ||
			inputdelivery.ManagedTextSHA256(delivery.Intent.Wire) != input.textSHA256 {
			return history.NativePage{}, sessionlaunch.ErrHeld
		}
	}
	return page, nil
}

func readSnajpagentPublicInputs(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore, recovery *snajpagentPublicInputRecovery,
) (map[uint64]snajpagentPublicInput, string, error) {
	return readSnajpagentPublicInputsWithFiles(ctx, lead, bound, store, recovery, nil, false)
}

func readSnajpagentPublicInputsWithFiles(ctx context.Context, lead *snajpagentHistoryLead, bound history.Watermark,
	store *inputdelivery.ManagedStore, recovery *snajpagentPublicInputRecovery, attached map[uint64]inputdelivery.ManagedAttempt, windowed bool,
) (map[uint64]snajpagentPublicInput, string, error) {
	sequence, _, err := lead.custody.Origin()
	initial := lead.receipt.Request.InitialInput
	if err != nil || sequence > bound.Sequence || lead.receipt.Request.Kind != "new" ||
		len(initial.AttachmentIDs) != 0 || initial.PrivateInputSHA256 != "" ||
		!validCreationRequestText(initial.Text, session.MaxMessageBytes) || planDigest(initial.Text) != initial.WireSHA256 {
		return nil, "", sessionlaunch.ErrHeld
	}
	ref := lead.audience.handle.Conversation
	inputs := make(map[uint64]snajpagentPublicInput)
	outsideCoverage := false
	filePending := false
	var pending []snajpagentPublicPendingInput
	addPending := func(attempt snajpagentPublicPendingInput) bool {
		if len(pending)+len(recovery.proofs) >= 8 {
			return false
		}
		pending = append(pending, attempt)
		return true
	}
	inScope := func(row inputdelivery.ManagedAttempt) bool {
		return row.Key.Member == ref.Member && row.Key.Conversation == ref.Incarnation && row.InputIssued
	}
	err = store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		frontier := row.Intent.Frontier
		atCut := frontier.Sequence == bound.Sequence
		if !inScope(row) || frontier.Sequence > bound.Sequence || (atCut && recovery == nil) {
			return true
		}
		if receipt, ordinary, err := snajpagentPublicOrdinaryReceipt(lead, row); ordinary || err != nil {
			if err != nil || atCut && (frontier.End != bound.End || frontier.SHA256 != bound.SHA256) {
				return false
			}
			if receipt.Status == "" || receipt.Status == sessionview.Pending {
				// Do not dispatch a lookup from History for ordinary Send. At the
				// same cut, the unchanged claim still fences fresh Send.
				if !atCut || recovery == nil {
					return false
				}
				return recovery.rememberOrdinary(row, len(pending), false)
			}
			if atCut || row.InputProof.State == inputdelivery.ManagedProofRefused {
				return true
			}
			seq := receipt.Sequence
			if receipt.Status != sessionview.Committed || receipt.Event != "input_received" || seq != frontier.Sequence+1 {
				// Racing Submit effects supply no transcript input. Preserve
				// their independent receipt and let strict coverage decide.
				outsideCoverage = true
				return true
			}
			if _, duplicate := inputs[seq]; duplicate || seq <= sequence || seq > bound.Sequence {
				return false
			}
			inputs[seq] = snajpagentPublicOrdinaryInput(row)
			return true
		}
		request, receipt, err := snajpagentPublicDirectReceipt(lead, row)
		if atCut {
			// An issued plain request at this exact frontier cannot yet
			// supply a row in the cut. It still fences a fresh action offer.
			if errors.Is(err, errSnajpagentPublicHistoryDelivery) {
				return true
			}
			if err != nil || frontier.End != bound.End || frontier.SHA256 != bound.SHA256 {
				return false
			}
			if receipt.Status == sessionview.Committed || receipt.Status == sessionview.Rejected {
				return true
			}
		}
		seq := receipt.Sequence
		if errors.Is(err, errSnajpagentPublicHistoryDelivery) && attached != nil && receipt.Status == sessionview.Committed {
			var detail snajpagentDirectIntentDetail
			// The receipt check above proved the exact reservation and owner.
			// Reopen the catalog only after releasing the indexed store scan.
			if _, duplicate := inputs[seq]; duplicate || seq <= sequence || seq > bound.Sequence ||
				row.Retired || seq != frontier.Sequence+1 || !windowed && len(attached) >= history.MaxPublicDisplayPrivateInputs ||
				json.Unmarshal(row.Intent.Detail, &detail) != nil ||
				detail.Files == nil || !messageDigestPattern.MatchString(detail.Files.PrivateInputSHA256) {
				outsideCoverage = true
				return true
			}
			input := snajpagentPublicPlainDirectInput(row)
			input.privateSHA256 = detail.Files.PrivateInputSHA256
			inputs[seq], attached[seq] = input, row
			return true
		}
		if errors.Is(err, errSnajpagentPublicHistoryDelivery) {
			if attached != nil && !row.Retired && frontier.Sequence >= sequence &&
				(receipt.Status == "" || receipt.Status == sessionview.Unknown || receipt.Status == sessionview.Pending) {
				// The cut may already contain the input while Go is still settling its receipt.
				// Wait for that receipt without selecting strict History or doing native work.
				filePending = true
				return true
			}
			outsideCoverage = true
			return seq == 0 || seq > sequence && seq <= bound.Sequence
		}
		if err != nil {
			return false
		}
		switch receipt.Status {
		case sessionview.Committed:
			if _, duplicate := inputs[seq]; duplicate || seq <= sequence || seq > bound.Sequence {
				return false
			}
			inputs[seq] = snajpagentPublicPlainDirectInput(row)
		case "", sessionview.Unknown, sessionview.Pending:
			if recovery != nil {
				return !row.Retired && addPending(snajpagentPublicPendingInput{row: row, direct: request})
			}
		}
		return true
	})
	if err != nil {
		return nil, "", err
	}
	if err := store.ReadComposer(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !inScope(row) || row.Intent.Frontier.Sequence >= bound.Sequence || row.InputProof.State == inputdelivery.ManagedProofRefused {
			return true
		}
		if row.Intent.ComposerAction == inputdelivery.ComposerSteer {
			proof := row.InputProof
			if recovery != nil && (proof.State == "" || proof.State == inputdelivery.ManagedProofPending) {
				_, detail, err := snajpagentPublicSteerIntent(lead, row)
				if err != nil || (proof.State == inputdelivery.ManagedProofPending && !snajpagentPublicSteerProof(proof)) {
					return false
				}
				return addPending(snajpagentPublicPendingInput{row: row, steer: detail})
			}
			input, err := snajpagentPublicSteerInput(lead, row)
			seq := row.InputProof.Sequence
			if _, duplicate := inputs[seq]; err != nil || duplicate || seq <= sequence || seq > bound.Sequence {
				return false
			}
			inputs[seq] = input
			return true
		}
		var detail snajpagentComposerDetail
		owner, ok := lead.publicInputOwner(row)
		if !ok || row.Claim == nil || row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
			row.Intent.BindingRevision != lead.originalBinding.Revision || json.Unmarshal(row.Intent.Detail, &detail) != nil ||
			detail.Schema != 1 || detail.ReceiptID != lead.receipt.ReceiptID || detail.ReceiptSHA256 != lead.audience.receiptSHA256 ||
			detail.Boot != owner.BootID || detail.PID != owner.PID || detail.Start != owner.StartTicks {
			return false
		}
		canonical, err := json.Marshal(detail)
		outsideCoverage = true
		seq := row.InputProof.Sequence
		return err == nil && bytes.Equal(canonical, row.Intent.Detail) && (seq == 0 || seq > sequence && seq <= bound.Sequence)
	}); err != nil {
		return nil, "", err
	}
	if outsideCoverage {
		return nil, "", errSnajpagentPublicHistoryDelivery
	}
	if filePending {
		return nil, "", errSnajpagentPublicHistoryFilePending
	}
	if len(pending) != 0 {
		if err := recovery.read(ctx, pending, lead, sequence, bound.Sequence, inputs); err != nil {
			return nil, "", err
		}
	}
	return inputs, snajpagentPublicInputDigest(sequence, initial.WireSHA256, inputs), nil
}

func snajpagentPublicDirectReceipt(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (sessionview.DirectRequest, sessionview.DirectReceipt, error) {
	var emptyRequest sessionview.DirectRequest
	var emptyReceipt sessionview.DirectReceipt
	ref := lead.audience.handle.Conversation
	owner, ok := lead.publicInputOwner(row)
	var detail snajpagentDirectIntentDetail
	if !ok || row.Claim == nil || !row.InputIssued || row.Key.Kind != inputdelivery.ManagedDirect ||
		row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
		json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.PlanContext != "" ||
		detail.Files == nil && detail.ProtectedDirectRevision != "" {
		return emptyRequest, emptyReceipt, sessionlaunch.ErrHeld
	}
	delivery := snajpagentDirectDelivery{
		key: row.Key,
		intent: snajpagentDirectIntent{
			Recipient: ref, BrowserID: row.Key.ExternalID, Text: row.Intent.Wire,
			Selection: row.Intent.Selection, Frontier: sessionview.DirectWatermark(row.Intent.Frontier),
			Files: detail.Files, ProtectedDirectRevision: detail.ProtectedDirectRevision,
		},
		access: snajpagentDirectAccess{Owner: owner},
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
			ExpectedReceiptSHA256: lead.audience.receiptSHA256},
	}
	exact := delivery.reservation(row.Claim.RequestID, row.Intent.ControllerGeneration)
	if !reflect.DeepEqual(row.Intent, exact.Intent) || *row.Claim != *exact.Claim {
		return emptyRequest, emptyReceipt, sessionlaunch.ErrHeld
	}
	var guard []string
	if detail.ProtectedDirectRevision != "" {
		guard = append(guard, detail.ProtectedDirectRevision)
	}
	request, err := delivery.directRequest(row, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}, guard...)
	if err != nil {
		return emptyRequest, emptyReceipt, err
	}
	receipt, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	if err != nil || receipt.Status == sessionview.Committed && !receipt.ScopedFor(request) {
		return emptyRequest, emptyReceipt, sessionlaunch.ErrHeld
	}
	if receipt.Status != sessionview.Rejected && detail.Files != nil {
		return emptyRequest, receipt, errSnajpagentPublicHistoryDelivery
	}
	return request, receipt, nil
}

func snajpagentPublicPlainDirectInput(row inputdelivery.ManagedAttempt) snajpagentPublicInput {
	return snajpagentPublicInput{claim: *row.Claim, predecessor: row.Intent.Frontier,
		textSHA256: inputdelivery.ManagedTextSHA256(row.Intent.Wire)}
}

// Operator Steer is scoped to an open turn, so its accepted event can be
// later than the next event at the offered frontier.
func snajpagentPublicSteerInput(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (snajpagentPublicInput, error) {
	proof := row.InputProof
	if proof.State != inputdelivery.ManagedProofAccepted || proof.Event != "steering_added" ||
		proof.Sequence <= row.Intent.Frontier.Sequence || !snajpagentPublicSteerProof(proof) {
		return snajpagentPublicInput{}, sessionlaunch.ErrHeld
	}
	input, _, err := snajpagentPublicSteerIntent(lead, row)
	return input, err
}

func snajpagentPublicSteerProof(proof inputdelivery.ManagedInputProof) bool {
	var evidence snajpagentDirectProofDetail
	if json.Unmarshal(proof.Detail, &evidence) != nil || evidence.Schema != 1 || evidence.Diagnostic != "" {
		return false
	}
	encoded, err := json.Marshal(evidence)
	return err == nil && bytes.Equal(encoded, proof.Detail)
}

func (lead *snajpagentHistoryLead) publicSteerSelection(recorded snajpagentSavedSelection) bool {
	request, worker := lead.receipt.Request, lead.custody.Spec.Worker
	if !recorded.valid() || recorded.PrimaryDaybreak || recorded.ConfigDigest != worker.ConfigDigest {
		return false
	}
	if recorded.NativeDirect {
		return lead.publicTeamProvider && worker.FixedPrimarySelection && worker.NativeTeamFallback &&
			request.Profile == providerconfig.Gateway &&
			providerconfig.LaunchPermits(lead.publicLaunchConfig, providerconfig.Subscription, recorded.Model, recorded.Effort) &&
			providerconfig.LaunchPermits(lead.publicLaunchConfig, providerconfig.Gateway, recorded.Model, recorded.Effort)
	}
	return recorded.Provider == string(request.Profile) && recorded.HostProvider == request.HostProvider &&
		(recorded.Model == request.Model && recorded.Effort == request.Effort ||
			worker.FixedPrimarySelection && !recorded.Selectable &&
				providerconfig.LaunchPermits(lead.publicLaunchConfig, request.Profile, recorded.Model, recorded.Effort))
}

func snajpagentPublicSteerIntent(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (snajpagentPublicInput, snajpagentComposerDetail, error) {
	var zero snajpagentPublicInput
	ref := lead.audience.handle.Conversation
	owner, ok := lead.publicInputOwner(row)
	intent, claim := row.Intent, row.Claim
	var detail snajpagentComposerDetail
	if !ok || row.Key.Kind != inputdelivery.ManagedComposer || row.Key.Session != ref.Session ||
		row.Key.Member != ref.Member || row.Key.Conversation != ref.Incarnation ||
		row.Validate(ref.Session.Workspace) != nil || !row.InputIssued || row.Retired || claim == nil ||
		claim.SessionID != owner.SessionID || claim.InstanceID != owner.InstanceID ||
		intent.ComposerAction != inputdelivery.ComposerSteer || intent.BindingRevision != lead.originalBinding.Revision ||
		json.Unmarshal(intent.Detail, &detail) != nil || detail.Schema != 1 || detail.Queue != nil ||
		detail.Boot != owner.BootID || detail.PID != owner.PID || detail.Start != owner.StartTicks ||
		detail.ReceiptID != lead.receipt.ReceiptID || detail.ReceiptSHA256 != lead.audience.receiptSHA256 ||
		detail.StopOperation != "" && !snajpagentNativeID.MatchString(detail.StopOperation) {
		return zero, detail, sessionlaunch.ErrHeld
	}
	if !lead.publicSteerSelection(detail.Settings) {
		return zero, detail, sessionlaunch.ErrHeld
	}
	canonical, err := json.Marshal(detail)
	if err != nil || !bytes.Equal(canonical, intent.Detail) {
		return zero, detail, sessionlaunch.ErrHeld
	}
	text := intent.Wire
	// Native Steer accepts an escaped leading slash and commits one fewer slash.
	if strings.HasPrefix(text, "/") {
		if !strings.HasPrefix(text, "//") {
			return zero, detail, sessionlaunch.ErrHeld
		}
		text = text[1:]
	}
	return snajpagentPublicInput{claim: *claim, predecessor: intent.Frontier,
		textSHA256: inputdelivery.ManagedTextSHA256(text), steerTurn: intent.TurnID}, detail, nil
}

// The native reader still hashes every listed input. Only its independently
// proved plain suffix can contain rows outside this receipt inventory.
func (s *Server) snajpagentPublicManagedPlain(lead *snajpagentHistoryLead, reader string, inputs map[uint64]snajpagentPublicInput) []uint64 {
	worker := lead.custody.Spec.Worker
	installed := s.config.SnajpagentNew
	if !s.snajpagentTimerDisplayScope(lead, reader) || installed.SupportsHistoryNativePlain == nil ||
		!installed.SupportsHistoryNativePlain(reader) || worker.Action != supervisor.WorkerStart ||
		!worker.ManagedResume.IsZero() || worker.Member != "lead" {
		return nil
	}
	sequences := make([]uint64, 0, len(inputs))
	for seq, input := range inputs {
		if input.steerTurn == "" && input.privateSHA256 == "" {
			sequences = append(sequences, seq)
		}
	}
	sort.Slice(sequences, func(i, j int) bool { return sequences[i] < sequences[j] })
	return sequences
}

func snajpagentPublicInputDigest(initialSeq uint64, initialSHA256 string, inputs map[uint64]snajpagentPublicInput) string {
	ordered := make([]uint64, 0, len(inputs))
	for seq := range inputs {
		ordered = append(ordered, seq)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	digest := sha256.New()
	fmt.Fprintf(digest, "%d:%s\n", initialSeq, initialSHA256)
	for _, seq := range ordered {
		input := inputs[seq]
		if input.steerTurn != "" {
			fmt.Fprintf(digest, "steer:%d:%s:%s:%s\n", seq, input.steerTurn, input.claim.RequestID, input.textSHA256)
		} else if input.privateSHA256 != "" {
			fmt.Fprintf(digest, "file:%d:%d:%s:%s:%s\n", seq, input.predecessor.End, input.predecessor.SHA256, input.textSHA256, input.privateSHA256)
		} else {
			fmt.Fprintf(digest, "%d:%d:%s:%s\n", seq, input.predecessor.End, input.predecessor.SHA256, input.textSHA256)
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// The startup record identifies the worker for its lifetime. The native
// display reader separately samples the current login to mask secrets.
// A refresh atomically replaces that file, even for an unchanged account.
// Pass only the revision of the already pinned private file to the reader.
// Never use this value for launch, resume, delivery or provider authority.
func (files snajpagentPublicHistoryFiles) displayMaskRevision(startup string) string {
	if !messageDigestPattern.MatchString(startup) {
		return ""
	}
	var tag [32]byte
	n, err := unix.Lgetxattr(filepath.Join(files.authPath, files.loginName), "user.snajpagent.auth-revision", tag[:])
	if err != nil || n != len(tag) || !files.unchanged() {
		return startup
	}
	login := files.login
	return planDigest(fmt.Sprintf("%s.%d.%d.%d.%d", tag[:], login.device, login.inode, login.ctime.Sec, login.ctime.Nsec))
}
