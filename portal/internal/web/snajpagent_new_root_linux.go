package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

type snajpagentRootStore struct {
	stateRoot, root, app string
	run                  func(context.Context, ...string) ([]byte, error)
}

func newSnajpagentRootVerifier(nixStore, stateRoot, root, app string) func(context.Context, string, string, bool) error {
	store := snajpagentRootStore{stateRoot: stateRoot, root: root, app: app, run: func(ctx context.Context, args ...string) ([]byte, error) {
		if !filepath.IsAbs(nixStore) || filepath.Clean(nixStore) != nixStore ||
			!snajpagentAppStorePath.MatchString(filepath.Dir(filepath.Dir(nixStore))) ||
			filepath.Base(filepath.Dir(nixStore)) != "bin" || filepath.Base(nixStore) != "nix-store" {
			return nil, sessionlaunch.ErrHeld
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, nixStore, append([]string{"--store", "daemon"}, args...)...)
		cmd.Env = []string{"LANG=C.UTF-8", "PATH=/run/current-system/sw/bin"}
		return readSnajpagentRootCommand(cmd)
	}}
	return store.verify
}

func readSnajpagentRootCommand(cmd *exec.Cmd) ([]byte, error) {
	const maxOutput = 1024 * 1024
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(out, maxOutput+1))
	if len(data) > maxOutput || readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("Nix store root response unavailable or exceeds bounds")
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return data, nil
}

func (s snajpagentRootStore) verify(ctx context.Context, root, app string, register bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !filepath.IsAbs(s.stateRoot) || filepath.Clean(s.stateRoot) != s.stateRoot || s.stateRoot == "/" ||
		root != s.root || app != s.app || !snajpagentAppStorePath.MatchString(app) {
		return sessionlaunch.ErrConflict
	}
	relative, err := filepath.Rel(s.stateRoot, root)
	if err != nil {
		return sessionlaunch.ErrConflict
	}
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) != 5 || parts[0] != "instances" || parts[2] != "requests" || parts[4] != "package-root" ||
		!queueClientMessageIDPattern.MatchString(parts[1]) || !queueClientMessageIDPattern.MatchString(parts[3]) ||
		root != filepath.Join(s.stateRoot, relative) {
		return sessionlaunch.ErrConflict
	}
	request := filepath.Dir(root)
	if real, err := filepath.EvalSymlinks(request); err != nil || real != request {
		return sessionlaunch.ErrHeld
	}
	for directory := request; ; directory = filepath.Dir(directory) {
		if err := privatePreparationDirectory(directory); err != nil {
			return err
		}
		if directory == s.stateRoot {
			break
		}
	}
	want := []byte(root + " -> " + app)
	query := func() (bool, error) {
		data, err := s.run(ctx, "--query", "--roots", app)
		if err != nil {
			return false, err
		}
		matches := 0
		for row := range bytes.SplitSeq(data, []byte("\n")) {
			source, _, parsed := bytes.Cut(row, []byte(" -> "))
			if parsed && string(source) == root {
				if !bytes.Equal(row, want) {
					return false, sessionlaunch.ErrConflict
				}
				matches++
			}
		}
		if matches > 1 {
			return false, sessionlaunch.ErrConflict
		}
		return matches == 1, nil
	}
	target, err := os.Readlink(root)
	absent := errors.Is(err, os.ErrNotExist)
	if absent && !register || !absent && (err != nil || target != app) {
		return sessionlaunch.ErrConflict
	}
	found, err := query()
	if err != nil {
		return err
	}
	if absent {
		if found {
			return sessionlaunch.ErrConflict
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			return sessionlaunch.ErrConflict
		}
		if _, err := s.run(ctx, "--option", "substituters", "", "--option", "builders", "", "--option", "max-jobs", "0",
			"--realise", app, "--add-root", root, "--indirect"); err != nil {
			return err
		}
		found, err = query()
		if err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("%w: exact indirect root unregistered", sessionlaunch.ErrHeld)
	}
	if target, err := os.Readlink(root); err != nil || target != app {
		return sessionlaunch.ErrConflict
	}
	return ctx.Err()
}
