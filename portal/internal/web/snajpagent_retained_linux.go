package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// SnajpagentReceiptScope selects a single known slug. The caller authorizes
// the registered name, canonical workspace and trusted state root.
type SnajpagentReceiptScope struct {
	WorkspaceName string
	Workspace     string
	UserStateRoot string
	Slug          string
}

type SnajpagentReceiptAdmission struct {
	DeletionHistorySHA256 string
	ExpectedReceiptID     string // optional exact accepted receipt
	ExpectedReceiptSHA256 string // optional digest of original file bytes
}

// SnajpagentReceiptAdmit rechecks the caller's own locks and current read
// authority, including sensitivity and removal history, for this exact scope.
type SnajpagentReceiptAdmit func(context.Context, SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error)

// ReceiptFacts identifies an accepted reservation. Ready, input and liveness
// require independent evidence.
type ReceiptFacts struct {
	Creation              sessionlaunch.CreationRef
	DeletionHistorySHA256 string
	Sensitive             bool
	ReceiptSHA256         string
}

var (
	ErrSnajpagentReceiptAbsent = errors.New("snajpagent receipt slot is absent")
	ErrSnajpagentReceiptHeld   = errors.New("snajpagent receipt read held")
)

// SnajpagentReceiptHold classifies a held read without exposing decoder,
// filesystem or caller admission details.
type SnajpagentReceiptHold string

const (
	SnajpagentReceiptScopeHeld     SnajpagentReceiptHold = "scope"
	SnajpagentReceiptAdmissionHeld SnajpagentReceiptHold = "admission"
	SnajpagentReceiptStoreHeld     SnajpagentReceiptHold = "store"
	SnajpagentReceiptFormatHeld    SnajpagentReceiptHold = "format"
	SnajpagentReceiptClaimHeld     SnajpagentReceiptHold = "claim"
)

func (h SnajpagentReceiptHold) Error() string {
	return ErrSnajpagentReceiptHeld.Error() + " (" + string(h) + ")"
}
func (h SnajpagentReceiptHold) Unwrap() error { return ErrSnajpagentReceiptHeld }

// ReadSnajpagentReceipt reads the original bytes at one owned slot with fresh
// admission on both sides of the read. The caller keeps its locks through use.
// Absence is limited to this slot and does not establish lifecycle absence.
func ReadSnajpagentReceipt(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (ReceiptFacts, error) {
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return ReceiptFacts{}, err
	}
	defer retained.directory.Close()
	if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission); err != nil {
		return ReceiptFacts{}, err
	}
	return retained.facts, nil
}

// OpenSnajpagentReadyLead reopens the original ready lead and committed input
// evidence. The caller retains its admitted locks through use and separately
// proves any current owner, installation or terminal authority.
func OpenSnajpagentReadyLead(ctx context.Context, scope SnajpagentReceiptScope, expectedBinding session.BackendBinding, admit SnajpagentReceiptAdmit) (sessionlaunch.LeadCustody, error) {
	return openSnajpagentReadyLead(ctx, scope, expectedBinding, admit, false)
}

// OpenSnajpagentAttachLead shares the sole ready reader. The installed CLI
// supplies the matching package capability before opening Fork or plan.
func OpenSnajpagentAttachLead(ctx context.Context, scope SnajpagentReceiptScope, binding session.BackendBinding,
	admit SnajpagentReceiptAdmit, qualified bool,
) (sessionlaunch.LeadCustody, error) {
	return openSnajpagentLeadCustody(ctx, scope, binding, func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if selected != scope || admit == nil || requireNoSnajpagentUpdate(scope) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		return admit(ctx, selected)
	}, false, nil, func(receipt snajpagentCreationReceipt) bool {
		return receipt.Schema == snajpagentNewReceiptSchema || qualified
	})
}

func openSnajpagentReadyLead(ctx context.Context, scope SnajpagentReceiptScope, expectedBinding session.BackendBinding,
	admit SnajpagentReceiptAdmit, original bool,
) (sessionlaunch.LeadCustody, error) {
	return openSnajpagentLeadCustody(ctx, scope, expectedBinding, admit, original, nil, nil)
}

// OpenSnajpagentTeamLead joins the original receipt and initial input to an
// independently admitted Team binding. Callers hold those guards through use.
func OpenSnajpagentTeamLead(ctx context.Context, scope SnajpagentReceiptScope, binding session.BackendBinding,
	admit SnajpagentReceiptAdmit, verify sessionlaunch.TeamBindingRead,
) (sessionlaunch.LeadCustody, error) {
	if verify == nil {
		return sessionlaunch.LeadCustody{}, sessionlaunch.ErrHeld
	}
	return openSnajpagentLeadCustody(ctx, scope, binding, admit, false, verify, nil)
}

