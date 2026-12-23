package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

// snajpagentDeliveryStore keeps the trusted provisioning scope next to the
// admitted handle. Zero and version 1 retain the gateway-only claim rules;
// version 2 additionally participates in reciprocal selection exclusion.
type snajpagentDeliveryStore struct {
	managed *inputdelivery.ManagedStore
	scope   inputdelivery.ManagedProvisionScope
}

func (s *Server) snajpagentDeliveryStoreV2(store snajpagentDeliveryStore) (bool, error) {
	if store.managed == nil {
		return false, sessionlaunch.ErrHeld
	}
	if store.scope == (inputdelivery.ManagedProvisionScope{}) {
		raw := inputdelivery.ManagedProvisionScope{Workspace: s.config.Workspace, StoreVersion: 1}
		if !store.managed.MatchesManagedScope(s.config.UserStateRoot, raw) {
			return false, sessionlaunch.ErrHeld
		}
		return false, nil
	}
	if store.scope.WorkspaceName != s.config.WorkspaceName || store.scope.Workspace != s.config.Workspace ||
		!store.managed.MatchesManagedScope(s.config.UserStateRoot, store.scope) {
		return false, sessionlaunch.ErrHeld
	}
	switch store.scope.StoreVersion {
	case 0, 1:
		return false, nil
	case 2:
		return true, nil
	default:
		return false, sessionlaunch.ErrHeld
	}
}

// File-backed New and Stop publications serialize with a v2 provider
// reservation on the existing workspace delivery directory. The returned
// lease remains valid independently of the borrowed store's checked close.
func (s *Server) lockSnajpagentWriterClaims(ctx context.Context, store snajpagentDeliveryStore, mode int) (check func() error, release func(), err error) {
	return s.lockSnajpagentWriterClaimsWithWait(ctx, ctx, store, mode)
}

