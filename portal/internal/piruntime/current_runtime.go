package piruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

// CurrentRuntimeReader returns retained identity only. The returned ref does not
// establish native liveness, attachment readiness or current effect authority.
type CurrentRuntimeReader interface {
	ReadCurrentRuntime(context.Context, agentbackend.SessionRef) (RuntimeRef, error)
}

// ReadInitialStart observes the explicitly named root of the validated retained
// request chain. Current identity and a mutable profile are not its provenance.
func (m *Manager) ReadInitialStart(ctx context.Context, ref agentbackend.SessionRef, initialInputID string) (StartRequest, RuntimeRef, error) {
	if err := ctx.Err(); err != nil {
		return StartRequest{}, RuntimeRef{}, err
	}
	if !uuidPattern.MatchString(initialInputID) {
		return StartRequest{}, RuntimeRef{}, ErrScope
	}
	records, err := m.records(ref)
	if err != nil {
		return StartRequest{}, RuntimeRef{}, err
	}
	initial, ok := records.Requests[initialInputID]
	if !ok || initial.Phase != "starting" || initial.Start.BindingRevision != 1 || initial.Start.ReplacesRequestID != "" || initial.Start.RequestID != initialInputID || initial.Runtime.RequestID != initialInputID || initial.Start.Session != ref || initial.Runtime.Session != ref {
		return StartRequest{}, RuntimeRef{}, ErrScope
	}
	return initial.Start, initial.Runtime, nil
}

// TeamConflictRecoveryTransition is compatibility evidence from the owning
// retained journal reader, never readiness or authority to execute recovery.
type TeamConflictRecoveryTransition struct {
	RequestID        string `json:"requestId"`
	SourceGeneration string `json:"sourceGeneration"`
	BindingRevision  uint64 `json:"bindingRevision"`
	Phase            string `json:"phase"`
}

type RetainedRuntimeState struct {
	TeamConflictRecovery *TeamConflictRecoveryTransition `json:"teamConflictRecovery,omitempty"`
	AppStorePath         string
	DirectOriginPackage  string
	DirectOriginalStart  RuntimeRef
	Runtime              RuntimeRef
	Phase                string
}

// InspectRetainedCurrentRuntime is compatibility observation, not execution
// admission. Retained configuration is used only by the existing record codec;
// no host/auth path is opened or granted authority by this metadata reader.
func InspectRetainedCurrentRuntime(ctx context.Context, userStateRoot string, ref agentbackend.SessionRef) (RetainedRuntimeState, error) {
	if err := ctx.Err(); err != nil {
		return RetainedRuntimeState{}, err
	}
	if !filepath.IsAbs(userStateRoot) || filepath.Clean(userStateRoot) != userStateRoot {
		return RetainedRuntimeState{}, ErrScope
	}
	directory, err := stateDirectory(userStateRoot, ref)
	if err != nil {
		return RetainedRuntimeState{}, err
	}
	var raw json.RawMessage
	if err := readPrivate(filepath.Join(directory, "runtime.json"), &raw); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Preserve the owning empty/ordinary-lock versus retained-artifact
			// classifier even before configuration metadata can be decoded.
			_, classified := (&Manager{config: Config{UserStateRoot: userStateRoot}}).readSavedRuntimeRecord(ctx, ref)
			return RetainedRuntimeState{}, classified
		}
		return RetainedRuntimeState{}, err
	}
	var header struct{ Schema int }
	if err := json.Unmarshal(raw, &header); err != nil {
		return RetainedRuntimeState{}, err
	}
	var retained runtimeRecord
	switch header.Schema {
	case 1:
		if err := strictDecode(raw, &retained, recordLimit); err != nil {
			return RetainedRuntimeState{}, err
		}
	case 2:
		var records runtimeRecords
		if err := strictDecode(raw, &records, recordLimit); err != nil {
			return RetainedRuntimeState{}, err
		}
		retained = records.Requests[records.CurrentRequestID]
	default:
		return RetainedRuntimeState{}, ErrScope
	}
	if !filepath.IsAbs(retained.HostStateRoot) || filepath.Clean(retained.HostStateRoot) != retained.HostStateRoot || !filepath.IsAbs(retained.AuthDirectory) || filepath.Clean(retained.AuthDirectory) != retained.AuthDirectory || validateAccountBindings(retained.AccountBindings) != nil {
		return RetainedRuntimeState{}, ErrScope
	}
	observer := Manager{config: Config{UserStateRoot: userStateRoot, HostStateRoot: retained.HostStateRoot, AuthDirectory: retained.AuthDirectory, AccountBindings: retained.AccountBindings, DirectAccountBindings: retained.AccountBindings}}
	records, err := observer.readSavedRuntimeRecords(ctx, ref)
	if err != nil {
		return RetainedRuntimeState{}, err
	}
	current := records.Requests[records.CurrentRequestID]
	state := RetainedRuntimeState{Runtime: current.Runtime, Phase: current.Phase, AppStorePath: current.Start.AppStorePath}
	if current.Start.DirectSubscription {
		original := current
		for original.Start.ReplacesRequestID != "" {
			original = records.Requests[original.Start.ReplacesRequestID]
		}
		if original.Start.BindingRevision != 1 {
			return RetainedRuntimeState{}, ErrScope
		}
		state.DirectOriginPackage = original.Start.AppStorePath
		state.DirectOriginalStart = original.Runtime
	}
	return state, nil
}

