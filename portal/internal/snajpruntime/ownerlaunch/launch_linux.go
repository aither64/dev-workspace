//go:build linux

// Package ownerlaunch starts native snajpagent owners inside an authorized
// supervisor's execution boundary.
package ownerlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

var (
	// ErrUncertain means the CLI started and may have changed native state.
	// Reconcile the original request and retain its dotdir before attempting launch again.
	ErrUncertain = errors.New("snajpagent owner launch outcome is uncertain")
	// ErrOccupied means the target already has a launch, session or writer.
	ErrOccupied = errors.New("snajpagent owner launch target is occupied")
)

// HostTool binds one inherited socket to its queued definition. Only the
// previously deployed Tasks writer needs the single legacy option.
type HostTool struct {
	File        *os.File
	Digest      string
	LegacyTasks bool
}

// Request contains supervisor-authorized paths and environment. Dotdir is the
// dedicated private worker store. AuthDirectory optionally selects the
// caller-authorized private workspace credential directory. A missing
// selector preserves native DOTDIR auth.
// Specify Name for a new worker or the full SessionID for a retained worker.
// WorkingDirectory sets HOME for the public CLI, which uses it as the initial
// tool root. Resume keeps the native recorded working root, whose binding the
// caller authorizes before launch. Environment replaces the ambient environment.
type Request struct {
	Executable       string
	WorkingDirectory string
	Dotdir           string
	ConfigPath       string
	AuthDirectory    string
	Environment      []string
	Name             string
	SessionID        string
	// ManagedNewV1 is the first-input commitment for an authorized fresh owner.
	// The native bootstrap checks ConfigDigest against the bytes it parses.
	ManagedNewV1 string
	ConfigDigest string
	Cgroup       string
	// ResumeCut binds a managed retained launch to its stopped journal and
	// original Submit. It is empty for fresh and ordinary retained launches.
	ResumeCut string
	// RecoveryOperation distinguishes a same-boot fresh-context replacement
	// from an ordinary Resume. RecoveryPredecessor is the original view ID.
	RecoveryOperation   string
	RecoveryPredecessor string
	// ReleasedRecoveryPredecessor is a transient launch authorization from
	// the verified later Cold or Revive arm. It identifies that arm's
	// immediate predecessor, which need not be the original B issuer.
	ReleasedRecoveryPredecessor string
	// UpdateOperationID is present only for a managed held update launch.
	UpdateOperationID string
	// AllowPrimarySelection opts the committed fresh managed owner into exact
	// idle selection.
	AllowPrimarySelection bool
	// FixedPrimarySelection limits typed selection to the Full lead primary profile.
	FixedPrimarySelection bool
	// GoalPolicyV1 identifies a qualified managed lead, independently of consent.
	GoalPolicyV1 bool
	// Fork is the exact inherited pair supplied to a fresh managed child on
	// sealed descriptor 4. Its canonical digest is ManagedNewV1.
	Fork ForkSeed
	// ForkRole and ForkRolePayload are the admitted v3 commitment and bytes.
	// Full workers receive those bytes on FD 6 after context and IRC control.
	ForkRole        ForkRoleRef
	ForkRolePayload []byte
	// Launch consumes these fresh-writer endpoints on every result. They
	// are never represented in a retained owner receipt.
	HostTools         []HostTool
	HostTool          *os.File
	HostToolSHA256    string
	HostContextSHA256 string
	IRCStartupPeer    bool
	// NativeTeamFallback binds validation to the accepted mixed v2 mode.
	// The native launcher uses the frozen INI and the existing arguments.
	NativeTeamFallback bool
	// NativeDirect and PrimaryDaybreak identify the frozen subscription
	// primary and its explicit access-program choice.
	NativeDirect    bool
	PrimaryDaybreak bool
	IRCControl      *os.File
}

// ForkWatermark is the closed source journal frontier inherited by a child.
type ForkWatermark struct {
	Sequence uint64 `json:"seq"`
	End      uint64 `json:"end"`
	SHA256   string `json:"sha256"`
}

