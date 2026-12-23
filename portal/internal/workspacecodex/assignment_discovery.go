package workspacecodex

import (
	"context"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
)

type assignmentDiscoveryKey struct{}

type assignmentDiscovery struct {
	client                   *Client
	thread, text, id, action string
}

// PreflightAssignment warms the CLI client's native identity index after
// locked options lookup finds no owner. The walk opens no submission store.
// The returned function checks lineage under the reacquired locks and enables
// ordinary indexed discovery for an unbound assignment. Saved pages carry no
// absence proof, receipt or submission authority.
func (c *Client) PreflightAssignment(ctx context.Context, thread, text, id, action string, expected *codexproviders.ResolvedBinding) (func(context.Context) (context.Context, error), error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return nil, err
	}
	if (lineage == nil) != (expected == nil) || lineage != nil && lineage.Current != *expected {
		return nil, errors.New("assignment binding changed before history preflight")
	}
	if lineage == nil {
		if _, _, err := c.Client.FindMessageIdentityResumable(ctx, thread, id, text); err != nil {
			return nil, err
		}
	} else if _, err := c.bindingNativeSendPresent(ctx, lineage, text, id); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return func(locked context.Context) (context.Context, error) {
		current, err := c.bindingReceiptTargets(thread)
		if err != nil {
			return locked, err
		}
		if !reflect.DeepEqual(current, lineage) {
			return locked, errors.New("assignment receipt lineage changed during history preflight")
		}
		if lineage == nil {
			hint := assignmentDiscovery{c, thread, text, id, action}
			locked = context.WithValue(locked, assignmentDiscoveryKey{}, hint)
		}
		return locked, locked.Err()
	}, nil
}
