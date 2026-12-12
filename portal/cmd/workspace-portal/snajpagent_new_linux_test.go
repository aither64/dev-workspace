package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestInstalledSnajpagentNewOptInAndDrift(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installed portal runs as workspace owner")
	}
	scope := t.TempDir()
	data := fmt.Sprintf(`{"schema":1,"workspace_name":"fixture","workspace_root":%q,"gateway_provider":"test-gateway",
        "owner_uid":%d,"owner_home":%q,"state_root":%q,
        "host_helper":"/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-host/bin/workspace-snajpagent-host",
        "nix_store":"/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-nix/bin/nix-store"}`,
		filepath.Join(scope, "work"), os.Geteuid(), filepath.Join(scope, "home"), filepath.Join(scope, "runtime"))
	authority, err := decodeSnajpagentNewAuthority([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(data, `"schema":1`, `"schema":1,"schema":1`, 1),
		strings.Replace(data, `"schema":1`, `"Schema":1`, 1),
		strings.Replace(data, `"gateway_provider":"test-gateway"`, `"gateway_provider":null`, 1),
		data + " {}",
	} {
		if _, err := decodeSnajpagentNewAuthority([]byte(invalid)); err == nil {
			t.Fatal("accepted invalid authority")
		}
	}
	file := filepath.Join(scope, "authority.json")
	if err := os.WriteFile(file, []byte(data), 0444); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(scope, "alias")
	if err := os.Symlink(file, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnajpagentAuthorityFile(alias, uint32(os.Geteuid())); err == nil {
		t.Fatal("accepted a symlink authority")
	}
	if _, err := readSnajpagentAuthorityFile(file, 0); err == nil {
		t.Fatal("accepted a workspace-owned authority")
	}
	options := serveOptions{
		workspace: authority.WorkspaceRoot, workspaceName: authority.WorkspaceName,
		transitionLock: filepath.Join(scope, "transition.lock"), authorityDir: filepath.Join(scope, "authority"),
		userStateRoot: filepath.Join(scope, "user-state"),
	}
	checkRegistration := func(context.Context, string, string) error { return nil }
	missing := func() (snajpagentNewAuthority, error) { return snajpagentNewAuthority{}, os.ErrNotExist }
	current := authority
	load := func() (snajpagentNewAuthority, error) { return current, nil }
	packageChecks := 0
	var packageErr error
	verify := func(serveOptions, snajpagentNewAuthority) error { packageChecks++; return packageErr }
	ctx := t.Context()
	if services, err := composeSnajpagentNew(ctx, options, nil, missing, verify); err != nil || services != nil || packageChecks != 0 {
		t.Fatalf("ordinary startup = %v, %v", services, err)
	}
	other := options
	other.workspace = filepath.Join(scope, "other")
	if services, err := composeSnajpagentNew(ctx, other, checkRegistration, load, verify); err != nil || services != nil || packageChecks != 0 {
		t.Fatalf("foreign startup = %v, %v", services, err)
	}
	if _, err := composeSnajpagentNew(ctx, options, nil, load, verify); err == nil {
		t.Fatal("installed New accepted absent registry reader")
	}
	services, err := composeSnajpagentNew(ctx, options, checkRegistration, load, verify)
	if err != nil || services == nil || packageChecks != 1 || services.HostHelper != authority.HostHelper ||
		!strings.HasPrefix(services.AuthDirectory, filepath.Join(authority.OwnerHome, ".local/state/dev-workspaces/snajpagent/work-")) {
		t.Fatalf("selected workspace startup = %v, %v", services, err)
	}
	packageErr = errors.New("profile moved")
	if err := services.CheckAuthority(ctx); !errors.Is(err, packageErr) || packageChecks != 2 {
		t.Fatalf("profile drift = %v", err)
	}
	current.GatewayProvider = "other"
	if err := services.CheckAuthority(ctx); !errors.Is(err, errSnajpagentNewAuthority) || packageChecks != 2 {
		t.Fatalf("authority drift = %v", err)
	}
}

func TestInstalledSnajpagentRuntimeMarker(t *testing.T) {
	match := `{"schema":1,"host_launcher_contract":1,"launch_request_schema":1,"supervisor_protocol":1}`
	if err := decodeSnajpagentNewMarker([]byte(match)); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(match, `"schema":1`, `"schema":2`, 1),
		strings.Replace(match, `"host_launcher_contract":1`, `"host_launcher_contract":true`, 1),
		strings.Replace(match, `"supervisor_protocol":1`, `"supervisor_protocol":1,"extra":1`, 1),
	} {
		if err := decodeSnajpagentNewMarker([]byte(invalid)); err == nil {
			t.Fatal("accepted incompatible runtime marker")
		}
	}
}

