package stop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const maxRecord = 16 << 10

// Store keeps one hold per retained conversation in private user state.
type Store struct {
	Root string

	syncDir func(string) error // Test seam for uncertain publication.
}

func (s Store) path(ref agentbackend.ConversationRef) (string, error) {
	if !filepath.IsAbs(s.Root) || filepath.Clean(s.Root) != s.Root || s.Root == "/" || !validConversation(ref) {
		return "", ErrConflict
	}
	key := sha256.Sum256([]byte(ref.Session.Incarnation + "/" + ref.Incarnation))
	dir := userstate.WorkspaceDirectory(s.Root, "snajpagent-stop", ref.Session.Workspace)
	return filepath.Join(dir, ref.Session.Slug, hex.EncodeToString(key[:])+".json"), nil
}

// Load reads the retained record without acquiring a controller, writing state
// or inferring new owner authority. The caller supplies the authorized scope.
func (s Store) Load(ref agentbackend.ConversationRef) (Intent, error) {
	var intent Intent
	path, err := s.path(ref)
	if err != nil {
		return intent, err
	}
	if err := privateDirectory(filepath.Dir(path)); err != nil {
		return intent, err
	}
	return loadStopRecord(path, ref)
}

func loadStopRecord(path string, ref agentbackend.ConversationRef) (Intent, error) {
	var intent Intent
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return intent, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return intent, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &stat); err != nil {
		return intent, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Uid != uint32(os.Geteuid()) {
		return intent, ErrConflict
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return intent, err
	}
	if len(raw) > maxRecord || json.Unmarshal(raw, &intent) != nil ||
		!intent.valid() || !sameScope(intent.Target.Execution.Conversation, ref) {
		return Intent{}, ErrConflict
	}
	canonical, err := json.Marshal(intent)
	if err != nil || !bytes.Equal(raw, canonical) {
		return Intent{}, ErrConflict
	}
	return intent, nil
}

func sameScope(a, b agentbackend.ConversationRef) bool {
	a.NativeID, b.NativeID = "", ""
	return a == b
}

func (s Store) confirm(ref agentbackend.ConversationRef) error {
	path, err := s.path(ref)
	if err != nil {
		return err
	}
	return s.sync(filepath.Dir(path))
}

// Save compares the full previous value while the caller owns the injected
// execution lock. First publication cannot replace an outstanding hold.
func (s Store) save(before *Intent, next Intent) error {
	return s.saveIntent(before, next, false)
}

func (s Store) saveIntent(before *Intent, next Intent, rollover bool) error {
	if !next.valid() {
		return ErrConflict
	}
	ref := next.Target.Execution.Conversation
	path, err := s.path(ref)
	if err != nil {
		return err
	}
	prior, err := s.Load(ref)
	if before == nil {
		if !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				return ErrConflict
			}
			return err
		}
	} else if err != nil || prior != *before || !sameTargetScope(next.Target, prior.Target) ||
		!rollover && (next.OperationID != prior.OperationID || next.Target != prior.Target) {
		return ErrConflict
	}
	dir := filepath.Dir(path)
	if before == nil {
		workspace := filepath.Dir(dir)
		for _, name := range []string{filepath.Dir(workspace), workspace, dir} {
			if err := os.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			if err := privateDirectory(name); err != nil {
				return err
			}
			if err := s.sync(filepath.Dir(name)); err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(next)
	if err != nil || len(raw) > maxRecord {
		return ErrConflict
	}
	f, err := os.CreateTemp(dir, ".stop-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if before == nil {
		if err := os.Link(f.Name(), path); err != nil {
			return err
		}
		err = os.Remove(f.Name())
	} else {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	return s.sync(dir)
}

func (s Store) sync(path string) error {
	if s.syncDir != nil {
		return s.syncDir(path)
	}
	return syncDirectory(path)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func privateDirectory(path string) error {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o777 != 0700 || stat.Uid != uint32(os.Geteuid()) {
		return ErrConflict
	}
	return nil
}