func (m *Manager) ReadCurrentRuntime(ctx context.Context, ref agentbackend.SessionRef) (RuntimeRef, error) {
	record, err := m.readSavedRuntimeRecord(ctx, ref)
	if err != nil {
		return RuntimeRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return RuntimeRef{}, err
	}
	return record.Runtime, nil
}

// Both read ports use the owning current-record decoder and ReadStart's original
// absence classifier. Neither creates a lock or repairs an ambiguous directory.
func (m *Manager) readSavedRuntimeRecord(ctx context.Context, ref agentbackend.SessionRef) (runtimeRecord, error) {
	records, err := m.readSavedRuntimeRecords(ctx, ref)
	return records.Requests[records.CurrentRequestID], err
}

func (m *Manager) readSavedRuntimeRecords(ctx context.Context, ref agentbackend.SessionRef) (runtimeRecords, error) {
	if err := ctx.Err(); err != nil {
		return runtimeRecords{}, err
	}
	records, err := m.records(ref)
	if errors.Is(err, os.ErrNotExist) {
		directory, scopeErr := stateDirectory(m.config.UserStateRoot, ref)
		if scopeErr != nil {
			return runtimeRecords{}, scopeErr
		}
		info, statErr := os.Lstat(directory)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return runtimeRecords{}, ErrHeld
		}
		if statErr == nil {
			if !info.IsDir() {
				return runtimeRecords{}, ErrHeld
			}
			entries, readErr := os.ReadDir(directory)
			if readErr != nil {
				return runtimeRecords{}, ErrHeld
			}
			for _, entry := range entries {
				// An empty ordinary lock may precede first publication. Every
				// other artifact means missing runtime.json is ambiguous.
				if entry.Name() != "runtime.lock" {
					return runtimeRecords{}, ErrHeld
				}
				lock, lockErr := os.Lstat(filepath.Join(directory, entry.Name()))
				if lockErr != nil || !lock.Mode().IsRegular() || lock.Mode().Perm() != 0600 || lock.Size() != 0 {
					return runtimeRecords{}, ErrHeld
				}
				owner, ok := lock.Sys().(*syscall.Stat_t)
				if !ok || owner.Uid != uint32(os.Geteuid()) {
					return runtimeRecords{}, ErrHeld
				}
			}
		}
	}
	if err != nil {
		return runtimeRecords{}, fmt.Errorf("read saved Pi start: %w", err)
	}
	return records, nil
}

var _ CurrentRuntimeReader = (*Manager)(nil)