func TestInstalledSnajpagentNewWrappedNixStore(t *testing.T) {
	wrapper := "/nix/store/" + strings.Repeat("a", 32) + "-nix"
	payload := "/nix/store/" + strings.Repeat("b", 32) + "-nix"
	foreign := "/nix/store/" + strings.Repeat("c", 32) + "-nix"
	program := filepath.Join(wrapper, "bin", "nix-store")
	sibling := filepath.Join(wrapper, "bin", "nix")
	target := filepath.Join(payload, "bin", "nix")
	for _, test := range []struct {
		name, alias, link, resolved string
		path                        string
		mode, uid                   uint32
	}{
		{name: "exact selected two-link output", alias: "nix", link: target, resolved: target},
		{name: "direct cross-output alias", alias: target, link: target, resolved: target},
		{name: "extra relative component", alias: "./nix", link: target, resolved: target},
		{name: "relative escape", alias: "nix", link: "../../" + filepath.Base(payload) + "/bin/nix", resolved: target},
		{name: "wrong program name", alias: "nix", link: filepath.Join(payload, "bin", "other"), resolved: filepath.Join(payload, "bin", "other")},
		{name: "target outside store", alias: "nix", link: "/tmp/foreign/bin/nix", resolved: "/tmp/foreign/bin/nix"},
		{name: "unselected resolved output", alias: "nix", link: target, resolved: filepath.Join(foreign, "bin", "nix")},
		{name: "noncanonical raw target", alias: "nix", link: payload + "/./bin/nix", resolved: target},
		{name: "missing sibling link", alias: "nix", resolved: target},
		{name: "symlink wrapper directory", alias: "nix", link: target, resolved: target, path: wrapper, mode: unix.S_IFLNK | 0o777},
		{name: "symlink payload bin", alias: "nix", link: target, resolved: target, path: filepath.Dir(target), mode: unix.S_IFLNK | 0o777},
		{name: "writable payload directory", alias: "nix", link: target, resolved: target, path: payload, mode: unix.S_IFDIR | 0o775},
		{name: "foreign directory owner", alias: "nix", link: target, resolved: target, path: wrapper, mode: unix.S_IFDIR | 0o555, uid: 1000},
		{name: "linked payload", alias: "nix", link: target, resolved: target, path: target, mode: unix.S_IFLNK | 0o777},
		{name: "nonexecutable payload", alias: "nix", link: target, resolved: target, path: target, mode: unix.S_IFREG | 0o444},
	} {
		t.Run(test.name, func(t *testing.T) {
			readlink := func(path string) (string, error) {
				switch path {
				case program:
					return test.alias, nil
				case sibling:
					if test.link != "" {
						return test.link, nil
					}
				}
				return "", os.ErrNotExist
			}
			lstat := func(path string, info *unix.Stat_t) error {
				switch path {
				case wrapper, filepath.Dir(program), payload, filepath.Dir(target):
					info.Mode = unix.S_IFDIR | 0o555
				case target:
					info.Mode = unix.S_IFREG | 0o555
				default:
					return os.ErrNotExist
				}
				if path == test.path {
					info.Mode, info.Uid = test.mode, test.uid
				}
				return nil
			}
			if got := matchesWrappedSnajpagentNixStore(program, test.resolved, readlink, lstat); got != (test.name == "exact selected two-link output") {
				t.Fatalf("wrapped nix-store admission = %t", got)
			}
		})
	}
}
