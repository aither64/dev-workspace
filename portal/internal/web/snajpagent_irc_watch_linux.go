//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const ircAuthorityEvents = unix.IN_MODIFY | unix.IN_CREATE |
	unix.IN_DELETE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_UNMOUNT

const ircAuthorityInterval = 500 * time.Millisecond

// One watch belongs to one pair. Parents observe replacement of files and
// symlink hops, including a change reverted before the next authority read.
type ircAuthorityWatch struct {
	fd          int
	names       map[int32]map[string]supervisor.IRCRoomWatchComponent
	observeLoss func(error)
	publication func(string, supervisor.IRCRoomWatchComponent) bool
	mu          sync.Mutex
	loss        error
}

type IRCAuthorityPath struct {
	Path      string
	Component supervisor.IRCRoomWatchComponent
}

func ircWatchLoss(kind supervisor.IRCRoomLossKind, component supervisor.IRCRoomWatchComponent, event supervisor.IRCRoomWatchEvent) error {
	return errors.Join(teamruntime.ErrSnajpagentTeamHeld, &supervisor.IRCRoomLoss{Kind: kind, Component: component, Event: event})
}

func watchIRCAuthority(paths []string) (*ircAuthorityWatch, error) {
	entries := make([]IRCAuthorityPath, len(paths))
	for i, path := range paths {
		entries[i].Path = path
	}
	return watchIRCAuthorityPaths(entries)
}

func watchIRCAuthorityPaths(paths []IRCAuthorityPath) (*ircAuthorityWatch, error) {
	if len(paths) == 0 {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchSetup, 0, 0))
	}
	watch := &ircAuthorityWatch{fd: fd, names: make(map[int32]map[string]supervisor.IRCRoomWatchComponent)}
	for _, entry := range paths {
		if err := watch.add(entry); err != nil {
			unix.Close(fd)
			return nil, errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchSetup, entry.Component, 0))
		}
	}
	return watch, nil
}

func (w *ircAuthorityWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loss == nil {
		w.loss = teamruntime.ErrSnajpagentTeamHeld
	}
	_ = unix.Close(w.fd)
}

func (w *ircAuthorityWatch) add(entry IRCAuthorityPath) error {
	path := entry.Path
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	parent := "/"
	remaining := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for steps := 0; len(remaining) != 0; steps++ {
		if steps == 128 || len(w.names) == 128 {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		name := remaining[0]
		remaining = remaining[1:]
		// Watch metadata only on the grant and its containing directory.
		// Higher ancestors (including the user's home) are relevant only
		// for path changes. A shared descriptor keeps its leaf events.
		mask := uint32(ircAuthorityEvents | unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW | unix.IN_MASK_ADD)
		if len(remaining) == 0 {
			mask |= unix.IN_ATTRIB
		}
		descriptor, err := unix.InotifyAddWatch(w.fd, parent, mask)
		if err != nil {
			return err
		}
		names := w.names[int32(descriptor)]
		if names == nil {
			names = make(map[string]supervisor.IRCRoomWatchComponent)
			w.names[int32(descriptor)] = names
		}
		component := entry.Component
		if prior, ok := names[name]; ok && prior != component {
			component = supervisor.IRCRoomComponentShared
		}
		names[name] = component
		current := filepath.Join(parent, name)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			// The next creation of this exact component invalidates admission.
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			parent = current
			continue
		}
		target, err := os.Readlink(current)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(parent, target)
		}
		resolved := filepath.Join(target, filepath.Join(remaining...))
		parent = "/"
		remaining = strings.FieldsFunc(resolved, func(ch rune) bool { return ch == '/' })
	}
	return nil
}

// Drain is also called synchronously at the offer/activation boundary. Once
// loss is observed, another reader cannot turn a drained queue into consent.
func (w *ircAuthorityWatch) drain() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loss != nil {
		return w.loss
	}
	var buffer [16 * 1024]byte
	for range 8 {
		count, err := unix.Read(w.fd, buffer[:])
		if errors.Is(err, unix.EAGAIN) {
			return nil
		}
		if err != nil || count <= 0 {
			return w.rememberLossLocked(ircWatchLoss(supervisor.IRCRoomWatchRead, 0, 0))
		}
		if loss := w.changed(buffer[:count]); loss != nil {
			return w.rememberLossLocked(loss)
		}
	}
	return w.rememberLossLocked(ircWatchLoss(supervisor.IRCRoomWatchDrainLimit, 0, 0))
}

// The waiting and per-effect readers share the first terminal watch result.
func (w *ircAuthorityWatch) rememberLoss(err error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rememberLossLocked(err)
}

