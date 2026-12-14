package teamruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func rosterCacheFixture(t testing.TB, count int) (*Store, []byte, Roster) {
	t.Helper()
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0).UTC()
	roster := Roster{Schema: schema, Workspace: store.workspace, Slug: "example", RootThreadID: "root", Revision: 1, CreatedAt: at, UpdatedAt: at,
		ForkSource: &ForkSourceSnapshot{Workspace: store.workspace, Slug: "source", RootThreadID: "source-root", Revision: 1, Digest: strings.Repeat("a", 64), Members: []ForkSourceMember{{Address: "implementer0", Thread: "source-member", State: "ready"}}}}
	for i := 0; i < count; i++ {
		roster.Members = append(roster.Members, Member{Address: fmt.Sprintf("implementer%d", i), Role: "implementer", Index: uint64(i), Thread: fmt.Sprintf("member-%d", i), State: "ready", AddedAt: at, RemovedAt: &at,
			Behavior: "implementer", Purpose: "implementation", Access: "workspace_write", Instructions: strings.Repeat("Keep current identity and validate changes.\n", 24)})
	}
	if err := roster.Validate(store.workspace, "example", "root"); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(roster)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path("example"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return store, data, roster
}

// A real warm file read must avoid most JSON decoding allocations. Keep a broad
// ratio against the unchanged cold parser, independent of host timing and CPU.
func TestRosterUnchangedReadAllocationBudget(t *testing.T) {
	for _, count := range []int{1, 64} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			store, data, _ := rosterCacheFixture(t, count)
			cold := testing.AllocsPerRun(10, func() {
				var value Roster
				if err := json.Unmarshal(data, &value); err != nil {
					t.Fatal(err)
				}
				if err := value.Validate(store.workspace, "example", "root"); err != nil {
					t.Fatal(err)
				}
			})
			warm := testing.AllocsPerRun(10, func() {
				if _, err := store.Load("example", "root"); err != nil {
					t.Fatal(err)
				}
			})
			t.Logf("members=%d cold=%.0f warm=%.0f allocations/read", count, cold, warm)
			if warm > cold*0.75 {
				t.Fatalf("warm read %.0f exceeds 75%% of cold decode %.0f", warm, cold)
			}
		})
	}
}

func TestRosterWarmReadIsDetachedAndFresh(t *testing.T) {
	store, data, want := rosterCacheFixture(t, 2)
	for pass := 0; pass < 2; pass++ { // Both cold publication and warm return are detached.
		value, err := store.Load("example", "root")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*value, want) {
			t.Fatal("cached roster was mutated")
		}
		value.Workspace = "changed"
		value.Members[0].Instructions = "changed"
		*value.Members[0].RemovedAt = time.Time{}
		value.ForkSource.Slug = "changed"
		value.ForkSource.Members[0].Thread = "changed"
	}
	if _, err := store.Load("example", "other-root"); err == nil {
		t.Fatal("cache hid changed caller root")
	}
	other := *store
	other.workspace += "-other"
	if _, err := other.Load("example", "root"); err == nil {
		t.Fatal("cache hid changed workspace")
	}
	if value, err := store.load("example", "", true); err != nil || value.RootThreadID != "root" {
		t.Fatal("discover-mode read failed", err)
	}
	info, err := os.Stat(store.path("example"))
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(data, []byte(`"member-0"`), []byte(`"member-x"`), 1)
	if err := os.WriteFile(store.path("example"), changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(store.path("example"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if value, err := store.Load("example", "root"); err != nil || value.Members[0].Thread != "member-x" {
		t.Fatal("same-size/mtime replacement hidden", err)
	}
	for _, invalid := range [][]byte{
		[]byte(`{`),
		bytes.Replace(data, []byte(`"revision":1`), []byte(`"revision":0`), 1),
		bytes.Replace(data, []byte(`"forkSource":{`), []byte(`"forkSource":{"sourceNativeThreadId":"",`), 1),
	} {
		if err := os.WriteFile(store.path("example"), invalid, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Load("example", "root"); err == nil {
			t.Fatal("invalid replacement accepted")
		}
	}
	if err := os.Remove(store.path("example")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("example", "root"); !os.IsNotExist(err) {
		t.Fatal("cache hid missing file", err)
	}
	if err := os.WriteFile(store.path("example"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if value, err := store.Load("example", "root"); err != nil || !reflect.DeepEqual(*value, want) {
		t.Fatal("invalid reads poisoned original", err)
	}
}

func TestRosterCacheRetentionBounds(t *testing.T) {
	_, data, roster := rosterCacheFixture(t, 1)
	for _, padding := range []int{0, 180000} {
		var cache rosterDecodeCache
		var first []byte
		for i := 0; i < rosterCacheEntries+2; i++ {
			wire := append([]byte(fmt.Sprintf(`{"extra":%q,`, fmt.Sprint(i)+strings.Repeat("x", padding))), data[1:]...)
			if i == 0 {
				first = wire
			}
			cache.put(wire, roster)
			if _, ok := cache.get(wire); !ok {
				t.Fatal("latest roster missing")
			}
			cache.put(wire, roster)
			if len(cache.entries) > rosterCacheEntries || len(cache.order) != len(cache.entries) || cache.bytes > rosterCacheBytes {
				t.Fatal("cache exceeded retention bounds")
			}
		}
		if _, ok := cache.get(first); ok {
			t.Fatal("FIFO retained oldest roster")
		}
	}
	store, data, roster := rosterCacheFixture(t, rosterCacheMembers)
	var cache rosterDecodeCache
	cache.put(data, roster) // Fork member takes the decoded count above the bound.
	if _, ok := cache.get(data); ok {
		t.Fatal("oversized decoded roster retained")
	}
	if _, err := store.Load("example", "root"); err != nil {
		t.Fatal("retention bound restricted accepted roster", err)
	}
}

func TestRosterCacheConcurrentUpdates(t *testing.T) {
	store, _, _ := rosterCacheFixture(t, 2)
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				value, err := store.Load("example", "root")
				if err != nil || value.Members[0].Thread != "member-0" {
					t.Error("concurrent read changed identity", err)
					return
				}
				value.Members[0].Thread = "caller-mutation"
				if _, err := store.Update(context.Background(), "example", "root", false, func(r *Roster) error { r.Members[0].Model = fmt.Sprint(i); return nil }); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkRosterRead(b *testing.B) {
	store, data, _ := rosterCacheFixture(b, 64)
	for _, warm := range []bool{false, true} {
		b.Run(fmt.Sprintf("warm-file=%v", warm), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if warm {
					if _, err := store.Load("example", "root"); err != nil {
						b.Fatal(err)
					}
				} else {
					var value Roster
					if err := json.Unmarshal(data, &value); err != nil {
						b.Fatal(err)
					}
					if err := value.Validate(store.workspace, "example", "root"); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
