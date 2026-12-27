//go:build linux

package supervisor

import (
	"bytes"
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
	Config            []byte // original receipt bytes
	NativeConfig      []byte // exact file supplied to this owner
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
	raw, err := decodeWorkerAttempt(content)
	if err != nil || !digestPattern.MatchString(raw.Binding.EnvironmentDigest) {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	binding := workerBinding{Observation: host, InstanceDirectory: instanceDirectory,
		Executable: executable, AuthDirectory: authDirectory, EnvironmentDigest: raw.Binding.EnvironmentDigest}
	record, err := readWorkerAttempt(directory, binding, ref.Member)
	if err != nil {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	if _, err := workerLaunchStage(host, ref, owner, record); err != nil {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	configPath := configSnapshot(directory, record.Request.ID)
	config, err := readWorkerConfig(configPath, record.Request.ConfigDigest)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	return projectWorkerLaunch(directory, host, ref, record, config, readPrivateWorkerFile)
}

// ReadRetainedWorkerLaunch reconstructs an original launch during recovery
// reentry. readChecked must read each absolute original logical path through
// the caller's verified backup inventory and enforce its byte limit. The
// returned paths describe the original launch and confer no authority to open
// or launch it. The caller still owns stopped-source and reentry admission.
func ReadRetainedWorkerLaunch(instanceDirectory string, host Observation, ref WorkerRequestRef, owner ownerlaunch.Owner,
	executable, authDirectory string, readChecked func(logicalPath string, limit int64) ([]byte, error),
) (WorkerLaunchProjection, error) {
	scope := WorkerScope{Host: host, InstanceDirectory: instanceDirectory}
	directory, err := scope.logicalMemberDirectory(ref.Member)
	if err != nil || readChecked == nil || !ref.valid(workerLaunchStageVersion(ref.Member)) {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	content, err := readChecked(filepath.Join(directory, workerRecordName), workerRecordLimit)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	record, err := decodeWorkerAttempt(content)
	if err != nil || !digestPattern.MatchString(record.Binding.EnvironmentDigest) {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	binding := workerBinding{Observation: host, InstanceDirectory: instanceDirectory,
		Executable: executable, AuthDirectory: authDirectory, EnvironmentDigest: record.Binding.EnvironmentDigest}
	if err := record.validateBinding(binding, ref.Member); err != nil {
		return WorkerLaunchProjection{}, err
	}
	expectedStage, err := workerLaunchStage(host, ref, owner, record)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	stage, err := readChecked(filepath.Join(directory, "requests", ref.RequestID+".json"), workerStageLimit)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	if !bytes.Equal(stage, expectedStage) {
		return WorkerLaunchProjection{}, ErrIdentity
	}
	config, err := readChecked(configSnapshot(directory, ref.RequestID), workerConfigLimit)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	if err := validateWorkerConfig(config, record.Request.ConfigDigest); err != nil {
		return WorkerLaunchProjection{}, err
	}
	return projectWorkerLaunch(directory, host, ref, record, bytes.Clone(config), readChecked)
}

func workerLaunchStageVersion(member string) int {
	if member == "lead" {
		return WorkerWireVersion
	}
	return MemberWorkerWireVersion
}

func workerLaunchStage(host Observation, ref WorkerRequestRef, owner ownerlaunch.Owner, record workerAttempt) ([]byte, error) {
	if record.State != WorkerReady || record.Owner != owner || !record.Request.managed() {
		return nil, ErrIdentity
	}
	stage, expectedRef, err := encodeWorkerStage(host, record.Request, workerLaunchStageVersion(ref.Member))
	if err != nil || expectedRef != ref {
		return nil, ErrIdentity
	}
	return stage, nil
}

func projectWorkerLaunch(directory string, host Observation, ref WorkerRequestRef, record workerAttempt,
	config []byte, read func(string, int64) ([]byte, error),
) (WorkerLaunchProjection, error) {
	native := ownerlaunch.Request{
		Executable: record.Binding.Executable, WorkingDirectory: record.Request.WorkingDirectory,
		Dotdir: filepath.Join(directory, "dotdir"), ConfigPath: configSnapshot(directory, ref.RequestID),
		AuthDirectory: record.Binding.AuthDirectory,
		Name:          record.Request.Name, SessionID: record.Request.SessionID,
		ManagedNewV1: record.Request.ManagedNewV1, ConfigDigest: record.Request.ConfigDigest,
		Cgroup: host.ControlGroup, ResumeCut: record.Request.ManagedResume.Cut,
		UpdateOperationID:     record.Request.ManagedResume.NativeUpdateOperationID(),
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
	effective, err := teamConfig(host.Descriptor.AppStorePath, record.Request, config)
	if err != nil {
		return WorkerLaunchProjection{}, err
	}
	if !bytes.Equal(effective, config) {
		native.ConfigPath = TeamConfigPath(directory, record.Request.ID)
		native.ConfigDigest = sumHex(effective)
		snapshot, err := read(native.ConfigPath, workerConfigLimit)
		if err != nil || !bytes.Equal(snapshot, effective) {
			return WorkerLaunchProjection{}, ErrIdentity
		}
	}
	return WorkerLaunchProjection{Request: record.Request, Native: native, Owner: record.Owner,
		Predecessor:       ManagedResumePredecessor{Host: host, Worker: ref, EnvironmentDigest: record.Binding.EnvironmentDigest},
		EnvironmentDigest: record.Binding.EnvironmentDigest, Config: config, NativeConfig: effective}, nil
}
