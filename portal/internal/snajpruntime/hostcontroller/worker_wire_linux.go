//go:build linux

package hostcontroller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

// ErrWorkerUnknown reports a lost effect exchange after sending request bytes.
// Keep the admitted request and inspect its exact receipt independently.
var ErrWorkerUnknown = errors.New("snajpagent worker operation outcome is unknown")

// StageWorker publishes one immutable request for an already admitted lead.
// The caller owns authorization and prepares the private member directories
// and config. StageWorker does not contact the supervisor.
func (c *Controller) StageWorker(ready supervisor.Observation, request supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	instance, err := c.workerInstance(ready)
	if err != nil {
		return supervisor.WorkerRequestRef{}, err
	}
	return supervisor.StageWorker(instance, ready, request)
}

// StageMember uses the exact verified instance for an already admitted Add.
// The higher-level caller freezes the role, request and config before staging.
func (c *Controller) StageMember(ready supervisor.Observation, request supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error) {
	instance, err := c.workerInstance(ready)
	if err != nil {
		return supervisor.WorkerRequestRef{}, err
	}
	return supervisor.StageMember(instance, ready, request)
}

func (c *Controller) workerInstance(ready supervisor.Observation) (string, error) {
	_, ref, err := c.descriptorBytes(ready.Descriptor)
	if err != nil {
		return "", err
	}
	if ready.Digest != ref.Digest {
		return "", ErrIdentity
	}
	return filepath.Join(c.stateRoot, "instances", ref.InstanceID), nil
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
	return c.exchangeWorker(ctx, fresh, ready, workspaceUID, request)
}

// ExchangeMember requires package compatibility and durable issuance. The
// caller passes the archived owner when using Resume or inspecting its stage.
// Inspect recovers only that invocation and never issues a launch.
func (c *Controller) ExchangeMember(ctx context.Context, fresh HostObservation, ready supervisor.Observation,
	workspaceUID uint32, operation supervisor.WorkerOperation, ref supervisor.WorkerRequestRef, previous ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	request := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion, Operation: operation,
		Host: ready.WorkerHost(), Worker: ref}
	return c.exchangeWorker(ctx, fresh, ready, workspaceUID, request, previous...)
}

func (c *Controller) exchangeWorker(ctx context.Context, fresh HostObservation, ready supervisor.Observation,
	workspaceUID uint32, request supervisor.WorkerWireRequest, previous ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	data, err := request.Encode(previous...)
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	wait := supervisorObserveWait
	if request.Operation != supervisor.WorkerWireInspect {
		wait = supervisor.WorkerWireLaunchWait
	}
	body, err := c.exchangeVerifiedSupervisor(ctx, fresh, ready, workspaceUID, data, wait,
		request.Version == supervisor.WorkerWireVersion && request.Operation == supervisor.WorkerWireStart,
		request.Operation != supervisor.WorkerWireInspect)
	if err != nil {
		return supervisor.WorkerWireReply{}, err
	}
	reply, err := supervisor.DecodeWorkerReply(body, request, previous...)
	if err != nil && request.Operation != supervisor.WorkerWireInspect {
		return supervisor.WorkerWireReply{}, fmt.Errorf("%w: %w", ErrWorkerUnknown, err)
	}
	return reply, err
}

func (c *Controller) ExchangeIRC(ctx context.Context, fresh HostObservation, ready supervisor.Observation, uid uint32,
	request supervisor.IRCWireRequest,
) (supervisor.IRCWireReply, error) {
	data, err := request.Encode()
	if err != nil || request.Host != ready.WorkerHost() {
		return supervisor.IRCWireReply{}, ErrIdentity
	}
	effect := request.Operation != supervisor.IRCRoomStatus && request.Operation != supervisor.IRCRoomOperator
	_, wait := request.RoomTimeouts(ready.Descriptor)
	body, err := c.exchangeVerifiedSupervisor(ctx, fresh, ready, uid, data, wait, false, effect)
	if err != nil {
		return supervisor.IRCWireReply{}, err
	}
	reply, err := supervisor.DecodeIRCReply(body, request)
	if err != nil && effect {
		return supervisor.IRCWireReply{}, fmt.Errorf("%w: %w", ErrWorkerUnknown, err)
	}
	return reply, err
}

