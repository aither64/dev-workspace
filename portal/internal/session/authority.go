package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const authorityMaxSize = 64 * 1024

type RuntimeAuthority struct {
	CodexActiveThreadID  string `json:"codex_active_thread_id,omitempty"`
	CodexBindingRevision uint64 `json:"codex_binding_revision,omitempty"`
	Schema               int    `json:"schema"`
	State                string `json:"state"`
	Slug                 string `json:"slug"`
	Workspace            string `json:"workspace"`
	TmuxSocket           string `json:"tmux_socket"`
	TmuxSessionID        string `json:"tmux_session_id"`
	TmuxIdentity         string `json:"tmux_identity,omitempty"`
	CodexThreadID        string `json:"codex_thread_id,omitempty"`
	CodexSocketPath      string `json:"codex_socket_path,omitempty"`
	CodexClientVersion   string `json:"codex_client_version,omitempty"`
}

type RuntimeLock struct {
	session *os.File
}

// DuplicateForChild shares the held open file description with a synchronous
// child. The caller closes the duplicate and keeps the original lock held
// until the child exits. Neither the child nor the duplicate unlocks it.
func (l *RuntimeLock) DuplicateForChild() (*os.File, error) {
	if l == nil || l.session == nil {
		return nil, errors.New("runtime lock is missing")
	}
	fd, err := unix.FcntlInt(l.session.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), l.session.Name()), nil
}

func (l *RuntimeLock) Close() error {
	if l.session == nil {
		return nil
	}
	return l.session.Close()
}

// LockRuntimeShared serializes browser mutations with lifecycle commands for
// one session. The lock lives outside the LXC-writable workspace.
func LockRuntimeShared(directory, slug string) (*RuntimeLock, error) {
	return lockRuntime(directory, slug, ".lock", unix.LOCK_SH)
}

// LockRuntimeSharedContext lets HTTP callers wait for a legitimate exclusive
// operation within their request budget. Lifecycle callers remain fail-fast.
func LockRuntimeSharedContext(ctx context.Context, directory, slug string) (*RuntimeLock, error) {
	return lockRuntimeContext(ctx, directory, slug, ".lock", unix.LOCK_SH)
}

// TryLockExistingRuntimeShared observes an existing runtime without waiting
// for an exclusive owner or creating a lock file.
func TryLockExistingRuntimeShared(directory, slug string) (*RuntimeLock, error) {
	return acquireRuntimeLock(nil, directory, slug, ".lock", unix.LOCK_SH, false)
}

// LockExistingRuntimeSharedContext admits a passive read through the
// runtime's existing lock. Missing lock evidence remains absent.
func LockExistingRuntimeSharedContext(ctx context.Context, directory, slug string) (*RuntimeLock, error) {
	return acquireRuntimeLock(ctx, directory, slug, ".lock", unix.LOCK_SH, false)
}

// LockCreation and LockRuntimeExclusive use the CLI's creation-then-session
// lock order when reserving a destination that does not yet have an authority.
func LockCreation(directory, slug string) (*RuntimeLock, error) {
	return lockRuntime(directory, slug, ".creation.lock", unix.LOCK_EX)
}

