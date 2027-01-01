package sessionlaunch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const continuationLimit = 64 << 10

// ContinuationReadLimit bounds inventory reads. Canonical decoding applies
// the smaller limit to every record outside the fixed-primary Full case.
const ContinuationReadLimit = 128 << 10

// Full room workers are independent processes. The Codex child thread
// reservation only sizes the initial preset. Bound the persisted resume
// cohort separately to fit the continuation record.
const MaxRoomPeers = 12

type continuation struct {
	Schema     int                             `json:"schema"`
	Spec       Spec                            `json:"spec"`
	Phase      Phase                           `json:"phase"`
	Host       *hostcontroller.RequestRef      `json:"host,omitempty"`
	Running    *hostcontroller.HostObservation `json:"running,omitempty"`
	Supervisor *supervisor.Observation         `json:"supervisor,omitempty"`
	Worker     *supervisor.WorkerRequestRef    `json:"worker,omitempty"`
	Owner      *ownerlaunch.Owner              `json:"owner,omitempty"`
	Input      *sessionview.Receipt            `json:"input,omitempty"`
	Resume     *ManagedResumeRecord            `json:"resume,omitempty"`
}

func (r continuation) sizeLimit() int {
	if r.Resume != nil && (r.Phase == InputProved || r.Phase == ForkProved && r.Spec.isWholeTeamFork()) {
		request := r.Resume.Request
		linked := r.Schema == 4 && request.Recovery == nil && request.Cold == nil && request.Update == nil && request.Archive != nil && request.Archive.Valid() ||
			r.Schema == 5 && request.Recovery == nil && request.Archive == nil && request.Update == nil && request.Cold != nil &&
				request.Cold.Valid() && request.Cold.OperationID == request.OperationID ||
			r.Schema == 6 && r.Phase == InputProved && !r.Spec.isFork() &&
				request.Recovery == nil && request.Archive == nil && request.Cold == nil && request.Update != nil &&
				request.Update.Valid() && request.Update.OperationID == request.OperationID &&
				request.Spec.Worker.ManagedResume.UpdateOperationID == request.OperationID &&
				request.Spec.Worker.ManagedResume.Predecessor.Host.Descriptor.AppStorePath != "" &&
				request.Spec.Worker.ManagedResume.Predecessor.Host.Descriptor.AppStorePath != request.Spec.Descriptor.AppStorePath ||
			r.Schema == 7 && request.Archive == nil && request.Cold == nil && request.Update == nil && request.Recovery != nil &&
				request.Recovery.Valid() && request.Recovery.OperationID == request.OperationID && request.memberCount() == 8
		peers := request.memberCount()
		if linked && peers >= 5 && peers <= MaxRoomPeers &&
			r.Spec.Worker.FixedPrimarySelection && request.Spec.Worker.FixedPrimarySelection &&
			(request.Update != nil || request.Recovery != nil || r.Spec.Descriptor.AppStorePath == request.Spec.Descriptor.AppStorePath ||
				(r.Schema == 4 || r.Schema == 5) && !r.Spec.isFork() &&
					request.Spec.Worker.ManagedResume.Predecessor.Host.Descriptor.AppStorePath == request.Spec.Descriptor.AppStorePath) {
			return ContinuationReadLimit
		}
	}
	return continuationLimit
}

