//go:build linux

package supervisor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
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
	return stageWorker(instanceDirectory, host, request, WorkerWireVersion)
}

// StageMember publishes the frozen request for one already admitted Add. The
// caller owns the reservation, role policy and exact instance admission.
func StageMember(instanceDirectory string, host Observation, request WorkerRequest) (WorkerRequestRef, error) {
	return stageWorker(instanceDirectory, host, request, MemberWorkerWireVersion)
}

// LeadStageRef derives the exact v1 reference without opening a stage file.
func LeadStageRef(host Observation, request WorkerRequest) (WorkerRequestRef, error) {
	return stageReference(host, request, WorkerWireVersion)
}

// MemberStageRef freezes a v2 reference before reserving issuance or opening
// the stage file.
func MemberStageRef(host Observation, request WorkerRequest) (WorkerRequestRef, error) {
	return stageReference(host, request, MemberWorkerWireVersion)
}

// Resume chains derive the same references for each seat on every read.
// Only memoize the pure encoder. Staging and inspection still open the
// current files and compare the actual bytes. Never retain fork payloads.
type stageKey struct {
	host              WorkerHostRef
	workspace         string
	protocol, version int
	request           WorkerRequest
}

var stageReferences = struct {
	sync.Mutex
	entries map[stageKey]WorkerRequestRef
}{entries: make(map[stageKey]WorkerRequestRef)}

func stageReference(host Observation, request WorkerRequest, version int) (WorkerRequestRef, error) {
	if request.HostContext == "" || !request.Fork.IsZero() {
		_, ref, err := encodeWorkerStage(host, request, version)
		return ref, err
	}
	key := stageKey{host.WorkerHost(), host.Descriptor.Workspace, host.Version, version, request}
	stageReferences.Lock()
	ref, ok := stageReferences.entries[key]
	stageReferences.Unlock()
	if ok {
		return ref, nil
	}
	data, ref, err := encodeWorkerStage(host, request, version)
	if err == nil && len(data) <= 32<<10 {
		stageReferences.Lock()
		// One team can have two references per seat per resume. Avoid
		// flushing other active teams when a new one opens.
		if len(stageReferences.entries) >= 256 {
			for old := range stageReferences.entries {
				delete(stageReferences.entries, old)
				break
			}
		}
		stageReferences.entries[key] = ref
		stageReferences.Unlock()
	}
	return ref, err
}

func encodeWorkerStage(host Observation, request WorkerRequest, version int) ([]byte, WorkerRequestRef, error) {
	identity := host.WorkerHost()
	workspace := host.Descriptor.Workspace
	if host.Version != protocolVersion || !identity.valid() || !validPath(workspace) || request.validate(workspace) != nil {
		return nil, WorkerRequestRef{}, ErrIdentity
	}
	data, err := workerJSON(stagedWorker{Schema: version, Host: identity, Request: request}, workerStageLimit)
	if err != nil {
		return nil, WorkerRequestRef{}, err
	}
	ref := request.stageRef(sumHex(data))
	if !ref.valid(version) {
		return nil, WorkerRequestRef{}, ErrIdentity
	}
	return data, ref, nil
}

func stageWorker(instanceDirectory string, host Observation, request WorkerRequest, version int) (WorkerRequestRef, error) {
	data, ref, err := encodeWorkerStage(host, request, version)
	if err != nil {
		return WorkerRequestRef{}, err
	}
	scope := WorkerScope{Host: host, InstanceDirectory: instanceDirectory}
	path, err := stagedWorkerPath(scope, ref, version)
	if err != nil {
		return WorkerRequestRef{}, err
	}
	if version == MemberWorkerWireVersion {
		if err := canonicalDirectory(request.WorkingDirectory); err != nil {
			return WorkerRequestRef{}, err
		}
		member := filepath.Dir(filepath.Dir(path))
		config := filepath.Join(member, "config.ini")
		if request.Action == WorkerResume {
			config = configSnapshot(member, request.PreviousRequestID)
		}
		if _, err := readWorkerConfig(config, request.ConfigDigest); err != nil {
			return WorkerRequestRef{}, err
		}
	}
	if !request.ForkRole.IsZero() {
		if _, err := readForkRoleSeed(filepath.Dir(path), request); err != nil {
			return WorkerRequestRef{}, err
		}
	}
	if err := publishWorkerFile(path, data, workerStageLimit); err != nil {
		return WorkerRequestRef{}, err
	}
	return ref, nil
}