// ForkSeed is the bounded private payload for one new gateway-only child.
// Version is fixed by the launcher and is not caller-controlled.
type ForkSeed struct {
	Child           string        `json:"child"`
	Source          string        `json:"source"`
	Watermark       ForkWatermark `json:"watermark"`
	Operation       string        `json:"operation"`
	User            string        `json:"user"`
	Assistant       string        `json:"assistant"`
	GoalSetRevision uint64        `json:"goal_set_revision,omitempty"`
	Goals           ForkGoals     `json:"goals,omitempty"`
}

func (s ForkSeed) IsZero() bool { return s == (ForkSeed{}) }

type forkPayload struct {
	Version uint8 `json:"version"`
	ForkSeed
}

const forkPayloadBytes = 512 * 1024

const ForkSeedLimit = forkPayloadBytes

func (s ForkSeed) payload() ([]byte, string, error) {
	if !nativeID(s.Child) || !nativeID(s.Source) || s.Child == s.Source || !nativeID(s.Operation) ||
		s.Watermark.Sequence == 0 || s.Watermark.End == 0 || !lowerHex(s.Watermark.SHA256, 64) ||
		s.User == "" || len(s.User) > 16*1024 || !utf8.ValidString(s.User) ||
		s.Assistant == "" || len(s.Assistant) > 16*1024 || !utf8.ValidString(s.Assistant) {
		return nil, "", errors.New("managed Fork requires an exact bounded inherited pair")
	}
	version := uint8(1)
	if s.Goals != "" {
		if !s.Goals.valid() || s.GoalSetRevision == 0 || s.GoalSetRevision > s.Watermark.Sequence {
			return nil, "", errors.New("managed Fork has an invalid goal directory")
		}
		version = 2
	} else if s.GoalSetRevision != 0 {
		return nil, "", errors.New("managed Fork has a goal revision without rows")
	}
	body, err := json.Marshal(forkPayload{Version: version, ForkSeed: s})
	if err != nil || len(body) > forkPayloadBytes {
		return nil, "", errors.New("managed Fork payload exceeds its bound")
	}
	digest := sha256.Sum256(body)
	return body, hex.EncodeToString(digest[:]), nil
}

// SHA256 returns the commitment placed on argv for this exact canonical FD4
// payload. Launch independently recomputes it before starting the frontend.
func (s ForkSeed) SHA256() (string, error) {
	_, digest, err := s.payload()
	return digest, err
}

// Owner identifies one live native incarnation. On ErrUncertain, only fields
// established before the failure are returned, starting with the exact ID.
// The caller retains Request to reconcile failures before an ID is available.
type Owner struct {
	SessionID  string
	InstanceID string
	PID        int32
	StartTicks uint64
	BootID     string
}

const (
	launchTimeout = 15 * time.Second
	probeInterval = 30 * time.Millisecond
)

