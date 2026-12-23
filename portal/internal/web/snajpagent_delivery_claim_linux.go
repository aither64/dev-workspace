package web

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

var errSnajpagentDeliveryClaimCollision = errors.New("snajpagent delivery request ID is already claimed")

// The caller supplies the originally admitted recipient and independently
// attested live owner. This value preserves them across the publication.
type snajpagentDeliveryClaim struct {
	Recipient agentbackend.ConversationRef
	Owner     ownerlaunch.Owner
	RequestID string
}

// withSnajpagentDeliveryClaim checks external claims for fresh work. The
// caller keeps transition SH, resolves the logical key before entering, and
// supplies passive revalidation of its authority. Publication runs under the
// same transition, runtime, Team and conversation locks. The borrowed
// transition can be used by the store gate without acquiring it again.
func (s *Server) withSnajpagentDeliveryClaim(ctx context.Context, transition *os.File, store snajpagentDeliveryStore, claim snajpagentDeliveryClaim,
	admit SnajpagentReceiptAdmit, beforeClaims func() error, publish func(snajpagentDeliveryClaim) error,
) error {
	ref := claim.Recipient
	scope := SnajpagentReceiptScope{
		WorkspaceName: s.config.WorkspaceName, Workspace: s.config.Workspace,
		UserStateRoot: s.config.UserStateRoot, Slug: ref.Session.Slug,
	}
	if admit == nil || publish == nil || !scope.valid() || ref.Session.Workspace != scope.Workspace ||
		ref.Backend != snajpagentNewBackend || ref.Member != "lead" || !messageDigestPattern.MatchString(ref.Session.Incarnation) ||
		!messageDigestPattern.MatchString(ref.Incarnation) || !snajpagentNativeID.MatchString(ref.NativeID) ||
		claim.Owner.SessionID != ref.NativeID || !snajpagentNativeID.MatchString(claim.Owner.InstanceID) ||
		!snajpagentNativeID.MatchString(claim.RequestID) || s.requireRegisteredWorkspace(ctx, transition) != nil {
		return sessionlaunch.ErrHeld
	}
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return err
	}
	defer runtime.Close()
	release, err := s.lockSnajpagentDeliveryDestination(ctx, ref)
	if err != nil {
		return err
	}
	defer release()

	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil || binding.Backend != ref.Backend || binding.SessionIncarnation != ref.Session.Incarnation ||
		binding.Revision != 3 || binding.State != "ready" || len(binding.Conversations) != 1 ||
		binding.Conversations[0] != (session.BackendConversation{Address: "lead", Incarnation: ref.Incarnation, State: "ready", NativeID: ref.NativeID}) {
		return sessionlaunch.ErrHeld
	}
	var first SnajpagentReceiptAdmission
	authorize := func(ctx context.Context, selected SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		if s.requireRegisteredWorkspace(ctx, transition) != nil || s.requireCurrentHostProfileIdentity() != nil || s.requireMaintenanceAdmission() != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if selected, err := filepath.EvalSymlinks(s.config.HostProfile); err != nil || selected != s.config.PackageRoot {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" ||
			requireNoSnajpagentUpdate(scope) != nil {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		proof, err := admit(ctx, selected)
		if err != nil || proof.ExpectedReceiptID != "" && proof.ExpectedReceiptID != binding.CreationReceiptID {
			return SnajpagentReceiptAdmission{}, sessionlaunch.ErrHeld
		}
		proof.ExpectedReceiptID = binding.CreationReceiptID
		if first == (SnajpagentReceiptAdmission{}) {
			first = proof
		}
		return proof, nil
	}
	lead, err := OpenSnajpagentReadyLead(ctx, scope, binding, authorize)
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" || s.requireSnajpagentWriter(ctx, lead.Spec.Descriptor.AppStorePath) != nil || lead.Owner != claim.Owner {
		return sessionlaunch.ErrHeld
	}
	if err := recheckSnajpagentReceiptAdmission(ctx, scope, authorize, first); err != nil {
		return sessionlaunch.ErrHeld
	}
	_, originalOperation, err := lead.Origin()
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	if claim.RequestID == originalOperation {
		return errSnajpagentDeliveryClaimCollision
	}
	if beforeClaims != nil {
		if err := beforeClaims(); err != nil {
			return err
		}
	}
	if err := s.requireSnajpagentWriterClaimMisses(ctx, store, ref, claim.Owner, claim.RequestID); err != nil {
		return err
	}
	return publish(claim)
}

