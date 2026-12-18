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

func (s *Server) snajpagentPublicHistoryWitness(ctx context.Context, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, selected *snajpagentPublicHistoryReader,
) (snajpagentPublicHistoryWitness, error) {
	return s.readSnajpagentPublicHistoryWitness(ctx, lead, pinned, selected, false)
}

func (s *Server) readSnajpagentPublicHistoryWitness(ctx context.Context, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, selected *snajpagentPublicHistoryReader, startupOnly bool,
) (snajpagentPublicHistoryWitness, error) {
	worker := lead.custody.Spec.Worker
	authDirectory := s.snajpagentHistory.services.protected.authDirectory
	if s.config.AuthorityDir == "" || lead.receipt.Request.Team == nil || lead.receipt.Request.Kind != "new" ||
		lead.receipt.Request.Profile != providerconfig.Gateway || worker.ManagedNewV1 == "" ||
		worker.Action != supervisor.WorkerStart || !worker.NativeTeamFallback || worker.NativeDirect ||
		worker.AllowPrimarySelection || len(lead.receipt.Request.InitialInput.AttachmentIDs) != 0 ||
		lead.receipt.Request.InitialInput.PrivateInputSHA256 != "" ||
		!ownerlaunch.MatchesManagedAuthDirectory(authDirectory, pinned.authDirectory) {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	ownerSHA256 := snajpagentPublicHistoryOwnerKey(lead.audience.handle.Conversation, lead.audience.receiptSHA256,
		lead.custody.Owner, worker.ConfigDigest, authDirectory, pinned.authDirectory)
	if !startupOnly && (selected == nil || selected.witness.startup.AuthRevisionSHA256 == "") {
		legacy, err := readSnajpagentPublicHistoryWitness(s.config.AuthorityDir, ownerSHA256)
		if err == nil || selected != nil {
			return legacy, err
		}
	}
	installed := s.config.SnajpagentNew
	sequence, _, err := lead.custody.Origin()
	if err != nil || pinned.state.LastCompleted.Sequence <= sequence || !worker.FixedPrimarySelection ||
		installed == nil || installed.CheckOperator == nil ||
		installed.CheckOperator(ctx) != nil {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	startup, err := pinned.readManagedStartupWitness(sequence)
	if err != nil {
		return snajpagentPublicHistoryWitness{}, errSnajpagentPublicHistoryOutsideScope
	}
	return snajpagentPublicHistoryWitness{Schema: 1, OwnerSHA256: ownerSHA256,
		AuthRevisionSHA256: startup.AuthRevisionSHA256, startup: startup}, nil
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
			grant.publicReader.CompareAndSwap(nil, &reader)
		}
		selected := grant.publicReader.Load()
		if !currentProof || selected != nil && *selected != reader {
			if !transport.wrote {
				transport.Header().Del(snajpagentPublicHistoryHeader)
				transport.Header().Del(snajpagentSendFrontierHeader)
			}
			return sessionlaunch.ErrHeld
		}
		return nil
	}
}

type snajpagentOpenedPublicHistory struct {
	reader      *history.Reader
	files       snajpagentPublicHistoryFiles
	close       func()
	checkInputs func(context.Context) error
}

