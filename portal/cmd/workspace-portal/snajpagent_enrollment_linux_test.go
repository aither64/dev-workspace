package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestSnajpagentEnrollmentRequiresClosedPairMarker(t *testing.T) {
	const valid = `{"schema":1,"enrollment_contract":1}`
	if !validSnajpagentEnrollmentMarker([]byte(valid + "\n")) {
		t.Fatal("strict marker was refused")
	}
	for _, invalid := range []string{
		`{}`, `{"schema":1,"enrollment_contract":1.0}`, `{"schema":1,"enrollment_contract":true}`,
		`{"schema":1,"enrollment_contract":2}`, `{"schema":1,"enrollment_contract":null}`,
		`{"schema":1,"enrollment_contract":1,"enrollment_contract":1}`,
		`{"schema":1,"enrollment_contract":1,"native_executable":"foreign"}`,
		`{"schema":1,"terminal_fd_contract":1}`,
		`{"schema":1,"host_launcher_contract":1,"launch_request_schema":1,"supervisor_protocol":1}`,
		valid + " {}",
	} {
		if validSnajpagentEnrollmentMarker([]byte(invalid)) {
			t.Fatal("accepted an unproved package marker")
		}
	}
}

func TestSnajpagentEnrollmentPinsSelectedAuthority(t *testing.T) {
	for _, mode := range []string{"exact", "unproved", "withdrawn registry", "stale authority", "changed binary", "changed profile", "child deadline"} {
		t.Run(mode, func(t *testing.T) {
			root, dir := t.TempDir(), enrollmentFixtureDirectory(t)
			marker := filepath.Join(root, "invoked")
			helper := writeEnrollmentHelper(t, fmt.Sprintf("printf ran > '%s'\nprintf 'enrollment-v1 valid\\n'", marker))
			options := serveOptions{
				packageRoot: filepath.Join(root, "selected-app"), hostProfile: filepath.Join(root, "profile"),
				workspaceName: "fixture", workspace: filepath.Join(root, "workspace"),
			}
			if err := os.Symlink(options.packageRoot, options.hostProfile); err != nil {
				t.Fatal(err)
			}
			authChecks, registryChecks, packageChecks := 0, 0, 0
			services := &portalweb.SnajpagentNewServices{
				AuthDirectory: dir,
				CheckAuthority: func(context.Context) error {
					authChecks++
					if mode == "stale authority" {
						return errors.New("private-fixture-canary")
					}
					if mode == "child deadline" && authChecks == 3 {
						return fmt.Errorf("private-fixture-canary: %w", context.DeadlineExceeded)
					}
					if mode == "changed profile" && authChecks == 3 {
						replacement := options.hostProfile + ".new"
						if err := os.Symlink(options.packageRoot, replacement); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(replacement, options.hostProfile); err != nil {
							t.Fatal(err)
						}
					}
					return nil
				},
			}
			check := bindSnajpagentEnrollment(options, services, func(_ context.Context, name, workspace string) error {
				registryChecks++
				if name != options.workspaceName || workspace != options.workspace {
					t.Fatal("observed a foreign workspace")
				}
				if mode == "withdrawn registry" && registryChecks == 3 {
					return errors.New("private-fixture-canary")
				}
				return nil
			}, func(root string) (string, error) {
				packageChecks++
				if root != options.packageRoot {
					t.Fatal("checked a foreign package")
				}
				if mode == "unproved" {
					return "", errSnajpagentEnrollment
				}
				if mode == "changed binary" && packageChecks == 2 {
					return helper + "-foreign", nil
				}
				return helper, nil
			})
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("composition ran an enrollment helper: %v", err)
			}
			if mode == "unproved" {
				if check != nil {
					t.Fatal("unproved pair exposed an enrollment callback")
				}
				return
			}
			if check == nil {
				t.Fatal("valid pinned fixture did not expose a callback")
			}
			got, err := check(t.Context())
			if mode == "exact" {
				if got != portalweb.EnrollmentValid || err != nil || authChecks != 3 || registryChecks != 3 || packageChecks != 4 {
					t.Fatalf("pinned sample = %q, %v; rechecks %d/%d/%d", got, err, authChecks, registryChecks, packageChecks)
				}
			} else if got != portalweb.EnrollmentUnknown || !errors.Is(err, errSnajpagentEnrollment) {
				t.Fatalf("stale sample = %q, %v", got, err)
			}
			if errors.Is(err, context.DeadlineExceeded) != (mode == "child deadline") ||
				err != nil && strings.Contains(err.Error(), "private-fixture-canary") {
				t.Fatal("authority refusal did not retain only the observed deadline")
			}
			_, err = os.Stat(marker)
			if mode == "stale authority" || mode == "changed binary" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stale scope invoked helper: %v", err)
				}
			} else if err != nil {
				t.Fatalf("fixture did not exercise a post-invocation recheck: %v", err)
			}
		})
	}
}

