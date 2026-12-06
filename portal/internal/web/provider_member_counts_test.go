package web

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func providerMemberCountsCacheTestEntry(count int) providerMemberCountsCacheEntry {
	return providerMemberCountsCacheEntry{
		counts: teamruntime.ProviderMemberCounts{
			Counts: map[string]int{"openai": count}, RosterRevision: 7, BindingRevision: 9, Incarnation: "incarnation",
		},
		identity: "identity", root: "root", packageRoot: "package", providerIDs: []string{"openai"}, observedAt: time.Unix(1, 0),
	}
}

func TestProviderMemberCountsCacheDetachesAndRejectsStalePublication(t *testing.T) {
	var cache providerMemberCountsCache
	key := providerMemberCountsCacheKey{workspace: "workspace", slug: "session"}
	entry := providerMemberCountsCacheTestEntry(3)
	token := cache.begin(key)
	if !cache.publish(key, token, entry) {
		t.Fatal("current cache publication was rejected")
	}
	entry.counts.Counts["openai"] = 99
	entry.providerIDs[0] = "changed"
	first, ok := cache.lookup(key)
	if !ok || first.counts.Counts["openai"] != 3 || first.providerIDs[0] != "openai" {
		t.Fatalf("published aggregate aliases its caller: %#v", first)
	}
	first.counts.Counts["openai"] = 88
	first.providerIDs[0] = "changed"
	second, ok := cache.lookup(key)
	if !ok || second.counts.Counts["openai"] != 3 || second.providerIDs[0] != "openai" {
		t.Fatalf("returned aggregate aliases its cache: %#v", second)
	}
	stale := cache.begin(key)
	current := cache.begin(key)
	if cache.publish(key, stale, providerMemberCountsCacheTestEntry(4)) || !cache.publish(key, current, providerMemberCountsCacheTestEntry(5)) {
		t.Fatal("cache accepted stale publication or rejected its current publication")
	}
	cache.invalidate(key)
	if _, ok := cache.lookup(key); ok || cache.publish(key, current, providerMemberCountsCacheTestEntry(6)) {
		t.Fatal("invalidation retained or revived a stale aggregate")
	}
}

func TestProviderMemberCountsCacheIsBoundedAndConcurrent(t *testing.T) {
	var cache providerMemberCountsCache
	for i := 0; i < providerMemberCountsCacheLimit+8; i++ {
		key := providerMemberCountsCacheKey{workspace: "workspace", slug: fmt.Sprintf("session-%03d", i)}
		token := cache.begin(key)
		if !cache.publish(key, token, providerMemberCountsCacheTestEntry(i)) {
			t.Fatal("bounded cache rejected a current publication")
		}
	}
	if size := cache.size(); size != providerMemberCountsCacheLimit {
		t.Fatalf("bounded cache size = %d", size)
	}
	if _, ok := cache.lookup(providerMemberCountsCacheKey{workspace: "workspace", slug: "session-000"}); ok {
		t.Fatal("bounded cache retained its oldest entry")
	}
	key := providerMemberCountsCacheKey{workspace: "workspace", slug: "concurrent"}
	var workers sync.WaitGroup
	for i := 0; i < 32; i++ {
		workers.Add(1)
		go func(value int) {
			defer workers.Done()
			token := cache.begin(key)
			cache.publish(key, token, providerMemberCountsCacheTestEntry(value))
		}(i)
	}
	workers.Wait()
	if result, ok := cache.lookup(key); !ok || result.counts.Counts["openai"] < 0 || result.counts.Counts["openai"] >= 32 {
		t.Fatalf("concurrent cache publication left no detached current entry: %#v %t", result, ok)
	}
}
