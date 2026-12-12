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
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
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
func (s *Server) withSnajpagentDeliveryClaim(ctx context.Context, transition *os.File, claim snajpagentDeliveryClaim,
	admit SnajpagentReceiptAdmit, publish func(snajpagentDeliveryClaim) error,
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
	targets, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	runtime, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
	if err != nil {
		return err
	}
	defer runtime.Close()
	team, err := targets.LockOperationShared(ctx, scope.Slug)
	if err != nil {
		return err
	}
	defer team()
	release, err := targets.LockConversation(ctx, scope.Slug, ref.Session.Incarnation+"/"+ref.Incarnation)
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
		if pending, err := session.PendingLifecycle(scope.Workspace, scope.Slug); err != nil || pending != "" {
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
	if err != nil || lead.Spec.Worker.ManagedNewV1 == "" || lead.Spec.Descriptor.AppStorePath != s.config.PackageRoot || lead.Owner != claim.Owner {
		return sessionlaunch.ErrHeld
	}
	stopDir, err := (stop.Store{Root: scope.UserStateRoot}).RetainedDirectory(ref)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	providerDir := (primaryselection.Store{Root: scope.UserStateRoot}).RetainedDirectory(scope.Workspace)
	for _, path := range []string{stopDir, providerDir} {
		if !emptySnajpagentClaimDirectory(scope.UserStateRoot, path) {
			return sessionlaunch.ErrHeld
		}
	}
	if err := recheckSnajpagentReceiptAdmission(ctx, scope, authorize, first); err != nil {
		return sessionlaunch.ErrHeld
	}
	if claim.RequestID == lead.Input.RequestID {
		return errSnajpagentDeliveryClaimCollision
	}
	return publish(claim)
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
