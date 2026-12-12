package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// SnajpagentReceiptScope selects a single known slug. The caller authorizes
// the registered name, canonical workspace and trusted state root.
type SnajpagentReceiptScope struct {
	WorkspaceName string
	Workspace     string
	UserStateRoot string
	Slug          string
}

type SnajpagentReceiptAdmission struct {
	DeletionHistorySHA256 string
	ExpectedReceiptID     string // optional exact accepted receipt
	ExpectedReceiptSHA256 string // optional digest of original file bytes
}

// SnajpagentReceiptAdmit rechecks the caller's own locks and current read
// authority, including sensitivity and removal history, for this exact scope.
type SnajpagentReceiptAdmit func(context.Context, SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error)

// ReceiptFacts identifies an accepted reservation. Ready, input and liveness
// require independent evidence.
type ReceiptFacts struct {
	Creation              sessionlaunch.CreationRef
	DeletionHistorySHA256 string
	Sensitive             bool
	ReceiptSHA256         string
}

var (
	ErrSnajpagentReceiptAbsent = errors.New("snajpagent receipt slot is absent")
	ErrSnajpagentReceiptHeld   = errors.New("snajpagent receipt read held")
)

// SnajpagentReceiptHold classifies a held read without exposing decoder,
// filesystem or caller admission details.
type SnajpagentReceiptHold string

const (
	SnajpagentReceiptScopeHeld     SnajpagentReceiptHold = "scope"
	SnajpagentReceiptAdmissionHeld SnajpagentReceiptHold = "admission"
	SnajpagentReceiptStoreHeld     SnajpagentReceiptHold = "store"
	SnajpagentReceiptFormatHeld    SnajpagentReceiptHold = "format"
	SnajpagentReceiptClaimHeld     SnajpagentReceiptHold = "claim"
)

func (h SnajpagentReceiptHold) Error() string {
	return ErrSnajpagentReceiptHeld.Error() + " (" + string(h) + ")"
}
func (h SnajpagentReceiptHold) Unwrap() error { return ErrSnajpagentReceiptHeld }

// ReadSnajpagentReceipt reads the original bytes at one owned slot with fresh
// admission on both sides of the read. The caller keeps its locks through use.
// Absence is limited to this slot and does not establish lifecycle absence.
func ReadSnajpagentReceipt(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (ReceiptFacts, error) {
	var zero ReceiptFacts
	if !scope.valid() {
		return zero, SnajpagentReceiptScopeHeld
	}
	before, err := checkSnajpagentReceiptAdmission(ctx, scope, admit)
	if err != nil {
		return zero, err
	}
	directory, err := openRetainedSnajpagentReceiptDirectory(scope)
	if err != nil {
		return zero, SnajpagentReceiptStoreHeld
	}
	defer directory.Close()
	if ctx.Err() != nil {
		return zero, SnajpagentReceiptAdmissionHeld
	}

	receipt, raw, err := readSnajpagentCreationReceiptAt(directory, scope.WorkspaceName, scope.Workspace, scope.Slug)
	if errors.Is(err, errSnajpagentReceiptSlotMissing) {
		if before.ExpectedReceiptID != "" || before.ExpectedReceiptSHA256 != "" {
			return zero, SnajpagentReceiptClaimHeld
		}
		if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, before); err != nil {
			return zero, err
		}
		return zero, ErrSnajpagentReceiptAbsent
	}
	if err != nil {
		if raw != nil {
			return zero, SnajpagentReceiptFormatHeld
		}
		return zero, SnajpagentReceiptStoreHeld
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if receipt.DeletionHistorySHA256 != before.DeletionHistorySHA256 ||
		(before.ExpectedReceiptID != "" && before.ExpectedReceiptID != receipt.ReceiptID) ||
		(before.ExpectedReceiptSHA256 != "" && before.ExpectedReceiptSHA256 != digest) {
		return zero, SnajpagentReceiptClaimHeld
	}
	if err := recheckSnajpagentReceiptAdmission(ctx, scope, admit, before); err != nil {
		return zero, err
	}

	ids := receipt.Snajpagent
	return ReceiptFacts{
		Creation: sessionlaunch.CreationRef{
			Session:   agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: ids.SessionIncarnation},
			ReceiptID: receipt.ReceiptID, LeadIncarnation: ids.LeadIncarnation,
			HostInstanceID: ids.HostInstanceID, HostRequestID: ids.HostRequestID,
			WorkerRequestID: ids.WorkerRequestID, ConfigDigest: ids.ConfigDigest,
			InitialOperationID: receipt.Request.InitialInput.OperationID,
		},
		DeletionHistorySHA256: receipt.DeletionHistorySHA256,
		Sensitive:             receipt.Request.Sensitive,
		ReceiptSHA256:         digest,
	}, nil
}

