// Package hostcontroller stages admitted snajpagent launch requests and
// reconciles them with the installed host helper. The caller owns session
// authorization, file and GC-root provisioning, and lifecycle admission.
package hostcontroller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

const descriptorLimit = 64 << 10

var (
	ErrIdentity    = errors.New("snajpagent host identity mismatch")
	ErrUnavailable = errors.New("snajpagent host observation unavailable")

	uuidPattern      = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	digestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	slugPattern      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[a-z0-9][a-z0-9-]*$`)
	storeNamePattern = regexp.MustCompile(`^[a-z0-9]{32}-[^/]+$`)
)

// RequestRef identifies the exact frozen bytes for one host request.
type RequestRef struct {
	InstanceID string
	RequestID  string
	Digest     string
}

func (r RequestRef) valid() bool {
	return uuidPattern.MatchString(r.InstanceID) && uuidPattern.MatchString(r.RequestID) && digestPattern.MatchString(r.Digest)
}

func (c *Controller) descriptorBytes(d supervisor.Descriptor) ([]byte, RequestRef, error) {
	if d.Schema != 1 || d.BindingRevision == 0 || !cleanAbsolute(d.Workspace) ||
		len(d.Slug) > 4096 || !slugPattern.MatchString(d.Slug) || !digestPattern.MatchString(d.Incarnation) ||
		!uuidPattern.MatchString(d.InstanceID) || !uuidPattern.MatchString(d.RequestID) ||
		!cleanAbsolute(d.AppStorePath) || filepath.Dir(d.AppStorePath) != c.storeDir ||
		!storeNamePattern.MatchString(filepath.Base(d.AppStorePath)) ||
		(d.ReplacesRequestID != "" && (!uuidPattern.MatchString(d.ReplacesRequestID) || d.ReplacesRequestID == d.RequestID)) {
		return nil, RequestRef{}, fmt.Errorf("%w: launch descriptor", ErrIdentity)
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, RequestRef{}, err
	}
	data = append(data, '\n')
	if len(data) > descriptorLimit {
		return nil, RequestRef{}, fmt.Errorf("%w: launch descriptor too large", ErrIdentity)
	}
	digest := sha256.Sum256(data)
	return data, RequestRef{d.InstanceID, d.RequestID, hex.EncodeToString(digest[:])}, nil
}

func cleanAbsolute(path string) bool {
	return len(path) <= 4096 && filepath.IsAbs(path) && filepath.Clean(path) == path &&
		utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
}

func canonicalDirectory(path string, private bool) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if resolved != path {
		return fmt.Errorf("%w: noncanonical directory", ErrIdentity)
	}
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR ||
		(private && (stat.Uid != uint32(os.Geteuid()) || stat.Mode&0o777 != 0o700)) {
		return fmt.Errorf("%w: expected directory with the required ownership and mode", ErrIdentity)
	}
	return nil
}

// Prepare publishes the descriptor once at the exact host request path. The
// caller must have prepared the private instance, scratch and request dirs,
// and have independently verified GC protection through verifiedPackageRoot.
// This method checks the link and its exact target. It does not register a
// GC root or infer GC protection from a symlink.
func (c *Controller) Prepare(d supervisor.Descriptor, verifiedPackageRoot string) (RequestRef, error) {
	data, ref, err := c.descriptorBytes(d)
	if err != nil {
		return RequestRef{}, err
	}
	dir, err := c.requestDirectory(d, verifiedPackageRoot)
	if err != nil {
		return RequestRef{}, err
	}
	if err := publish(dir, data); err != nil {
		return RequestRef{}, err
	}
	return ref, nil
}

// ValidateRequest checks the retained descriptor and package-root link
// against the admitted request without staging any files.
func (c *Controller) ValidateRequest(d supervisor.Descriptor, ref RequestRef) error {
	data, expected, err := c.descriptorBytes(d)
	if err != nil {
		return err
	}
	if ref != expected {
		return fmt.Errorf("%w: retained launch digest", ErrIdentity)
	}
	dir, err := c.requestDirectory(d, c.packageRoot(d))
	if err != nil {
		return err
	}
	return verifySnapshot(filepath.Join(dir, "launch.json"), data)
}

func (c *Controller) requestDirectory(d supervisor.Descriptor, verifiedPackageRoot string) (string, error) {
	instance := filepath.Join(c.stateRoot, "instances", d.InstanceID)
	request := filepath.Join(instance, "requests", d.RequestID)
	for _, path := range []string{instance, filepath.Join(instance, "tmp"), filepath.Join(instance, "var-tmp"), request} {
		if err := canonicalDirectory(path, true); err != nil {
			return "", fmt.Errorf("verify host launch directories: %w", err)
		}
	}
	for _, path := range []string{d.Workspace, d.AppStorePath} {
		if err := canonicalDirectory(path, false); err != nil {
			return "", fmt.Errorf("verify host launch path: %w", err)
		}
	}
	if verifiedPackageRoot != c.packageRoot(d) {
		return "", fmt.Errorf("%w: package root path differs from the request layout", ErrIdentity)
	}
	info, err := os.Lstat(verifiedPackageRoot)
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(verifiedPackageRoot)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 || target != d.AppStorePath {
		return "", fmt.Errorf("%w: package root target differs from the admitted application", ErrIdentity)
	}
	return request, nil
}

func (c *Controller) packageRoot(d supervisor.Descriptor) string {
	return filepath.Join(c.stateRoot, "instances", d.InstanceID, "requests", d.RequestID, "package-root")
}

func publish(dir string, data []byte) error {
	path := filepath.Join(dir, "launch.json")
	if err := verifySnapshot(path, data); err == nil {
		return syncDirectory(dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	staging, err := os.CreateTemp(dir, ".launch-")
	if err != nil {
		return err
	}
	defer os.Remove(staging.Name())
	if err := staging.Chmod(0o600); err != nil {
		_ = staging.Close()
		return err
	}
	_, writeErr := staging.Write(data)
	if err := errors.Join(writeErr, staging.Sync(), staging.Close()); err != nil {
		return err
	}
	if err := os.Link(staging.Name(), path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := verifySnapshot(path, data); err != nil {
			return err
		}
	}
	if err := os.Remove(staging.Name()); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func verifySnapshot(path string, expected []byte) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o777 != 0o600 || stat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%w: launch snapshot type, mode or owner", ErrIdentity)
	}
	data, err := io.ReadAll(io.LimitReader(file, descriptorLimit+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(data, expected) {
		return fmt.Errorf("%w: frozen launch bytes differ", ErrIdentity)
	}
	return nil
}
