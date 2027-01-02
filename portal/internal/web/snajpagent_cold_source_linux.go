//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// snajpagentColdSource records the predecessor before a replacement is
// staged. It is also read after later boots and never grants execution.
type snajpagentColdSource struct {
	Schema             int                                      `json:"schema"`
	Session            agentbackend.SessionRef                  `json:"session"`
	ReceiptID          string                                   `json:"receipt_id"`
	ReceiptSHA256      string                                   `json:"receipt_sha256"`
	Source             sessionlaunch.ManagedColdResumeSource    `json:"source,omitzero"`
	Update             *sessionlaunch.ManagedUpdateResumeSource `json:"update,omitempty"`
	UpdateOperationID  string                                   `json:"update_operation_id,omitempty"`
	UpdateTargetID     string                                   `json:"update_target_id,omitempty"`
	DeliveriesSHA256   string                                   `json:"deliveries_sha256"`
	TeamAttemptsSHA256 string                                   `json:"team_attempts_sha256,omitempty"`
	RosterSHA256       string                                   `json:"roster_sha256,omitempty"`
	Room               *teamruntime.SnajpagentIRCRoom           `json:"room,omitempty"`
	RoomRecovery       *teamruntime.SnajpagentIRCRoomRecovery   `json:"room_recovery,omitempty"`
	Released           *sessionlaunch.ManagedRecoveryResumeLink `json:"released,omitempty"`
}

func (r snajpagentColdSource) operationID() string {
	if r.Update != nil {
		return r.UpdateOperationID
	}
	return inputdelivery.Digest([]any{"snajpagent-cold-resume-v1", r.Session, r.ReceiptSHA256,
		r.Source.Host.Predecessor.RequestRef, r.Source.Host.CurrentBootID})
}

func (r *snajpagentColdSource) cut() *sessionlaunch.ManagedResumeCutProof {
	if r.Update != nil {
		return &r.Update.Cut
	}
	return &r.Source.Cut
}

func (r snajpagentColdSource) matches(scope SnajpagentReceiptScope, operation string) bool {
	cut := r.cut()
	host := r.Source.Host
	invocation := host.Predecessor
	if r.Update == nil {
		if r.Schema != 1 || r.UpdateOperationID != "" || r.UpdateTargetID != "" ||
			host.CurrentBootID == "" || host.CurrentBootID == invocation.BootID {
			return false
		}
	} else {
		u := r.Update
		invocation = u.Predecessor
		if r.Schema != 2 || r.Released != nil || r.RoomRecovery != nil || !reflect.DeepEqual(r.Source, sessionlaunch.ManagedColdResumeSource{}) ||
			!messageDigestPattern.MatchString(r.UpdateOperationID) || !messageDigestPattern.MatchString(r.UpdateTargetID) ||
			!snajpagentUpdatePackageRoot(u.SourceApp) || !snajpagentUpdatePackageRoot(u.TargetApp) ||
			u.SourceApp == u.TargetApp || cut.Lead.Worker.Host.Descriptor.AppStorePath != u.SourceApp {
			return false
		}
	}
	lead := cut.Lead.Worker.Host
	d := lead.Descriptor
	if r.Session.Workspace != scope.Workspace || r.Session.Slug != scope.Slug ||
		d.Workspace != r.Session.Workspace || d.Slug != r.Session.Slug || d.Incarnation != r.Session.Incarnation ||
		!messageDigestPattern.MatchString(r.Session.Incarnation) || !messageDigestPattern.MatchString(r.ReceiptID) ||
		!messageDigestPattern.MatchString(r.ReceiptSHA256) || !messageDigestPattern.MatchString(cut.BindingSHA256) ||
		!messageDigestPattern.MatchString(r.DeliveriesSHA256) ||
		!cut.Lead.Worker.Valid() || invocation.InstanceID != d.InstanceID || invocation.RequestID != d.RequestID ||
		invocation.Digest != lead.Digest || invocation.BootID != lead.BootID ||
		invocation.InvocationID != lead.InvocationID || invocation.ControlGroup != lead.ControlGroup ||
		operation != r.operationID() {
		return false
	}
	if r.Room == nil {
		return r.RoomRecovery == nil && r.Released == nil && len(cut.Members) == 0 && cut.BindingRevision == 3 &&
			r.RosterSHA256 == "" && r.TeamAttemptsSHA256 == ""
	}
	if r.Released != nil {
		if !r.Released.Valid() || !sessionlaunch.ValidRecoveryMemberCount(len(cut.Members)) ||
			cut.Completed == nil || !cut.Completed.Complete() || cut.Completed.Request.Spec.Descriptor != d ||
			!releasedRoomDesired(r.ReceiptID, r.frozenRoom()) {
			return false
		}
	} else if r.RoomRecovery != nil || r.Room.State != "enabled" {
		return false
	}
	return len(cut.Members) >= 5 && len(cut.Members) <= sessionlaunch.MaxRoomPeers &&
		len(r.Room.Owners) == len(cut.Members)+1 && cut.BindingRevision == r.Room.RosterRevision+3 &&
		messageDigestPattern.MatchString(r.RosterSHA256) && messageDigestPattern.MatchString(r.TeamAttemptsSHA256) &&
		r.Room.SupervisorSHA256 == inputdelivery.Digest(lead.WorkerHost())
}

