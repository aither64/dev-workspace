package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const snajpagentResourceTimeout = 5 * time.Second

var errSnajpagentResourceSource = fmt.Errorf("%w: resource source changed", sessionlaunch.ErrHeld)

type snajpagentResourceHost interface {
	snajpagentHistoryHost
	ValidateRequest(supervisor.Descriptor, hostcontroller.RequestRef) error
}

type snajpagentResourceReader struct {
	host          snajpagentResourceHost
	hostStateRoot string
	cgroupRoot    string
	scratchMounts func(int32) [2]string
	connectOwner  func(context.Context, string, string, ownerlaunch.Owner, string) (func(context.Context) error, func(), error)
}

func newSnajpagentResourceReader(host snajpagentResourceHost, hostStateRoot string) snajpagentResourceReader {
	return snajpagentResourceReader{
		host: host, hostStateRoot: hostStateRoot, cgroupRoot: "/sys/fs/cgroup",
		scratchMounts: snajpagentScratchMounts,
		connectOwner: func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (func(context.Context) error, func(), error) {
			client, recheck, err := ownerlaunch.ConnectView(ctx, dotdir, executable, owner, group)
			if err != nil {
				return nil, nil, err
			}
			return recheck, func() { _ = client.Close() }, nil
		},
	}
}

// A prior observation is private, minted only by a complete running join.
// Paths and identities in its source are never part of the measured values.
type snajpagentResourceSample struct {
	source snajpagentResourceSource
	values snajpruntime.ResourceSample
	dirs   [3]os.FileInfo // cgroup, tmp, var-tmp
}

type snajpagentResourceSource struct {
	spec       sessionlaunch.Spec
	running    hostcontroller.HostObservation
	supervisor supervisor.Observation
	worker     supervisor.WorkerRequestRef
	owner      ownerlaunch.Owner
}

type snajpagentResourceObservation struct {
	sample     snajpagentResourceSample
	historical bool
}