func observeSnajpagentEnrollment(ctx context.Context, executable, directory string, uid uint32, admit func(context.Context) error) (portalweb.EnrollmentState, error) {
	return sampleSnajpagentEnrollment(func(ctx context.Context) (*portalweb.SnajpagentEnrollmentPin, error) {
		return pinSnajpagentEnrollment(ctx, executable, directory, uid, admit)
	})(ctx)
}

func TestSnajpagentEnrollmentPrivateInvocation(t *testing.T) {
	dir := enrollmentFixtureDirectory(t)
	t.Setenv("UNRELATED_ENROLLMENT_CANARY", "private-fixture-canary")
	for _, tt := range []struct {
		name, shell string
		state       portalweb.EnrollmentState
		held        bool
	}{
		{"valid", "printf 'enrollment-v1 valid\\n'", portalweb.EnrollmentValid, false},
		{"absent", "printf 'enrollment-v1 absent\\n'", portalweb.EnrollmentAbsent, false},
		{"expired", "printf 'enrollment-v1 expired\\n'", portalweb.EnrollmentExpired, false},
		{"refresh due", "printf 'enrollment-v1 refresh_due\\n'", portalweb.EnrollmentRefreshDue, false},
		{"native unknown", "printf 'enrollment-v1 unknown\\n'", portalweb.EnrollmentUnknown, false},
		{"extra line", "printf 'enrollment-v1 valid\\nprivate-fixture-canary\\n'", portalweb.EnrollmentUnknown, true},
		{"stderr", "printf 'private-fixture-canary' >&2; printf 'enrollment-v1 valid\\n'", portalweb.EnrollmentUnknown, true},
		{"nonzero", "printf 'enrollment-v1 valid\\n'; exit 2", portalweb.EnrollmentUnknown, true},
		{"oversize", "printf '%080d' 0", portalweb.EnrollmentUnknown, true},
		{"missing newline", "printf 'enrollment-v1 valid'", portalweb.EnrollmentUnknown, true},
		{"human diagnostic", "printf 'codex: chatgpt (stored)\\n'", portalweb.EnrollmentUnknown, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			helper := writeEnrollmentHelper(t, tt.shell)
			checks := 0
			got, err := observeSnajpagentEnrollment(t.Context(), helper, dir, uint32(os.Geteuid()), func(context.Context) error {
				checks++
				return nil
			})
			if got != tt.state || ((err != nil) != tt.held) ||
				(err != nil && err.Error() != errSnajpagentEnrollment.Error()) {
				t.Fatalf("observation = %q, %v", got, err)
			}
			if !tt.held && checks != 3 {
				t.Fatalf("accepted reply with %d authority checks", checks)
			}
		})
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "synthetic-directory-identity" {
		t.Fatalf("observation changed synthetic directory: %v, %v", entries, err)
	}
}

func TestSnajpagentEnrollmentRejectsRevokedOrReplacedScope(t *testing.T) {
	for _, mode := range []string{"before", "after", "wrong UID", "missing", "insecure mode", "symlink", "ancestor symlink", "directory swap", "context"} {
		t.Run(mode, func(t *testing.T) {
			root, dir := t.TempDir(), enrollmentFixtureDirectory(t)
			marker := filepath.Join(root, "invoked")
			helper := writeEnrollmentHelper(t, fmt.Sprintf("printf ran > '%s'\nprintf 'enrollment-v1 valid\\n'", marker))
			uid := uint32(os.Geteuid())
			switch mode {
			case "wrong UID":
				uid++
			case "missing":
				dir += "-missing"
			case "insecure mode":
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(dir, dir+"-link"); err != nil {
					t.Fatal(err)
				}
				dir += "-link"
			case "ancestor symlink":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(dir), alias); err != nil {
					t.Fatal(err)
				}
				dir = filepath.Join(alias, filepath.Base(dir))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checks := 0
			got, err := observeSnajpagentEnrollment(ctx, helper, dir, uid, func(context.Context) error {
				checks++
				switch {
				case mode == "before", mode == "after" && checks == 3:
					return errors.New("private-fixture-canary")
				case mode == "directory swap" && checks == 3:
					if err := os.Rename(dir, dir+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(dir, 0700); err != nil {
						t.Fatal(err)
					}
				case mode == "context" && checks == 3:
					cancel()
				}
				return nil
			})
			if got != portalweb.EnrollmentUnknown || !errors.Is(err, errSnajpagentEnrollment) {
				t.Fatalf("observation = %q, %v", got, err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("withdrawal, identity loss or cancellation reported a deadline")
			}
			_, err = os.Stat(marker)
			wantInvocation := mode == "after" || mode == "directory swap" || mode == "context"
			if wantInvocation && err != nil || !wantInvocation && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("helper spawn want %t, stat returned %v", wantInvocation, err)
			}
		})
	}
}

func TestSnajpagentEnrollmentPinRejectsExpiredOpenPhase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pin, err := pinSnajpagentEnrollment(ctx, "", enrollmentFixtureDirectory(t), uint32(os.Geteuid()), func(phase context.Context) error {
		<-phase.Done()
		return nil
	})
	if pin != nil {
		pin.Close()
		t.Fatal("returned an enrollment pin after the open phase expired")
	}
	if ctx.Err() != nil || !errors.Is(err, errSnajpagentEnrollment) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired local open phase = %v, caller = %v", err, ctx.Err())
	}
}