func openSnajpagentLeadCustody(ctx context.Context, scope SnajpagentReceiptScope, expectedBinding session.BackendBinding,
	admit SnajpagentReceiptAdmit, original bool, verifyTeam sessionlaunch.TeamBindingRead,
	qualifies func(snajpagentCreationReceipt) bool,
) (sessionlaunch.LeadCustody, error) {
	return openSnajpagentLeadCustodyForStartup(ctx, scope, expectedBinding, admit, original, verifyTeam, qualifies, snajpagentForkPeerStartup{})
}

func openSnajpagentLeadCustodyForStartup(ctx context.Context, scope SnajpagentReceiptScope, expectedBinding session.BackendBinding,
	admit SnajpagentReceiptAdmit, original bool, verifyTeam sessionlaunch.TeamBindingRead,
	qualifies func(snajpagentCreationReceipt) bool, startup snajpagentForkPeerStartup,
) (sessionlaunch.LeadCustody, error) {
	custody, _, err := openSnajpagentLeadCustodyWithResume(ctx, scope, expectedBinding, admit, original, verifyTeam, qualifies, startup, nil)
	return custody, err
}

func openSnajpagentLeadCustodyWithResume(ctx context.Context, scope SnajpagentReceiptScope, expectedBinding session.BackendBinding,
	admit SnajpagentReceiptAdmit, original bool, verifyTeam sessionlaunch.TeamBindingRead,
	qualifies func(snajpagentCreationReceipt) bool, startup snajpagentForkPeerStartup, release SnajpagentReleasedRecoveryCheck,
) (sessionlaunch.LeadCustody, *sessionlaunch.ManagedResumeRecord, error) {
	var zero sessionlaunch.LeadCustody
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	defer retained.directory.Close()

	if qualifies != nil && !qualifies(retained.receipt) {
		return zero, nil, sessionlaunch.ErrHeld
	}
	forkStartup := false
	if fork := retained.receipt.Request.WholeFork; fork != nil {
		if !matchesWholeForkBinding(fork, expectedBinding, false) {
			forkStartup = !original && verifyTeam != nil && startup.matches(retained.receipt, expectedBinding)
			if !forkStartup {
				return zero, nil, sessionlaunch.ErrHeld
			}
		}
		if verifyTeam == nil && retained.receipt.Request.Team != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
	}
	if expectedBinding.Revision < 3 || (verifyTeam == nil && expectedBinding.Revision != 3) || expectedBinding.State != "ready" {
		return zero, nil, sessionlaunch.ErrHeld
	}
	tracking, err := session.FindSnajpagentTracking(scope.Workspace, scope.Slug)
	if err != nil || !matchesSnajpagentTracking(tracking, retained.receipt, "ready") ||
		tracking.ArchiveOperationID != "" || !matchesRetainedSnajpagentPrivacy(scope, retained.facts.Sensitive) {
		return zero, nil, sessionlaunch.ErrHeld
	}

	controller := snajpagentContinuityController(scope)
	if release != nil && verifyTeam != nil && !original {
		bindSnajpagentReleasedRecovery(&controller, scope, retained.facts.ReceiptSHA256, func(ctx context.Context) error {
			return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
		}, release)
	}
	open := controller.OpenLead
	inputBinding := expectedBinding
	var completed *sessionlaunch.ManagedResumeRecord
	if verifyTeam != nil {
		open = func(ctx context.Context, accepted sessionlaunch.CreationRef, current session.BackendBinding, admit sessionlaunch.ReadAdmission) (sessionlaunch.LeadCustody, error) {
			verify := func(ctx context.Context, original, full session.BackendBinding) error {
				inputBinding = original
				return verifyTeam(ctx, original, full)
			}
			if original {
				return controller.OpenOriginalTeamLead(ctx, accepted, current, admit, verify)
			}
			custody, arm, err := controller.OpenTeamLeadWithResume(ctx, accepted, current, admit, verify)
			completed = arm
			return custody, err
		}
	} else if original {
		open = controller.OpenOriginalLead
	}
	custody, err := open(ctx, retained.facts.Creation, expectedBinding, func(ctx context.Context, _ sessionlaunch.CreationRef) error {
		return recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission)
	})
	worker := custody.Spec.Worker
	validWorker := worker.Action == supervisor.WorkerStart && worker.Name == scope.Slug ||
		worker.Action == supervisor.WorkerResume && !worker.ManagedResume.IsZero() && custody.Spec.Descriptor.Slug == scope.Slug
	if err != nil || !validWorker || verifyTeam != nil && worker.ManagedNewV1 == "" {
		return zero, nil, sessionlaunch.ErrHeld
	}
	inputOwner := custody.Owner
	if worker.Action == supervisor.WorkerResume && retained.receipt.hasInitialInput() {
		// Initial input remains attached to New across every replacement.
		var ownerErr error
		inputOwner, ownerErr = controller.OriginalInputOwner(custody)
		if ownerErr != nil {
			return zero, nil, sessionlaunch.ErrHeld
		}
	}
	origin := custody
	if forkStartup {
		if custody.Phase != sessionlaunch.ForkProved || worker.Action != supervisor.WorkerStart || !worker.ValidForkRole() {
			return zero, nil, sessionlaunch.ErrHeld
		}
		// The controller has proved the original lead and run verifyTeam
		// against the full binding. The lead origin itself uses that r3 cut.
		origin.Binding = inputBinding
	}
	if verifySnajpagentLeadOrigin(retained.directory, snajpagentInitialInputName(retained.receipt), retained.receipt, origin, inputBinding, inputOwner) != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, retained.admission); err != nil {
		return zero, nil, sessionlaunch.ErrHeld
	}
	return custody, completed, nil
}