// Launch opens the native frontend on a temporary PTY and waits for both private
// owner endpoints to identify the native child. Closing the frontend PTY
// releases its lease. The native owner keeps its own PTY and remains in the
// caller's cgroup. Launch reaps only the frontend it started.
func Launch(ctx context.Context, req Request) (Owner, error) {
	closePrivate := func() {
		for _, tool := range req.HostTools {
			if tool.File != nil {
				_ = tool.File.Close()
			}
		}
		req.HostTools = nil
		if req.HostTool != nil {
			_ = req.HostTool.Close()
			req.HostTool = nil
		}
		if req.IRCControl != nil {
			_ = req.IRCControl.Close()
			req.IRCControl = nil
		}
	}
	defer closePrivate()
	result := Owner{SessionID: req.SessionID}
	if err := req.validate(); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()

	dotdir, err := openPrivateDir(req.Dotdir)
	if err != nil {
		return result, fmt.Errorf("open snajpagent worker store: %w", err)
	}
	defer dotdir.Close()
	// Serialize the empty-store check through detachment across launch callers.
	// This flock is on the dotdir itself, separate from the native writer lock.
	if err := unix.Flock(int(dotdir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return result, ErrOccupied
		}
		return result, fmt.Errorf("lock snajpagent worker store: %w", err)
	}
	sessions := filepath.Join(req.Dotdir, "sessions")
	if err := preflight(sessions, req.SessionID); err != nil {
		return result, err
	}
	bootID, err := currentBootID()
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}

	command := req.command()
	var report net.Conn
	var child *os.File
	var forkFile *os.File
	if req.managed() {
		group, err := workerCgroup(int32(os.Getpid()))
		if err != nil {
			return result, err
		}
		if group != req.Cgroup {
			return result, errors.New("managed New caller is outside the admitted supervisor cgroup")
		}
		report, child, err = startupSocket()
		if err != nil {
			return result, err
		}
		defer report.Close()
		command.ExtraFiles, forkFile, err = req.managedFiles(child)
		if err == nil && len(req.HostTools) > 0 {
			// FD 3 is the startup receipt. Fork, report and IRC use FDs 4 through 6.
			for len(command.ExtraFiles) < 4 {
				command.ExtraFiles = append(command.ExtraFiles, nil)
			}
			for _, tool := range req.HostTools {
				command.ExtraFiles = append(command.ExtraFiles, tool.File)
			}
		}
		if err != nil {
			child.Close()
			return result, err
		}
	}
	if err := ctx.Err(); err != nil {
		if child != nil {
			child.Close()
		}
		if forkFile != nil {
			forkFile.Close()
		}
		return result, err
	}
	frontend, err := startFrontend(command)
	closePrivate()
	if child != nil {
		child.Close()
	}
	if forkFile != nil {
		forkFile.Close()
	}
	if err != nil {
		return result, fmt.Errorf("start snajpagent PTY frontend: %w", err)
	}
	defer frontend.close()
	uncertain := func(err error) (Owner, error) {
		if result.SessionID == "" {
			result.SessionID, _ = discoverSession(sessions)
		}
		return result, fmt.Errorf("%w: %w", ErrUncertain, err)
	}

	if report != nil {
		reported, err := readStartupReport(ctx, report)
		report.Close()
		if err != nil {
			return uncertain(err)
		}
		discovered, err := discoverSession(sessions)
		if err != nil {
			return uncertain(err)
		}
		if discovered != reported || !req.ForkRole.IsZero() && reported != req.ForkRole.Child {
			return uncertain(errors.New("native startup report does not match the sole new session"))
		}
		result.SessionID = discovered
	}

	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()
	for {
		if result.SessionID == "" {
			result.SessionID, err = discoverSession(sessions)
			if err != nil {
				return uncertain(err)
			}
		}
		if result.SessionID != "" {
			candidate, attached, err := observe(ctx, sessions, result.SessionID, bootID)
			if err == nil {
				if !attached || candidate.parentPID() != frontend.pid() {
					return uncertain(errors.New("native owner is not attached to the launched frontend"))
				}
				if err := candidate.verifyExecutable(req.Executable); err != nil {
					return uncertain(err)
				}
				result = candidate
				if report != nil {
					if err := verifyManagedNewPolicy(ctx, req, result, true); err != nil {
						return uncertain(err)
					}
					if result.parentPID() != frontend.pid() {
						return uncertain(errors.New("managed New frontend parent changed"))
					}
				}
				break
			}
			if !ownerStarting(err) {
				return uncertain(err)
			}
		}
		select {
		case <-frontend.done:
			return uncertain(frontend.startupError())
		case <-ctx.Done():
			return uncertain(ctx.Err())
		case <-ticker.C:
		}
	}

	frontend.detach()
	select {
	case <-frontend.done:
	case <-ctx.Done():
		return uncertain(ctx.Err())
	}
	for {
		observed, attached, err := observe(ctx, sessions, result.SessionID, result.BootID)
		if err == nil {
			if observed != result {
				return uncertain(errors.New("native owner changed during frontend detach"))
			}
			if !attached {
				if report != nil {
					if err := verifyManagedNewPolicy(ctx, req, result, false); err != nil {
						return uncertain(err)
					}
				}
				return result, nil
			}
		} else if !ownerStarting(err) {
			return uncertain(err)
		}
		select {
		case <-ctx.Done():
			return uncertain(ctx.Err())
		case <-ticker.C:
		}
	}
}

