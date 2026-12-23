package snajpruntime

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const maxCounterBytes = 64 << 10

type MeasurementState uint8

const (
	MeasurementUnavailable MeasurementState = iota
	MeasurementPartial
	MeasurementComplete
)

// Measurement carries a value only when State is complete or partial. A
// partial value is the subtotal of the data that could be observed.
type Measurement struct {
	Value uint64
	State MeasurementState
}

type IOUsage struct {
	ReadBytes, WriteBytes           Measurement
	ReadOperations, WriteOperations Measurement
}

// ScratchUsage counts logical regular-file bytes and allocated blocks of
// visible inodes. An inode seen through both roots contributes only once.
type ScratchUsage struct {
	LogicalBytes, AllocatedBytes Measurement
}

type ResourceSample struct {
	ObservedAt   time.Time
	CPUUsageUsec Measurement
	MemoryBytes  Measurement
	PIDs         Measurement // Cgroup tasks, including threads.
	Processes    Measurement // Unique processes, only for a verified leaf cgroup.
	IO           IOUsage
	Scratch      ScratchUsage
}

// SampleResources passively samples one host invocation on Linux. The caller
// must pass a cgroup directory and two backing scratch directories already
// verified for that invocation. The caller owns authorization, checking whether
// the invocation is still current, and any caching. ObservedAt is the start of
// the sample. The live counters and filesystem walk are not an atomic snapshot.
func SampleResources(ctx context.Context, cgroupDir string, scratchRoots [2]string) ResourceSample {
	result := ResourceSample{ObservedAt: time.Now().UTC()}
	if ctx.Err() != nil {
		return result
	}
	if fd, err := openDirectory(cgroupDir); err == nil {
		defer unix.Close(fd)
		result.CPUUsageUsec = parseNamedCounter(readCounter(ctx, fd, "cpu.stat"), "usage_usec")
		result.MemoryBytes = parseScalar(readCounter(ctx, fd, "memory.current"))
		result.PIDs = parseScalar(readCounter(ctx, fd, "pids.current"))
		result.IO = parseIO(readCounter(ctx, fd, "io.stat"))
		result.Processes = sampleProcesses(ctx, fd)
	}
	result.Scratch = scanScratch(ctx, scratchRoots, maxScratchEntries, openScratchEntry)
	return result
}

func openDirectory(path string) (int, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return -1, unix.EINVAL
	}
	return unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func readCounter(ctx context.Context, dir int, name string) *string {
	if ctx.Err() != nil {
		return nil
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCounterBytes+1))
	if err != nil || len(data) > maxCounterBytes || ctx.Err() != nil {
		return nil
	}
	s := string(data)
	return &s
}

func complete(value uint64) Measurement {
	return Measurement{Value: value, State: MeasurementComplete}
}

func parseScalar(data *string) Measurement {
	if data == nil {
		return Measurement{}
	}
	return parseUnsigned(strings.TrimSpace(*data))
}

func parseUnsigned(value string) Measurement {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return Measurement{}
	}
	return complete(n)
}

func parseNamedCounter(data *string, name string) Measurement {
	var measurement Measurement
	if data == nil {
		return measurement
	}
	found := false
	for line := range strings.SplitSeq(*data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != name {
			continue
		}
		if found || len(fields) != 2 {
			return Measurement{}
		}
		measurement = parseUnsigned(fields[1])
		found = true
	}
	return measurement
}

func sampleProcesses(ctx context.Context, dir int) Measurement {
	stat := readCounter(ctx, dir, "cgroup.stat")
	if stat == nil || !strings.HasSuffix(*stat, "\n") || parseNamedCounter(stat, "nr_descendants") != complete(0) {
		return Measurement{}
	}
	// cgroup.procs lists only this group. Linux can repeat an ID during a
	// read, so count unique positive PIDs and require a complete line for each.
	data := readCounter(ctx, dir, "cgroup.procs")
	if data == nil || !strings.HasSuffix(*data, "\n") {
		return Measurement{}
	}
	seen := make(map[uint64]struct{})
	for line := range strings.SplitSeq(strings.TrimSuffix(*data, "\n"), "\n") {
		// Linux pid_t is signed, and zero is not a visible process ID.
		pid, err := strconv.ParseUint(line, 10, 31)
		if err != nil || pid == 0 {
			return Measurement{}
		}
		seen[pid] = struct{}{}
	}
	return complete(uint64(len(seen)))
}

func parseIO(data *string) IOUsage {
	if data == nil {
		return IOUsage{}
	}
	names := [...]string{"rbytes", "wbytes", "rios", "wios"}
	var totals [len(names)]uint64
	var observed [len(names)]int
	var overflow [len(names)]bool
	type blockDevice struct{ major, minor uint64 }
	devices := make(map[blockDevice]bool)
	for line := range strings.SplitSeq(*data, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		major, minor, ok := strings.Cut(fields[0], ":")
		majorID, majorErr := strconv.ParseUint(major, 10, 32)
		minorID, minorErr := strconv.ParseUint(minor, 10, 32)
		device := blockDevice{majorID, minorID}
		if !ok || majorErr != nil || minorErr != nil || devices[device] {
			return IOUsage{}
		}
		devices[device] = true
		row := make(map[string]string, len(fields)-1)
		for _, field := range fields[1:] {
			key, value, _ := strings.Cut(field, "=")
			if _, duplicate := row[key]; duplicate {
				value = ""
			}
			row[key] = value
		}
		for i, name := range names {
			cell := parseUnsigned(row[name])
			if cell.State == MeasurementUnavailable {
				continue
			}
			observed[i]++
			if math.MaxUint64-totals[i] < cell.Value {
				overflow[i] = true
			} else {
				totals[i] += cell.Value
			}
		}
	}
	var result [len(names)]Measurement
	for i, total := range totals {
		switch {
		case !overflow[i] && observed[i] == len(devices):
			result[i] = complete(total)
		case !overflow[i] && observed[i] > 0:
			result[i] = Measurement{Value: total, State: MeasurementPartial}
		}
	}
	return IOUsage{ReadBytes: result[0], WriteBytes: result[1], ReadOperations: result[2], WriteOperations: result[3]}
}
