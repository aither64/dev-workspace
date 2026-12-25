//go:build linux

package main

import (
	"context"
	"os"
	"path/filepath"
)

// An older profile cannot forward task calls. Keep both selections stable
// through the call and accept only the viewer actually serving this socket.
func (b teamMCPBinding) lockPairedTasks(ctx context.Context) (func(), error) {
	transition, err := b.lockTransition(ctx)
	if err != nil {
		return nil, err
	}
	lock := filepath.Join(b.stateRoot, "portal-serving", b.pairedTasks+".lock")
	release, err := lockPairedWriterIntake(lock, func() error {
		runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
		profile, err := filepath.EvalSymlinks(b.hostProfile)
		if err != nil || !canonicalAbsolutePath(runtimeDir) {
			return errPortalServingSelection
		}
		options := serveOptions{workspaceName: b.pairedTasks, workspace: b.workspace,
			packageRoot: profile, hostProfile: b.hostProfile, pairedCommand: true}
		selection, err := openFreshPortalServingSelection(options)
		if err != nil || !selection.hasSeparatePrimary() {
			return errPortalServingSelection
		}
		socket := filepath.Join(runtimeDir, "dev-workspaces", b.pairedTasks, "portal.sock")
		conn, err := dialSelectedPortal(ctx, socket, b.pairedTasks, selection)
		if err != nil {
			return err
		}
		return conn.Close()
	})
	if err != nil {
		transition.Close()
		return nil, err
	}
	return func() { release(); transition.Close() }, nil
}