func verifyManagedNewPolicy(ctx context.Context, req Request, owner Owner, attached bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	client, recheck, err := ConnectView(ctx, req.Dotdir, req.Executable, owner, req.Cgroup)
	if err != nil {
		return err
	}
	defer client.Close()
	state, err := client.NextState(ctx)
	if err != nil {
		return err
	}
	if req.RecoveryOperation != "" || req.ReleasedRecoveryPredecessor != "" {
		role := "lead"
		if req.IRCStartupPeer {
			role = "startup"
		}
		parts := strings.Split(req.ResumeCut, ":")
		cut := sessionview.DirectWatermark{
			Sequence: parseResumeUint(parts[6]), End: parseResumeUint(parts[7]), SHA256: parts[8],
		}
		if req.ReleasedRecoveryPredecessor == "" {
			if err := state.VerifyInitialRecovery(req.RecoveryOperation, req.RecoveryPredecessor, req.ConfigDigest, role, cut); err != nil {
				return err
			}
		} else if recovery := state.ContextRecovery; recovery.Status != "held" ||
			recovery.ConfigSHA256 != req.ConfigDigest || recovery.Role != role || state.Active ||
			state.Sequence != cut.Sequence || state.End != cut.End || state.SHA256 != cut.SHA256 {
			return errors.New("released recovery Resume did not retain the exact held startup cut")
		}
	}
	if req.UpdateOperationID != "" {
		target := sessionview.UpdateResumeTarget{
			Owner: sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}, OperationID: req.UpdateOperationID,
			Cut: ResumeCutWatermark(req.ResumeCut),
		}
		if state.UpdateResume.Status != sessionview.UpdateResumeHeld || !state.UpdateResume.Matches(target) {
			return errors.New("native owner did not attest its exact held update cut")
		}
	}
	expected := sessionview.ManagedGoalPolicy{}
	if req.GoalPolicyV1 {
		expected = sessionview.ManagedGoalPolicy{Selectable: req.AllowPrimarySelection, Phase: sessionview.GoalPolicyActive}
		if req.ResumeCut != "" || !req.Fork.IsZero() || !req.ForkRole.IsZero() {
			expected.Phase = sessionview.GoalPolicyHeld
		}
	}
	if state.GoalPolicy != expected ||
		(!req.GoalPolicyV1 && (state.ManagedNewSelectV1 != req.AllowPrimarySelection ||
			state.ManagedNewOffV1 == req.AllowPrimarySelection)) {
		return errors.New("native owner did not attest effective managed New policy")
	}
	if req.NativeDirect && (state.Provider != string(providerconfig.Subscription) ||
		!MatchesManagedAuthDirectory(req.AuthDirectory, state.AuthDirectory)) {
		return errors.New("native owner did not attest the direct subscription launch")
	}
	current, err := terminalStatus(ctx, filepath.Join(req.Dotdir, "sessions", owner.SessionID), owner.PID)
	if err != nil {
		return err
	}
	if current != attached {
		return errors.New("native terminal attachment changed during managed New proof")
	}
	return recheck(ctx)
}

func ownerStarting(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ECONNREFUSED) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, unix.EAGAIN)
}

func (r Request) managed() bool { return r.ManagedNewV1 != "" || r.IRCStartupPeer }

