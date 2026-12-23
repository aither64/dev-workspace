package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/processgroup"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

var errSnajpagentEnrollment = errors.New("native subscription enrollment observation unavailable")

const (
	snajpagentEnrollmentMarker        = "share/dev-workspace/snajpagent-codex-enrollment.json"
	snajpagentEnrollmentCheckTimeout  = 2 * time.Second
	snajpagentEnrollmentSampleTimeout = 6 * time.Second
)

func bindSnajpagentEnrollment(options serveOptions, services *portalweb.SnajpagentNewServices, checkRegistration func(context.Context, string, string) error,
	verifyPair func(string) (string, error)) func(context.Context) (portalweb.EnrollmentState, error) {
	return sampleSnajpagentEnrollment(bindSnajpagentEnrollmentPin(options, services, checkRegistration, verifyPair))
}

func bindSnajpagentEnrollmentPin(options serveOptions, services *portalweb.SnajpagentNewServices, checkRegistration func(context.Context, string, string) error,
	verifyPair func(string) (string, error)) func(context.Context) (*portalweb.SnajpagentEnrollmentPin, error) {
	executable, err := verifyPair(options.packageRoot)
	if err != nil {
		return nil
	}
	profile, err := readCommunicationProfileIdentity(options.hostProfile)
	if err != nil || services.CheckAuthority == nil || checkRegistration == nil {
		return nil
	}
	directory, checkAuthority := services.AuthDirectory, services.CheckAuthority
	uid := uint32(os.Geteuid())
	return func(ctx context.Context) (*portalweb.SnajpagentEnrollmentPin, error) {
		return pinSnajpagentEnrollment(ctx, executable, directory, uid, func(ctx context.Context) error {
			if err := checkAuthority(ctx); err != nil {
				return snajpagentEnrollmentRefusal(ctx, err)
			}
			if err := checkRegistration(ctx, options.workspaceName, options.workspace); err != nil {
				return snajpagentEnrollmentRefusal(ctx, err)
			}
			current, err := verifyPair(options.packageRoot)
			if err != nil || current != executable {
				return errSnajpagentEnrollment
			}
			if selected, err := readCommunicationProfileIdentity(options.hostProfile); err != nil || selected != profile {
				return errSnajpagentEnrollment
			}
			return ctx.Err()
		})
	}
}

func verifySnajpagentEnrollmentPair(packageRoot string) (string, error) {
	if !snajpagentNewStorePath.MatchString(packageRoot) {
		return "", errSnajpagentEnrollment
	}
	marker := filepath.Join(packageRoot, snajpagentEnrollmentMarker)
	if resolved, err := filepath.EvalSymlinks(marker); err != nil || resolved != marker {
		return "", errSnajpagentEnrollment
	}
	if info, err := os.Lstat(marker); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0444 {
		return "", errSnajpagentEnrollment
	}
	data, err := readSnajpagentAuthorityFile(marker, 0)
	if err != nil || !validSnajpagentEnrollmentMarker(data) {
		return "", errSnajpagentEnrollment
	}
	link := filepath.Join(packageRoot, "bin", "snajpagent")
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return "", errSnajpagentEnrollment
	}
	native, err := filepath.EvalSymlinks(link)
	if err != nil || !snajpagentStoreProgram(native, "snajpagent") {
		return "", errSnajpagentEnrollment
	}
	if info, err := os.Stat(native); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", errSnajpagentEnrollment
	}
	return native, nil
}

func validSnajpagentEnrollmentMarker(data []byte) bool {
	var marker struct {
		Schema     int `json:"schema"`
		Enrollment int `json:"enrollment_contract"`
	}
	return decodeSnajpagentInstalledObject(data, &marker, "schema", "enrollment_contract") == nil &&
		marker.Schema == 1 && marker.Enrollment == 1
}

// Keep the refusal opaque except for a deadline the observer actually saw.
func snajpagentEnrollmentRefusal(ctx context.Context, cause error) error {
	if errors.Is(cause, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.Join(errSnajpagentEnrollment, context.DeadlineExceeded)
	}
	return errSnajpagentEnrollment
}

func sampleSnajpagentEnrollment(open func(context.Context) (*portalweb.SnajpagentEnrollmentPin, error)) func(context.Context) (portalweb.EnrollmentState, error) {
	if open == nil {
		return nil
	}
	return func(ctx context.Context) (portalweb.EnrollmentState, error) {
		ctx, cancel := context.WithTimeout(ctx, snajpagentEnrollmentSampleTimeout)
		defer cancel()
		pin, err := open(ctx)
		if err != nil {
			return portalweb.EnrollmentUnknown, err
		}
		defer pin.Close()
		return pin.Sample(ctx)
	}
}