func (s *Server) openSnajpagentPublicHistory(ctx context.Context, grant *snajpagentHistoryGrant, lead *snajpagentHistoryLead,
	pinned snajpagentPinnedHistory, id backend.Identity, status, executable string, selected snajpagentPublicHistoryReader,
	wrap func(history.Source) history.Source,
) (snajpagentOpenedPublicHistory, error) {
	worker := lead.custody.Spec.Worker
	authDirectory := s.snajpagentHistory.services.protected.authDirectory
	launch, err := supervisor.ReadWorkerLaunch(lead.custody.Spec.InstanceDirectory, lead.custody.Supervisor,
		lead.custody.Worker, lead.custody.Owner, executable, authDirectory)
	if err != nil || launch.Request != worker || launch.Native.ConfigDigest != lead.receipt.Snajpagent.ConfigDigest {
		return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
	}
	if selected.witness.startup.AuthRevisionSHA256 != "" &&
		s.verifySnajpagentPublicStartup(ctx, grant, lead, pinned, selected) != nil {
		return snajpagentOpenedPublicHistory{}, errSnajpagentPublicHistoryOutsideScope
	}
	gatewayPath, ok := providerconfig.ManagedGatewayKeyPath(launch.Config)
	if !ok {
		return snajpagentOpenedPublicHistory{}, sessionlaunch.ErrHeld
	}
	store, err := inputdelivery.OpenProvisionedManaged(ctx, s.config.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: grant.audience.receipt.Workspace,
		StoreVersion: s.snajpagentHistory.services.protected.storeVersion,
	}, func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		return snajpagentOpenedPublicHistory{}, err
	}
	closeStore := func() { _ = store.Close(context.WithoutCancel(ctx)) }
	var client *sessionview.Client
	var peer func(context.Context) error
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()
	recovery := snajpagentPublicSteerRecovery{
		lookup: func(ctx context.Context, row inputdelivery.ManagedAttempt, detail snajpagentComposerDetail) (snajpagentComposerReceipt, error) {
			var zero snajpagentComposerReceipt
			if client == nil {
				installed := s.config.SnajpagentNew
				if installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
					return zero, sessionlaunch.ErrHeld
				}
				var err error
				client, peer, _, err = s.connectSnajpagentProtectedOwner(ctx, lead.custody)
				if err != nil {
					return zero, err
				}
			}
			exchange, err := bindSnajpagentComposerNative(client, row, detail)
			if err != nil || peer(ctx) != nil {
				return zero, sessionlaunch.ErrHeld
			}
			got, err := exchange.lookup(ctx)
			return got, errors.Join(err, peer(ctx))
		},
	}
	inputs, inputSHA, err := readSnajpagentPublicInputs(ctx, lead, pinned.bound, store, &recovery)
	if err != nil {
		closeStore()
		return snajpagentOpenedPublicHistory{}, err
	}
	origin := lead.custody.Input
	ref := grant.audience.handle.Conversation
	source, err := grant.helpers.PublicDisplaySource(history.PublicDisplayAdmission{
		ProtectedAdmission: history.ProtectedAdmission{
			Conversation: ref, Pin: pinned.idlePin, PolicyRevision: grant.policyRevision,
			InitialSequence: origin.Sequence, InitialID: origin.RequestID,
		},
		ActivePin: pinned.activePin, Reader: selected.executable,
		Config: launch.Native.ConfigPath, ConfigSHA256: launch.Native.ConfigDigest, AuthDir: authDirectory,
		AuthDirectory:      ownerlaunch.JournalFileID{Device: pinned.authDirectory.Device, Inode: pinned.authDirectory.Inode},
		AuthRevisionSHA256: selected.witness.AuthRevisionSHA256, InputSHA256: inputSHA,
	})
	if err != nil {
		closeStore()
		return snajpagentOpenedPublicHistory{}, err
	}
	// A cursor for ungrouped public rows cannot select a strict turn page,
	// even though both sources serve the same protected conversation scope.
	publicKey := snajpagentPublicHistoryCursorKey(s.snajpagentHistory.key, selected)
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: status, Watermark: pinned.bound},
		wrap(snajpagentPublicHistorySource{Source: source, store: store, inputs: inputs,
			initialSequence: origin.Sequence, lead: lead, recovered: recovery.proofs}), publicKey)
	if err != nil {
		closeStore()
		return snajpagentOpenedPublicHistory{}, err
	}
	files, err := sampleSnajpagentPublicHistoryFiles(launch.Native.ConfigPath, gatewayPath, authDirectory, pinned.authDirectory)
	if err != nil {
		closeStore()
		return snajpagentOpenedPublicHistory{}, err
	}
	display := snajpagentOpenedPublicHistory{reader: reader, files: files, close: closeStore}
	if len(recovery.proofs) != 0 {
		display.checkInputs = func(ctx context.Context) error {
			installed := s.config.SnajpagentNew
			if installed == nil || installed.CheckOperator == nil || installed.CheckOperator(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			for claim, proof := range recovery.proofs {
				row, err := store.Claimed(ctx, claim)
				if err != nil || !proof.matches(row) {
					return sessionlaunch.ErrHeld
				}
			}
			return ctx.Err()
		}
	}
	return display, nil
}