func (r Request) validate() error {
	if r.UpdateOperationID != "" && (!nativeID(r.UpdateOperationID) || !r.managed() || r.SessionID == "" ||
		r.RecoveryOperation != "" || r.RecoveryPredecessor != "" || r.ReleasedRecoveryPredecessor != "" ||
		!ValidResumeCut(r.ResumeCut) || !r.Fork.IsZero() || !r.ForkRole.IsZero()) {
		return errors.New("held update requires a managed stopped cut and operation")
	}
	for _, tool := range r.HostTools {
		if !r.managed() || tool.File == nil || !lowerHex(tool.Digest, 64) || tool.LegacyTasks && len(r.HostTools) != 1 {
			return errors.New("invalid managed host tool channel")
		}
	}
	roleFork := !r.ForkRole.IsZero()
	if roleFork {
		seed, err := VerifyForkRoleSeed(r.ForkRolePayload, r.ForkRole)
		peer := r.ForkRole.Address != "lead"
		soloDirectIRC := r.NativeDirect && !r.NativeTeamFallback && !peer && r.HostContextSHA256 == "" && r.HostTool == nil
		if err != nil || !r.Fork.IsZero() || r.SessionID != "" || r.ResumeCut != "" || r.AllowPrimarySelection ||
			peer != r.IRCStartupPeer || !peer && r.ManagedNewV1 != r.ForkRole.SHA256 ||
			r.HostToolSHA256 != "" || !soloDirectIRC && (r.HostContextSHA256 != "") != (r.IRCControl != nil) ||
			seed.Goals != "" && !r.GoalPolicyV1 {
			return errors.New("managed role Fork requires the exact fresh owner and private seed")
		}
	} else if len(r.ForkRolePayload) != 0 {
		return errors.New("managed role Fork payload requires an accepted reference")
	}
	if r.FixedPrimarySelection && (!r.managed() || r.HostContextSHA256 == "" || r.IRCStartupPeer ||
		r.AllowPrimarySelection || !r.Fork.IsZero() || !(r.NativeTeamFallback || r.NativeDirect)) {
		return errors.New("private Team channels require an exact managed owner")
	}
	if (r.PrimaryDaybreak && !r.NativeDirect) ||
		(r.NativeDirect && (!r.managed() || r.NativeTeamFallback || r.AllowPrimarySelection || r.HostToolSHA256 != "" || !r.Fork.IsZero())) {
		return errors.New("direct subscription requires an exact fixed managed owner")
	}
	if (r.HostTool == nil) != (r.HostToolSHA256 == "" && r.HostContextSHA256 == "") ||
		(r.HostToolSHA256 != "" && (!lowerHex(r.HostToolSHA256, 64) || r.AllowPrimarySelection)) ||
		(r.HostContextSHA256 != "" && (!lowerHex(r.HostContextSHA256, 64) || r.HostToolSHA256 != "" || r.IRCControl == nil || r.AllowPrimarySelection)) ||
		(r.IRCStartupPeer && (r.HostContextSHA256 == "" || r.ManagedNewV1 != "" || r.GoalPolicyV1)) ||
		(r.NativeTeamFallback && r.HostContextSHA256 == "") ||
		((r.HostTool != nil || r.IRCControl != nil) &&
			(!r.managed() || !r.Fork.IsZero())) ||
		(r.HostTool != nil && r.IRCControl != nil && r.HostTool.Fd() == r.IRCControl.Fd()) {
		return errors.New("private Team channels require an exact managed owner")
	}
	if r.RecoveryOperation != "" || r.RecoveryPredecessor != "" {
		if !r.managed() || !nativeID(r.RecoveryOperation) || !nativeID(r.RecoveryPredecessor) ||
			r.SessionID == "" || !r.Fork.IsZero() || !r.ForkRole.IsZero() ||
			!ValidResumeCut(r.ResumeCut) || r.HostContextSHA256 == "" || r.IRCControl == nil {
			return errors.New("managed context recovery requires the exact original Full owner and cut")
		}
	}
	if r.ReleasedRecoveryPredecessor != "" {
		if !nativeID(r.ReleasedRecoveryPredecessor) || r.SessionID == "" || !ValidResumeCut(r.ResumeCut) ||
			r.RecoveryOperation != "" || r.RecoveryPredecessor != "" || !r.Fork.IsZero() || !r.ForkRole.IsZero() ||
			r.NativeDirect || !r.NativeTeamFallback || !r.IRCStartupPeer && !r.FixedPrimarySelection ||
			r.HostContextSHA256 == "" || r.IRCControl == nil {
			return errors.New("released recovery Resume requires an exact retained Full owner and cut")
		}
	}
	if r.managed() {
		if r.AuthDirectory == "" || (!r.IRCStartupPeer && !lowerHex(r.ManagedNewV1, 64)) ||
			!lowerHex(r.ConfigDigest, 64) || r.Cgroup == "/" || !filepath.IsAbs(r.Cgroup) || filepath.Clean(r.Cgroup) != r.Cgroup {
			return errors.New("managed New requires exact auth, config, commitment and cgroup")
		}
		if r.Fork != (ForkSeed{}) {
			_, digest, err := r.Fork.payload()
			if err != nil || digest != r.ManagedNewV1 || r.SessionID != "" || r.ResumeCut != "" ||
				r.AllowPrimarySelection || r.Fork.Goals != "" && !r.GoalPolicyV1 {
				return errors.New("managed Fork requires its exact fresh gateway payload")
			}
		} else if r.SessionID == "" {
			if r.ResumeCut != "" {
				return errors.New("fresh managed New cannot carry a resume cut")
			}
		} else if !ValidResumeCut(r.ResumeCut) || r.IRCStartupPeer != IsPeerResumeCut(r.ResumeCut) ||
			r.NativeDirect && r.HostContextSHA256 == "" && !ResumeCutHasAuthRevision(r.ResumeCut) ||
			r.HostContextSHA256 != "" && !MatchesNativeTeamResumeCut(r.ResumeCut, r.HostContextSHA256, r.IRCStartupPeer, r.NativeTeamFallback || r.NativeDirect) {
			return errors.New("managed resume requires an exact stopped cut")
		}
	} else if r.ConfigDigest != "" || r.Cgroup != "" || r.ResumeCut != "" || r.AllowPrimarySelection ||
		r.GoalPolicyV1 || !r.Fork.IsZero() {
		return errors.New("managed New launch fields require an input commitment")
	}
	paths := []string{r.Executable, r.WorkingDirectory, r.Dotdir, r.ConfigPath}
	if r.AuthDirectory != "" {
		paths = append(paths, r.AuthDirectory)
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return errors.New("snajpagent launch paths must be clean and absolute")
		}
	}
	if r.SessionID != "" {
		if r.Name != "" || !nativeID(r.SessionID) {
			return errors.New("snajpagent resume requires an exact native session ID")
		}
	} else if r.Name == "" || len(r.Name) > 16384 || !utf8.ValidString(r.Name) || strings.ContainsFunc(r.Name, unicode.IsControl) {
		return errors.New("snajpagent start requires a valid native session name")
	}
	return nil
}