func (r WorkerRequest) stageRef(digest string) WorkerRequestRef {
	return WorkerRequestRef{
		Member: r.Member, RequestID: r.ID, Digest: digest,
		AddID: r.AddID, MemberIncarnation: r.MemberIncarnation,
	}
}

func stagedWorkerPath(scope WorkerScope, ref WorkerRequestRef, version int) (string, error) {
	if !ref.valid(version) {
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

func publishWorkerFile(path string, data []byte, limit int64) error {
	directory := filepath.Dir(path)
	verify := func() error {
		retained, err := readPrivateWorkerFile(path, limit)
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

// StageForkRoleSeed publishes the exact private bytes for one accepted role.
// The caller holds the destination and role admission and stages before issue.
func StageForkRoleSeed(instanceDirectory string, request WorkerRequest, seed ownerlaunch.ForkRoleSeed) error {
	if !request.ValidForkRole() || !validPath(instanceDirectory) ||
		!idPattern.MatchString(filepath.Base(instanceDirectory)) || filepath.Base(filepath.Dir(instanceDirectory)) != "instances" ||
		!idPattern.MatchString(request.ID) || !memberName.MatchString(request.Member) {
		return ErrIdentity
	}
	body, ref, err := seed.Encode()
	if err != nil || ref != request.ForkRole || seed.Goals != "" && !request.GoalPolicyV1 {
		return ErrWorkerConflict
	}
	members := filepath.Join(instanceDirectory, "members")
	member := filepath.Join(members, request.Member)
	requests := filepath.Join(member, "requests")
	for _, dir := range []string{instanceDirectory, members, member, requests} {
		if err := privateDirectory(dir); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(filepath.Join(member, workerRecordName)); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrWorkerHeld, err)
	}
	return publishWorkerFile(forkRoleSeedPath(requests, request), body, ownerlaunch.ForkSeedLimit)
}

func forkRoleSeedPath(requests string, request WorkerRequest) string {
	return filepath.Join(requests, request.ID+".fork-seed.json")
}

func readForkRoleSeed(requests string, request WorkerRequest) ([]byte, error) {
	if err := privateDirectory(requests); err != nil {
		return nil, err
	}
	body, err := readPrivateWorkerFile(forkRoleSeedPath(requests, request), int64(request.ForkRole.Bytes))
	if err != nil {
		return nil, err
	}
	seed, err := ownerlaunch.VerifyForkRoleSeed(body, request.ForkRole)
	if err != nil || seed.Goals != "" && !request.GoalPolicyV1 {
		return nil, ErrWorkerConflict
	}
	return body, nil
}

// ReadForkMemberRole returns the commitment from the member's original
// immutable stage, even after the current worker record has been replaced.
// The caller supplies the host and worker references from original Ready
// evidence and separately verifies the accepted receipt and Startup anchor.
func ReadForkMemberRole(instanceDirectory, workspace string, host WorkerHostRef, worker WorkerRequestRef) (ownerlaunch.ForkRoleRef, error) {
	wire := WorkerWireRequest{Version: MemberWorkerWireVersion, Operation: WorkerWireInspect, Host: host, Worker: worker}
	if !wire.valid() || !validPath(workspace) {
		return ownerlaunch.ForkRoleRef{}, ErrIdentity
	}
	scope := WorkerScope{InstanceDirectory: instanceDirectory, Host: Observation{
		Descriptor: Descriptor{Workspace: workspace, InstanceID: host.InstanceID},
	}}
	request, err := readStagedWorker(scope, wire)
	if err != nil {
		return ownerlaunch.ForkRoleRef{}, err
	}
	if !request.ValidForkRole() {
		return ownerlaunch.ForkRoleRef{}, ErrIdentity
	}
	return request.ForkRole, nil
}

func readStagedWorker(scope WorkerScope, wire WorkerWireRequest) (WorkerRequest, error) {
	path, err := stagedWorkerPath(scope, wire.Worker, wire.Version)
	if err != nil {
		return WorkerRequest{}, err
	}
	data, err := readPrivateWorkerFile(path, workerStageLimit)
	if err != nil {
		return WorkerRequest{}, err
	}
	var staged stagedWorker
	digest := sumHex(data)
	if digest != wire.Worker.Digest || decodeWorkerJSON(data, workerStageLimit, &staged) != nil || staged.Schema != wire.Version ||
		staged.Host != wire.Host || staged.Request.stageRef(digest) != wire.Worker ||
		staged.Request.validate(scope.Host.Descriptor.Workspace) != nil {
		return WorkerRequest{}, ErrIdentity
	}
	return staged.Request, nil
}