// observe borrows an already admitted original Ready lead. The caller retains
// its locks and supplies a recheck of the same custody and current read grant.
// A stopped result can use only a prior observation of that exact source.
func (r snajpagentResourceReader) observe(ctx context.Context, lead sessionlaunch.LeadCustody,
	admit func(context.Context) error, previous *snajpagentResourceSample, reuse bool,
) (snajpagentResourceObservation, error) {
	var zero snajpagentResourceObservation
	ctx, cancel := context.WithTimeout(ctx, snajpagentResourceTimeout)
	defer cancel()

	spec := lead.Spec
	instance := filepath.Join(r.hostStateRoot, "instances", lead.Host.InstanceID)
	group := "/system.slice/workspace-snajpagent-session@" + lead.Host.InstanceID + ".service"
	if r.host == nil || admit == nil || !filepath.IsAbs(r.hostStateRoot) || filepath.Clean(r.hostStateRoot) != r.hostStateRoot ||
		r.hostStateRoot == "/" || spec.InstanceDirectory != instance ||
		lead.Phase != sessionlaunch.InputProved || lead.Binding.State != "ready" || lead.Binding.Revision != 3 ||
		lead.Running.Outcome != hostcontroller.Running || lead.Running.RequestRef != lead.Host ||
		lead.Running.MainPID <= 0 || lead.Running.ControlGroup != group || filepath.Clean(group) != group ||
		lead.Running.BootID == "" || lead.Running.InvocationID == "" {
		return zero, sessionlaunch.ErrHeld
	}
	if ctx.Err() != nil || admit(ctx) != nil || ctx.Err() != nil ||
		r.host.ValidateRequest(spec.Descriptor, lead.Host) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	fresh, err := r.host.Inspect(ctx, lead.Host)
	if err != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if fresh.InvocationRef != lead.Running.InvocationRef {
		return zero, errSnajpagentResourceSource
	}
	source := snajpagentResourceSource{
		spec: spec, running: lead.Running, supervisor: lead.Supervisor, worker: lead.Worker, owner: lead.Owner,
	}
	if fresh.Outcome == hostcontroller.Stopped {
		if fresh.MainPID != 0 || previous == nil || previous.source != source || previous.values.ObservedAt.IsZero() ||
			admit(ctx) != nil || ctx.Err() != nil {
			return zero, sessionlaunch.ErrHeld
		}
		return snajpagentResourceObservation{sample: *previous, historical: true}, nil
	}
	if r.connectOwner == nil || r.scratchMounts == nil {
		return zero, sessionlaunch.ErrHeld
	}
	if fresh.Outcome == hostcontroller.Running && fresh.MainPID != lead.Running.MainPID {
		return zero, errSnajpagentResourceSource
	}
	if _, err := verifySnajpagentRunningOwner(ctx, r.host, lead, fresh); err != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}

	// The production connector does one passive hello, then checks the same
	// kernel peer, process birth, executable, writer lock and cgroup at use.
	recheckOwner, closeOwner, err := r.connectOwner(ctx,
		filepath.Join(instance, "members", "lead", "dotdir"), filepath.Join(spec.Descriptor.AppStorePath, "bin", "snajpagent"), lead.Owner, group)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	defer closeOwner()

	cgroup := filepath.Join(r.cgroupRoot, group)
	scratch := [2]string{filepath.Join(instance, "tmp"), filepath.Join(instance, "var-tmp")}
	paths := [...]string{cgroup, scratch[0], scratch[1]}
	mounts := r.scratchMounts(lead.Owner.PID)
	if previous != nil && previous.source != source {
		return zero, errSnajpagentResourceSource
	}
	if previous != nil && reuse {
		if admit(ctx) != nil || recheckOwner(ctx) != nil || ctx.Err() != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if !sameSnajpagentResourceDirs(paths, previous.dirs) ||
			!sameSnajpagentScratchMounts(mounts, [2]os.FileInfo{previous.dirs[1], previous.dirs[2]}) {
			return zero, errSnajpagentResourceSource
		}
		return snajpagentResourceObservation{sample: *previous}, nil
	}
	var sources [len(paths)]os.FileInfo
	for i, path := range paths {
		dir, err := os.OpenFile(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		if err != nil {
			if previous != nil {
				return zero, errSnajpagentResourceSource
			}
			return zero, sessionlaunch.ErrHeld
		}
		defer dir.Close()
		sources[i], err = dir.Stat()
		if err != nil {
			return zero, sessionlaunch.ErrHeld
		}
		if previous != nil && !os.SameFile(sources[i], previous.dirs[i]) {
			return zero, errSnajpagentResourceSource
		}
	}
	// A running bind can still point to the old inode after the backing
	// name was replaced. Walk the worker's mounts only after joining them
	// to the corresponding held backing directories.
	backing := [2]os.FileInfo{sources[1], sources[2]}
	if admit(ctx) != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if !sameSnajpagentScratchMounts(mounts, backing) {
		return zero, errSnajpagentResourceSource
	}
	values := snajpruntime.SampleResources(ctx, cgroup, mounts)
	if ctx.Err() != nil || r.host.ValidateRequest(spec.Descriptor, lead.Host) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	fresh, err = r.host.Inspect(ctx, lead.Host)
	if err != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if _, err := verifySnajpagentRunningOwner(ctx, r.host, lead, fresh); err != nil ||
		admit(ctx) != nil || recheckOwner(ctx) != nil || ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if !sameSnajpagentScratchMounts(mounts, backing) || !sameSnajpagentResourceDirs(paths, sources) {
		return zero, errSnajpagentResourceSource
	}
	if ctx.Err() != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return snajpagentResourceObservation{sample: snajpagentResourceSample{source: source, values: values, dirs: sources}}, nil
}

func sameSnajpagentResourceDirs(paths [3]string, sources [3]os.FileInfo) bool {
	for i, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !os.SameFile(sources[i], info) {
			return false
		}
	}
	return true
}

// The kernel's proc root link resolves in this original worker's mount
// namespace. Compare the directory leaves without following final symlinks.
func snajpagentScratchMounts(pid int32) [2]string {
	root := filepath.Join("/proc", strconv.FormatInt(int64(pid), 10), "root")
	return [2]string{filepath.Join(root, "tmp"), filepath.Join(root, "var", "tmp")}
}

func sameSnajpagentScratchMounts(mounts [2]string, sources [2]os.FileInfo) bool {
	for i, path := range mounts {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !os.SameFile(info, sources[i]) {
			return false
		}
	}
	return true
}
