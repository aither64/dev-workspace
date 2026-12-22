package snajpruntime

import (
	"context"
	"errors"
	"io"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

const (
	maxScratchEntries = 20_000
	maxScratchDepth   = 64
	scratchReadBatch  = 64
)

// O_PATH lets us inspect each object without opening files for I/O. NO_XDEV
// also rejects same-filesystem bind mounts. O_NOFOLLOW with O_PATH opens a
// final symlink itself without following it.
func openScratchEntry(dir int, name string) (int, error) {
	return unix.Openat2(dir, name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS,
	})
}

type scratchWalk struct {
	ctx        context.Context
	openEntry  func(int, string) (int, error)
	remaining  int
	incomplete bool
	observed   bool
	seen       map[scratchInode]struct{}
	logical    scratchTotal
	allocated  scratchTotal
}

type scratchInode struct {
	device, inode uint64
}

type scratchTotal struct {
	bytes    uint64
	overflow bool
}

func (t *scratchTotal) add(bytes uint64) {
	if math.MaxUint64-t.bytes < bytes {
		t.overflow = true
		return
	}
	t.bytes += bytes
}

func (t scratchTotal) measurement(state MeasurementState) Measurement {
	if t.overflow {
		return Measurement{}
	}
	return Measurement{Value: t.bytes, State: state}
}

func scanScratch(ctx context.Context, roots [2]string, limit int, openEntry func(int, string) (int, error)) ScratchUsage {
	walk := scratchWalk{
		ctx: ctx, openEntry: openEntry, remaining: limit,
		seen: make(map[scratchInode]struct{}),
	}
	for _, root := range roots {
		if !walk.reserve() {
			break
		}
		dir, err := openDirectory(root)
		if err != nil {
			walk.incomplete = true
			continue
		}
		walk.visit(dir, 0)
		unix.Close(dir)
	}
	if !walk.observed {
		return ScratchUsage{}
	}
	state := MeasurementComplete
	if walk.incomplete {
		state = MeasurementPartial
	}
	return ScratchUsage{
		LogicalBytes:   walk.logical.measurement(state),
		AllocatedBytes: walk.allocated.measurement(state),
	}
}

func (w *scratchWalk) reserve() bool {
	if w.ctx.Err() != nil || w.remaining == 0 {
		w.incomplete = true
		return false
	}
	w.remaining--
	return true
}

func (w *scratchWalk) visit(fd, depth int) {
	if w.ctx.Err() != nil {
		w.incomplete = true
		return
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		w.incomplete = true
		return
	}
	w.observed = true
	kind := st.Mode & unix.S_IFMT
	key := scratchInode{uint64(st.Dev), uint64(st.Ino)}
	if _, counted := w.seen[key]; !counted {
		w.seen[key] = struct{}{}
		if kind == unix.S_IFREG {
			w.logical.add(uint64(st.Size))
		}
		if st.Blocks < 0 || uint64(st.Blocks) > math.MaxUint64/512 {
			w.allocated.overflow = true
		} else {
			w.allocated.add(uint64(st.Blocks) * 512)
		}
	}
	if kind != unix.S_IFDIR {
		return
	}
	if depth >= maxScratchDepth {
		w.incomplete = true
		return
	}
	w.readDirectory(fd, depth)
}

func (w *scratchWalk) readDirectory(fd, depth int) {
	reader, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		w.incomplete = true
		return
	}
	dir := os.NewFile(uintptr(reader), "scratch directory")
	defer dir.Close()
	for {
		if w.ctx.Err() != nil {
			w.incomplete = true
			return
		}
		// Read one extra name to distinguish reaching the budget exactly
		// from leaving part of a directory unobserved.
		names, err := dir.Readdirnames(min(scratchReadBatch, w.remaining+1))
		for _, name := range names {
			if !w.reserve() {
				return
			}
			child, err := w.openEntry(reader, name)
			if errors.Is(err, unix.EXDEV) {
				continue
			}
			if err != nil {
				w.incomplete = true
				continue
			}
			w.visit(child, depth+1)
			unix.Close(child)
		}
		if err != nil {
			if err != io.EOF {
				w.incomplete = true
			}
			return
		}
	}
}
