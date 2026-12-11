//go:build linux

package supervisor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

// The stage is bounded by the same name and path limits as the receipt.
const workerStageLimit = workerRecordLimit

type stagedWorker struct {
	Schema  int           `json:"schema"`
	Host    WorkerHostRef `json:"host"`
	Request WorkerRequest `json:"request"`
}

// StageWorker publishes one immutable descriptor after caller-owned member
// admission. The controller prepares the private member/requests directory
// and provider config before staging. Staging never starts a worker.
func StageWorker(instanceDirectory string, host Observation, request WorkerRequest) (WorkerRequestRef, error) {
	identity := host.WorkerHost()
	if host.Version != protocolVersion || !identity.valid() || request.Member != "lead" || request.validate(host.Descriptor.Workspace) != nil {
		return WorkerRequestRef{}, ErrIdentity
	}
	data, err := workerJSON(stagedWorker{Schema: 1, Host: identity, Request: request}, workerStageLimit)
	if err != nil {
		return WorkerRequestRef{}, err
	}
	ref := WorkerRequestRef{Member: request.Member, RequestID: request.ID, Digest: sumHex(data)}
	scope := WorkerScope{Host: host, InstanceDirectory: instanceDirectory}
	path, err := stagedWorkerPath(scope, ref)
	if err != nil {
		return WorkerRequestRef{}, err
	}
	if err := publishWorkerStage(path, data); err != nil {
		return WorkerRequestRef{}, err
	}
	return ref, nil
}

func stagedWorkerPath(scope WorkerScope, ref WorkerRequestRef) (string, error) {
	if !ref.valid() {
		return "", ErrIdentity
	}
	member, err := scope.memberDirectory(ref.Member)
	if err != nil {
		return "", err
	}
	requests := filepath.Join(member, "requests")
	if err := privateDirectory(requests); err != nil {
		return "", err
	}
	return filepath.Join(requests, ref.RequestID+".json"), nil
}

func publishWorkerStage(path string, data []byte) error {
	directory := filepath.Dir(path)
	verify := func() error {
		retained, err := readPrivateWorkerFile(path, workerStageLimit)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, retained) {
			return ErrWorkerConflict
		}
		return syncWorkerDirectory(directory)
	}
	if err := verify(); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(directory, ".worker-request-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := syncWorkerFile(file, data); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return verify()
		}
		return err
	}
	return syncWorkerDirectory(directory)
}

func readStagedWorker(scope WorkerScope, wire WorkerWireRequest) (WorkerRequest, error) {
	path, err := stagedWorkerPath(scope, wire.Worker)
	if err != nil {
		return WorkerRequest{}, err
	}
	data, err := readPrivateWorkerFile(path, workerStageLimit)
	if err != nil {
		return WorkerRequest{}, err
	}
	var staged stagedWorker
	if sumHex(data) != wire.Worker.Digest || decodeWorkerJSON(data, workerStageLimit, &staged) != nil || staged.Schema != 1 ||
		staged.Host != wire.Host || staged.Request.Member != wire.Worker.Member || staged.Request.ID != wire.Worker.RequestID ||
		staged.Request.validate(scope.Host.Descriptor.Workspace) != nil {
		return WorkerRequest{}, ErrIdentity
	}
	return staged.Request, nil
}