// Match the admitted origin to its immutable receipt and the exact issuance
// selector. An inherited pair has no submission file at that selector.
func verifySnajpagentLeadOrigin(directory *os.File, inputName string, receipt snajpagentCreationReceipt,
	lead sessionlaunch.LeadCustody, binding session.BackendBinding, originalOwner ownerlaunch.Owner,
) error {
	_, operation, err := lead.Origin()
	if err != nil || operation != receipt.operationID() || !matchesSnajpagentLeadCommitment(lead, receipt) {
		return sessionlaunch.ErrHeld
	}
	file, err := openRetainedSnajpagentFile(directory, inputName)
	if receipt.retainedForkSource() != "" {
		if file != nil {
			_ = file.Close()
		}
		if lead.Phase != sessionlaunch.ForkProved || !errors.Is(err, os.ErrNotExist) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if !receipt.hasInitialInput() || lead.Phase != sessionlaunch.InputProved || err != nil {
		if file != nil {
			_ = file.Close()
		}
		return sessionlaunch.ErrHeld
	}
	issuance, readErr := decodeSnajpagentInitialInput(file)
	closeErr := file.Close()
	progress := sessionlaunch.Progress{Phase: sessionlaunch.Ready, Binding: binding, Lead: originalOwner, Input: lead.Input}
	return errors.Join(readErr, closeErr, proveSnajpagentReadyInput(receipt, progress, issuance))
}

func verifySnajpagentLifecycleOrigin(scope SnajpagentReceiptScope, receipt snajpagentCreationReceipt,
	lead sessionlaunch.LeadCustody, binding session.BackendBinding,
) error {
	owner := lead.Owner
	if receipt.hasInitialInput() && lead.Spec.Worker.Action == supervisor.WorkerResume {
		controller := snajpagentContinuityController(scope)
		var err error
		owner, err = controller.OriginalInputOwner(lead)
		if err != nil {
			return err
		}
	}
	directory, err := openRetainedSnajpagentReceiptDirectory(scope)
	if err != nil {
		return err
	}
	err = verifySnajpagentLeadOrigin(directory, snajpagentInitialInputName(receipt), receipt, lead, binding, owner)
	return errors.Join(err, directory.Close())
}

func matchesSnajpagentLeadCommitment(custody sessionlaunch.LeadCustody, receipt snajpagentCreationReceipt) bool {
	if custody.Spec.Worker.GoalPolicyV1 != receipt.Snajpagent.GoalPolicyV1 ||
		custody.Spec.Worker.FixedPrimarySelection != receipt.Snajpagent.FixedPrimarySelection ||
		!receipt.Snajpagent.matchesProvider(custody.Spec.Worker) ||
		receipt.Snajpagent.NativeDirect && custody.Spec.Worker.AllowPrimarySelection ||
		receipt.Snajpagent.authBound() && custody.Spec.Worker.ConfigDigest != receipt.Snajpagent.ConfigDigest ||
		custody.Spec.Worker.IRCControl != (receipt.Snajpagent.IRCControlVersion != 0) ||
		!matchesSnajpagentNewTeamWorker(custody.Spec.Worker, receipt.Request.Team) {
		return false
	}
	commitment := custody.Spec.Worker.ManagedNewV1
	expected, err := receipt.managedCommitment()
	if receipt.Request.WholeFork != nil {
		return err == nil && commitment == expected && matchesWholeForkLead(receipt, custody)
	}
	if !custody.Spec.Worker.ForkRole.IsZero() {
		return false
	}
	if fork := receipt.Request.Fork; fork != nil {
		worker := custody.Spec.Worker
		return err == nil && commitment == expected &&
			(worker.Action == supervisor.WorkerStart && worker.Fork == fork.Seed ||
				worker.Action == supervisor.WorkerResume && worker.Fork.IsZero())
	}
	return err == nil && (commitment == expected ||
		!receipt.Snajpagent.GoalPolicyV1 && !receipt.Snajpagent.authBound() && commitment == "" && receipt.Request.InitialInput.PrivateInputSHA256 == "")
}

type admittedSnajpagentReceipt struct {
	directory *os.File
	admission SnajpagentReceiptAdmission
	receipt   snajpagentCreationReceipt
	facts     ReceiptFacts
}

func openAdmittedSnajpagentReceipt(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (admittedSnajpagentReceipt, error) {
	var zero admittedSnajpagentReceipt
	if !scope.valid() {
		return zero, SnajpagentReceiptScopeHeld
	}
	before, err := checkSnajpagentReceiptAdmission(ctx, scope, admit)
	if err != nil {
		return zero, err
	}
	directory, err := openRetainedSnajpagentReceiptDirectory(scope)
	if err != nil {
		return zero, SnajpagentReceiptStoreHeld
	}
	retained, err := readAdmittedSnajpagentReceipt(ctx, scope, admit, before, directory)
	if err != nil {
		directory.Close()
	}
	return retained, err
}

func readAdmittedSnajpagentReceipt(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit, before SnajpagentReceiptAdmission, directory *os.File) (admittedSnajpagentReceipt, error) {
	var zero admittedSnajpagentReceipt
	if ctx.Err() != nil {
		return zero, SnajpagentReceiptAdmissionHeld
	}

	receipt, raw, err := readSnajpagentCreationReceiptAt(directory, scope.WorkspaceName, scope.Workspace, scope.Slug)
	if errors.Is(err, errSnajpagentReceiptSlotMissing) {
		if before.ExpectedReceiptID != "" || before.ExpectedReceiptSHA256 != "" {
			return zero, SnajpagentReceiptClaimHeld
		}
		if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, before); err != nil {
			return zero, err
		}
		return zero, ErrSnajpagentReceiptAbsent
	}
	if err != nil {
		if raw != nil {
			return zero, SnajpagentReceiptFormatHeld
		}
		return zero, SnajpagentReceiptStoreHeld
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if receipt.DeletionHistorySHA256 != before.DeletionHistorySHA256 ||
		(before.ExpectedReceiptID != "" && before.ExpectedReceiptID != receipt.ReceiptID) ||
		(before.ExpectedReceiptSHA256 != "" && before.ExpectedReceiptSHA256 != digest) {
		return zero, SnajpagentReceiptClaimHeld
	}
	facts := ReceiptFacts{
		Creation:              retainedSnajpagentCreationRef(receipt),
		DeletionHistorySHA256: receipt.DeletionHistorySHA256,
		Sensitive:             receipt.Request.Sensitive,
		ReceiptSHA256:         digest,
	}
	return admittedSnajpagentReceipt{directory: directory, admission: before, receipt: receipt, facts: facts}, nil
}

func retainedSnajpagentCreationRef(receipt snajpagentCreationReceipt) sessionlaunch.CreationRef {
	ids := receipt.Snajpagent
	return sessionlaunch.CreationRef{
		Session:   agentbackend.SessionRef{Workspace: receipt.Workspace, Slug: receipt.Request.Slug, Incarnation: ids.SessionIncarnation},
		ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation,
		HostInstanceID: ids.HostInstanceID, HostRequestID: ids.HostRequestID,
		WorkerRequestID: ids.WorkerRequestID, ConfigDigest: ids.ConfigDigest, InitialOperationID: receipt.operationID(),
	}
}

func (scope SnajpagentReceiptScope) valid() bool {
	return snajpagentWorkspaceName.MatchString(scope.WorkspaceName) &&
		validCreationOpaqueID(scope.Workspace, 4096) && filepath.IsAbs(scope.Workspace) && filepath.Clean(scope.Workspace) == scope.Workspace &&
		validCreationOpaqueID(scope.UserStateRoot, 4096) && filepath.IsAbs(scope.UserStateRoot) &&
		filepath.Clean(scope.UserStateRoot) == scope.UserStateRoot && scope.UserStateRoot != "/" &&
		len(scope.Slug) <= 256 && session.ValidSlug(scope.Slug)
}

func checkSnajpagentReceiptAdmission(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (SnajpagentReceiptAdmission, error) {
	if admit == nil || ctx.Err() != nil {
		return SnajpagentReceiptAdmission{}, SnajpagentReceiptAdmissionHeld
	}
	proof, err := admit(ctx, scope)
	if err != nil || ctx.Err() != nil ||
		!messageDigestPattern.MatchString(proof.DeletionHistorySHA256) || strings.Trim(proof.DeletionHistorySHA256, "0") == "" ||
		(proof.ExpectedReceiptID != "" && !messageDigestPattern.MatchString(proof.ExpectedReceiptID)) ||
		(proof.ExpectedReceiptSHA256 != "" && !messageDigestPattern.MatchString(proof.ExpectedReceiptSHA256)) {
		return SnajpagentReceiptAdmission{}, SnajpagentReceiptAdmissionHeld
	}
	return proof, nil
}

func recheckSnajpagentReceiptAdmission(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit, before SnajpagentReceiptAdmission) error {
	after, err := checkSnajpagentReceiptAdmission(ctx, scope, admit)
	if err != nil || after != before {
		return SnajpagentReceiptAdmissionHeld
	}
	return nil
}

// Open each derived directory relative to the trusted configured root.
// Ancestors can be readable to others. Only the owner can change them.
func openRetainedSnajpagentReceiptDirectory(scope SnajpagentReceiptScope) (*os.File, error) {
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace))
	return openRetainedSnajpagentDirectory(scope.UserStateRoot, "portal", key, "creations")
}

func openRetainedSnajpagentDirectory(root string, names ...string) (*os.File, error) {
	directory, err := os.OpenFile(root, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		path := filepath.Join(directory.Name(), name)
		directory.Close()
		if err != nil {
			return nil, err
		}
		directory = os.NewFile(uintptr(fd), path)
		info, err := directory.Stat()
		if err != nil {
			directory.Close()
			return nil, err
		}
		stat, owned := info.Sys().(*syscall.Stat_t)
		if !owned || stat.Uid != uint32(os.Geteuid()) || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			directory.Close()
			return nil, SnajpagentReceiptStoreHeld
		}
	}
	return directory, nil
}

