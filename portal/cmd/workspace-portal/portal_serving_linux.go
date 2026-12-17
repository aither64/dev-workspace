//go:build linux

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

type portalServingDeclaration struct {
	Schema        int    `json:"schema"`
	WorkspaceName string `json:"workspaceName"`
	WorkspaceRoot string `json:"workspaceRoot"`
	RuntimeRoot   string `json:"runtimeRoot"`
	Reader        string `json:"reader"`
}

func openPortalServingSelection(options serveOptions) (*portalServingSelection, error) {
	if !options.compatibleServing {
		return nil, nil
	}
	selection, err := readPortalServingPair(options)
	if err != nil {
		return nil, err
	}
	profile, err := readCommunicationProfileIdentity(options.hostProfile)
	if err != nil {
		return nil, errPortalServingSelection
	}
	home, err := os.UserHomeDir()
	if err != nil || !canonicalAbsolutePath(home) {
		return nil, errPortalServingSelection
	}
	name := "workspace-portal@" + options.workspaceName + ".service"
	unitLink := filepath.Join(home, ".config/systemd/user", name)
	unit := filepath.Join(filepath.Dir(filepath.Dir(selection.executable)), "share/dev-workspace/portal-serving", name)
	selection.check = func() error {
		return checkPortalServingSelection(options.hostProfile, profile, options.packageRoot, unitLink, unit)
	}
	if err := selection.check(); err != nil {
		return nil, err
	}
	return selection, nil
}

// The host checks the profile and unit separately before changing the link.
// Preflight only reads the immutable executable and native pair used at serve.
func checkPortalServingPair(args []string) error {
	if len(args) != 3 {
		return errPortalServingSelection
	}
	_, err := readPortalServingPair(serveOptions{workspaceName: args[0], workspace: args[1], packageRoot: args[2]})
	return err
}

func readPortalServingPair(options serveOptions) (*portalServingSelection, error) {
	executable, err := os.Executable()
	if err != nil || !snajpagentStoreProgram(executable, "workspace-portal") {
		return nil, errPortalServingSelection
	}
	root := filepath.Dir(filepath.Dir(executable))
	raw, err := readSnajpagentAuthorityFile(filepath.Join(root, "share/dev-workspace/portal-serving.json"), 0)
	if err != nil {
		return nil, errPortalServingSelection
	}
	decl, err := decodePortalServingDeclaration(raw, options)
	if err != nil || root == decl.RuntimeRoot {
		return nil, errPortalServingSelection
	}
	writer, err := snajpagentReadNative(decl.RuntimeRoot)
	if err != nil {
		return nil, errPortalServingSelection
	}
	if err := checkPortalServingReader(decl.Reader, writer); err != nil {
		return nil, err
	}
	return &portalServingSelection{executable: executable, reader: decl.Reader, writer: writer}, nil
}

func checkPortalServingReader(reader, writer string) error {
	if reader == "" {
		return nil
	}
	if reader == writer {
		return errPortalServingSelection
	}
	info, err := os.Lstat(reader)
	actual, resolveErr := filepath.EvalSymlinks(reader)
	if err != nil || resolveErr != nil || actual != reader {
		return errPortalServingSelection
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != 0 || !info.Mode().IsRegular() ||
		info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0222 != 0 {
		return errPortalServingSelection
	}
	return nil
}

func decodePortalServingDeclaration(raw []byte, options serveOptions) (portalServingDeclaration, error) {
	var decl portalServingDeclaration
	if decodeSnajpagentInstalledObject(raw, &decl, "schema", "workspaceName", "workspaceRoot", "runtimeRoot", "reader") != nil ||
		decl.Schema != 1 || !workspaceNamePattern.MatchString(decl.WorkspaceName) ||
		decl.WorkspaceName != options.workspaceName || decl.WorkspaceRoot != options.workspace ||
		!canonicalAbsolutePath(decl.WorkspaceRoot) || decl.WorkspaceRoot == "/" ||
		decl.RuntimeRoot != options.packageRoot || !snajpagentNewStorePath.MatchString(decl.RuntimeRoot) ||
		decl.Reader != "" && !snajpagentStoreProgram(decl.Reader, "snajpagent") {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	return decl, nil
}

func checkPortalServingSelection(profilePath string, profile communicationProfileIdentity, runtime, unitLink, unit string) error {
	selected, err := filepath.EvalSymlinks(profilePath)
	current, profileErr := readCommunicationProfileIdentity(profilePath)
	link, linkErr := os.Readlink(unitLink)
	if err != nil || profileErr != nil || current != profile || selected != runtime || linkErr != nil || link != unit {
		return errPortalServingSelection
	}
	return nil
}
