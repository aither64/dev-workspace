package teamruntime

import (
	"slices"
	"sync"
)

const (
	rosterCacheEntries = 8
	rosterCacheBytes   = 1 << 20
	rosterCacheMembers = 128
)

// Cache only decoding of exact bytes. Load still reads the file and validates
// the caller's current identity on every call; no route or admission is cached.
// Bound both wire bytes and decoded slice sizes, including permissive legacy
// fork snapshots. Larger valid rosters remain readable without being retained.
var decodedRosters rosterDecodeCache

type rosterDecodeCache struct {
	mu      sync.Mutex
	entries map[string]Roster
	order   []string
	bytes   int
}

func detachedRoster(value Roster) Roster {
	value.Members = slices.Clone(value.Members)
	for i := range value.Members {
		if at := value.Members[i].RemovedAt; at != nil {
			copy := *at
			value.Members[i].RemovedAt = &copy
		}
	}
	if value.ForkSource != nil {
		copy := *value.ForkSource
		copy.Members = slices.Clone(copy.Members)
		value.ForkSource = &copy
	}
	return value
}

func (cache *rosterDecodeCache) get(data []byte) (Roster, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	value, ok := cache.entries[string(data)]
	if !ok {
		return Roster{}, false
	}
	return detachedRoster(value), true
}

// Called only after successful decoding and validation. The retained value must
// not alias either a cold Load result or a mutable Update input.
func (cache *rosterDecodeCache) put(data []byte, value Roster) {
	members := len(value.Members)
	if value.ForkSource != nil {
		members += len(value.ForkSource.Members)
	}
	if len(data) > maxRosterBytes || members > rosterCacheMembers {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if _, ok := cache.entries[string(data)]; ok {
		return
	}
	if cache.entries == nil {
		cache.entries = make(map[string]Roster)
	}
	for len(cache.order) >= rosterCacheEntries || cache.bytes+len(data) > rosterCacheBytes {
		oldest := cache.order[0]
		delete(cache.entries, oldest)
		cache.order[0] = ""
		cache.order = cache.order[1:]
		cache.bytes -= len(oldest)
	}
	key := string(data)
	cache.entries[key] = detachedRoster(value)
	cache.order = append(cache.order, key)
	cache.bytes += len(key)
}