func (r continuation) validate(spec Spec) error {
	if r.Spec != spec {
		return ErrConflict
	}
	proved := r.Phase == InputProved || r.Phase == ForkProved
	var requireHost, requireRunning, requireSupervisor, requireWorker, requireOwner bool
	switch r.Phase {
	case InputProved, ForkProved, LeadProved:
		requireOwner = true
		fallthrough
	case WorkerIssued:
		requireWorker = true
		fallthrough
	case HostReady:
		requireSupervisor = true
		fallthrough
	case HostRunning:
		requireRunning = true
		fallthrough
	case HostIssued:
		requireHost = true
	case Accepted:
	default:
		return ErrConflict
	}
	if (r.Host != nil) != requireHost || (r.Running != nil) != requireRunning ||
		(r.Supervisor != nil) != requireSupervisor ||
		(r.Worker != nil) != requireWorker || (r.Owner != nil) != requireOwner ||
		(r.Input != nil) != (r.Phase == InputProved) ||
		(proved && (r.Phase == ForkProved) != spec.isFork()) {
		return ErrConflict
	}
	if (requireHost && !hostRefMatches(*r.Host, spec.Descriptor)) ||
		(requireRunning && !runningMatches(*r.Running, *r.Host)) ||
		(requireSupervisor && (!supervisorMatches(*r.Supervisor, *r.Host, spec.Descriptor) ||
			r.Supervisor.BootID != r.Running.BootID || r.Supervisor.InvocationID != r.Running.InvocationID ||
			r.Supervisor.PID != r.Running.MainPID)) ||
		(requireOwner && !ownerMatches(*r.Owner, *r.Supervisor)) ||
		(requireOwner && !spec.Worker.ForkRole.IsZero() && r.Owner.SessionID != spec.Worker.ForkRole.Child) ||
		(r.Input != nil && !inputMatches(*r.Input, spec.InitialOperationID)) {
		return ErrConflict
	}
	if requireWorker {
		expected, err := supervisor.LeadStageRef(*r.Supervisor, spec.Worker)
		if err != nil || *r.Worker != expected {
			return ErrConflict
		}
	}
	if r.Resume == nil {
		if r.Schema != 1 {
			return ErrConflict
		}
	} else {
		if r.Schema != r.Resume.Request.continuationSchema() || !proved || r.Resume.validate(r) != nil {
			return ErrConflict
		}
	}
	return nil
}

func (r continuation) custody() LeadCustody {
	proof := LeadCustody{Spec: r.Spec, Phase: r.Phase}
	if r.Phase == ForkProved {
		worker := r.Spec.Worker
		proof.forkOrigin = ForkWriterOrigin{Child: worker.Fork.Child, Operation: worker.Fork.Operation, SeedSHA256: worker.ManagedNewV1}
		if role := worker.ForkRole; !role.IsZero() {
			proof.forkOrigin = ForkWriterOrigin{Child: role.Child, Operation: role.Operation, SeedSHA256: role.SHA256, Role: role}
		}
	}
	if r.Host != nil {
		proof.Host = *r.Host
	}
	if r.Running != nil {
		proof.Running = *r.Running
	}
	if r.Supervisor != nil {
		proof.Supervisor = *r.Supervisor
	}
	if r.Worker != nil {
		proof.Worker = *r.Worker
	}
	if r.Owner != nil {
		proof.Owner = *r.Owner
	}
	if r.Input != nil {
		proof.Input = *r.Input
	}
	return proof
}

func (r continuation) custodyWithBinding(binding session.BackendBinding) LeadCustody {
	proof := r.custody()
	proof.Binding = binding
	return proof
}

func (c *Controller) currentCustody(ctx context.Context, r *continuation, binding session.BackendBinding) (LeadCustody, error) {
	lead, _, _, err := c.resolveResumeChain(ctx, *r, binding, r.Resume)
	return lead, err
}

func (r continuation) progress(binding session.BackendBinding) Progress {
	out := Progress{Phase: r.Phase, Binding: binding}
	if r.Host != nil {
		out.Host = *r.Host
	}
	if r.Supervisor != nil {
		out.Observed = *r.Supervisor
	}
	if r.Worker != nil {
		out.Worker = *r.Worker
	}
	if r.Owner != nil {
		out.Lead = *r.Owner
	}
	if r.Input != nil {
		out.Input = *r.Input
	}
	if binding.Revision == 3 && binding.State == "ready" {
		out.Phase = Ready
	}
	return out
}

func (c *Controller) continuationPath(spec Spec) (string, error) {
	if err := spec.validate(c.Bindings.Workspace); err != nil {
		return "", err
	}
	return c.continuationPathForSlug(spec.Descriptor.Slug)
}

func (c *Controller) continuationPathForSlug(slug string) (string, error) {
	if !absolute(c.Bindings.Root) || c.Bindings.Root == "/" || !absolute(c.Bindings.Workspace) || !session.ValidSlug(slug) {
		return "", ErrConflict
	}
	base := userstate.WorkspaceDirectory(c.Bindings.Root, "snajpagent", c.Bindings.Workspace)
	return filepath.Join(base, "creation", slug+".json"), nil
}

