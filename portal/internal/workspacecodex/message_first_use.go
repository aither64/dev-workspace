package workspacecodex

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"github.com/aither64/codex-web/codex"
	"github.com/google/uuid"
)

// Match the ordinary browser dispatch FIFO. Offers are disposable and grant no
// permission. Only one unused batch per lead or member survives replacement.
const messageFirstUseBatchSize = 20

type messageFirstUseOffers struct {
	mu      sync.Mutex
	batches map[[2]string][]string
	ids     map[string]*messageFirstUse
}

type messageFirstUse struct {
	scope      MessageDiscoveryScope
	generation uint64
	lineage    *bindingReceiptLineage
	held       bool
	entered    bool
}

type messageFirstUseKey struct{}

func (c *Client) OfferMessageFirstUse(ctx context.Context, scope MessageDiscoveryScope) ([]string, error) {
	generation, _ := c.ObserverGeneration()
	if generation == 0 {
		return nil, &codex.TransportError{Err: errors.New("message first use requires a ready connection")}
	}
	lineage, err := c.bindingReceiptTargets(scope.Thread)
	if err != nil {
		return nil, err
	}
	ids := make([]string, messageFirstUseBatchSize)
	for i := range ids {
		id, err := uuid.NewRandom()
		if err != nil {
			return nil, err
		}
		ids[i] = id.String()
	}
	state := &c.messageFirstUse
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if current, _ := c.ObserverGeneration(); current != generation {
		return nil, &codex.TransportError{Err: errors.New("message first use connection changed")}
	}
	if state.ids == nil {
		state.ids = make(map[string]*messageFirstUse)
		state.batches = make(map[[2]string][]string)
	}
	for _, id := range ids {
		if state.ids[id] != nil {
			return nil, errors.New("message first use ID is already allocated")
		}
	}
	key := [2]string{scope.Slug, scope.Member}
	for _, id := range state.batches[key] {
		if offer := state.ids[id]; offer != nil && !offer.held {
			delete(state.ids, id)
		}
	}
	for _, id := range ids {
		state.ids[id] = &messageFirstUse{scope: scope, generation: generation, lineage: lineage}
	}
	state.batches[key] = ids
	return ids, nil
}

// TakeMessageFirstUse is called with the current worker and recipient held.
// Attachments and native submission both remain under that same custody.
func (c *Client) TakeMessageFirstUse(scope MessageDiscoveryScope, id string) (func(context.Context) context.Context, func()) {
	state := &c.messageFirstUse
	state.mu.Lock()
	offer := state.ids[id]
	state.mu.Unlock()
	if offer == nil {
		return nil, nil
	}
	lineage, err := c.bindingReceiptTargets(scope.Thread)
	state.mu.Lock()
	if state.ids[id] != offer || offer.held {
		state.mu.Unlock()
		return nil, nil
	}
	if err != nil || scope != offer.scope || !c.sameMessageFirstUse(offer, scope.Thread, lineage) {
		delete(state.ids, id)
		state.mu.Unlock()
		return nil, nil
	}
	offer.held = true
	state.mu.Unlock()
	return func(ctx context.Context) context.Context {
			return context.WithValue(ctx, messageFirstUseKey{}, offer)
		}, func() {
			state.mu.Lock()
			defer state.mu.Unlock()
			if state.ids[id] == offer {
				delete(state.ids, id)
			}
		}
}

// An alternate use of an offered ID removes its proof before any durable
// effects. An in-flight first use keeps the ID until its caller releases it.
func (c *Client) enterMessageID(id string, first *messageFirstUse) error {
	state := &c.messageFirstUse
	state.mu.Lock()
	defer state.mu.Unlock()
	offer := state.ids[id]
	if offer == nil && first == nil {
		return nil
	}
	if offer != nil && !offer.held && first == nil {
		delete(state.ids, id)
		return nil
	}
	if offer != nil && offer.held && !offer.entered && first == offer {
		offer.entered = true
		return nil
	}
	return &codex.UnknownSendOutcomeError{Err: errors.New("message first use is no longer available")}
}

func (c *Client) sameMessageFirstUse(offer *messageFirstUse, thread string, lineage *bindingReceiptLineage) bool {
	generation, _ := c.ObserverGeneration()
	return generation == offer.generation && thread == offer.scope.Thread && reflect.DeepEqual(lineage, offer.lineage)
}

func (c *Client) PrepareSend(thread, text, id, action string, steered bool) error {
	return c.PrepareSendWithOptions(thread, text, id, action, steered, codex.TurnOptions{})
}

func (c *Client) PrepareSendWithOptions(thread, text, id, action string, steered bool, options codex.TurnOptions) error {
	if err := c.enterMessageID(id, nil); err != nil {
		return err
	}
	return c.Client.PrepareSendWithOptions(thread, text, id, action, steered, options)
}

func (c *Client) AcknowledgeSends(ctx context.Context, thread string, values []codex.SendAcknowledgement) ([]string, error) {
	for _, value := range values {
		if err := c.enterMessageID(value.ClientUserMessageID, nil); err != nil {
			return nil, err
		}
	}
	return c.Client.AcknowledgeSends(ctx, thread, values)
}
