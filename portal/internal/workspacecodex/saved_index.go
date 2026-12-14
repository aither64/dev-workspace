package workspacecodex

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// A workspace owns one in-memory projection. Directory notifications are
// invalidations, never evidence of a file's contents. One mutex serializes
// the nonblocking queue drain with queries and initial reconciliation.
type savedIndex struct {
	mu               sync.Mutex
	home             string
	identity         os.FileInfo
	fd               int
	watches          map[int]string
	dirs             map[string]os.FileInfo
	dirty            map[string]bool
	files            map[string]string // path -> cwd, empty for ignored or unresolved files
	count            map[string]int
	unknown          map[string]bool
	fallback         map[string]string
	fallbackRevision uint64
	observing        map[*savedProof]bool // only live connections that sampled clear
	readCount        int
}

type savedProof struct {
	cwd              string
	fallbackRevision uint64
}

var errSavedCoverage = errors.New("saved conversation watch coverage lost")

const maxSavedEntries = 250000

func openSavedIndex(home string) (*savedIndex, error) {
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil || resolved != home || !canonicalObservationCWD(home) {
		return nil, errSavedCoverage
	}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, err
	}
	idx := &savedIndex{home: home, fd: fd, watches: map[int]string{}, dirs: map[string]os.FileInfo{},
		observing: map[*savedProof]bool{}, dirty: map[string]bool{}, files: map[string]string{}, count: map[string]int{},
		unknown: map[string]bool{}, fallback: map[string]string{}}
	if err := idx.watch(home); err != nil {
		unix.Close(fd)
		return nil, err
	}
	idx.identity = idx.dirs[home]
	for _, name := range []string{"sessions", "archived_sessions"} {
		if err := idx.refresh(filepath.Join(home, name)); err != nil {
			unix.Close(fd)
			return nil, err
		}
	}
	return idx, nil
}