func (c *Controller) load(spec Spec) (*continuation, error) {
	path, err := c.continuationPath(spec)
	if err != nil {
		return nil, err
	}
	record, err := readContinuation(path)
	if err != nil {
		return nil, err
	}
	if err := record.validate(spec); err != nil {
		return nil, err
	}
	return record, nil
}

// checkContinuationAbsence confirms a clean empty slot under the caller's
// locks. A dangling parent can also cause ENOENT from the continuation read.
func (c *Controller) checkContinuationAbsence(spec Spec, path string) error {
	for dir := filepath.Dir(path); dir != c.Bindings.Root; dir = filepath.Dir(dir) {
		_, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: prior continuation directory: %w", ErrHeld, err)
		}
		if err := privateDirectory(dir); err != nil {
			return fmt.Errorf("%w: prior continuation directory: %w", ErrHeld, err)
		}
		break
	}
	if _, err := c.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
		return ErrHeld
	}
	return nil
}

func readContinuation(path string) (*continuation, error) {
	directory := filepath.Dir(path)
	if err := privateDirectory(directory); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, err
	}
	if stat.Uid != uint32(os.Geteuid()) || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 {
		return nil, ErrConflict
	}
	data, err := io.ReadAll(io.LimitReader(file, ContinuationReadLimit+1))
	if err != nil {
		return nil, err
	}
	var record continuation
	if len(data) > ContinuationReadLimit || json.Unmarshal(data, &record) != nil {
		return nil, ErrConflict
	}
	// The internal writer emits one exact encoding. Re-encoding rejects
	// unknown, repeated, aliased or omitted fields in the private record.
	canonical, err := encode(record)
	if err != nil || !bytes.Equal(data, canonical) {
		return nil, ErrConflict
	}
	return &record, nil
}

func (c *Controller) begin(spec Spec) (*continuation, error) {
	if _, err := c.Bindings.LoadRetained(spec.Descriptor.Slug); !errors.Is(err, agentbackend.ErrNotBound) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: binding has no creation continuation", ErrHeld)
	}
	path, err := c.continuationPath(spec)
	if err != nil {
		return nil, err
	}
	if err := ensureCreationDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	record := continuation{Schema: 1, Spec: spec, Phase: Accepted}
	if err := publish(path, record, true); err != nil {
		if errors.Is(err, os.ErrExist) {
			return c.load(spec)
		}
		return nil, err
	}
	return &record, nil
}

func (c *Controller) checkpoint(current *continuation, change func(*continuation)) error {
	next := *current
	change(&next)
	if err := next.validate(current.Spec); err != nil {
		return err
	}
	path, err := c.continuationPath(current.Spec)
	if err != nil {
		return err
	}
	if err := publish(path, next, false); err != nil {
		return err
	}
	*current = next
	return nil
}

func encode(record continuation) ([]byte, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	if len(data) >= record.sizeLimit() {
		return nil, fmt.Errorf("%w: creation continuation exceeds its record limit", ErrConflict)
	}
	return append(data, '\n'), nil
}

func publish(path string, record continuation, first bool) error {
	data, err := encode(record)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := privateDirectory(directory); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".creation-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if first {
		if err := os.Link(file.Name(), path); err != nil {
			return err
		}
		if err := os.Remove(file.Name()); err != nil {
			return err
		}
	} else if err := os.Rename(file.Name(), path); err != nil {
		return err
	}

	return syncDirectory(directory)
}

func ensureCreationDirectory(directory string) error {
	namespace := filepath.Dir(filepath.Dir(directory))
	for _, path := range []string{namespace, filepath.Dir(directory), directory} {
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := privateDirectory(path); err != nil {
			return err
		}
		if err := syncDirectory(filepath.Dir(path)); err != nil {
			return err
		}
	}
	return nil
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
	name, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if name != path {
		return ErrConflict
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Uid != uint32(os.Geteuid()) || stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o777 != 0o700 {
		return ErrConflict
	}
	return nil
}