// The caller admits the executable and workspace. The canonical name can
// confirm this descriptor across waits, including Start, but cannot replace it.
func pinSnajpagentEnrollment(ctx context.Context, executable, directory string, uid uint32, admit func(context.Context) error) (*portalweb.SnajpagentEnrollmentPin, error) {
	ctx, cancel := context.WithTimeout(ctx, snajpagentEnrollmentCheckTimeout)
	defer cancel()
	if ctx.Err() != nil || uid != uint32(os.Getuid()) || uid != uint32(os.Geteuid()) || admit == nil {
		return nil, snajpagentEnrollmentRefusal(ctx, nil)
	}
	if err := admit(ctx); err != nil {
		return nil, snajpagentEnrollmentRefusal(ctx, err)
	}
	auth, identity, err := openSnajpagentEnrollmentDirectory(directory, uid)
	if err != nil {
		return nil, snajpagentEnrollmentRefusal(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		auth.Close()
		return nil, snajpagentEnrollmentRefusal(ctx, err)
	}
	recheck := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, snajpagentEnrollmentCheckTimeout)
		defer cancel()
		if ctx.Err() != nil {
			return snajpagentEnrollmentRefusal(ctx, nil)
		}
		if err := admit(ctx); err != nil {
			return snajpagentEnrollmentRefusal(ctx, err)
		}
		var held unix.Stat_t
		if unix.Fstat(int(auth.Fd()), &held) != nil || !sameSnajpagentEnrollmentDirectory(held, identity) {
			return snajpagentEnrollmentRefusal(ctx, nil)
		}
		current, now, err := openSnajpagentEnrollmentDirectory(directory, uid)
		if err != nil {
			return snajpagentEnrollmentRefusal(ctx, err)
		}
		defer current.Close()
		if !sameSnajpagentEnrollmentDirectory(now, identity) || ctx.Err() != nil {
			return snajpagentEnrollmentRefusal(ctx, nil)
		}
		return nil
	}
	return &portalweb.SnajpagentEnrollmentPin{
		Directory: sessionview.ManagedAuthDirectory{Device: uint64(identity.Dev), Inode: identity.Ino},
		Sample: func(ctx context.Context) (portalweb.EnrollmentState, error) {
			ctx, cancel := context.WithTimeout(ctx, snajpagentEnrollmentSampleTimeout)
			defer cancel()
			if err := recheck(ctx); err != nil {
				return portalweb.EnrollmentUnknown, err
			}
			state, err := readSnajpagentEnrollmentSample(ctx, executable, auth)
			if err != nil {
				return portalweb.EnrollmentUnknown, err
			}
			if err := recheck(ctx); err != nil {
				return portalweb.EnrollmentUnknown, err
			}
			return state, nil
		},
		Recheck: recheck,
		Close:   auth.Close,
	}, nil
}

func sameSnajpagentEnrollmentDirectory(current, pinned unix.Stat_t) bool {
	return current.Dev == pinned.Dev && current.Ino == pinned.Ino && current.Ctim == pinned.Ctim &&
		current.Uid == pinned.Uid && current.Mode == pinned.Mode && current.Nlink != 0
}

func readSnajpagentEnrollmentSample(ctx context.Context, executable string, auth *os.File) (portalweb.EnrollmentState, error) {
	var reply snajpagentEnrollmentReply
	defer clear(reply.bytes[:])
	command := exec.Command(executable, "--internal-codex-enrollment-v1")
	command.Env = []string{"LC_ALL=C"}
	command.Dir = "/"
	command.ExtraFiles = []*os.File{auth}
	command.Stdout = &reply
	command.Stderr = noSnajpagentEnrollmentDiagnostics{}
	command.WaitDelay = 100 * time.Millisecond
	if err := processgroup.Run(ctx, command); err != nil || ctx.Err() != nil {
		return portalweb.EnrollmentUnknown, snajpagentEnrollmentRefusal(ctx, err)
	}
	return reply.state()
}

func openSnajpagentEnrollmentDirectory(path string, uid uint32) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	if path == "/" || !canonicalAbsolutePath(path) {
		return nil, stat, errSnajpagentEnrollment
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, stat, errSnajpagentEnrollment
	}
	if err := unix.Fstat(fd, &stat); err != nil || stat.Uid != uid || stat.Mode&unix.S_IFMT != unix.S_IFDIR ||
		stat.Mode&07777 != 0700 || stat.Nlink == 0 {
		unix.Close(fd)
		return nil, stat, errSnajpagentEnrollment
	}
	return os.NewFile(uintptr(fd), "managed-enrollment-directory"), stat, nil
}

type snajpagentEnrollmentReply struct {
	bytes [64]byte
	size  int
}

func (r *snajpagentEnrollmentReply) Write(data []byte) (int, error) {
	if len(data) > len(r.bytes)-r.size {
		return 0, errSnajpagentEnrollment
	}
	r.size += copy(r.bytes[r.size:], data)
	return len(data), nil
}

func (r *snajpagentEnrollmentReply) state() (portalweb.EnrollmentState, error) {
	switch string(r.bytes[:r.size]) {
	case "enrollment-v1 valid\n":
		return portalweb.EnrollmentValid, nil
	case "enrollment-v1 absent\n":
		return portalweb.EnrollmentAbsent, nil
	case "enrollment-v1 expired\n":
		return portalweb.EnrollmentExpired, nil
	case "enrollment-v1 refresh_due\n":
		return portalweb.EnrollmentRefreshDue, nil
	case "enrollment-v1 unknown\n":
		return portalweb.EnrollmentUnknown, nil
	default:
		return portalweb.EnrollmentUnknown, errSnajpagentEnrollment
	}
}

type noSnajpagentEnrollmentDiagnostics struct{}

func (noSnajpagentEnrollmentDiagnostics) Write([]byte) (int, error) {
	return 0, errSnajpagentEnrollment
}