func (scope SnajpagentReceiptScope) valid() bool {
	return snajpagentWorkspaceName.MatchString(scope.WorkspaceName) &&
		validCreationOpaqueID(scope.Workspace, 4096) && filepath.IsAbs(scope.Workspace) && filepath.Clean(scope.Workspace) == scope.Workspace &&
		validCreationOpaqueID(scope.UserStateRoot, 4096) && filepath.IsAbs(scope.UserStateRoot) &&
		filepath.Clean(scope.UserStateRoot) == scope.UserStateRoot && scope.UserStateRoot != "/" &&
		len(scope.Slug) <= 256 && session.ValidSlug(scope.Slug)
}

func checkSnajpagentReceiptAdmission(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit) (SnajpagentReceiptAdmission, error) {
	if admit == nil || ctx.Err() != nil {
		return SnajpagentReceiptAdmission{}, SnajpagentReceiptAdmissionHeld
	}
	proof, err := admit(ctx, scope)
	if err != nil || ctx.Err() != nil ||
		!messageDigestPattern.MatchString(proof.DeletionHistorySHA256) || strings.Trim(proof.DeletionHistorySHA256, "0") == "" ||
		(proof.ExpectedReceiptID != "" && !messageDigestPattern.MatchString(proof.ExpectedReceiptID)) ||
		(proof.ExpectedReceiptSHA256 != "" && !messageDigestPattern.MatchString(proof.ExpectedReceiptSHA256)) {
		return SnajpagentReceiptAdmission{}, SnajpagentReceiptAdmissionHeld
	}
	return proof, nil
}

func recheckSnajpagentReceiptAdmission(ctx context.Context, scope SnajpagentReceiptScope, admit SnajpagentReceiptAdmit, before SnajpagentReceiptAdmission) error {
	after, err := checkSnajpagentReceiptAdmission(ctx, scope, admit)
	if err != nil || after != before {
		return SnajpagentReceiptAdmissionHeld
	}
	return nil
}

// Open each derived directory relative to the trusted configured root.
// Ancestors can be readable to others. Only the owner can change them.
func openRetainedSnajpagentReceiptDirectory(scope SnajpagentReceiptScope) (*os.File, error) {
	directory, err := os.OpenFile(scope.UserStateRoot, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	key := filepath.Base(userstate.WorkspaceDirectory(scope.UserStateRoot, "portal", scope.Workspace))
	for _, name := range []string{"portal", key, "creations"} {
		fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		path := filepath.Join(directory.Name(), name)
		directory.Close()
		if err != nil {
			return nil, err
		}
		directory = os.NewFile(uintptr(fd), path)
		info, err := directory.Stat()
		if err != nil {
			directory.Close()
			return nil, err
		}
		stat, owned := info.Sys().(*syscall.Stat_t)
		if !owned || stat.Uid != uint32(os.Geteuid()) || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			directory.Close()
			return nil, SnajpagentReceiptStoreHeld
		}
	}
	return directory, nil
}
