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
	profile, err := readCommunicationProfileIdentity(options.hostProfile)
	if err != nil {
		return nil, errPortalServingSelection
	}
	home, err := os.UserHomeDir()
	if err != nil || !canonicalAbsolutePath(home) {
		return nil, errPortalServingSelection
	}
	name := "workspace-portal@" + decl.WorkspaceName + ".service"
	unitLink := filepath.Join(home, ".config/systemd/user", name)
	unit := filepath.Join(root, "share/dev-workspace/portal-serving", name)
	check := func() error {
		return checkPortalServingSelection(options.hostProfile, profile, decl.RuntimeRoot, unitLink, unit)
	}
	if err := check(); err != nil {
		return nil, err
	}
	writer, err := snajpagentReadNative(decl.RuntimeRoot)
	if err != nil {
		return nil, errPortalServingSelection
	}
	if decl.Reader != "" {
		// The package declaration owns reader selection. The original owner
		// executable remains part of the journal pin even when this differs.
		info, err := os.Lstat(decl.Reader)
		actual, resolveErr := filepath.EvalSymlinks(decl.Reader)
		if err != nil || resolveErr != nil || actual != decl.Reader || decl.Reader == writer {
			return nil, errPortalServingSelection
		}
		stat, owned := info.Sys().(*syscall.Stat_t)
		if !owned || stat.Uid != 0 || !info.Mode().IsRegular() ||
			info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0222 != 0 {
			return nil, errPortalServingSelection
		}
	}
	return &portalServingSelection{executable: executable, reader: decl.Reader, writer: writer, check: check}, nil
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