// CheckCreationDestinationIdle passively probes both destination locks in
// creation order. It does not create lock files or reserve the destination.
func CheckCreationDestinationIdle(directory, slug string) error {
	for _, suffix := range []string{".creation.lock", ".lock"} {
		lock, err := acquireRuntimeLock(nil, directory, slug, suffix, unix.LOCK_EX, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	return nil
}

func LockRuntimeExclusive(directory, slug string) (*RuntimeLock, error) {
	return lockRuntime(directory, slug, ".lock", unix.LOCK_EX)
}

// LockRuntimeExclusiveContext lets HTTP and bootstrap callers wait for exclusive
// runtime access within their context budget. Fail-fast callers are unchanged.
func LockRuntimeExclusiveContext(ctx context.Context, directory, slug string) (*RuntimeLock, error) {
	return lockRuntimeContext(ctx, directory, slug, ".lock", unix.LOCK_EX)
}

func lockRuntime(directory, slug, suffix string, mode int) (*RuntimeLock, error) {
	return lockRuntimeContext(nil, directory, slug, suffix, mode)
}

func lockRuntimeContext(ctx context.Context, directory, slug, suffix string, mode int) (*RuntimeLock, error) {
	return acquireRuntimeLock(ctx, directory, slug, suffix, mode, true)
}

func acquireRuntimeLock(ctx context.Context, directory, slug, suffix string, mode int, create bool) (*RuntimeLock, error) {
	if directory == "" || !ValidSlug(slug) {
		return nil, errors.New("runtime locking is not configured")
	}
	directoryFD, err := openAuthorityDirectory(directory)
	if err != nil {
		return nil, err
	}
	defer unix.Close(directoryFD)

	session, err := openOwnedLock(directoryFD, slug+suffix, create)
	if err != nil {
		return nil, fmt.Errorf("open runtime session lock: %w", err)
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			session.Close()
			return nil, ctx.Err()
		}
		err := unix.Flock(int(session.Fd()), mode|unix.LOCK_NB)
		if err == nil {
			if ctx != nil && ctx.Err() != nil {
				session.Close()
				return nil, ctx.Err()
			}
			return &RuntimeLock{session: session}, nil
		}
		if ctx == nil || !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			session.Close()
			return nil, fmt.Errorf("session is changing: %w", err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			session.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func openAuthorityDirectory(directory string) (int, error) {
	directoryFD, err := unix.Open(directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open runtime authority directory: %w", err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(directoryFD, &stat); err != nil {
		unix.Close(directoryFD)
		return -1, fmt.Errorf("inspect runtime authority directory: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o777 != 0o700 {
		unix.Close(directoryFD)
		return -1, errors.New("runtime authority directory must be owned by the portal uid with mode 0700")
	}
	return directoryFD, nil
}

func openOwnedLock(directoryFD int, path string, create bool) (*os.File, error) {
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Openat(directoryFD, path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		unix.Close(fd)
		return nil, errors.New("invalid lock file descriptor")
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o777 != 0o600 {
		file.Close()
		return nil, errors.New("runtime lock must be a portal-uid mode-0600 regular file")
	}
	return file, nil
}

func LoadRuntimeAuthority(directory, slug, workspace string) (RuntimeAuthority, error) {
	var authority RuntimeAuthority
	if directory == "" || !ValidSlug(slug) {
		return authority, errors.New("runtime authority is not configured")
	}
	directoryFD, err := openAuthorityDirectory(directory)
	if err != nil {
		return authority, err
	}
	defer unix.Close(directoryFD)
	fileFD, err := unix.Openat(directoryFD, slug+".json", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return authority, fmt.Errorf("open runtime authority: %w", err)
	}
	file := os.NewFile(uintptr(fileFD), slug+".json")
	if file == nil {
		unix.Close(fileFD)
		return authority, errors.New("open runtime authority: invalid file descriptor")
	}
	defer file.Close()
	var fileStat unix.Stat_t
	if err := unix.Fstat(fileFD, &fileStat); err != nil {
		return authority, fmt.Errorf("inspect runtime authority: %w", err)
	}
	if fileStat.Mode&unix.S_IFMT != unix.S_IFREG || fileStat.Uid != uint32(os.Geteuid()) || fileStat.Mode&0o777 != 0o600 {
		return authority, errors.New("runtime authority must be a portal-uid mode-0600 regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, authorityMaxSize+1))
	if err != nil {
		return authority, fmt.Errorf("read runtime authority: %w", err)
	}
	if len(data) > authorityMaxSize {
		return authority, errors.New("runtime authority exceeds 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&authority); err != nil {
		return RuntimeAuthority{}, fmt.Errorf("decode runtime authority: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return RuntimeAuthority{}, errors.New("runtime authority contains trailing JSON data")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return RuntimeAuthority{}, fmt.Errorf("decode runtime authority fields: %w", err)
	}
	codexKeys := []string{"codex_thread_id", "codex_socket_path", "codex_client_version"}
	present := 0
	for _, key := range codexKeys {
		value, ok := raw[key]
		if !ok {
			continue
		}
		present++
		var text string
		if err := json.Unmarshal(value, &text); err != nil || text == "" {
			return RuntimeAuthority{}, errors.New("invalid runtime Codex authority")
		}
	}
	if present != 0 && present != len(codexKeys) {
		return RuntimeAuthority{}, errors.New("invalid runtime Codex authority")
	}
	if value, ok := raw["tmux_identity"]; ok {
		var identity string
		if err := json.Unmarshal(value, &identity); err != nil || !isLowerHex(identity, 64) {
			return RuntimeAuthority{}, errors.New("invalid runtime tmux identity")
		}
	}
	if authority.Schema < 3 && (raw["codex_active_thread_id"] != nil || raw["codex_binding_revision"] != nil) {
		return RuntimeAuthority{}, errors.New("binding authority fields require schema3")
	}
	if err := authority.Validate(slug, workspace); err != nil {
		return RuntimeAuthority{}, err
	}
	return authority, nil
}

func (a RuntimeAuthority) Validate(slug, workspace string) error {
	if a.Schema >= 3 {
		if a.CodexThreadID == "" || a.CodexActiveThreadID == "" || len(a.CodexActiveThreadID) > 512 || strings.ContainsAny(a.CodexActiveThreadID, "\x00\t\r\n ") || a.CodexBindingRevision == 0 || a.TmuxIdentity == "" {
			return errors.New("invalid binding runtime authority")
		}
	} else if a.CodexActiveThreadID != "" || a.CodexBindingRevision != 0 {
		return errors.New("binding authority fields require schema3")
	}
	if (a.Schema != 1 && a.Schema != 3 && a.Schema != 4) || (a.State != "creating" && a.State != "ready") ||
		a.Slug != slug || a.Workspace != workspace ||
		!validSocketPath(a.TmuxSocket) || len(a.TmuxSessionID) < 2 ||
		a.TmuxSessionID[0] != '$' || strings.Trim(a.TmuxSessionID[1:], "0123456789") != "" ||
		(a.TmuxIdentity != "" && !isLowerHex(a.TmuxIdentity, 64)) {
		return errors.New("invalid runtime authority identity")
	}
	codexCount := 0
	for _, value := range []string{a.CodexThreadID, a.CodexSocketPath, a.CodexClientVersion} {
		if value != "" {
			codexCount++
		}
	}
	if codexCount != 0 && (codexCount != 3 || !validSocketPath(a.CodexSocketPath) ||
		!clientVersionPattern.MatchString(a.CodexClientVersion)) {
		return errors.New("invalid runtime Codex authority")
	}
	return nil
}

func (a RuntimeAuthority) VerifyTmux(ctx context.Context, tmux string) error {
	_, err := a.tmuxFields(ctx, tmux)
	return err
}

// VerifyStoppedPane is used under Runtime EX before cold explicit activation.
// It observes the retained pane; it never interrupts a running native client.
func (a RuntimeAuthority) VerifyStoppedPane(ctx context.Context, tmux string) error {
	fields, err := a.tmuxFields(ctx, tmux)
	if err != nil {
		return err
	}
	if tmux == "" {
		tmux = "tmux"
	}
	output, err := exec.CommandContext(ctx, tmux, "-S", a.TmuxSocket, "display-message", "-p", "-t", fields[10], "#{pane_id}\t#{session_id}\t#{pane_dead}\t#{pane_current_command}\t#{default-shell}").Output()
	if err != nil {
		return fmt.Errorf("inspect managed Codex pane: %w", err)
	}
	pane := strings.Split(strings.TrimSuffix(string(output), "\n"), "\t")
	if len(pane) != 5 || pane[0] != fields[10] || pane[1] != a.TmuxSessionID {
		return errors.New("managed Codex pane identity changed")
	}
	if pane[2] == "1" {
		return nil
	}
	if pane[2] != "0" || pane[4] == "" || pane[3] != filepath.Base(pane[4]) {
		return errors.New("managed Codex terminal is running; leave it idle at its shell before sending new input")
	}
	return nil
}

func (a RuntimeAuthority) tmuxFields(ctx context.Context, tmux string) ([]string, error) {
	if tmux == "" {
		tmux = "tmux"
	}
	command := exec.CommandContext(
		ctx, tmux, "-S", a.TmuxSocket, "display-message", "-p",
		"-t", a.TmuxSessionID+":", tmuxAuthorityFormat(),
	)
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("inspect live tmux session: %w", err)
	}
	fields := strings.Split(strings.TrimSuffix(string(output), "\n"), "\t")
	socketMatches := len(fields) == 12 && (fields[6] == a.TmuxSocket ||
		(a.TmuxIdentity != "" && fields[11] == a.TmuxIdentity))
	target := a.CodexThreadID
	if a.Schema >= 3 {
		target = a.CodexActiveThreadID
	}
	if !socketMatches || fields[0] != a.TmuxSessionID || fields[1] != a.Slug ||
		fields[2] != "1" || fields[3] != a.Slug || fields[4] != a.Workspace ||
		fields[5] != a.Slug ||
		fields[7] != target || fields[8] != a.CodexSocketPath ||
		fields[9] != a.CodexClientVersion ||
		(a.CodexThreadID != "" && (len(fields[10]) < 2 || fields[10][0] != '%' || strings.Trim(fields[10][1:], "0123456789") != "")) ||
		(a.CodexThreadID == "" && fields[10] != "") ||
		(fields[11] != "" && !isLowerHex(fields[11], 64)) ||
		(a.TmuxIdentity != "" && fields[11] != a.TmuxIdentity) {
		return nil, errors.New("live tmux session does not match runtime authority")
	}
	return fields, nil
}

func isLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	return strings.Trim(value, "0123456789abcdef") == ""
}

// ResolveCodexBinding keeps the manifest/roster origin separate from a current
// execution target. Eligibility must come from the owning current roster reader;
// this function does not authenticate a caller or authorize historical receipts.
func (a RuntimeAuthority) ResolveCodexBinding(summary *Summary, state codexproviders.State, member, original string, eligible bool) (codexproviders.ResolvedBinding, error) {
	if summary == nil || summary.Codex.ThreadID == "" || a.State != "ready" || a.Slug != summary.Slug || a.Workspace != summary.Workspace || a.CodexThreadID != summary.Codex.ThreadID || a.CodexSocketPath != summary.Codex.SocketPath || state.Root != summary.Workspace || state.Socket != a.CodexSocketPath || summary.Codex.BindingSchema >= 3 && state.Schema < summary.Codex.BindingSchema {
		return codexproviders.ResolvedBinding{}, errors.New("current Codex origin authority changed")
	}
	required := summary.Codex.BindingSchema >= 3
	_, bound := state.Bindings[summary.Slug]
	if required || bound || a.Schema >= 3 {
		if !required || !bound || a.Schema != summary.Codex.BindingSchema {
			return codexproviders.ResolvedBinding{}, errors.New("Codex binding projection is incomplete")
		}
	}
	if !required && !bound {
		if !eligible || original == "" || member == "" || member == "lead" && original != summary.Codex.ThreadID {
			return codexproviders.ResolvedBinding{}, errors.New("legacy Codex conversation is not eligible")
		}
		return codexproviders.ResolvedBinding{Key: codexproviders.BindingKey{Workspace: summary.Workspace, Slug: summary.Slug, Incarnation: a.TmuxIdentity, RootThreadID: summary.Codex.ThreadID, Member: member, OriginalThreadID: original}, ThreadID: original, Provider: state.Provider(summary.Slug, summary.Codex.ThreadID), Socket: a.CodexSocketPath}, nil
	}
	current := codexproviders.CurrentBinding{Key: codexproviders.BindingKey{Workspace: summary.Workspace, Slug: summary.Slug, Incarnation: a.TmuxIdentity, RootThreadID: summary.Codex.ThreadID, Member: member, OriginalThreadID: original}, BindingRequired: required, ExpectedRevision: a.CodexBindingRevision, Provider: state.WorkerProvider(codexproviders.BindingKey{Workspace: summary.Workspace, Slug: summary.Slug, Incarnation: a.TmuxIdentity, RootThreadID: summary.Codex.ThreadID, Member: member, OriginalThreadID: original}), Socket: a.CodexSocketPath, Eligible: eligible}
	result, err := state.ResolveCurrent(current)
	if err != nil {
		return result, err
	}
	if required {
		lead := current
		lead.Key.Member = "lead"
		lead.Key.OriginalThreadID = summary.Codex.ThreadID
		lead.Provider = state.WorkerProvider(lead.Key)
		root, err := state.ResolveCurrent(lead)
		if err != nil || root.ThreadID != a.CodexActiveThreadID {
			return codexproviders.ResolvedBinding{}, errors.New("current Codex active authority changed")
		}
	}
	return result, nil
}
