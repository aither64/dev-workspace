//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

const (
	managedProvisionStoreVersionV1 = 1
	managedProvisionStoreVersionV2 = 2
	managedProvisionLimit          = 4096
	managedProvisionName           = "snajpagent-delivery.json"
)

var managedWorkspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ManagedStoreVersion maps the selected package's managed-session proof to
// the provisioned format. Readers must use the same proof as first use.
func ManagedStoreVersion(managedSessionV1 bool) int {
	if managedSessionV1 {
		return managedProvisionStoreVersionV2
	}
	return managedProvisionStoreVersionV1
}

// ManagedProvisionScope is the exact registered workspace identity retained by
// the one-use offline provisioning operation. It contains no admission grant.
type ManagedProvisionScope struct {
	WorkspaceName string
	Workspace     string
	// StoreVersion selects a newly provisioned format. Zero preserves the
	// original gateway-only version 1 contract.
	StoreVersion int
}

// ManagedFirstUse rechecks the caller's positive first-use proof while its
// ordinary transition Gate is held. It must not acquire locks or perform I/O.
type ManagedFirstUse func(context.Context, ManagedProvisionScope) error

type managedProvisionRecord struct {
	WorkspaceName string `json:"workspaceName"`
	Workspace     string `json:"workspace"`
	StoreVersion  int    `json:"storeVersion"`
}

func (scope ManagedProvisionScope) valid() bool {
	return managedWorkspaceName.MatchString(scope.WorkspaceName) &&
		filepath.IsAbs(scope.Workspace) && filepath.Clean(scope.Workspace) == scope.Workspace &&
		scope.Workspace != "/" && (scope.StoreVersion == 0 || scope.StoreVersion == managedProvisionStoreVersionV1 ||
		scope.StoreVersion == managedProvisionStoreVersionV2)
}

func (scope ManagedProvisionScope) storeVersion() int {
	if scope.StoreVersion == 0 {
		return managedProvisionStoreVersionV1
	}
	return scope.StoreVersion
}

func (scope ManagedProvisionScope) record() managedProvisionRecord {
	return managedProvisionRecord{
		WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace,
		StoreVersion: scope.storeVersion(),
	}
}

// ManagedProvisionPath is the fixed private provisioning record. Inventory
// may check this path passively; callers must not infer freshness from absence.
func ManagedProvisionPath(root, workspace string) string {
	return filepath.Join(userstate.WorkspaceDirectory(root, "portal", workspace), managedProvisionName)
}

func validateManagedProvision(root string, scope ManagedProvisionScope, gate Gate) error {
	if gate == nil || !scope.valid() || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return ErrInvalid
	}
	return nil
}

func managedProvisionGate(scope ManagedProvisionScope, gate Gate, firstUse ManagedFirstUse) Gate {
	return func(ctx context.Context, run func() error) error {
		return gate(ctx, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := firstUse(ctx, scope); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return run()
		})
	}
}

