package snajpruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSampleResources(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cpu.stat", "user_usec 30\nusage_usec 42\nsystem_usec 12\n")
	writeFixture(t, dir, "memory.current", "8192\n")
	writeFixture(t, dir, "pids.current", "7\n")
	writeFixture(t, dir, "cgroup.stat", "nr_descendants 0\nnr_dying_descendants 0\n")
	writeFixture(t, dir, "cgroup.procs", "13\n23\n")
	writeFixture(t, dir, "io.stat", "8:0 wios=4 rbytes=2048 wbytes=512 rios=2\n8:16 rbytes=1024 wbytes=0 rios=1 wios=0 dbytes=5\n")
	roots := [2]string{t.TempDir(), t.TempDir()}

	start := time.Now()
	got := SampleResources(t.Context(), dir, roots)
	if got.ObservedAt.Before(start) || got.ObservedAt.After(time.Now()) || got.ObservedAt.Location() != time.UTC {
		t.Fatalf("unexpected observation time %v", got.ObservedAt)
	}
	if got.CPUUsageUsec != complete(42) || got.MemoryBytes != complete(8192) || got.PIDs != complete(7) || got.Processes != complete(2) {
		t.Fatalf("unexpected cgroup counters: %+v", got)
	}
	if want := (IOUsage{complete(3072), complete(512), complete(3), complete(4)}); got.IO != want {
		t.Fatalf("I/O = %+v, want %+v", got.IO, want)
	}
	if got.Scratch.LogicalBytes != complete(0) || got.Scratch.AllocatedBytes.State != MeasurementComplete {
		t.Fatalf("empty scratch: %+v", got.Scratch)
	}
}

func TestCounterAvailability(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "cpu.stat", "usage_usec 0\nuser_usec 0\n")
	writeFixture(t, dir, "memory.current", strings.Repeat("0", maxCounterBytes+1))
	writeFixture(t, dir, "pids.current", "-1\n")

	got := SampleResources(t.Context(), dir, [2]string{})
	if got.CPUUsageUsec != complete(0) || got.MemoryBytes != (Measurement{}) ||
		got.PIDs != (Measurement{}) || got.IO != (IOUsage{}) || got.Scratch != (ScratchUsage{}) {
		t.Fatalf("unexpected counter availability: %+v", got)
	}

	writeFixture(t, dir, "io.stat", "")
	writeFixture(t, dir, "cgroup.stat", "nr_descendants 0\n")
	writeFixture(t, dir, "cgroup.procs", "2\n")
	got = SampleResources(t.Context(), dir, [2]string{})
	if want := (IOUsage{complete(0), complete(0), complete(0), complete(0)}); got.IO != want {
		t.Fatalf("empty io.stat = %+v, want %+v", got.IO, want)
	}
	if got.PIDs != (Measurement{}) || got.Processes != complete(1) {
		t.Fatalf("unavailable task count changed complete process count: %+v", got)
	}

	writeFixture(t, dir, "io.stat", "8:0 rbytes=18446744073709551615 wbytes=11 rios=1 wios=bad\n8:16 rbytes=1 rios=0\n")
	got = SampleResources(t.Context(), dir, [2]string{})
	want := IOUsage{
		WriteBytes:     Measurement{Value: 11, State: MeasurementPartial},
		ReadOperations: complete(1),
	}
	if got.IO != want {
		t.Fatalf("incomplete io.stat = %+v, want %+v", got.IO, want)
	}
}

func TestSampleResourcesProcessAvailability(t *testing.T) {
	text := func(value string) *string { return &value }
	leaf := "nr_descendants 0\nnr_dying_descendants 0\n"
	full := strings.Repeat("1\n", maxCounterBytes/2-1) + "2\n"
	for _, tc := range []struct {
		name       string
		stat, list *string
		want       Measurement
	}{
		{"duplicate and unordered", &leaf, text("23\n2\n23\n1\n2\n"), complete(3)},
		{"exact list byte limit", &leaf, &full, complete(2)},
		{"oversized list", &leaf, text(full + "1\n"), Measurement{}},
		{"missing list", &leaf, nil, Measurement{}},
		{"empty running list", &leaf, text(""), Measurement{}},
		{"unterminated final row", &leaf, text("23\n2"), Measurement{}},
		{"empty row", &leaf, text("23\n\n2\n"), Measurement{}},
		{"nondecimal PID", &leaf, text("23\n0x10\n"), Measurement{}},
		{"zero PID", &leaf, text("23\n0\n"), Measurement{}},
		{"negative PID", &leaf, text("23\n-2\n"), Measurement{}},
		{"overflow PID", &leaf, text("23\n2147483648\n"), Measurement{}},
		{"multiple PID fields", &leaf, text("23 2\n"), Measurement{}},
		{"child cgroup", text("nr_descendants 1\nnr_dying_descendants 0\n"), text("23\n"), Measurement{}},
		{"missing cgroup.stat", nil, text("23\n"), Measurement{}},
		{"missing descendant field", text("nr_dying_descendants 0\n"), text("23\n"), Measurement{}},
		{"duplicate descendant field", text(leaf + "nr_descendants 0\n"), text("23\n"), Measurement{}},
		{"malformed descendant field", text("nr_descendants wrong\n"), text("23\n"), Measurement{}},
		{"unterminated cgroup.stat", text("nr_descendants 0"), text("23\n"), Measurement{}},
		{"oversized cgroup.stat", text(leaf + strings.Repeat("0", maxCounterBytes)), text("23\n"), Measurement{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "pids.current", "9\n")
			writeFixture(t, dir, "cpu.stat", "usage_usec 0\n")
			writeFixture(t, dir, "io.stat", "1:2 rbytes=8 wbytes=0 rios=1 wios=0\n1:3 wbytes=2 rios=2 wios=0\n")
			if tc.stat != nil {
				writeFixture(t, dir, "cgroup.stat", *tc.stat)
			}
			if tc.list != nil {
				writeFixture(t, dir, "cgroup.procs", *tc.list)
			}
			got := SampleResources(t.Context(), dir, [2]string{})
			if got.Processes != tc.want || got.PIDs != complete(9) || got.CPUUsageUsec != complete(0) ||
				got.IO.ReadBytes != (Measurement{Value: 8, State: MeasurementPartial}) || got.MemoryBytes != (Measurement{}) {
				t.Fatalf("sample = %+v, want processes %+v and independent counters", got, tc.want)
			}
		})
	}
}

