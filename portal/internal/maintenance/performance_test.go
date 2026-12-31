package maintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

func performanceFixture(t testing.TB, participants int) (Store, []byte) {
	t.Helper()
	c, _ := fixture(t)
	o, err := c.Store.Load(testID)
	if err != nil {
		t.Fatal(err)
	}
	p := o.Participants[0]
	o.Participants = nil
	for i := 0; i < participants; i++ {
		p.Thread = fmt.Sprintf("thread-%d", i)
		o.Participants = append(o.Participants, p)
	}
	if err := atomic(c.Store.Path(testID), o); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(c.Store.Path(testID))
	if err != nil {
		t.Fatal(err)
	}
	return c.Store, data
}

// Compare allocation counts, not elapsed time. The cold reference is the full
// strict parser; the warm measurement includes real file/identity/semantic
// checks. A broad relative budget tolerates Go changes but catches restoring
// an entire YAML syntax tree on each unchanged admission read.
func TestMaintenanceUnchangedReadAllocationBudget(t *testing.T) {
	for _, count := range []int{1, 100} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			store, data := performanceFixture(t, count)
			cold := testing.AllocsPerRun(10, func() {
				var o Operation
				if err := decode(data, &o); err != nil {
					t.Fatal(err)
				}
			})
			warm := testing.AllocsPerRun(10, func() {
				if _, err := store.Load(testID); err != nil {
					t.Fatal(err)
				}
			})
			t.Logf("participants=%d cold=%.0f warm=%.0f allocations/read", count, cold, warm)
			if warm > cold/2 {
				t.Fatalf("unchanged operation read allocates %.0f; budget is half the cold parser's %.0f", warm, cold)
			}
		})
	}
}

func TestMaintenanceWarmReadsKeepValidationFresh(t *testing.T) {
	store, data := performanceFixture(t, 2)
	first, err := store.Load(testID)
	if err != nil {
		t.Fatal(err)
	}
	first.Participants[0].Thread = "caller-mutation"
	first.Phase = "complete"
	again, err := store.Load(testID)
	if err != nil || again.Participants[0].Thread == "caller-mutation" || again.Terminal() {
		t.Fatal("result mutation affected subsequent read", err)
	}
	other := store
	other.Profile += "-other"
	if _, err := other.Load(testID); err == nil {
		t.Fatal("warm wire validation authorized a different profile")
	}
	if err := os.Chmod(store.Path(testID), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(testID); err == nil {
		t.Fatal("warm read skipped current file permissions")
	}
	if err := os.Chmod(store.Path(testID), 0600); err != nil {
		t.Fatal(err)
	}
	for name, changed := range map[string][]byte{
		"duplicate":         append([]byte(`{"schema":2,`), data[1:]...),
		"escaped duplicate": append([]byte(`{"sch\u0065ma":2,`), data[1:]...),
		"trailing":          append(bytes.Clone(data), []byte(` {}`)...),
		"unknown":           append([]byte(`{"unknown":true,`), data[1:]...),
		"wrong phase":       bytes.Replace(data, []byte(`"pausing"`), []byte(`"bogus"`), 1),
		"wrong id":          bytes.Replace(data, []byte(testID), []byte(testAck), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(store.Path(testID), changed, 0600); err != nil {
				t.Fatal(err)
			}
			// The routing envelope intentionally allows private fields. Even a
			// successful envelope parse must not relax Load's typed validation.
			_, _ = store.Identity(testID)
			if _, err := store.Load(testID); err == nil {
				t.Fatal("changed or invalid operation accepted")
			}
			if err := os.WriteFile(store.Path(testID), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Load(testID); err != nil {
				t.Fatal("invalid read poisoned valid operation", err)
			}
		})
	}
	again.Phase = "complete"
	if err := atomic(store.Path(testID), again); err != nil {
		t.Fatal(err)
	}
	if current, err := store.Active(); err != nil || !current.Terminal() {
		t.Fatal("changed valid operation did not become visible", err)
	}
}

func TestMaintenanceConcurrentWireReplacement(t *testing.T) {
	stores := make([]Store, 4)
	for i := range stores {
		stores[i], _ = performanceFixture(t, i+1)
	}
	var wg sync.WaitGroup
	for _, store := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				o, err := store.Load(testID)
				if err != nil || o.Profile != store.Profile {
					t.Error("concurrent wire replacement changed result", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestMaintenanceWireRetentionBoundDoesNotLimitAcceptedRecords(t *testing.T) {
	store, _ := performanceFixture(t, 1)
	o, err := store.Load(testID)
	if err != nil {
		t.Fatal(err)
	}
	o.Participants[0].NoticeText = strings.Repeat("x", (1<<20)+1)
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(testID), data, 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := store.Load(testID); err != nil {
			t.Fatal("retention budget became an acceptance bound", err)
		}
	}
	if operationWire.Matches(data) {
		t.Fatal("oversized record retained")
	}
}

func BenchmarkMaintenanceOperationRead(b *testing.B) {
	store, data := performanceFixture(b, 100)
	b.Run("cold-parser", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var o Operation
			if err := decode(data, &o); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("unchanged-file", func(b *testing.B) {
		if _, err := store.Load(testID); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			if _, err := store.Load(testID); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestRepeatedAdmissionReadsCurrentPhase(t *testing.T) {
	store, data := performanceFixture(t, 100)
	check := func() error { return RequireAdmission(store.Root, store.Profile, "/workspace") }
	complete := bytes.Replace(data, []byte(`"pausing"`), []byte(`"complete"`), 1)
	write := func(body []byte) {
		t.Helper()
		if err := os.WriteFile(store.Path(testID), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(complete)
	warm := testing.AllocsPerRun(5, func() {
		if err := check(); err != nil {
			t.Fatal(err)
		}
	})
	if warm > 500 {
		t.Errorf("redecoded participant inventory on admission: %.0f allocations", warm)
	}
	if err := os.Chmod(store.Path(testID), 0644); err != nil {
		t.Fatal(err)
	}
	if check() == nil {
		t.Fatal("accepted non-private operation")
	}
	if err := os.Chmod(store.Path(testID), 0600); err != nil {
		t.Fatal(err)
	}
	write(bytes.Replace(complete, []byte(`"complete"`), []byte(`"badphase"`), 1))
	if check() == nil {
		t.Fatal("accepted changed invalid phase")
	}
	write(data)
	if check() == nil {
		t.Fatal("missed pending operation")
	}
	write(complete)
	if err := check(); err != nil {
		t.Fatal(err)
	}
}