func (r Request) command() *exec.Cmd {
	args := []string{"--dotdir", r.Dotdir, "--config", r.ConfigPath}
	if r.AuthDirectory != "" {
		args = append(args, "--auth-dir", r.AuthDirectory)
	}
	if r.RecoveryOperation != "" {
		args = append(args, "--recover-context-v1", r.SessionID)
	} else if r.SessionID == "" {
		args = append(args, "--name", r.Name)
	} else {
		args = append(args, "--resume", r.SessionID)
	}
	if r.managed() {
		args = append([]string{"--internal-managed-new-v1"}, args...)
		args = append(args, "--config-sha256", r.ConfigDigest)
		if r.RecoveryOperation != "" {
			args = append(args, "--recovery-cut", r.ResumeCut, "--recovery-operation",
				r.RecoveryOperation, "--recovery-predecessor", r.RecoveryPredecessor)
		} else if r.Fork != (ForkSeed{}) {
			args = append(args, "--fork-sha256", r.ManagedNewV1)
		} else if !r.ForkRole.IsZero() {
			args = append(args, "--fork-sha256", r.ForkRole.SHA256, "--fork-address", r.ForkRole.Address)
		} else if r.ResumeCut == "" && r.IRCStartupPeer {
			args = append(args, "--peer")
		} else if r.ResumeCut == "" {
			args = append(args, "--initial-sha256", r.ManagedNewV1)
		} else {
			args = append(args, "--resume-cut", r.ResumeCut)
			if r.ReleasedRecoveryPredecessor != "" {
				args = append(args, "--released-recovery-v1", r.ReleasedRecoveryPredecessor)
			}
			if r.UpdateOperationID != "" {
				args = append(args, "--update-resume", r.UpdateOperationID)
			}
		}
		if r.AllowPrimarySelection {
			args = append(args, "--allow-primary-selection")
		} else if r.FixedPrimarySelection {
			args = append(args, "--allow-fixed-primary-selection")
		}
		if r.GoalPolicyV1 {
			args = append(args, "--goal-policy-v1")
		}
		if r.HostContextSHA256 != "" {
			args = append(args, "--host-context-v1", r.HostContextSHA256, "--irc-control-v2")
		} else {
			if r.HostTool != nil {
				args = append(args, "--host-tool-v1", r.HostToolSHA256)
			}
			if r.IRCControl != nil {
				args = append(args, "--irc-control-v1")
			}
		}
	}
	for _, tool := range r.HostTools {
		flag := "--host-tool-v2"
		if tool.LegacyTasks {
			flag = "--host-tasks-v1"
		}
		args = append(args, flag, tool.Digest)
	}
	cmd := exec.Command(r.Executable, args...)
	cmd.Dir = r.WorkingDirectory
	cmd.Env = append(append([]string{}, r.Environment...), "HOME="+r.WorkingDirectory, "TERM=xterm-256color")
	return cmd
}

