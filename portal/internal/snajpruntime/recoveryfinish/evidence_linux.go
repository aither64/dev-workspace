package recoveryfinish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

var (
	hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func nativeID(s string) bool { return hex32.MatchString(s) }
func digest(s string) bool   { return hex64.MatchString(s) }
func hash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func encode(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	return append(raw, '\n'), err
}

func decodeExact(raw []byte, value any) bool {
	if json.Unmarshal(raw, value) != nil {
		return false
	}
	canonical, err := encode(value)
	return err == nil && bytes.Equal(canonical, raw)
}

// Custodian records are sorted, compact JSON plus LF. A canonical comparison
// rejects duplicate fields. The typed decode rejects fields outside the schema.
func decodeSorted(raw []byte, value any) bool {
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&fields) != nil || fields == nil {
		return false
	}
	canonical, err := encode(fields)
	if err != nil || !bytes.Equal(canonical, raw) {
		return false
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(value) == nil
}

type directory struct {
	parent, root, attempt int
	operation             string
}

func (d directory) close() {
	unix.Close(d.attempt)
	unix.Close(d.parent)
}

func openDirectory(dir *os.File, binding Binding) (directory, error) {
	var zero directory
	if dir == nil || !binding.Link.Valid() || !digest(binding.HolderSHA256) ||
		!digest(binding.ReservationSHA256) || binding.BorrowGeneration == 0 {
		return zero, sessionlaunch.ErrHeld
	}
	fd := int(dir.Fd())
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	parent, err := unix.Openat(fd, "..", flags, 0)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	attempt, err := unix.Openat(fd, "attempt", flags, 0)
	if err != nil {
		unix.Close(parent)
		return zero, sessionlaunch.ErrHeld
	}
	d := directory{parent: parent, root: fd, attempt: attempt, operation: binding.Link.OperationID}
	if err := d.recheck(); err != nil {
		d.close()
		return zero, err
	}
	return d, nil
}

func (d directory) recheck() error {
	root, ok := privateDirectory(d.root)
	attempt, attemptOK := privateDirectory(d.attempt)
	_, parentOK := privateDirectory(d.parent)
	var namedRoot, namedAttempt unix.Stat_t
	if !ok || !attemptOK || !parentOK || unix.Fstatat(d.parent, d.operation, &namedRoot, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		unix.Fstatat(d.root, "attempt", &namedAttempt, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		root != namedRoot || attempt != namedAttempt {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func privateDirectory(fd int) (unix.Stat_t, bool) {
	var info unix.Stat_t
	ok := unix.Fstat(fd, &info) == nil && info.Mode == unix.S_IFDIR|0700 && info.Uid == uint32(os.Geteuid())
	return info, ok
}

func (d directory) custody(binding Binding, operation, target, boot string) bool {
	var saved struct {
		Schema       int               `json:"schema"`
		Operation    string            `json:"operation"`
		TargetSHA256 string            `json:"target_sha256"`
		Attempt      string            `json:"attempt"`
		Locks        map[string]string `json:"locks"`
	}
	var holder struct {
		Schema            int    `json:"schema"`
		ReservationSHA256 string `json:"reservation_sha256"`
		Identity          struct {
			Boot  string `json:"boot"`
			PID   int    `json:"pid"`
			Birth uint64 `json:"birth"`
		} `json:"identity"`
		Pins [][]json.Number `json:"pins"`
	}
	var team struct {
		HolderSHA256  string `json:"holder_sha256"`
		StoppedSHA256 string `json:"stopped_sha256"`
	}
	reservation, err := readFile(d.root, "reservation.json", binding.ReservationSHA256)
	if err != nil || !decodeSorted(reservation, &saved) || saved.Schema != 1 || saved.Operation != operation ||
		saved.TargetSHA256 != target || !filepath.IsAbs(saved.Attempt) || filepath.Clean(saved.Attempt) != saved.Attempt ||
		filepath.Base(saved.Attempt) != "attempt" || filepath.Base(filepath.Dir(saved.Attempt)) != d.operation || len(saved.Locks) != 5 {
		return false
	}
	var named unix.Stat_t
	attempt, _ := privateDirectory(d.attempt)
	if unix.Lstat(saved.Attempt, &named) != nil || named.Dev != attempt.Dev || named.Ino != attempt.Ino {
		return false
	}
	for _, key := range []string{"transition", "provider_creation", "creation", "runtime", "team"} {
		if path := saved.Locks[key]; !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return false
		}
	}
	held, err := readFile(d.root, "holder.json", binding.HolderSHA256)
	if err != nil || !decodeSorted(held, &holder) || holder.Schema != 1 || holder.ReservationSHA256 != binding.ReservationSHA256 ||
		holder.Identity.Boot == "" || holder.Identity.Boot != boot || holder.Identity.PID <= 0 || holder.Identity.Birth == 0 ||
		len(holder.Pins) != 5 {
		return false
	}
	transferred, err := readFile(d.root, "team-released.json", "")
	return err == nil && decodeSorted(transferred, &team) && team.HolderSHA256 == binding.HolderSHA256 &&
		team.StoppedSHA256 == binding.Link.StoppedSHA256
}

func readFile(dir int, name, pin string) ([]byte, error) {
	if pin != "" && !digest(pin) {
		return nil, sessionlaunch.ErrHeld
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var before, after, named unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode != unix.S_IFREG|0600 || before.Uid != uint32(os.Geteuid()) ||
		before.Nlink != 1 || before.Size <= 0 || before.Size > session.MaxManagedCohortLifecycleBytes {
		return nil, sessionlaunch.ErrHeld
	}
	raw, err := io.ReadAll(io.LimitReader(file, before.Size+1))
	if err != nil || int64(len(raw)) != before.Size || pin != "" && hash(raw) != pin || unix.Fstat(fd, &after) != nil ||
		unix.Fstatat(dir, name, &named, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameMember(before, after) || !sameMember(before, named) {
		return nil, sessionlaunch.ErrHeld
	}
	return raw, nil
}

func sameMember(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid && a.Nlink == b.Nlink &&
		a.Size == b.Size && a.Ctim == b.Ctim
}

func (d directory) publish(ctx context.Context, name string, raw []byte, check func() error) error {
	if len(raw) == 0 || len(raw) > session.MaxManagedCohortLifecycleBytes || ctx.Err() != nil {
		return sessionlaunch.ErrHeld
	}
	base := "/proc/self/fd/" + strconv.Itoa(d.attempt)
	file, err := os.CreateTemp(base, ".finish-")
	if err != nil {
		return err
	}
	tmp := filepath.Base(file.Name())
	defer unix.Unlinkat(d.attempt, tmp, 0)
	_, writeErr := file.Write(raw)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		return err
	}
	if err := errors.Join(ctx.Err(), check(), d.recheck()); err != nil {
		return err
	}
	err = unix.Renameat2(d.attempt, tmp, d.attempt, name, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		prior, readErr := readFile(d.attempt, name, hash(raw))
		if readErr != nil || !bytes.Equal(prior, raw) {
			return sessionlaunch.ErrHeld
		}
	} else if err != nil {
		return err
	}
	return unix.Fsync(d.attempt)
}
