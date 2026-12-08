package codexproviders

import (
	"bytes"
	"io"
	"maps"
	"slices"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func readProviderBytes(reader io.Reader, sizeHint, max int64) ([]byte, error) {
	if sizeHint < 0 || sizeHint > max {
		sizeHint = 0
	}
	buffer := bytes.NewBuffer(make([]byte, 0, int(sizeHint)+bytes.MinRead+1))
	_, err := buffer.ReadFrom(io.LimitReader(reader, max+1))
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

type bindingWirePair struct {
	certificate   *userstate.WireValidation
	value         State
	canonicalSize int
	bindingRoute  bool
	catalog       Catalog
}

// One immutable wire pair, never a resolved route or authority decision. Its
// owned input is at most 1 MiB; the decoded graph is additional retained memory.
// Replacements may remain transiently reachable by an in-flight clone.
var bindingWireSlot struct {
	sync.Mutex
	pair *bindingWirePair
}

func matchingBindingWire(data []byte) *bindingWirePair {
	bindingWireSlot.Lock()
	pair := bindingWireSlot.pair
	bindingWireSlot.Unlock()
	if pair == nil || !pair.certificate.Matches(data) {
		return nil
	}
	return pair
}

func publishBindingWire(data []byte, value State, canonicalSize int, catalog Catalog) {
	// This separate copy precedes returning the cold result or applying any
	// ReadState operation-control sidecar. The pair is never changed afterward.
	pair := &bindingWirePair{
		certificate: userstate.NewWireValidation(bindingStateLimit), value: cloneBindingWire(value),
		canonicalSize: canonicalSize,
		bindingRoute:  value.Schema >= 3 || value.Operation != nil && IsForkStrategy(value.Operation.Strategy),
		catalog:       catalog,
	}
	pair.catalog.Providers = slices.Clone(catalog.Providers)
	pair.certificate.Publish(data)
	bindingWireSlot.Lock()
	bindingWireSlot.pair = pair
	bindingWireSlot.Unlock()
}

func (pair *bindingWirePair) matchesCatalog(catalog Catalog) bool {
	return pair.catalog.Schema == catalog.Schema && pair.catalog.InitialProvider == catalog.InitialProvider &&
		pair.catalog.Digest == catalog.Digest && slices.Equal(pair.catalog.Providers, catalog.Providers)
}

func cloneBindingKey(value *BindingKey) *BindingKey {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneAutomaticGuard(value *AutomaticGuard) *AutomaticGuard {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func cloneBindingWire(value State) State {
	copy := value
	copy.Sessions = maps.Clone(value.Sessions)
	copy.Workers = maps.Clone(value.Workers)
	copy.Receipts = maps.Clone(value.Receipts)
	for key, receipt := range copy.Receipts {
		receipt.Worker = cloneBindingKey(receipt.Worker)
		receipt.Automatic = cloneAutomaticGuard(receipt.Automatic)
		copy.Receipts[key] = receipt
	}
	copy.Bindings = maps.Clone(value.Bindings)
	for key, binding := range copy.Bindings {
		binding.Conversations = maps.Clone(binding.Conversations)
		copy.Bindings[key] = binding
	}
	if value.Operation != nil {
		operation := *value.Operation
		operation.Blockers = slices.Clone(operation.Blockers)
		operation.Sessions = slices.Clone(operation.Sessions)
		operation.Roots = maps.Clone(operation.Roots)
		operation.Worker = cloneBindingKey(operation.Worker)
		operation.Automatic = cloneAutomaticGuard(operation.Automatic)
		copy.Operation = &operation
	}
	return copy
}