func (idx *savedIndex) watch(path string) error {
	before, err := os.Lstat(path)
	if err != nil || !ownedSavedInfo(before) || !before.IsDir() || len(idx.dirs) >= maxSavedEntries {
		return errSavedCoverage
	}
	if old, ok := idx.dirs[path]; ok {
		if !os.SameFile(old, before) {
			return errSavedCoverage
		}
		return nil
	}
	const mask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_ATTRIB | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW
	wd, err := unix.InotifyAddWatch(idx.fd, path, mask)
	if err != nil {
		return err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || idx.watches[wd] != "" {
		return errSavedCoverage
	}
	idx.dirs[path], idx.watches[wd] = after, path
	return nil
}

func (idx *savedIndex) refresh(path string) error {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errSavedCoverage
	}
	if old := idx.dirs[path]; old != nil {
		if err != nil || !os.SameFile(old, info) || !ownedSavedInfo(info) {
			return errSavedCoverage
		}
		return nil
	}
	if prev, ok := idx.files[path]; ok {
		if prev != "" {
			idx.count[prev]--
			if idx.count[prev] == 0 {
				delete(idx.count, prev)
			}
		}
		delete(idx.files, path)
		// Native metadata is tied to this particular file. A replacement
		// can retain both its name and thread ID. Any dirty fallback
		// invalidates metadata already fetched by overlapping clients.
		if _, ok := idx.fallback[path]; ok {
			idx.fallbackRevision++
			delete(idx.fallback, path)
		}
		delete(idx.unknown, path)
	}
	if err != nil {
		return nil
	}
	if info.IsDir() {
		// Watch first, then enumerate. Any changes during the walk are
		// replayed at the queue barrier, including populated directory moves.
		if err := idx.watch(path); err != nil {
			return err
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return errSavedCoverage
		}
		for _, entry := range entries {
			if err := idx.refresh(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if len(idx.files) >= maxSavedEntries {
		return errSavedCoverage
	}
	idx.readCount++
	file, err := classifySavedFile(path, info)
	idx.files[path] = file.cwd
	// A hard-linked file can be written through an unwatched name.
	if err != nil || info.Sys().(*syscall.Stat_t).Nlink != 1 || filepath.Dir(path) == idx.home {
		idx.files[path] = ""
		idx.unknown[path] = true
	} else if file.fallbackID != "" {
		idx.fallbackRevision++
		idx.fallback[path] = file.fallbackID
	} else if file.cwd != "" {
		idx.count[file.cwd]++
		// A proof begins only on an empty directory. Any positive
		// membership observed before its end invalidates that proof,
		// even if a concurrent query later sees it removed.
		for proof := range idx.observing {
			if proof.cwd == file.cwd {
				idx.observing[proof] = true
			}
		}
	}
	return nil
}

// Drain the same inotify descriptor to EAGAIN immediately before answering.
// An overflow, detached watch or descriptor reuse discards this entire
// generation. Normal file moves affect only the two names and their siblings.
func (idx *savedIndex) drain() error {
	var buf [65536]byte
	for nread := 0; nread < 1024; nread++ {
		n, err := unix.Read(idx.fd, buf[:])
		if errors.Is(err, unix.EAGAIN) {
			return nil
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			return errSavedCoverage
		}
		if err := idx.consume(buf[:n]); err != nil {
			return err
		}
	}
	return errSavedCoverage
}

func (idx *savedIndex) consume(buf []byte) error {
	n := len(buf)
	for offset := 0; offset < n; {
		data := buf[offset:n]
		if len(data) < unix.SizeofInotifyEvent {
			return errSavedCoverage
		}
		wd := int(binary.NativeEndian.Uint32(data))
		mask := binary.NativeEndian.Uint32(data[4:])
		end := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(data[12:]))
		dir := idx.watches[wd]
		if end > len(data) || dir == "" || mask&(unix.IN_Q_OVERFLOW|unix.IN_IGNORED|unix.IN_UNMOUNT|unix.IN_MOVE_SELF|unix.IN_DELETE_SELF) != 0 {
			return errSavedCoverage
		}
		name := strings.TrimRight(string(data[unix.SizeofInotifyEvent:end]), "\x00")
		offset += end
		if name == "" {
			return errSavedCoverage
		}
		if dir == idx.home && name != "sessions" && name != "archived_sessions" {
			continue
		}
		path := filepath.Join(dir, name)
		idx.dirty[path] = true
		if strings.HasSuffix(path, ".jsonl") && mask&(unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO) != 0 {
			idx.dirty[path+".zst"] = true
		}
		if len(idx.dirty) > maxSavedEntries {
			return errSavedCoverage
		}
	}
	return nil
}

// In the absence of queries only coalesce names, never continuously parse
// headers on every append. The listener exits on coverage loss and systemd
// builds one fresh generation. Never serve a partial snapshot.
func (idx *savedIndex) collect() error {
	poll := []unix.PollFd{{Fd: int32(idx.fd), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(poll, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		idx.mu.Lock()
		err = idx.drain()
		if err != nil {
			idx.identity = nil
		}
		idx.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (idx *savedIndex) release(proof *savedProof) {
	idx.mu.Lock()
	delete(idx.observing, proof)
	idx.mu.Unlock()
}

func (idx *savedIndex) sample(proof *savedProof) (map[string]string, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	// A move during refresh can remove a dirty source before we read
	// it. Consume its destination too before publishing the sample.
	for round := 0; ; round++ {
		home, err := os.Lstat(idx.home)
		if err != nil || idx.identity == nil || !os.SameFile(idx.identity, home) || !ownedSavedInfo(home) || idx.drain() != nil {
			idx.identity = nil
			return nil, errSavedCoverage
		}
		if len(idx.dirty) == 0 {
			break
		}
		if round >= 32 {
			return nil, savedInventoryChanged()
		}
		for path := range idx.dirty {
			if err := idx.refresh(path); err != nil {
				idx.identity = nil
				return nil, errors.Join(errSavedCoverage, err)
			}
			delete(idx.dirty, path)
		}
	}
	if idx.count[proof.cwd] != 0 || idx.observing[proof] {
		return nil, savedConflict()
	}
	if len(idx.unknown) > 0 || len(idx.fallback) > 4096 {
		return nil, errors.New("unverified saved conversation")
	}
	if _, active := idx.observing[proof]; active && proof.fallbackRevision != idx.fallbackRevision {
		return nil, savedInventoryChanged()
	}
	proof.fallbackRevision = idx.fallbackRevision
	idx.observing[proof] = false
	return maps.Clone(idx.fallback), nil
}