// BeginMemberOfferStatus sends the selected Activity's sole optional Status
// frame and transfers the connection to finish only after a complete write.
// Awaiting finish does not grant another exchange. The serving lifetime and
// original wire deadline own cleanup after the request stops waiting.
func (c *Controller) BeginMemberOfferStatus(ctx, serving context.Context, fresh HostObservation, ready supervisor.Observation,
	uid uint32, request supervisor.IRCWireRequest,
) (finish func() (supervisor.IRCWireReply, error), err error) {
	if request.Version != 2 || request.Operation != supervisor.IRCRoomStatus || request.Host != ready.WorkerHost() {
		return nil, ErrIdentity
	}
	data, err := request.Encode()
	if err != nil {
		return nil, err
	}
	_, wait := request.RoomTimeouts(ready.Descriptor)
	end := time.Now().Add(wait)
	wire, cancelWire := context.WithDeadline(serving, end)
	admit, cancelAdmission := context.WithDeadline(ctx, end)
	defer cancelAdmission()
	stopAdmission := context.AfterFunc(wire, cancelAdmission)
	defer stopAdmission()
	if err := wire.Err(); err != nil {
		cancelWire()
		return nil, err
	}
	path := filepath.Join(c.stateRoot, "instances", ready.Descriptor.InstanceID, "control.sock")
	conn, err := dialSupervisor(admit, path, uid)
	if err != nil {
		cancelWire()
		return nil, err
	}
	stopClose := context.AfterFunc(wire, func() { _ = conn.Close() })
	cleanup := func() {
		stopClose()
		_ = conn.Close()
		cancelWire()
	}
	defer func() {
		if finish == nil {
			cleanup()
		}
	}()
	writeDeadline, _ := admit.Deadline()
	if err := conn.SetWriteDeadline(writeDeadline); err != nil {
		return nil, err
	}
	if err := conn.SetReadDeadline(end); err != nil {
		return nil, err
	}
	// A canceled write may still have sent the entire frame. Leave its read
	// half open so the caller can keep the exclusion until the same reply.
	stopWrite := context.AfterFunc(admit, func() { _ = conn.SetWriteDeadline(time.Now()) })
	defer stopWrite()
	if err := c.verifySupervisorConnection(conn, fresh, ready, uid); err != nil {
		return nil, err
	}
	if err := admit.Err(); err != nil {
		return nil, err
	}
	if err := wire.Err(); err != nil {
		return nil, err
	}
	n, writeErr := conn.Write(data)
	if n != len(data) {
		if err := admit.Err(); err != nil {
			return nil, err
		}
		return nil, errors.Join(io.ErrShortWrite, writeErr)
	}
	return func() (supervisor.IRCWireReply, error) {
		defer cleanup()
		closeErr := conn.CloseWrite()
		body, readErr := io.ReadAll(io.LimitReader(conn, supervisor.WorkerWireLimit+1))
		if err := errors.Join(wire.Err(), writeErr, closeErr, readErr); err != nil {
			return supervisor.IRCWireReply{}, err
		}
		return supervisor.DecodeIRCReply(body, request)
	}, nil
}

func (c *Controller) verifySupervisorConnection(conn *net.UnixConn, fresh HostObservation, ready supervisor.Observation, workspaceUID uint32) error {
	peer, err := supervisorPeer(conn)
	if err != nil {
		return err
	}
	if workspaceUID == 0 || peer.UID != workspaceUID || peer.PID != fresh.MainPID || peer.PID <= 0 {
		return ErrIdentity
	}
	peer.PIDStart, err = readPeerBirth(peer.PID)
	if err != nil {
		return err
	}
	if err := c.VerifyReady(ready.Descriptor, fresh, ready, peer, workspaceUID); err != nil {
		return err
	}
	return nil
}

func (c *Controller) exchangeVerifiedSupervisor(ctx context.Context, fresh HostObservation, ready supervisor.Observation,
	workspaceUID uint32, data []byte, wait time.Duration, startAdmission, effect bool, fds ...int,
) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	path := filepath.Join(c.stateRoot, "instances", ready.Descriptor.InstanceID, "control.sock")
	conn, err := dialSupervisor(ctx, path, workspaceUID)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if err := c.verifySupervisorConnection(conn, fresh, ready, workspaceUID); err != nil {
		return nil, err
	}
	if startAdmission {
		if err := c.checkStartAdmission(ctx); err != nil {
			return nil, err
		}
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}

	var n int
	if len(fds) == 0 {
		n, err = conn.Write(data)
	} else {
		rights := unix.UnixRights(fds...)
		var written int
		n, written, err = conn.WriteMsgUnix(data, rights, nil)
		if err == nil && written != len(rights) {
			err = io.ErrShortWrite
		}
	}
	lost := func(err error) ([]byte, error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if n != 0 && effect {
			err = fmt.Errorf("%w: %w", ErrWorkerUnknown, err)
		}
		return nil, err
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
	if err := ctx.Err(); err != nil {
		return lost(err)
	}
	return body, nil
}