func (s *Server) verifySnajpagentPublicStartup(ctx context.Context, grant *snajpagentHistoryGrant,
	lead *snajpagentHistoryLead, pinned snajpagentPinnedHistory, selected snajpagentPublicHistoryReader,
) error {
	// Publishing the reader remembers its exact proved startup. Each later
	// read still checks the named witness and verifies its own journal cut.
	if prior := grant.publicReader.Load(); prior != nil && *prior == selected {
		return ctx.Err()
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
	claim       inputdelivery.ManagedClaim
	predecessor inputdelivery.ManagedFrontier
	textSHA256  string
	steerTurn   string
}

type snajpagentPublicRecoveredSteer struct {
	original inputdelivery.ManagedAttempt
	observed inputdelivery.ManagedInputProof
}

func (proof snajpagentPublicRecoveredSteer) matches(row inputdelivery.ManagedAttempt) bool {
	if reflect.DeepEqual(row, proof.original) {
		return true
	}
	if proof.observed.State != inputdelivery.ManagedProofAccepted || !reflect.DeepEqual(row.InputProof, proof.observed) {
		return false
	}
	row.InputProof = proof.original.InputProof
	return reflect.DeepEqual(row, proof.original)
}

type snajpagentPublicSteerRecovery struct {
	lookup func(context.Context, inputdelivery.ManagedAttempt, snajpagentComposerDetail) (snajpagentComposerReceipt, error)
	proofs map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredSteer
}

type snajpagentPublicHistorySource struct {
	history.Source
	store           *inputdelivery.ManagedStore
	inputs          map[uint64]snajpagentPublicInput
	initialSequence uint64
	lead            *snajpagentHistoryLead
	recovered       map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredSteer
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
		if seq == s.initialSequence && row.ID == eventPrefix+"input_received" {
			continue
		}
		input, ok := s.inputs[seq]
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
		if input.steerTurn != "" {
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
	store *inputdelivery.ManagedStore, recovery *snajpagentPublicSteerRecovery,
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
	inScope := func(row inputdelivery.ManagedAttempt) bool {
		return row.Key.Member == ref.Member && row.Key.Conversation == ref.Incarnation && row.InputIssued &&
			row.Intent.Frontier.Sequence < bound.Sequence
	}
	err = store.ReadDirect(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !inScope(row) {
			return true
		}
		input, seq, err := snajpagentPublicDirectInput(lead, row)
		if errors.Is(err, errSnajpagentPublicHistoryDelivery) {
			outsideCoverage = true
			return seq == 0 || seq > sequence && seq <= bound.Sequence
		}
		if err != nil {
			return false
		}
		if seq == 0 {
			return true
		}
		if _, duplicate := inputs[seq]; duplicate || seq <= sequence || seq > bound.Sequence {
			return false
		}
		inputs[seq] = input
		return true
	})
	if err != nil {
		return nil, "", err
	}
	type pendingSteer struct {
		row    inputdelivery.ManagedAttempt
		detail snajpagentComposerDetail
	}
	var pending []pendingSteer
	if err := store.ReadComposer(ctx, ref.Session, func(row inputdelivery.ManagedAttempt) bool {
		if !inScope(row) || row.InputProof.State == inputdelivery.ManagedProofRefused {
			return true
		}
		if row.Intent.ComposerAction == inputdelivery.ComposerSteer {
			if recovery != nil && row.InputProof.State == inputdelivery.ManagedProofPending {
				// Bound the extra reads independently of journal and delivery-store size.
				if len(pending) == 8 {
					return false
				}
				_, detail, err := snajpagentPublicSteerIntent(lead, row)
				if err != nil || !snajpagentPublicSteerProof(row.InputProof) {
					return false
				}
				pending = append(pending, pendingSteer{row, detail})
				return true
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
		owner := lead.custody.Owner
		if row.Claim == nil || row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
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
	if len(pending) != 0 {
		// The indexed scan is closed before any native receipt lookup.
		wait, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		recovery.proofs = make(map[inputdelivery.ManagedClaim]snajpagentPublicRecoveredSteer, len(pending))
		for _, attempt := range pending {
			row := attempt.row
			got, err := recovery.lookup(wait, row, attempt.detail)
			if err != nil {
				return nil, "", err
			}
			observed, err := snajpagentComposerProof(row, got)
			_, publish, compareErr := snajpagentComposerCompare(row.InputProof, observed)
			if err != nil || compareErr != nil || !publish {
				return nil, "", sessionlaunch.ErrHeld
			}
			recovery.proofs[*row.Claim] = snajpagentPublicRecoveredSteer{row, observed}
			if observed.State == inputdelivery.ManagedProofPending {
				continue
			}
			row.InputProof = observed
			input, err := snajpagentPublicSteerInput(lead, row)
			seq := observed.Sequence
			if _, duplicate := inputs[seq]; err != nil || duplicate || seq <= sequence {
				return nil, "", sessionlaunch.ErrHeld
			}
			if seq <= bound.Sequence {
				inputs[seq] = input
			}
		}
	}
	return inputs, snajpagentPublicInputDigest(sequence, initial.WireSHA256, inputs), nil
}

func snajpagentPublicDirectInput(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (snajpagentPublicInput, uint64, error) {
	var zero snajpagentPublicInput
	ref, owner := lead.audience.handle.Conversation, lead.custody.Owner
	var detail snajpagentDirectIntentDetail
	if row.Claim == nil || !row.InputIssued || row.Key.Kind != inputdelivery.ManagedDirect ||
		row.Claim.SessionID != owner.SessionID || row.Claim.InstanceID != owner.InstanceID ||
		json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.PlanContext != "" ||
		detail.Files == nil && detail.ProtectedDirectRevision != "" {
		return zero, 0, sessionlaunch.ErrHeld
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
		return zero, 0, sessionlaunch.ErrHeld
	}
	var guard []string
	if detail.ProtectedDirectRevision != "" {
		guard = append(guard, detail.ProtectedDirectRevision)
	}
	request, err := delivery.directRequest(row, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}, guard...)
	if err != nil {
		return zero, 0, err
	}
	receipt, err := snajpagentSavedDirectReceipt(row.InputProof, request)
	if err != nil || receipt.Status == sessionview.Committed && !receipt.ScopedFor(request) {
		return zero, 0, sessionlaunch.ErrHeld
	}
	if receipt.Status != sessionview.Rejected && detail.Files != nil {
		return zero, receipt.Sequence, errSnajpagentPublicHistoryDelivery
	}
	if receipt.Status != sessionview.Committed {
		// The witness includes accepted inputs only. An unproved commit cannot
		// match the native digest and cannot disclose a caption or response.
		return zero, 0, nil
	}
	return snajpagentPublicInput{claim: *row.Claim, predecessor: row.Intent.Frontier,
		textSHA256: inputdelivery.ManagedTextSHA256(row.Intent.Wire)}, receipt.Sequence, nil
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

func snajpagentPublicSteerIntent(lead *snajpagentHistoryLead, row inputdelivery.ManagedAttempt) (snajpagentPublicInput, snajpagentComposerDetail, error) {
	var zero snajpagentPublicInput
	ref, owner := lead.audience.handle.Conversation, lead.custody.Owner
	intent, claim := row.Intent, row.Claim
	var detail snajpagentComposerDetail
	if row.Key.Kind != inputdelivery.ManagedComposer || row.Key.Session != ref.Session ||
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
	recorded, request := detail.Settings, lead.receipt.Request
	if !recorded.valid() || recorded.NativeDirect || recorded.PrimaryDaybreak ||
		recorded.ConfigDigest != lead.custody.Spec.Worker.ConfigDigest ||
		recorded.Provider != string(request.Profile) || recorded.HostProvider != request.HostProvider ||
		recorded.Model != request.Model || recorded.Effort != request.Effort {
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
		} else {
			fmt.Fprintf(digest, "%d:%d:%s:%s\n", seq, input.predecessor.End, input.predecessor.SHA256, input.textSHA256)
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}
