package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

// Preparation borrows only the transition description. It owns this separate
// runtime SH description, never the executor's exclusive admission or authority.
type archivePreparationAdmission struct {
	parent                                           *communicationAdmission
	runtime                                          *os.File
	workspace, stateRoot, authorityDir, slug, socket string
	expected                                         portalweb.ArchivePreparationInput
	authority                                        session.RuntimeAuthority
}

func admitArchivePreparationRead(input io.Reader, options communicationAdmissionOptions, workspace, stateRoot, authorityDir, slug, root, socket, home, cwd string) (*archivePreparationAdmission, error) {
	for _, name := range []string{"DEV_SESSION_LIFECYCLE_OPERATION", "DEV_SESSION_LIFECYCLE_LOCK_FD", "DEV_SESSION_LIFECYCLE_LOCK_PATH"} {
		if _, present := os.LookupEnv(name); present {
			return nil, errors.New("archive preparation conflicts with lifecycle executor input")
		}
	}
	data, err := io.ReadAll(io.LimitReader(input, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	expected, err := portalweb.DecodeArchivePreparationInput(data)
	if err != nil {
		return nil, err
	}
	if expected.Workspace != workspace || expected.Slug != slug || expected.OriginalRoot != root || !canonicalAbsolutePath(socket) ||
		authorityDir != filepath.Join(filepath.Dir(socket), "authority") || !canonicalAbsolutePath(home) || home != os.Getenv("DEV_WORKSPACE_CODEX_HOME") || cwd != filepath.Join(workspace, "work", slug) {
		return nil, errors.New("archive preparation input differs from its selected session")
	}
	fd, err := strconv.Atoi(options.descriptor)
	if err != nil || fd < 3 || strconv.Itoa(fd) != options.descriptor || !canonicalAbsolutePath(options.packageRoot) || !canonicalAbsolutePath(options.profile) || !canonicalAbsolutePath(options.lockPath) {
		return nil, errors.New("archive preparation requires the complete parent invocation")
	}
	identity, err := decodeCommunicationProfileIdentity(options.identity)
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	parent := &communicationAdmission{active: true, options: options, fd: fd, profile: identity, executable: executable}
	if executable != filepath.Join(options.packageRoot, "bin/workspace-portal") {
		parent.checkForwarder, err = monitorArchiveExecutor(stateRoot, workspace)
		if err != nil {
			return nil, err
		}
	}
	if err = parent.recheckParentInvocation(); err != nil {
		return nil, err
	}
	runtime, err := lockArchivePreparationRuntime(authorityDir, slug)
	if err != nil {
		return nil, err
	}
	a := &archivePreparationAdmission{parent: parent, runtime: runtime, workspace: workspace, stateRoot: stateRoot, authorityDir: authorityDir, slug: slug, socket: socket, expected: expected}
	if err = a.recheck(); err != nil {
		runtime.Close()
		return nil, err
	}
	return a, nil
}

func lockArchivePreparationRuntime(directory, slug string) (*os.File, error) {
	if !canonicalAbsolutePath(directory) || !session.ValidSlug(slug) {
		return nil, errors.New("invalid archive preparation runtime lock")
	}
	dir, err := unix.Open(directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	var st unix.Stat_t
	if err = unix.Fstat(dir, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 {
		return nil, errors.New("archive preparation authority directory is not owned and private")
	}
	fd, err := unix.Openat(dir, slug+".lock", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), filepath.Join(directory, slug+".lock"))
	fail := func(e error) (*os.File, error) { file.Close(); return nil, e }
	var path unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return fail(err)
	}
	if err = unix.Fstatat(dir, slug+".lock", &path, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fail(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0600 || path.Dev != st.Dev || path.Ino != st.Ino {
		return fail(errors.New("archive preparation runtime lock changed or is not private"))
	}
	if err = unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return fail(fmt.Errorf("archive preparation runtime is exclusively owned: %w", err))
	}
	return file, nil
}

func (a *archivePreparationAdmission) recheck() error {
	if err := a.parent.recheckParentInvocation(); err != nil {
		return err
	}
	var held, path unix.Stat_t
	if err := unix.Fstat(int(a.runtime.Fd()), &held); err != nil {
		return err
	}
	if err := unix.Lstat(a.runtime.Name(), &path); err != nil {
		return err
	}
	if path.Mode&unix.S_IFMT != unix.S_IFREG || path.Uid != uint32(os.Geteuid()) || path.Mode&0777 != 0600 || held.Dev != path.Dev || held.Ino != path.Ino {
		return errors.New("archive preparation runtime lock replaced")
	}
	if err := portalweb.ValidateArchivePreparationRead(a.workspace, a.stateRoot, a.expected); err != nil {
		return err
	}
	summary, err := session.Find(a.workspace, a.slug)
	if err != nil {
		return err
	}
	authority, err := session.LoadRuntimeAuthority(a.authorityDir, a.slug, a.workspace)
	if err != nil {
		return err
	}
	// The manifest records the original client version. The parent checks
	// the live tmux version against its authority, which can survive multiple
	// upgrades while a conversation is idle. Pin that whole record across
	// the native reads instead of comparing it with the creation version.
	if authority.State != "ready" || authority.CodexThreadID != a.expected.OriginalRoot || authority.CodexSocketPath != a.socket ||
		summary.Codex.SocketPath != a.socket || (a.authority.State != "" && authority != a.authority) {
		return errors.New("archive preparation ready authority changed")
	}
	a.authority = authority
	if summary.Codex.BindingSchema >= 3 {
		if a.expected.CodexTargets == nil || authority.Schema != summary.Codex.BindingSchema || authority.TmuxIdentity != a.expected.CodexTargets.Incarnation || authority.CodexBindingRevision != a.expected.CodexTargets.Revision || authority.CodexActiveThreadID != a.expected.CodexTargets.ThreadID {
			return errors.New("archive preparation binding authority changed")
		}
		data, err := os.ReadFile(filepath.Join(a.parent.options.packageRoot, "share/workspace-portal/runtime-contract.json"))
		var contract map[string]json.RawMessage
		if err != nil || session.DecodePiCreationJSON(data, &contract, 64<<10) != nil || string(contract["codexProviderBindingStateSchema"]) != "4" || string(contract["codexProviderForkTransitionPolicy"]) != "2" || string(contract["codexRuntimeAuthoritySchema"]) != "4" {
			return errors.New("archive preparation binding consumers are unavailable")
		}
	}
	// Provider admission is read-only. Missing optional legacy catalog/state keeps
	// its existing semantics; marked selections require the full binding reader.
	name := filepath.Base(filepath.Dir(a.socket))
	statePath, err := codexproviders.StatePath(a.stateRoot, name)
	if err != nil {
		return err
	}
	_, stateErr := os.Lstat(statePath)
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if errors.Is(err, os.ErrNotExist) && errors.Is(stateErr, os.ErrNotExist) && summary.Codex.BindingSchema < 3 {
		return nil
	}
	if err != nil {
		return err
	}
	var state codexproviders.State
	if summary.Codex.BindingSchema >= 3 {
		state, err = codexproviders.ReadBindingState(a.stateRoot, name, a.workspace, a.socket, catalog)
	} else {
		state, err = codexproviders.ReadState(a.stateRoot, name, a.workspace, a.socket, catalog)
	}
	if err != nil {
		return err
	}
	if summary.Codex.BindingSchema >= 3 {
		binding, ok := state.Bindings[a.slug]
		if !ok || binding.RootThreadID != a.expected.OriginalRoot {
			return errors.New("archive preparation original binding changed")
		}
	} else if _, ok := state.Bindings[a.slug]; ok {
		return errors.New("archive preparation binding has no marked manifest")
	}
	if state.BlocksSession(a.slug, a.expected.OriginalRoot) {
		return errors.New("archive preparation provider scope is fenced")
	}
	return nil
}