// The caller holds transition SH and the original slug runtime SH.
func (s *Server) lockSnajpagentDeliveryDestination(ctx context.Context, ref agentbackend.ConversationRef) (func(), error) {
	return s.lockSnajpagentDeliveryConversation(ctx, ref, false)
}

func (lead *snajpagentHistoryLead) lockDeliveryDestination(ctx context.Context, s *Server, ref agentbackend.ConversationRef) (func(), error) {
	return lead.lockDeliveryDestinationOnContention(ctx, s, ref, nil)
}

func (lead *snajpagentHistoryLead) lockDeliveryDestinationOnContention(ctx context.Context, s *Server,
	ref agentbackend.ConversationRef, onContention func(),
) (func(), error) {
	if lead.audience.handle.Conversation != ref {
		return nil, sessionlaunch.ErrHeld
	}
	return s.lockSnajpagentDeliveryConversationOnContention(ctx, ref, lead.teamHeld, onContention)
}

func (s *Server) lockSnajpagentDeliveryConversation(ctx context.Context, ref agentbackend.ConversationRef, teamHeld bool) (func(), error) {
	return s.lockSnajpagentDeliveryConversationOnContention(ctx, ref, teamHeld, nil)
}

func (s *Server) lockSnajpagentDeliveryConversationOnContention(ctx context.Context, ref agentbackend.ConversationRef,
	teamHeld bool, onContention func(),
) (func(), error) {
	targets, err := teamruntime.NewStore(s.config.UserStateRoot, ref.Session.Workspace)
	if err != nil {
		return nil, sessionlaunch.ErrHeld
	}
	key := ref.Session.Incarnation + "/" + ref.Incarnation
	if teamHeld {
		return targets.LockConversationOnContention(ctx, ref.Session.Slug, key, onContention)
	}
	team, err := targets.LockOperationShared(ctx, ref.Session.Slug)
	if err != nil {
		return nil, err
	}
	conversation, err := targets.LockConversationOnContention(ctx, ref.Session.Slug, key, onContention)
	if err != nil {
		team()
		return nil, err
	}
	return func() {
		conversation()
		team()
	}, nil
}

// The namespace writers create private directories. A missing component
// counts as absent only below a verified ancestor. One directory entry is
// sufficient to hold delivery, without opening any retained record.
func emptySnajpagentClaimDirectory(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(root); err != nil || resolved != root {
		return false
	}
	const openDirectory = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open(root, openDirectory, 0)
	if err != nil {
		return false
	}
	directory := os.NewFile(uintptr(fd), root)
	defer func() { directory.Close() }()
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Uid != uint32(os.Geteuid()) || info.Mode&0022 != 0 {
		return false
	}
	for _, name := range strings.Split(relative, "/") {
		fd, err := unix.Openat(int(directory.Fd()), name, openDirectory, 0)
		if err != nil {
			return errors.Is(err, os.ErrNotExist)
		}
		directory.Close()
		directory = os.NewFile(uintptr(fd), name)
		if unix.Fstat(fd, &info) != nil || info.Uid != uint32(os.Geteuid()) || info.Mode&0777 != 0700 {
			return false
		}
	}
	names, err := directory.Readdirnames(1)
	return len(names) == 0 && errors.Is(err, io.EOF)
}
