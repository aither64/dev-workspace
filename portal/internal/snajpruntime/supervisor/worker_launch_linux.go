//go:build linux

package supervisor

import (
	"bytes"
	"encoding/json"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// WorkerLaunchProjection is the immutable managed launch witness available to
// an admitted portal reader. EnvironmentDigest proves the supervisor's frozen
// environment without exposing or replaying its contents.
type WorkerLaunchProjection struct {
	Request           WorkerRequest
	Native            ownerlaunch.Request
	Owner             ownerlaunch.Owner
	Predecessor       ManagedResumePredecessor
	EnvironmentDigest string
	Config            []byte
}

// ReadWorkerLaunch reconstructs the exact original launch from the canonical
// worker record and frozen config. It performs no socket or process probe; the
// caller separately supplies the freshly inspected supervisor and worker.
func ReadWorkerLaunch(instanceDirectory string, host Observation, ref WorkerRequestRef, owner ownerlaunch.Owner,
	executable, authDirectory string,
) (WorkerLaunchProjection, error) {
	scope := WorkerScope{Host: host, InstanceDirectory: instanceDirectory}
	directory, err := scope.memberDirectory(ref.Member)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	content, err := readPrivateWorkerFile(filepath.Join(directory, workerRecordName), workerRecordLimit)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	var raw workerAttempt
	if json.Unmarshal(content, &raw) != nil {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	canonical, encodeErr := encodeWorkerAttempt(raw)
	if encodeErr != nil || !bytes.Equal(content, canonical) || !digestPattern.MatchString(raw.Binding.EnvironmentDigest) {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	binding := workerBinding{Observation: host, InstanceDirectory: instanceDirectory,
		Executable: executable, AuthDirectory: authDirectory, EnvironmentDigest: raw.Binding.EnvironmentDigest}
	record, err := readWorkerAttempt(directory, binding, ref.Member)
	stageRef := LeadStageRef
	if ref.Member != "lead" {
		stageRef = MemberStageRef
	}
	expectedRef, refErr := stageRef(host, record.Request)
	if err != nil || refErr != nil || record.State != WorkerReady || record.Owner != owner || expectedRef != ref ||
		!record.Request.managed() {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	configPath := configSnapshot(directory, record.Request.ID)
	config, err := readWorkerConfig(configPath, record.Request.ConfigDigest)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	native := ownerlaunch.Request{
		Executable: executable, WorkingDirectory: record.Request.WorkingDirectory,
		Dotdir: filepath.Join(directory, "dotdir"), ConfigPath: configPath, AuthDirectory: authDirectory,
		Name: record.Request.Name, SessionID: record.Request.SessionID,
		ManagedNewV1: record.Request.ManagedNewV1, ConfigDigest: record.Request.ConfigDigest,
		Cgroup: host.ControlGroup, ResumeCut: record.Request.ManagedResume.Cut,
		AllowPrimarySelection: record.Request.AllowPrimarySelection, Fork: record.Request.Fork,
		ForkRole:          record.Request.ForkRole,
		GoalPolicyV1:      record.Request.GoalPolicyV1,
		HostContextSHA256: record.Request.HostContextSHA256, IRCStartupPeer: record.Request.IRCStartupPeer,
		NativeTeamFallback:    record.Request.NativeTeamFallback,
		FixedPrimarySelection: record.Request.FixedPrimarySelection,
		NativeDirect:          record.Request.NativeDirect,
		PrimaryDaybreak:       record.Request.PrimaryDaybreak,
	}
	if record.Request.ManagedResume.RecoveryOperation != "" {
		native.RecoveryOperation = record.Request.ManagedResume.RecoveryOperation
		native.RecoveryPredecessor = record.Request.ManagedResume.Owner.InstanceID
	}
	return WorkerLaunchProjection{Request: record.Request, Native: native, Owner: record.Owner,
		Predecessor:       ManagedResumePredecessor{Host: host, Worker: ref, EnvironmentDigest: record.Binding.EnvironmentDigest},
		EnvironmentDigest: record.Binding.EnvironmentDigest, Config: config}, nil
}
