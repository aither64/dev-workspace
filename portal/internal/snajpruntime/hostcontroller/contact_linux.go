//go:build linux

package hostcontroller

import (
	"context"
	"fmt"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func (c *Controller) ExchangeContact(ctx context.Context, fresh HostObservation, ready supervisor.Observation, uid uint32,
	request supervisor.ContactRequest, fds ...int,
) (supervisor.ContactReply, error) {
	data, err := request.Encode()
	offer := request.Operation == supervisor.ContactOffer
	if err != nil || request.Lead.Supervisor != ready.WorkerHost() || offer && len(fds) != 2 || !offer && len(fds) != 0 {
		return supervisor.ContactReply{}, ErrIdentity
	}
	body, err := c.exchangeVerifiedSupervisor(ctx, fresh, ready, uid, data, supervisor.WorkerWireLaunchWait, false, true, fds...)
	if err != nil {
		return supervisor.ContactReply{}, err
	}
	reply, err := supervisor.DecodeContactReply(body, request)
	if err != nil {
		return supervisor.ContactReply{}, fmt.Errorf("%w: %w", ErrWorkerUnknown, err)
	}
	return reply, nil
}
