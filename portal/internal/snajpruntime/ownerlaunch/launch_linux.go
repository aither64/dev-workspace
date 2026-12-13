//go:build linux

// Package ownerlaunch starts native snajpagent owners inside an authorized
// supervisor's execution boundary.
package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var (
	// ErrUncertain means the CLI started and may have changed native state.
	// Reconcile the original request and retain its dotdir before attempting launch again.
	ErrUncertain = errors.New("snajpagent owner launch outcome is uncertain")
	// ErrOccupied means the target already has a launch, session or writer.
	ErrOccupied = errors.New("snajpagent owner launch target is occupied")
)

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
	// ManagedNewV1 is the first-input commitment for an authorized fresh lead.
	// The native bootstrap checks ConfigDigest against the bytes it parses.
	ManagedNewV1 string
	ConfigDigest string
	Cgroup       string
	// AllowPrimarySelection opts the committed fresh managed owner into exact
	// idle selection.
	AllowPrimarySelection bool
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
	if req.ManagedNewV1 != "" {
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
		command.ExtraFiles = []*os.File{child}
	}
	if err := ctx.Err(); err != nil {
		if child != nil {
			child.Close()
		}
		return result, err
	}
	frontend, err := startFrontend(command)
	if child != nil {
		child.Close()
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
		if discovered != reported {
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
	if state.ManagedNewSelectV1 != req.AllowPrimarySelection ||
		state.ManagedNewOffV1 == req.AllowPrimarySelection {
		return errors.New("native owner did not attest effective managed New policy")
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

func (r Request) validate() error {
	if r.ManagedNewV1 != "" {
		if r.SessionID != "" || r.AuthDirectory == "" || !lowerHex(r.ManagedNewV1, 64) ||
			!lowerHex(r.ConfigDigest, 64) || r.Cgroup == "/" || !filepath.IsAbs(r.Cgroup) || filepath.Clean(r.Cgroup) != r.Cgroup {
			return errors.New("managed New requires a fresh named launch with exact auth, config, commitment and cgroup")
		}
	} else if r.ConfigDigest != "" || r.Cgroup != "" || r.AllowPrimarySelection {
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
	if r.SessionID == "" {
		args = append(args, "--name", r.Name)
	} else {
		args = append(args, "--resume", r.SessionID)
	}
	if r.ManagedNewV1 != "" {
		args = append([]string{"--internal-managed-new-v1"}, args...)
		args = append(args, "--config-sha256", r.ConfigDigest, "--initial-sha256", r.ManagedNewV1)
		if r.AllowPrimarySelection {
			args = append(args, "--allow-primary-selection")
		}
	}
	cmd := exec.Command(r.Executable, args...)
	cmd.Dir = r.WorkingDirectory
	cmd.Env = append(append([]string{}, r.Environment...), "HOME="+r.WorkingDirectory, "TERM=xterm-256color")
	return cmd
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