// A bounded wait ends after acquisition. The held lease continues to use the
// caller's authority context through the local transaction.
func (s *Server) lockSnajpagentWriterClaimsWithWait(ctx, wait context.Context, store snajpagentDeliveryStore, mode int) (check func() error, release func(), err error) {
	if mode != unix.LOCK_SH && mode != unix.LOCK_EX {
		return nil, nil, sessionlaunch.ErrHeld
	}
	v2, err := s.snajpagentDeliveryStoreV2(store)
	if err != nil {
		return nil, nil, err
	}
	if err := wait.Err(); err != nil {
		return nil, nil, err
	}
	if !v2 {
		if mode != unix.LOCK_SH {
			return nil, nil, sessionlaunch.ErrHeld
		}
		return nil, nil, nil
	}
	directory := filepath.Dir(inputdelivery.ManagedPath(s.config.UserStateRoot, store.scope.Workspace))
	file, err := openCreationDirectory(directory)
	if err != nil {
		return nil, nil, err
	}
	release = func() { _ = file.Close() }
	check = func() error {
		var held, named unix.Stat_t
		if unix.Fstat(int(file.Fd()), &held) != nil || held.Mode != unix.S_IFDIR|0700 ||
			held.Uid != uint32(os.Geteuid()) || unix.Lstat(directory, &named) != nil ||
			held.Dev != named.Dev || held.Ino != named.Ino {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	if err = flockCreationDirectory(wait, file, mode); err == nil {
		if err = check(); err == nil {
			err = wait.Err()
		}
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return check, release, nil
}

func (s *Server) preflightSnajpagentStop(ctx context.Context, transition *os.File, store snajpagentDeliveryStore, lead sessionlaunch.LeadCustody,
	target stop.Target, pauseID, cancelID string,
) error {
	if target.OriginalRoot != lead.Owner.SessionID || pauseID == cancelID {
		return sessionlaunch.ErrHeld
	}
	return s.checkSnajpagentWriterClaims(ctx, transition, store, lead, target.Execution, target.BindingRevision, target.Owner, pauseID, cancelID)
}

func (s *Server) preflightSnajpagentStopRollover(ctx context.Context, transition *os.File, store snajpagentDeliveryStore,
	lead sessionlaunch.LeadCustody, target stop.Target, prior stop.Intent, pauseID, cancelID string,
) error {
	if target.OriginalRoot != lead.Owner.SessionID || pauseID == cancelID {
		return sessionlaunch.ErrHeld
	}
	if err := s.checkSnajpagentWriterTarget(ctx, transition, store, lead, target.Execution, target.BindingRevision, target.Owner, pauseID, cancelID); err != nil {
		return err
	}
	retained := stop.Store{Root: s.config.UserStateRoot}
	saved, err := retained.ReadCurrent(prior.Target)
	if err != nil || saved != prior ||
		retained.CheckRetiredNativeIDs(target, pauseID, cancelID) != nil {
		return sessionlaunch.ErrHeld
	}
	for _, id := range []string{pauseID, cancelID} {
		if id == prior.PauseID || id == prior.CancelID {
			return errSnajpagentDeliveryClaimCollision
		}
	}
	return s.requireSnajpagentManagedClaimMisses(ctx, store, target.Execution.Conversation, target.Owner, pauseID, cancelID)
}

// The paired Change caller excludes competing publications in this
// workspace before this preflight.
func (s *Server) preflightSnajpagentProvider(ctx context.Context, transition *os.File, store snajpagentDeliveryStore,
	lead sessionlaunch.LeadCustody, scope primaryselection.Scope, origin primaryselection.Origin, requestID string,
) error {
	expected := primaryselection.Origin{
		Package: lead.Spec.Descriptor.AppStorePath, Invocation: lead.Running.InvocationRef, MainPID: lead.Running.MainPID,
		Supervisor: lead.Supervisor.WorkerHost(), Worker: lead.Worker, Owner: lead.Owner,
	}
	if origin != expected || scope.ReceiptID != lead.Spec.ReceiptID {
		return sessionlaunch.ErrHeld
	}
	target := agentbackend.ExecutionHandle{
		Conversation: agentbackend.ConversationRef{Session: scope.Session, Backend: snajpagentNewBackend, Member: "lead",
			Incarnation: scope.LeadIncarnation, NativeID: scope.NativeSessionID},
		Generation: origin.Owner.InstanceID,
	}
	return s.checkSnajpagentWriterClaims(ctx, transition, store, lead, target, scope.BindingRevision, origin.Owner, requestID)
}

// The caller keeps transition SH, creation EX, and destination runtime EX.
// It supplies the admitted workspace store, the original proved progress and
// the prospective issuance after proving the compound slot absent.
func (s *Server) preflightSnajpagentNew(ctx context.Context, transition *os.File, store snajpagentDeliveryStore,
	receipt snajpagentCreationReceipt, spec sessionlaunch.Spec, progress sessionlaunch.Progress, issuance snajpagentInitialInputIssuance,
) error {
	binding := progress.Binding
	commitment, err := receipt.managedCommitment()
	if store.managed == nil || progress.Phase != sessionlaunch.LeadProved || progress.Input != (sessionview.Receipt{}) ||
		binding.Revision != 2 || binding.State != "creating" || s.config.PackageRoot == "" ||
		receipt.validate(s.config.WorkspaceName, s.config.Workspace, receipt.Request.Slug) != nil ||
		!matchesSnajpagentSpec(receipt, spec) || err != nil || spec.Worker.ManagedNewV1 != commitment {
		return sessionlaunch.ErrHeld
	}
	if err := s.requireSnajpagentWriter(ctx, spec.Descriptor.AppStorePath); err != nil {
		return err
	}
	ref := snajpagentRetainedInitialInputRef(progress, receipt)
	if !issuance.matches(receipt, binding, ref) {
		return sessionlaunch.ErrHeld
	}
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return err
	}
	return s.requireSnajpagentWriterClaimMisses(ctx, store, ref.Conversation, ref.Owner, ref.OperationID)
}

// The caller obtains lead through the original Ready receipt join under its
// current authority and locks. It admits the existing store for this exact
// workspace and state root with a Gate borrowing its transition, and retains
// that transition and destination exclusion through first publication.
func (s *Server) checkSnajpagentWriterClaims(ctx context.Context, transition *os.File, store snajpagentDeliveryStore, lead sessionlaunch.LeadCustody,
	target agentbackend.ExecutionHandle, revision uint64, owner ownerlaunch.Owner, ids ...string,
) error {
	if err := s.checkSnajpagentWriterTarget(ctx, transition, store, lead, target, revision, owner, ids...); err != nil {
		return err
	}
	return s.requireSnajpagentWriterClaimMisses(ctx, store, target.Conversation, owner, ids...)
}

// Fresh explicit Direct can cross one exact settled Stop. Other writers
// still require absence. The Direct pin proves the settled cut before the
// controller is acquired and on each subsequent admission.
func (s *Server) preflightSnajpagentDirectAfterStop(ctx context.Context, transition *os.File,
	store snajpagentDeliveryStore, lead sessionlaunch.LeadCustody, handle agentbackend.ExecutionHandle, id string,
) (stop.Settled, error) {
	target := stop.Target{Execution: handle, OriginalRoot: lead.Owner.SessionID, BindingRevision: lead.Binding.Revision, Owner: lead.Owner}
	settled, err := (stop.Store{Root: s.config.UserStateRoot}).ReadSettled(target)
	if err != nil {
		return stop.Settled{}, errors.Join(sessionlaunch.ErrHeld, err)
	}
	return settled, s.checkSnajpagentDirectStopClaims(ctx, transition, store, lead, target, settled, id)
}

func (s *Server) checkSnajpagentDirectStopClaims(ctx context.Context, transition *os.File,
	store snajpagentDeliveryStore, lead sessionlaunch.LeadCustody, target stop.Target, settled stop.Settled, id string,
) error {
	return s.checkSnajpagentDirectStopClaim(ctx, transition, store, lead, target, settled, id, nil)
}

func (s *Server) checkSnajpagentDirectStopClaim(ctx context.Context, transition *os.File,
	store snajpagentDeliveryStore, lead sessionlaunch.LeadCustody, target stop.Target, settled stop.Settled, id string, reserved *inputdelivery.ManagedAttempt,
) error {
	if err := s.checkSnajpagentWriterTarget(ctx, transition, store, lead, target.Execution, target.BindingRevision, lead.Owner, id); err != nil {
		return err
	}
	if id == settled.PauseID || id == settled.CancelID ||
		(stop.Store{Root: s.config.UserStateRoot}).CheckRetiredNativeIDs(target, id) != nil {
		return errSnajpagentDeliveryClaimCollision
	}
	return s.requireSnajpagentManagedClaims(ctx, store, target.Execution.Conversation, lead.Owner, reserved, id)
}

func (s *Server) checkSnajpagentWriterTarget(ctx context.Context, transition *os.File, store snajpagentDeliveryStore,
	lead sessionlaunch.LeadCustody, target agentbackend.ExecutionHandle, revision uint64, owner ownerlaunch.Owner, ids ...string,
) error {
	ref, binding := target.Conversation, lead.Binding
	_, originalOperation, originErr := lead.Origin()
	if store.managed == nil || originErr != nil || !snajpagentNativeID.MatchString(originalOperation) || lead.Spec.Worker.ManagedNewV1 == "" ||
		ref.Session.Workspace != s.config.Workspace || ref.Session.Workspace != binding.Workspace ||
		ref.Session.Slug != binding.Slug || ref.Session.Incarnation != binding.SessionIncarnation ||
		ref.Backend != snajpagentNewBackend || ref.Backend != binding.Backend || ref.Member != "lead" ||
		binding.Revision != 3 || revision != binding.Revision || binding.State != "ready" ||
		len(binding.Conversations) != 1 || binding.Conversations[0] != (session.BackendConversation{
		Address: ref.Member, Incarnation: ref.Incarnation, NativeID: ref.NativeID, State: "ready",
	}) || owner != lead.Owner || ref.NativeID != owner.SessionID || target.Generation != owner.InstanceID ||
		s.requireSnajpagentWriter(ctx, lead.Spec.Descriptor.AppStorePath) != nil {
		return sessionlaunch.ErrHeld
	}
	if err := s.requireRegisteredWorkspace(ctx, transition); err != nil {
		return err
	}
	for _, id := range ids {
		if !snajpagentNativeID.MatchString(id) {
			return sessionlaunch.ErrHeld
		}
		if id == originalOperation {
			return errSnajpagentDeliveryClaimCollision
		}
	}
	return ctx.Err()
}

func (s *Server) requireSnajpagentWriterClaimMisses(ctx context.Context, store snajpagentDeliveryStore,
	ref agentbackend.ConversationRef, owner ownerlaunch.Owner, ids ...string,
) error {
	root := s.config.UserStateRoot
	stopDir, err := (stop.Store{Root: root}).RetainedDirectory(ref)
	if err != nil || !emptySnajpagentClaimDirectory(root, stopDir) {
		return sessionlaunch.ErrHeld
	}
	return s.requireSnajpagentManagedClaimMisses(ctx, store, ref, owner, ids...)
}

func (s *Server) requireSnajpagentManagedClaimMisses(ctx context.Context, store snajpagentDeliveryStore,
	ref agentbackend.ConversationRef, owner ownerlaunch.Owner, ids ...string,
) error {
	return s.requireSnajpagentManagedClaims(ctx, store, ref, owner, nil, ids...)
}

func (s *Server) requireSnajpagentManagedClaims(ctx context.Context, store snajpagentDeliveryStore,
	ref agentbackend.ConversationRef, owner ownerlaunch.Owner, reserved *inputdelivery.ManagedAttempt, ids ...string,
) error {
	v2, err := s.snajpagentDeliveryStoreV2(store)
	if err != nil {
		return err
	}
	root, workspace := s.config.UserStateRoot, ref.Session.Workspace
	providerDir := (primaryselection.Store{Root: root}).RetainedDirectory(workspace)
	if !emptySnajpagentClaimDirectory(root, providerDir) {
		return sessionlaunch.ErrHeld
	}
	if v2 {
		pending, err := store.managed.SelectionPending(ctx)
		if err != nil {
			return err
		}
		if pending {
			return errSnajpagentDeliveryClaimCollision
		}
	}

	for _, id := range ids {
		row, err := store.managed.Claimed(ctx, inputdelivery.ManagedClaim{
			SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: id,
		})
		switch {
		case errors.Is(err, inputdelivery.ErrNotFound) && reserved == nil:
			continue
		case err == nil && reserved != nil && v2 && reflect.DeepEqual(row, *reserved):
			continue
		case errors.Is(err, inputdelivery.ErrConflict):
			return errSnajpagentDeliveryClaimCollision
		case err != nil:
			return err
		default:
			return errSnajpagentDeliveryClaimCollision
		}
	}
	return ctx.Err()
}
