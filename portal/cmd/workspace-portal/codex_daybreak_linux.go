//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

var errPairedCodexDaybreak = errors.New("Daybreak Blue requires the active viewer and Codex subscription")

// Ruby holds the transition, provider and destination admission locks. The
// installed viewer's connection proves the serving endpoint for this projection.
func bindPairedCodexDaybreak(ctx context.Context, options serveOptions) (string, func(context.Context) error, error) {
	if !canonicalAbsolutePath(options.unixSocket) || !canonicalAbsolutePath(options.hostProfile) ||
		!canonicalAbsolutePath(options.servingLinksHome) {
		return "", nil, errPairedCodexDaybreak
	}
	options.pairedCommand = true
	selection, err := openFreshPortalServingSelection(options)
	if err != nil || selection.declaredPrimary == "" {
		return "", nil, errPairedCodexDaybreak
	}
	allow := pairedCodexDaybreakPeerPolicy(selection, options.workspaceName)
	if allow == nil {
		return "", nil, errPairedCodexDaybreak
	}
	observePeer := func(ctx context.Context) (operatorPeer, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", options.unixSocket)
		if err != nil {
			return operatorPeer{}, errPairedCodexDaybreak
		}
		defer conn.Close()
		peer, verify := operatorConnectionPeerProof(conn, allow)
		if verify == nil || ctx.Err() != nil {
			return operatorPeer{}, errPairedCodexDaybreak
		}
		return peer, nil
	}
	original, err := observePeer(ctx)
	if err != nil {
		return "", nil, err
	}
	// Reopen the current socket. A saved connection could still name a viewer
	// that has been replaced at this path, since successive viewers share links.
	verify := func(ctx context.Context) error {
		peer, err := observePeer(ctx)
		if err != nil || peer != original {
			return errPairedCodexDaybreak
		}
		return nil
	}
	return filepath.Dir(filepath.Dir(selection.executable)), verify, nil
}

func pairedCodexDaybreakPeerPolicy(selection *portalServingSelection, workspace string) func(operatorPeer) bool {
	allow := portalOperatorPolicy(selection.executable, selection.executable, "", uint32(os.Geteuid()))
	if allow == nil {
		return nil
	}
	return func(peer operatorPeer) bool {
		if !installedPortalGroup(peer.cgroup, workspace) || !allow(peer) {
			return false
		}
		// Different marker-bearing store roots may share an executable inode.
		executable, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", peer.Pid))
		return err == nil && executable == selection.executable && selection.check() == nil
	}
}