func openRetainedSnajpagentFile(directory *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// The Ruby tracking writer publishes this marker before sensitive tracking.
// Either a missing marker for sensitive tracking or a marker alongside a
// nonsensitive projection is contradictory evidence.
func matchesRetainedSnajpagentPrivacy(scope SnajpagentReceiptScope, sensitive bool) bool {
	return matchesRetainedSnajpagentPrivacyState(scope, sensitive, false)
}

func matchesRetainedSnajpagentArchivedPrivacy(scope SnajpagentReceiptScope, sensitive bool) bool {
	return matchesRetainedSnajpagentPrivacyState(scope, sensitive, true)
}

func matchesRetainedSnajpagentPrivacyState(scope SnajpagentReceiptScope, sensitive, archived bool) bool {
	const namespace = "sensitive-sessions"
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, namespace, scope.Workspace))
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, namespace, key)
	if err != nil {
		return !sensitive && errors.Is(err, os.ErrNotExist)
	}
	defer directory.Close()
	file, err := openRetainedSnajpagentFile(directory, scope.Slug+".json")
	if err != nil {
		return !sensitive && errors.Is(err, os.ErrNotExist)
	}
	defer file.Close()
	if !sensitive {
		return false
	}

	data, err := readSnajpagentPrivateRecord(file, 4096)
	if err != nil || !utf8.Valid(data) || rejectDuplicateCreationJSONKeys(data) != nil {
		return false
	}
	if _, err := snajpagentReceiptFields(data, []string{"schema", "workspace", "slug", "archived"}); err != nil {
		return false
	}
	var marker struct {
		Schema    int    `json:"schema"`
		Workspace string `json:"workspace"`
		Slug      string `json:"slug"`
		Archived  bool   `json:"archived"`
	}
	return json.Unmarshal(data, &marker) == nil && marker.Schema == 1 &&
		marker.Workspace == scope.Workspace && marker.Slug == scope.Slug && marker.Archived == archived
}