func (r Request) managedFiles(ready *os.File) ([]*os.File, *os.File, error) {
	files := []*os.File{ready} // FD 3.
	if !r.Fork.IsZero() {
		seed, err := forkPayloadFile(r.Fork)
		if err != nil {
			return nil, nil, err
		}
		return append(files, seed), seed, nil // Legacy FD 4.
	}
	if r.HostTool != nil || r.IRCControl != nil {
		files = append(files, r.HostTool) // FD 4, reserved if absent.
	}
	if r.IRCControl != nil {
		files = append(files, r.IRCControl) // FD 5.
	}
	if !r.ForkRole.IsZero() {
		seed, err := sealForkPayload(r.ForkRolePayload)
		if err != nil {
			return nil, nil, err
		}
		return append(files, seed), seed, nil // FD 6 with IRC control, otherwise FD 4.
	}
	return files, nil, nil
}

func forkPayloadFile(seed ForkSeed) (*os.File, error) {
	body, _, err := seed.payload()
	if err != nil {
		return nil, err
	}
	return sealForkPayload(body)
}

func sealForkPayload(body []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate("snajpagent-fork", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, fmt.Errorf("create managed Fork payload: %w", err)
	}
	file := os.NewFile(uintptr(fd), "snajpagent Fork payload")
	failed := true
	defer func() {
		if failed {
			file.Close()
		}
	}()
	if n, err := file.Write(body); err != nil {
		return nil, fmt.Errorf("write managed Fork payload: %w", err)
	} else if n != len(body) {
		return nil, fmt.Errorf("write managed Fork payload: %w", io.ErrShortWrite)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind managed Fork payload: %w", err)
	}
	seals := unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, seals); err != nil {
		return nil, fmt.Errorf("seal managed Fork payload: %w", err)
	}
	failed = false
	return file, nil
}

// ValidResumeCut validates the exact private managed-resume handoff. It does
// not open any of the named files or grant a launch.
func ValidResumeCut(value string) bool {
	parts := strings.Split(value, ":")
	peer := IsPeerResumeCut(value)
	if len(parts) != 11 && len(parts) != 12 && !peer || !lowerHex(parts[8], 64) || (!peer && !nativeID(parts[10])) {
		return false
	}
	values := make([]uint64, 8)
	for i, part := range parts[:8] {
		if part == "" || len(part) > 20 || part != strconv.FormatUint(parseResumeUint(part), 10) {
			return false
		}
		values[i] = parseResumeUint(part)
		if values[i] == 0 {
			return false
		}
	}
	if values[0] == values[2] && values[1] == values[3] ||
		values[0] == values[4] && values[1] == values[5] ||
		values[2] == values[4] && values[3] == values[5] {
		return false
	}
	if peer {
		end := parseResumeUint(parts[10])
		return parts[10] == strconv.FormatUint(end, 10) && end > 0 && end <= values[7] &&
			lowerHex(parts[11], 64) && lowerHex(parts[12], 64) && (len(parts) == 13 || validAuthRevision(parts[13]))
	}
	initial := parseResumeUint(parts[9])
	return initial > 0 && parts[9] == strconv.FormatUint(initial, 10) && initial < values[6] &&
		(len(parts) == 11 || validAuthRevision(parts[11]))
}

