//go:build linux

package supervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	workerRecordName  = "worker-launch.json"
	workerRecordLimit = 128 << 10 // Includes the native name and absolute paths after JSON escaping.
	workerConfigLimit = 64 << 10  // Native INI file limit.
)

type workerBinding struct {
	Observation       `json:"host"`
	InstanceDirectory string `json:"instance_directory"`
	Executable        string `json:"executable"`
	AuthDirectory     string `json:"auth_directory,omitempty"`
	EnvironmentDigest string `json:"environment_digest"`
}

type workerAttempt struct {
	Schema        int               `json:"schema"`
	Binding       workerBinding     `json:"binding"`
	Request       WorkerRequest     `json:"request"`
	State         WorkerState       `json:"state"`
	Owner         ownerlaunch.Owner `json:"owner"`
	PreviousOwner ownerlaunch.Owner `json:"previous_owner"`
}

func (r workerAttempt) receipt() WorkerReceipt {
	return WorkerReceipt{RequestID: r.Request.ID, State: r.State, Owner: r.Owner, PreviousOwner: r.PreviousOwner}
}

func (r workerAttempt) completeOwner() bool {
	return completeWorkerOwner(r.Owner, r.Binding.BootID) &&
		(r.Request.ForkRole.IsZero() || r.Owner.SessionID == r.Request.ForkRole.Child) &&
		(r.Request.Action == WorkerStart ||
			r.Owner.SessionID == r.Request.SessionID && r.Owner.InstanceID != r.PreviousOwner.InstanceID)
}

func completeWorkerOwner(owner ownerlaunch.Owner, bootID string) bool {
	return invocationPattern.MatchString(owner.SessionID) && invocationPattern.MatchString(owner.InstanceID) &&
		owner.PID > 0 && owner.StartTicks != 0 && owner.BootID == bootID
}

func readWorkerAttempt(directory string, binding workerBinding, member string) (workerAttempt, error) {
	path := filepath.Join(directory, workerRecordName)
	content, err := readPrivateWorkerFile(path, workerRecordLimit)
	if err != nil {
		return workerAttempt{}, err
	}
	record, err := decodeWorkerAttempt(content)
	if err != nil {
		return workerAttempt{}, err
	}
	if err := record.validateBinding(binding, member); err != nil {
		return workerAttempt{}, err
	}
	return record, nil
}

func decodeWorkerAttempt(content []byte) (workerAttempt, error) {
	var record workerAttempt
	if len(content) > workerRecordLimit || json.Unmarshal(content, &record) != nil {
		return workerAttempt{}, fmt.Errorf("%w: malformed worker record", ErrWorkerHeld)
	}
	// The writer always emits canonical JSON. Requiring those exact bytes also
	// rejects unknown and duplicate keys, aliases, and null scalar fields.
	encoded, err := encodeWorkerAttempt(record)
	if err != nil || !bytes.Equal(content, encoded) {
		return workerAttempt{}, fmt.Errorf("%w: worker record does not match the admitted invocation", ErrWorkerHeld)
	}
	return record, nil
}

func (record workerAttempt) validateBinding(binding workerBinding, member string) error {
	if record.Schema != 1 || record.Binding != binding ||
		record.Request.Member != member || record.Request.validate(binding.Descriptor.Workspace) != nil {
		return fmt.Errorf("%w: worker record does not match the admitted invocation", ErrWorkerHeld)
	}
	previousBoot := binding.BootID
	if !record.Request.ManagedResume.IsZero() {
		previousBoot = record.Request.ManagedResume.Owner.BootID
	}
	if record.Request.Action == WorkerStart && record.PreviousOwner != (ownerlaunch.Owner{}) ||
		record.Request.Action == WorkerResume && (!completeWorkerOwner(record.PreviousOwner, previousBoot) ||
			record.PreviousOwner.SessionID != record.Request.SessionID ||
			!record.Request.ManagedResume.IsZero() && record.PreviousOwner != record.Request.ManagedResume.Owner) {
		return fmt.Errorf("%w: worker record does not match the retained predecessor", ErrWorkerHeld)
	}
	if record.Request.managed() && binding.AuthDirectory == "" {
		return fmt.Errorf("%w: managed New attempt lacks workspace auth custody", ErrWorkerHeld)
	}
	switch record.State {
	case WorkerPending:
		if record.Owner != (ownerlaunch.Owner{}) {
			return fmt.Errorf("%w: pending record contains a launch outcome", ErrWorkerHeld)
		}
	case WorkerUnknown, WorkerRefused:
	case WorkerReady:
		if !record.completeOwner() {
			return fmt.Errorf("%w: ready record lacks exact native owner identity", ErrWorkerHeld)
		}
	default:
		return fmt.Errorf("%w: unrecognized worker state", ErrWorkerHeld)
	}
	return nil
}

func encodeWorkerAttempt(record workerAttempt) ([]byte, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	if len(data) >= workerRecordLimit {
		return nil, errors.New("worker launch record is too large")
	}
	return append(data, '\n'), nil
}

func writeWorkerAttempt(directory string, record workerAttempt, syncDir func(string) error) error {
	data, err := encodeWorkerAttempt(record)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".worker-launch-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := syncWorkerFile(file, data); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(directory, workerRecordName)); err != nil {
		return err
	}
	return syncDir(directory)
}

func configSnapshot(directory, requestID string) string {
	return filepath.Join(directory, "config-"+requestID+".ini")
}

func readWorkerConfig(path, digest string) ([]byte, error) {
	data, err := readPrivateWorkerFile(path, workerConfigLimit)
	if err != nil {
		return nil, err
	}
	if err := validateWorkerConfig(data, digest); err != nil {
		return nil, err
	}
	return data, nil
}

func validateWorkerConfig(data []byte, digest string) error {
	if len(data) > workerConfigLimit || sumHex(data) != digest {
		return fmt.Errorf("%w: worker config digest differs", ErrWorkerConflict)
	}
	return nil
}

func readPrivateWorkerFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !workspaceOwned(info) || info.Mode().Perm()&0o077 != 0 || info.Size() > limit {
		return nil, ErrIdentity
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		return nil, ErrIdentity
	}
	return data, err
}

func writeNewWorkerConfig(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := syncWorkerFile(file, data); err != nil {
		return err
	}
	return syncWorkerDirectory(filepath.Dir(path))
}

func syncWorkerFile(file *os.File, data []byte) error {
	_, err := file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

func syncWorkerDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
