package monitoroperation

import (
	"bytes"
	"sync"
)

// Every caller still reads current private file bytes. Only the pure decode is
// reused; discovery, observer pairing, native proof and admission remain fresh.
// Share this across short-lived Store instances created for individual requests.
var operationDecodes = operationDecodeCache{entries: make(map[operationDecodeKey]operationDecodeEntry)}

type operationDecodeKey struct{ path, workspace string }
type operationDecodeEntry struct {
	data []byte
	op   Operation
}
type operationDecodeCache struct {
	mu      sync.Mutex
	entries map[operationDecodeKey]operationDecodeEntry
	bytes   int
}

func (c *operationDecodeCache) read(store *Store, path string, data []byte) (Operation, error) {
	key := operationDecodeKey{path, store.workspace}
	c.mu.Lock()
	prior, ok := c.entries[key]
	c.mu.Unlock()
	if ok && bytes.Equal(prior.data, data) {
		return copyOperationSnapshot(prior.op), nil
	}
	op, err := store.decodeOperation(path, data)
	if err != nil {
		return op, err
	}
	entry := operationDecodeEntry{data: bytes.Clone(data), op: copyOperationSnapshot(op)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, exists := c.entries[key]; exists {
		c.bytes -= len(old.data)
		delete(c.entries, key)
	}
	// Bounded encoded input and record count also bound the decoded object graph.
	for other, old := range c.entries {
		if len(c.entries) < 1024 && c.bytes+len(data) <= 32*1024*1024 {
			break
		}
		c.bytes -= len(old.data)
		delete(c.entries, other)
	}
	c.entries[key] = entry
	c.bytes += len(data)
	return op, nil
}