// ResumeCutSequence returns the sealed journal sequence, or zero for an
// invalid cut. The caller must bind the cut to the admitted writer.
func ResumeCutSequence(cut string) uint64 {
	return ResumeCutWatermark(cut).Sequence
}

// ResumeCutWatermark returns the sealed journal head, or zero for an invalid
// cut. The caller must bind the cut to the admitted writer.
func ResumeCutWatermark(cut string) sessionview.DirectWatermark {
	if !ValidResumeCut(cut) {
		return sessionview.DirectWatermark{}
	}
	parts := strings.Split(cut, ":")
	return sessionview.DirectWatermark{
		Sequence: parseResumeUint(parts[6]), End: parseResumeUint(parts[7]), SHA256: parts[8],
	}
}

// IsPeerResumeCut identifies the typed origin arm before full validation.
func IsPeerResumeCut(value string) bool {
	parts := strings.Split(value, ":")
	return (len(parts) == 13 || len(parts) == 14) && parts[9] == "peer"
}

// MatchesNativeTeamResumeCut checks a validated cut against the already
// admitted mode and context. Mixed fallback and direct launches bind auth.
func MatchesNativeTeamResumeCut(cut, contextSHA256 string, peer, enrolled bool) bool {
	if !ValidResumeCut(cut) || !lowerHex(contextSHA256, 64) || peer != IsPeerResumeCut(cut) {
		return false
	}
	parts := strings.Split(cut, ":")
	if peer {
		return parts[12] == contextSHA256 && (len(parts) == 14) == enrolled
	}
	return (len(parts) == 12) == enrolled
}

// ResumeCutHasAuthRevision checks the credential suffix of a validated cut.
func ResumeCutHasAuthRevision(cut string) bool {
	i := strings.LastIndexByte(cut, ':')
	return i >= 0 && validAuthRevision(cut[i+1:])
}

func parseResumeUint(value string) uint64 {
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func validAuthRevision(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 5 || !nativeID(parts[0]) {
		return false
	}
	for i, part := range parts[1:] {
		value := parseResumeUint(part)
		if part == "" || len(part) > 20 || part != strconv.FormatUint(value, 10) || i < 3 && value == 0 || i == 3 && value >= 1_000_000_000 {
			return false
		}
	}
	return true
}

func nativeID(s string) bool {
	return lowerHex(s, 32)
}

func lowerHex(s string, size int) bool {
	return len(s) == size && strings.IndexFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) == -1
}

func preflight(sessions, id string) error {
	folder, err := openPrivateDir(sessions)
	if id == "" && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer folder.Close()
	if id == "" {
		_, err = folder.ReadDir(1)
		if err == io.EOF {
			return nil
		}
		if err == nil {
			return ErrOccupied
		}
		return err
	}
	pid, err := writerPID(filepath.Join(sessions, id))
	if err != nil {
		return fmt.Errorf("inspect retained snajpagent writer: %w", err)
	}
	if pid != 0 {
		return ErrOccupied
	}
	return nil
}

func discoverSession(sessions string) (string, error) {
	folder, err := openPrivateDir(sessions)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer folder.Close()
	entries, err := folder.ReadDir(2)
	if err != nil && err != io.EOF {
		return "", err
	}
	if len(entries) > 1 {
		return "", errors.New("multiple entries in the new snajpagent session store")
	}
	if len(entries) == 1 && entries[0].IsDir() && nativeID(entries[0].Name()) {
		return entries[0].Name(), nil
	}
	return "", nil
}