// ProvisionManaged performs the one authorized offline creation. The caller
// holds its complete external exclusion for this entire call; Gate only borrows
// that admission. The positive first-use proof is rechecked separately before
// every effect. A failed or uncertain attempt leaves all evidence in place and
// can never authorize another create.
func ProvisionManaged(ctx context.Context, root string, scope ManagedProvisionScope, gate Gate, firstUse ManagedFirstUse) (*ManagedStore, error) {
	if err := validateManagedProvision(root, scope, gate); err != nil || firstUse == nil {
		return nil, ErrInvalid
	}
	fresh := managedProvisionGate(scope, gate, firstUse)
	path := ManagedProvisionPath(root, scope.Workspace)
	var data []byte
	if err := fresh(ctx, func() error {
		var err error
		data, err = json.Marshal(scope.record())
		if err != nil || len(data) > managedProvisionLimit {
			return ErrInvalid
		}
		var canonical managedProvisionRecord
		if json.Unmarshal(data, &canonical) != nil || canonical != scope.record() {
			return ErrInvalid
		}
		if err := private(filepath.Dir(path), true); err != nil {
			return err
		}
		if _, err := os.Lstat(path); err == nil {
			return ErrConflict
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}); err != nil {
		return nil, err
	}

	created, err := openManagedVersion(ctx, root, scope.Workspace, fresh, privateSQLiteCreate, true, scope.storeVersion())
	if err != nil {
		return nil, err
	}
	// Cleanup is not a new effect and must not depend on a withdrawn first-use
	// proof. The caller still supplies ordinary transition admission.
	created.gate = gate
	if err := created.Close(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}

	verified, err := openManagedVersion(ctx, root, scope.Workspace, fresh, privateSQLiteExisting, false, scope.storeVersion())
	if err != nil {
		return nil, err
	}
	verified.gate = gate
	if err := verified.Close(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}

	if err := fresh(ctx, func() error { return publishManagedProvision(path, data) }); err != nil {
		return nil, err
	}

	ready, err := openProvisionedManaged(ctx, root, scope, fresh, gate)
	if err != nil {
		return nil, err
	}
	if err := fresh(ctx, func() error { return ctx.Err() }); err != nil {
		_ = ready.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return ready, nil
}

// OpenProvisionedManaged is the only service/cold-recovery opener for paired
// delivery. Its caller retains the external exclusion represented by Gate for
// the returned operation. It validates the exact immutable record and opens an
// existing exact-version database; it never creates or repairs either half.
func OpenProvisionedManaged(ctx context.Context, root string, scope ManagedProvisionScope, gate Gate) (*ManagedStore, error) {
	if err := validateManagedProvision(root, scope, gate); err != nil {
		return nil, err
	}
	return openProvisionedManaged(ctx, root, scope, gate, gate)
}

func openProvisionedManaged(ctx context.Context, root string, scope ManagedProvisionScope, gate, storeGate Gate) (*ManagedStore, error) {
	path := ManagedProvisionPath(root, scope.Workspace)
	var before []byte
	var beforeInfo os.FileInfo
	if err := gate(ctx, func() error {
		var err error
		before, beforeInfo, err = readManagedProvision(path, scope.record())
		return err
	}); err != nil {
		return nil, err
	}
	store, err := openManagedVersion(ctx, root, scope.Workspace, gate, privateSQLiteExisting, false, scope.storeVersion())
	if err != nil {
		return nil, err
	}
	// Provisioning performs its last validation under the stronger first-use
	// gate, but cleanup and the returned handle use ordinary admission only.
	store.gate = storeGate
	var after []byte
	var afterInfo os.FileInfo
	if err := gate(ctx, func() error {
		var err error
		after, afterInfo, err = readManagedProvision(path, scope.record())
		return err
	}); err != nil || !bytes.Equal(before, after) || !os.SameFile(beforeInfo, afterInfo) {
		closeErr := store.Close(context.WithoutCancel(ctx))
		if err == nil {
			err = ErrConflict
		}
		return nil, errors.Join(err, closeErr)
	}
	store.provisionedWorkspaceName = scope.WorkspaceName
	return store, nil
}

// MatchesManagedScope compares immutable opener facts only. An empty name is
// the raw v1 fixture contract; provisioned handles retain their validated name.
func (store *ManagedStore) MatchesManagedScope(root string, scope ManagedProvisionScope) bool {
	if store == nil || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" ||
		!filepath.IsAbs(scope.Workspace) || filepath.Clean(scope.Workspace) != scope.Workspace || scope.Workspace == "/" ||
		scope.StoreVersion < 0 || scope.StoreVersion > managedProvisionStoreVersionV2 ||
		scope.WorkspaceName != "" && !managedWorkspaceName.MatchString(scope.WorkspaceName) {
		return false
	}
	return store.provisionedWorkspaceName == scope.WorkspaceName && store.version == scope.storeVersion() &&
		store.workspace == scope.Workspace && store.path == ManagedPath(root, scope.Workspace)
}

func publishManagedProvision(path string, data []byte) error {
	directory := filepath.Dir(path)
	if err := ensureDirectory(directory); err != nil {
		return err
	}
	if err := private(directory, true); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	writeErr := error(nil)
	if _, writeErr = file.Write(data); writeErr == nil {
		writeErr = file.Sync()
	}
	writeErr = errors.Join(writeErr, file.Close())
	if writeErr != nil {
		return writeErr
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func readManagedProvision(path string, expected managedProvisionRecord) ([]byte, os.FileInfo, error) {
	if err := private(filepath.Dir(path), true); err != nil {
		return nil, nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0o600 || info.Size() < 1 || info.Size() > managedProvisionLimit {
		return nil, nil, ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, managedProvisionLimit+1))
	if err != nil || len(data) > managedProvisionLimit {
		return nil, nil, ErrInvalid
	}
	var record managedProvisionRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, nil, ErrInvalid
	}
	canonical, err := json.Marshal(record)
	if err != nil || !bytes.Equal(data, canonical) {
		return nil, nil, ErrInvalid
	}
	if record != expected {
		return nil, nil, ErrConflict
	}
	return data, info, nil
}