func TestScratchCountsUniqueVisibleInodes(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	file := writeFixture(t, a, "file", strings.Repeat("x", 8192))
	if err := os.Link(file, filepath.Join(b, "hardlink")); err != nil {
		t.Fatal(err)
	}
	sparse := writeFixture(t, b, "sparse", "")
	if err := os.Truncate(sparse, 8<<20); err != nil {
		t.Fatal(err)
	}
	outside := writeFixture(t, t.TempDir(), "outside", strings.Repeat("x", 32768))
	link := filepath.Join(a, "symlink")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	mountedDir := filepath.Join(a, "mounted")
	nestedDir := filepath.Join(a, "nested")
	for _, path := range []string{mountedDir, nestedDir} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	nested := writeFixture(t, nestedDir, "other-file", "xyz")
	writeFixture(t, mountedDir, "other-tree", "must be excluded")
	writeFixture(t, b, "mounted-file", "must also be excluded")
	openEntry := func(dir int, name string) (int, error) {
		if name == "mounted" || name == "mounted-file" {
			return -1, unix.EXDEV
		}
		return openScratchEntry(dir, name)
	}

	got := scanScratch(t.Context(), [2]string{a, b}, maxScratchEntries, openEntry)
	var blocks uint64
	for _, path := range []string{a, b, file, sparse, link, nestedDir, nested} {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			t.Fatal(err)
		}
		blocks += uint64(st.Blocks)
	}
	want := ScratchUsage{LogicalBytes: complete((8 << 20) + 8192 + 3), AllocatedBytes: complete(blocks * 512)}
	if got != want {
		t.Fatalf("scratch = %+v, want %+v", got, want)
	}
}

// NixOS provides a same-device mount over /nix/store on the development host.
// Use existing mount metadata when available without setting up a mount.
func TestScratchOpenRejectsSameDeviceMount(t *testing.T) {
	var parent, child unix.Statx_t
	for path, stat := range map[string]*unix.Statx_t{"/nix": &parent, "/nix/store": &child} {
		if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, stat); err != nil ||
			stat.Mask&unix.STATX_MNT_ID == 0 {
			t.Skip("same-device mount fixture unavailable")
		}
	}
	if parent.Mnt_id == child.Mnt_id || parent.Dev_major != child.Dev_major || parent.Dev_minor != child.Dev_minor {
		t.Skip("same-device mount fixture unavailable")
	}
	dir, err := openDirectory("/nix")
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dir)
	fd, err := openScratchEntry(dir, "store")
	if err == nil {
		unix.Close(fd)
	}
	if !errors.Is(err, unix.EXDEV) {
		t.Fatalf("opening across same-device mount returned %v, want EXDEV", err)
	}
}

func TestScratchBudgetAndCancellation(t *testing.T) {
	roots := [2]string{t.TempDir(), t.TempDir()}
	writeFixture(t, roots[0], "visible", "one")
	writeFixture(t, roots[1], "visible", "four")
	for _, tc := range []struct {
		name  string
		limit int
		want  Measurement
	}{
		{"incomplete", 2, Measurement{Value: 3, State: MeasurementPartial}},
		{"exact", 4, complete(7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scanScratch(t.Context(), roots, tc.limit, openScratchEntry)
			if got.LogicalBytes != tc.want || got.AllocatedBytes.State != tc.want.State {
				t.Fatalf("budget result = %+v, logical want %+v", got, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	calls := 0
	openEntry := func(dir int, name string) (int, error) {
		calls++
		cancel()
		return openScratchEntry(dir, name)
	}
	got := scanScratch(ctx, roots, maxScratchEntries, openEntry)
	if calls != 1 || got.LogicalBytes != (Measurement{State: MeasurementPartial}) ||
		got.AllocatedBytes.State != MeasurementPartial {
		t.Fatalf("canceled scratch = %+v, attempted %d entries", got, calls)
	}
	if got := SampleResources(ctx, roots[0], roots); got.Scratch != (ScratchUsage{}) || got.ObservedAt.IsZero() {
		t.Fatalf("pre-canceled sample = %+v", got)
	}
}

func TestScratchDepthAndMissingRoot(t *testing.T) {
	root := t.TempDir()
	path := root
	for range maxScratchDepth {
		path = filepath.Join(path, "d")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, path, "beyond-depth", "not counted")
	other := t.TempDir()
	writeFixture(t, other, "visible", "seen")
	got := SampleResources(t.Context(), "", [2]string{root, other}).Scratch
	if got.LogicalBytes != (Measurement{Value: 4, State: MeasurementPartial}) {
		t.Fatalf("depth limit result = %+v", got)
	}
	if got := SampleResources(t.Context(), "", [2]string{other, filepath.Join(root, "missing")}).Scratch; got.LogicalBytes != (Measurement{Value: 4, State: MeasurementPartial}) {
		t.Fatalf("missing root result = %+v", got)
	}
}

func writeFixture(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