// frozenRoom restores the separately sealed private projection. The legacy
// grant's JSON deliberately omits Recovery.
func (r snajpagentColdSource) frozenRoom() teamruntime.SnajpagentIRCRoom {
	room := *r.Room
	room.Recovery = r.RoomRecovery
	return room
}

func (r snajpagentColdSource) encode() ([]byte, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(raw) >= session.MaxManagedCohortLifecycleBytes {
		return nil, sessionlaunch.ErrHeld
	}
	return append(raw, '\n'), nil
}

func readSnajpagentColdSource(ctx context.Context, scope SnajpagentReceiptScope, link sessionlaunch.ManagedColdResumeLink) (snajpagentColdSource, error) {
	return readSnajpagentTransferSource(ctx, scope, link.OperationID, link.SourceSHA256, false)
}

func readSnajpagentTransferSource(ctx context.Context, scope SnajpagentReceiptScope, operation, digest string, update bool) (snajpagentColdSource, error) {
	raw, err := readSnajpagentTransferBytes(ctx, scope, operation, digest)
	if err != nil {
		return snajpagentColdSource{}, err
	}
	record, err := decodeSnajpagentTransferSource(raw, scope, operation, update)
	return record, errors.Join(err, ctx.Err())
}

func readSnajpagentTransferBytes(ctx context.Context, scope SnajpagentReceiptScope, operation, digest string) ([]byte, error) {
	if ctx.Err() != nil || !scope.valid() || !messageDigestPattern.MatchString(operation) ||
		!messageDigestPattern.MatchString(digest) {
		return nil, sessionlaunch.ErrHeld
	}
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace))
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key, "recovery")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	file, err := openRetainedSnajpagentFile(directory, operation+".json")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
	if err != nil || planDigest(string(raw)) != digest {
		return nil, sessionlaunch.ErrHeld
	}
	return raw, ctx.Err()
}

func decodeSnajpagentTransferSource(raw []byte, scope SnajpagentReceiptScope, operation string, update bool) (snajpagentColdSource, error) {
	var record snajpagentColdSource
	if !scope.valid() || json.Unmarshal(raw, &record) != nil ||
		(record.Update != nil) != update || !record.matches(scope, operation) {
		return snajpagentColdSource{}, sessionlaunch.ErrHeld
	}
	canonical, err := record.encode()
	if err != nil || !bytes.Equal(raw, canonical) {
		return snajpagentColdSource{}, sessionlaunch.ErrHeld
	}
	return record, nil
}

// publishSnajpagentColdSource is called under the destination's creation and
// runtime guards. A lost return may be reconciled only against identical bytes.
func publishSnajpagentColdSource(ctx context.Context, scope SnajpagentReceiptScope, record snajpagentColdSource) (sessionlaunch.ManagedColdResumeLink, error) {
	var zero sessionlaunch.ManagedColdResumeLink
	operation := record.operationID()
	if ctx.Err() != nil || !scope.valid() || !record.matches(scope, operation) {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := record.encode()
	if err != nil {
		return zero, err
	}
	digest, err := publishSnajpagentLinkedSource(ctx, scope, operation, raw)
	if err != nil {
		return zero, err
	}
	return sessionlaunch.ManagedColdResumeLink{OperationID: operation, SourceSHA256: digest}, nil
}

func publishSnajpagentLinkedSource(ctx context.Context, scope SnajpagentReceiptScope, operation string, raw []byte) (string, error) {
	return publishSnajpagentRecoveryRecord(ctx, scope, operation+".json", raw)
}

func publishSnajpagentRecoveryRecord(ctx context.Context, scope SnajpagentReceiptScope, name string, raw []byte) (string, error) {
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace))
	parent, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := unix.Mkdirat(int(parent.Fd()), "recovery", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := parent.Sync(); err != nil {
		return "", err
	}
	directory, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "snajpagent", key, "recovery")
	if err != nil {
		return "", err
	}
	defer directory.Close()
	digest := planDigest(string(raw))
	path := filepath.Join(directory.Name(), name)
	if err := publishSnajpagentPrivateFile(path, raw); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		file, err := openRetainedSnajpagentFile(directory, name)
		if err != nil {
			return "", err
		}
		saved, readErr := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
		file.Close()
		if readErr != nil || !bytes.Equal(saved, raw) {
			return "", sessionlaunch.ErrHeld
		}
	}
	if err := directory.Sync(); err != nil {
		return "", err
	}
	return digest, ctx.Err()
}

func snajpagentUpdatePackageRoot(path string) bool {
	return snajpagentAppStorePath.MatchString(path)
}

func readSnajpagentUpdateSource(ctx context.Context, scope SnajpagentReceiptScope, link sessionlaunch.ManagedUpdateResumeLink) (sessionlaunch.ManagedUpdateResumeSource, error) {
	if !link.Valid() {
		return sessionlaunch.ManagedUpdateResumeSource{}, sessionlaunch.ErrHeld
	}
	raw, err := readSnajpagentTransferBytes(ctx, scope, link.OperationID, link.SourceSHA256)
	if err != nil {
		return sessionlaunch.ManagedUpdateResumeSource{}, err
	}
	source, err := decodedUpdates.decode(raw, scope, link)
	return source, errors.Join(err, ctx.Err())
}