func (w *ircAuthorityWatch) rememberLossLocked(err error) error {
	if w.loss == nil {
		// Record the Room reason before a transfer can overtake this
		// terminal observation while Watch is returning.
		if w.observeLoss != nil {
			w.observeLoss(err)
		}
		w.loss = err
	}
	return w.loss
}

func (w *ircAuthorityWatch) changed(events []byte) error {
	for len(events) >= unix.SizeofInotifyEvent {
		wd := int32(binary.NativeEndian.Uint32(events))
		mask := binary.NativeEndian.Uint32(events[4:])
		length := binary.NativeEndian.Uint32(events[12:])
		events = events[unix.SizeofInotifyEvent:]
		if uint64(length) > uint64(len(events)) {
			return ircWatchLoss(supervisor.IRCRoomWatchMalformed, 0, 0)
		}
		if mask&unix.IN_Q_OVERFLOW != 0 {
			return ircWatchLoss(supervisor.IRCRoomWatchOverflow, 0, 0)
		}
		names, known := w.names[wd]
		if !known {
			return ircWatchLoss(supervisor.IRCRoomWatchLost, supervisor.IRCRoomComponentUnknown, ircWatchEvent(mask))
		}
		if mask&(unix.IN_IGNORED|unix.IN_UNMOUNT|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 || length == 0 {
			return ircWatchLoss(supervisor.IRCRoomWatchLost, supervisor.IRCRoomComponentAncestor, ircWatchEvent(mask))
		}
		name, _, terminated := bytes.Cut(events[:length], []byte{0})
		if !terminated {
			return ircWatchLoss(supervisor.IRCRoomWatchMalformed, 0, 0)
		}
		if component, matches := names[string(name)]; matches &&
			!(mask == unix.IN_MOVED_TO && w.publication != nil && w.publication(string(name), component)) {
			return ircWatchLoss(supervisor.IRCRoomWatchComponentChanged, component, ircWatchEvent(mask))
		}
		events = events[length:]
	}
	if len(events) != 0 {
		return ircWatchLoss(supervisor.IRCRoomWatchMalformed, 0, 0)
	}
	return nil
}

func ircWatchEvent(mask uint32) supervisor.IRCRoomWatchEvent {
	switch {
	case mask&unix.IN_UNMOUNT != 0:
		return supervisor.IRCRoomEventUnmount
	case mask&unix.IN_IGNORED != 0:
		return supervisor.IRCRoomEventIgnored
	case mask&(unix.IN_MOVED_FROM|unix.IN_MOVED_TO|unix.IN_MOVE_SELF) != 0:
		return supervisor.IRCRoomEventMove
	case mask&(unix.IN_DELETE|unix.IN_DELETE_SELF) != 0:
		return supervisor.IRCRoomEventDelete
	case mask&unix.IN_CREATE != 0:
		return supervisor.IRCRoomEventCreate
	case mask&unix.IN_ATTRIB != 0:
		return supervisor.IRCRoomEventAttribute
	case mask&unix.IN_MODIFY != 0:
		return supervisor.IRCRoomEventModify
	default:
		return supervisor.IRCRoomEventUnknown
	}
}

func (w *ircAuthorityWatch) wait(ctx context.Context, recheck func(context.Context) error) error {
	next := time.Now().Add(ircAuthorityInterval)
	wake, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return w.rememberLoss(errors.Join(err, ircWatchLoss(supervisor.IRCRoomWatchPoll, 0, 0)))
	}
	defer unix.Close(wake)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		var value [8]byte
		binary.NativeEndian.PutUint64(value[:], 1)
		_, _ = unix.Write(wake, value[:])
		close(closed)
	})
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}, {Fd: int32(wake), Events: unix.POLLIN}}
	for ctx.Err() == nil {
		wait := max(0, time.Until(next))
		_, err := unix.Poll(fds, int((wait+time.Millisecond-1)/time.Millisecond))
		if !errors.Is(err, unix.EINTR) && (err != nil || fds[0].Revents & ^int16(unix.POLLIN) != 0) {
			return w.rememberLoss(ircWatchLoss(supervisor.IRCRoomWatchPoll, 0, 0))
		}
		if err := w.drain(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Unrelated events can wake every poll without changing authority.
		// Recheck on the original schedule after draining those events.
		if time.Now().Before(next) {
			continue
		}
		if err := recheck(ctx); err != nil {
			return w.rememberLoss(err)
		}
		next = time.Now().Add(ircAuthorityInterval)
	}
	return ctx.Err()
}
