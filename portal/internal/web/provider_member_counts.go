package web

import (
	"sort"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const providerMemberCountsCacheLimit = 64

type providerMemberCountsCacheKey struct {
	workspace string
	slug      string
}

type providerMemberCountsCacheEntry struct {
	counts      teamruntime.ProviderMemberCounts
	identity    string
	root        string
	packageRoot string
	providerIDs []string
	observedAt  time.Time
}

type providerMemberCountsCacheSlot struct {
	token uint64
	order uint64
	entry *providerMemberCountsCacheEntry
}

type providerMemberCountsCache struct {
	mu        sync.Mutex
	slots     map[providerMemberCountsCacheKey]*providerMemberCountsCacheSlot
	nextToken uint64
	nextOrder uint64
}

func providerMemberCountsProviderIDs(providers []codexproviders.PublicProvider) ([]string, bool) {
	ids := make([]string, 0, len(providers))
	seen := make(map[string]bool, len(providers))
	for _, provider := range providers {
		if provider.ID == "" || seen[provider.ID] {
			return nil, false
		}
		seen[provider.ID] = true
		ids = append(ids, provider.ID)
	}
	sort.Strings(ids)
	return ids, len(ids) > 0
}

func cloneProviderMemberCounts(value teamruntime.ProviderMemberCounts) teamruntime.ProviderMemberCounts {
	result := value
	result.Counts = make(map[string]int, len(value.Counts))
	for provider, count := range value.Counts {
		result.Counts[provider] = count
	}
	return result
}

func cloneProviderMemberCountsCacheEntry(value providerMemberCountsCacheEntry) providerMemberCountsCacheEntry {
	value.counts = cloneProviderMemberCounts(value.counts)
	value.providerIDs = append([]string(nil), value.providerIDs...)
	return value
}

func (c *providerMemberCountsCache) touch(slot *providerMemberCountsCacheSlot) {
	c.nextOrder++
	slot.order = c.nextOrder
}

func (c *providerMemberCountsCache) ensure(key providerMemberCountsCacheKey) *providerMemberCountsCacheSlot {
	if c.slots == nil {
		c.slots = make(map[providerMemberCountsCacheKey]*providerMemberCountsCacheSlot)
	}
	if slot := c.slots[key]; slot != nil {
		c.touch(slot)
		return slot
	}
	if len(c.slots) >= providerMemberCountsCacheLimit {
		var oldest providerMemberCountsCacheKey
		var oldestOrder uint64
		first := true
		for candidate, slot := range c.slots {
			if first || slot.order < oldestOrder || slot.order == oldestOrder && (candidate.workspace < oldest.workspace || candidate.workspace == oldest.workspace && candidate.slug < oldest.slug) {
				oldest, oldestOrder, first = candidate, slot.order, false
			}
		}
		delete(c.slots, oldest)
	}
	slot := &providerMemberCountsCacheSlot{}
	c.slots[key] = slot
	c.touch(slot)
	return slot
}

func (c *providerMemberCountsCache) lookup(key providerMemberCountsCacheKey) (providerMemberCountsCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := c.slots[key]
	if slot == nil || slot.entry == nil {
		return providerMemberCountsCacheEntry{}, false
	}
	c.touch(slot)
	return cloneProviderMemberCountsCacheEntry(*slot.entry), true
}

func (c *providerMemberCountsCache) begin(key providerMemberCountsCacheKey) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := c.ensure(key)
	c.nextToken++
	slot.token, slot.entry = c.nextToken, nil
	return slot.token
}

func (c *providerMemberCountsCache) invalidate(key providerMemberCountsCacheKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := c.ensure(key)
	c.nextToken++
	slot.token, slot.entry = c.nextToken, nil
}

func (c *providerMemberCountsCache) publish(key providerMemberCountsCacheKey, token uint64, entry providerMemberCountsCacheEntry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := c.slots[key]
	if slot == nil || slot.token != token {
		return false
	}
	copy := cloneProviderMemberCountsCacheEntry(entry)
	slot.entry = &copy
	c.touch(slot)
	return true
}

func (c *providerMemberCountsCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.slots)
}
