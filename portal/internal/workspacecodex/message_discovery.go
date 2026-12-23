package workspacecodex

import (
	"context"
	"errors"
	"reflect"
	"time"
)

type messageIdentityAdvancer interface {
	AdvanceMessageIdentityIndex(context.Context, string) (bool, error)
}

// SupportsMessageDiscovery is false when the serving binary is paired with an
// older SDK. The browser then keeps its existing dispatch path.
func (c *Client) SupportsMessageDiscovery() bool {
	_, ok := any(c.Client).(messageIdentityAdvancer)
	return c.Client != nil && ok
}

// AdvanceConversationMessageIndex warms only disposable evidence on this
// serving client. The caller budgets for a separate, final scope check.
func (c *Client) AdvanceConversationMessageIndex(ctx context.Context, thread string) (bool, error) {
	step, ok := any(c.Client).(messageIdentityAdvancer)
	deadline, bounded := ctx.Deadline()
	if c.Client == nil || !ok || !bounded {
		return false, errors.New("message discovery is unavailable")
	}
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return false, err
	}
	targets := []string{thread}
	if lineage != nil {
		if len(lineage.Targets) == 0 {
			return false, errors.New("message discovery lineage is unavailable")
		}
		targets = targets[:0]
		for _, target := range lineage.Targets {
			targets = append(targets, target.ThreadID)
		}
	}
	advanced, complete := false, true
	var longest time.Duration
pages:
	for _, target := range targets {
		for {
			if advanced && time.Until(deadline) <= longest {
				complete = false
				break pages
			}
			started := time.Now()
			done, err := step.AdvanceMessageIdentityIndex(ctx, target)
			if err != nil {
				return false, err
			}
			longest = max(longest, time.Since(started))
			if done {
				break
			}
			advanced = true
		}
	}
	current, err := c.bindingReceiptTargets(thread)
	if err != nil || !reflect.DeepEqual(lineage, current) {
		return false, errors.Join(errors.New("message discovery lineage changed"), err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return complete, nil
}