func TestSnajpagentEnrollmentPinRejectsReplacedDirectoryAfterSample(t *testing.T) {
	ctx := t.Context()
	directory := enrollmentFixtureDirectory(t)
	helper := writeEnrollmentHelper(t, "printf 'enrollment-v1 valid\\n'")
	pin, err := pinSnajpagentEnrollment(ctx, helper, directory, uint32(os.Geteuid()), func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if state, err := pin.Sample(ctx); err != nil || state != portalweb.EnrollmentValid || pin.Directory.Inode == 0 {
		t.Fatalf("initial pinned observation = %s, %v", state, err)
	}
	if err := os.Rename(directory, directory+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := pin.Recheck(ctx); !errors.Is(err, errSnajpagentEnrollment) {
		t.Fatalf("old sample admitted the replacement: %v", err)
	}
	if state, err := pin.Sample(ctx); state != portalweb.EnrollmentUnknown || !errors.Is(err, errSnajpagentEnrollment) {
		t.Fatalf("old pin observed the replacement: %s, %v", state, err)
	}
}

func TestSnajpagentEnrollmentAllowsBoundedSlowObservation(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"one-shot", "pinned"} {
		t.Run(entry, func(t *testing.T) {
			dir := enrollmentFixtureDirectory(t)
			invocations := filepath.Join(t.TempDir(), "invocations")
			helper := writeEnrollmentHelper(t, fmt.Sprintf("printf 'observed\\n' >> %q\n%q 2.2\nprintf 'enrollment-v1 expired\\n'", invocations, sleep))
			// Close both fixture scripts before either subtest can fork.
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			checks := 0
			admit := func(ctx context.Context) error {
				checks++
				return ctx.Err()
			}
			var state portalweb.EnrollmentState
			var err error
			if entry == "one-shot" {
				state, err = observeSnajpagentEnrollment(ctx, helper, dir, uint32(os.Geteuid()), admit)
			} else {
				pin, openErr := pinSnajpagentEnrollment(ctx, helper, dir, uint32(os.Geteuid()), admit)
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer pin.Close()
				state, err = pin.Sample(ctx)
			}
			if state != portalweb.EnrollmentExpired || err != nil || checks != 3 {
				t.Errorf("delayed observation = %q, %v with %d authority checks", state, err, checks)
			}
			calls, err := os.ReadFile(invocations)
			if err != nil || string(calls) != "observed\n" {
				t.Fatal("expected exactly one native helper invocation")
			}
		})
	}
}

func TestSnajpagentEnrollmentHonorsShortParentDeadline(t *testing.T) {
	dir := enrollmentFixtureDirectory(t)
	// No command or account operation outside this synthetic process.
	helper := writeEnrollmentHelper(t, "while :; do :; done")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	state, err := observeSnajpagentEnrollment(ctx, helper, dir, uint32(os.Geteuid()), func(context.Context) error { return nil })
	if state != portalweb.EnrollmentUnknown || !errors.Is(err, errSnajpagentEnrollment) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline = %q, %v", state, err)
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("fixture did not reach its parent deadline")
	}
}

func enrollmentFixtureDirectory(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "auth")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "synthetic-directory-identity"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeEnrollmentHelper(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "enrollment-helper")
	script := `#!/bin/sh
set -eu
[ "$#" -eq 1 ] && [ "$1" = --internal-codex-enrollment-v1 ] || exit 3
[ -z "${UNRELATED_ENROLLMENT_CANARY-}" ] && [ "$LC_ALL" = C ] && [ "$PWD" = / ] || exit 4
if IFS= read -r unexpected; then exit 5; fi
IFS= read -r fixture < /proc/self/fd/3/synthetic-directory-identity
[ "$fixture" = fixture ] || exit 6
`
	if err := os.WriteFile(path, []byte(script+strings.TrimSpace(body)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
