//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetachedUpdateSupervisorSelectsOwnNDeclaration(t *testing.T) {
	store := func(letter string) string { return "/nix/store/" + strings.Repeat(letter, 32) + "-fixture" }
	options := serveOptions{workspaceName: "fixture", workspace: "/workspace", packageRoot: store("a"), pairedCommand: true}
	b, d, h, n, target := store("b"), store("d"), store("h"), store("n"), store("u")
	base := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		RuntimeRoot: options.packageRoot, FreshManagedNew: true, Reader: filepath.Join(store("r"), "bin", "snajpagent")}
	own := func(reader, previous string) portalServingDeclaration {
		decl := base
		decl.UseOwnWriter, decl.PairedPackage, decl.PreviousPrimaryPackage = true, b, previous
		decl.Reader = filepath.Join(store(reader), "bin", "snajpagent")
		return decl
	}
	declarations := map[string]portalServingDeclaration{b: base, d: own("1", ""), h: own("2", d), n: own("3", h)}
	read := func(root string) ([]byte, error) {
		decl, ok := declarations[root]
		if !ok {
			return nil, os.ErrNotExist
		}
		return json.Marshal(decl)
	}
	s, err := readSnajpagentUpdateSupervisorSource(options, n, read)
	if err != nil || s.primaryPackage() != n || s.packageRoot != b || s.primaryReader != own("3", h).Reader {
		t.Fatal("strict own N declaration did not select its B pair:", err)
	}
	if _, err := readSnajpagentUpdateSupervisorSource(options, target, read); err == nil {
		t.Fatal("the detached target acquired a serving declaration")
	}
	crossed := declarations[n]
	crossed.WorkspaceName = "other"
	declarations[n] = crossed
	if _, err := readSnajpagentUpdateSupervisorSource(options, n, read); err == nil {
		t.Fatal("a crossed workspace acquired the source package")
	}
}

func TestDetachedUpdateSupervisorBLinksAreIndependentOfViewer(t *testing.T) {
	for _, name := range []string{"stock", "site override"} {
		t.Run(name, func(t *testing.T) {
			home, a, b := t.TempDir(), t.TempDir(), t.TempDir()
			unitName := "workspace-portal@fixture.service"
			unitLink := filepath.Join(home, ".config", "systemd", "user", unitName)
			unit := filepath.Join(b, "share", "dev-workspace", "portal-serving", unitName)
			cli := filepath.Join(home, "bin", "dev-session")
			profile := filepath.Join(home, "profile")
			for _, link := range [][2]string{{profile, a}, {unitLink, unit}, {cli, filepath.Join(b, "bin", "dev-session")}} {
				if err := os.MkdirAll(filepath.Dir(link[0]), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(link[1], link[0]); err != nil {
					t.Fatal(err)
				}
			}
			if name == "site override" {
				dir := unitLink + ".d"
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "override.conf"), []byte("[Service]\nExecStart=/fixture-viewer\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			options := serveOptions{workspaceName: "fixture", packageRoot: a, hostProfile: profile, servingLinksHome: home}
			selection := &portalServingSelection{packageRoot: b, freshManagedNew: true}
			if err := bindPortalServingLinks(options, selection); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(cli); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(a, "bin", "dev-session"), cli); err != nil {
				t.Fatal(err)
			}
			if selection.check() == nil {
				t.Fatal("changed public dispatcher retained source authority")
			}
		})
	}
}
