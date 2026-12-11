//go:build linux

package hostcontroller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ErrWorkerUnknown reports a lost effect exchange after sending request bytes.
// Keep the admitted request and inspect its exact receipt independently.
var ErrWorkerUnknown = errors.New("snajpagent worker operation outcome is unknown")

// StageWorker publishes one immutable request for an already admitted lead.
// The caller owns authorization and prepares the private member directories
// and config. StageWorker does not contact the supervisor.
func (c *Controller) StageWorker(ready supervisor.Observation, request supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	_, ref, err := c.descriptorBytes(ready.Descriptor)
	if err != nil {
		return supervisor.WorkerRequestRef{}, err
	}
	if ready.Digest != ref.Digest {
		return supervisor.WorkerRequestRef{}, ErrIdentity
	}
	return supervisor.StageWorker(filepath.Join(c.stateRoot, "instances", ref.InstanceID), ready, request)
}

// ExchangeWorker acts only on the explicit operation and staged request.
// Supply a fresh exact host inspection and a verified readiness observation
// for the same scope. The kernel peer is checked again on this connection
// before any request bytes are sent. There is no implicit retry.
func (c *Controller) ExchangeWorker(ctx context.Context, fresh HostObservation, ready supervisor.Observation,
	workspaceUID uint32, operation supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	request := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion, Operation: operation,
		Host: ready.WorkerHost(), Worker: ref}
	data, err := request.Encode()
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	wait := supervisorObserveWait
	if operation != supervisor.WorkerWireInspect {
		wait = supervisor.WorkerWireLaunchWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	path := filepath.Join(c.stateRoot, "instances", request.Host.InstanceID, "control.sock")
	conn, err := dialSupervisor(ctx, path, workspaceUID)
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	peer, err := supervisorPeer(conn)
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	if workspaceUID == 0 || peer.UID != workspaceUID || peer.PID != fresh.MainPID || peer.PID <= 0 {
		return supervisor.WorkerWireReply{}, ErrIdentity
	}
	peer.PIDStart, err = readPeerBirth(peer.PID)
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	if err := c.VerifyReady(ready.Descriptor, fresh, ready, peer, workspaceUID); err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	if err := ctx.Err(); err != nil {
		return supervisor.WorkerWireReply{}, err
	}

	n, err := conn.Write(data)
	lost := func(err error) (supervisor.WorkerWireReply, error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if n != 0 && operation != supervisor.WorkerWireInspect {
			err = fmt.Errorf("%w: %w", ErrWorkerUnknown, err)
		}
		return supervisor.WorkerWireReply{}, err
	}
	if err != nil {
		return lost(err)
	}
	if n != len(data) {
		return lost(io.ErrShortWrite)
	}
	if err := conn.CloseWrite(); err != nil {
		return lost(err)
	}
	body, err := io.ReadAll(io.LimitReader(conn, supervisor.WorkerWireLimit+1))
	if err != nil {
		return lost(err)
	}
	reply, err := supervisor.DecodeWorkerReply(body, request)
	if err != nil {
		return lost(err)
	}
	return reply, nil
}
