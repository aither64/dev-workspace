package stop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var settledChainOperation = strings.Repeat("a", 32)
var settledChainDifferentOperation = strings.Repeat("b", 32)

func TestSettledChainOverflowAndReuse(t *testing.T) {
	for _, overflow := range []string{"2417 records", "range bytes", "prefix bytes"} {
		t.Run(overflow, func(t *testing.T) {
			f := newEvidenceFixture(t)
			switch overflow {
			case "2417 records":
				f.through = boundary(f.from.Sequence + 2417)
			case "range bytes":
				f.through.End = f.from.End + evidenceRangeMax + 1
			case "prefix bytes":
				f.from.End = evidencePrefixMax + 1
				f.through.End = f.from.End + 100
			}
			if err := os.Truncate(f.journal, int64(f.through.End)); err != nil {
				t.Fatal(err)
			}
			writer := f.executable
			passive := filepath.Join(f.root, "passive")
			f.executable = passive
			reply := f.response("", f.through)
			reply["settled_chain"] = 1
			f.reply(string(mustJSON(t, reply)), 0)
			f.executable = writer
			reader := f.reader()
			var cached atomic.Pointer[SettledRelation]
			var qualified int
			open := func(_ context.Context, path string) (string, error) {
				if path != writer {
					t.Fatalf("reader selected for crossed writer: %s", path)
				}
				qualified++
				return passive, nil
			}
			verify := func(operation string) error {
				return reader.VerifySettledChain(t.Context(), f.target, operation, f.from, f.through, open, &cached)
			}
			if err := reader.VerifyChain(t.Context(), f.target, f.from, f.through); !errors.Is(err, ErrHeld) {
				t.Fatalf("old structural reader: %v", err)
			}
			if err := verify(settledChainOperation); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(f.requestLog)
			var sent evidenceRequest
			if err != nil || json.Unmarshal(raw, &sent) != nil ||
				sent != (evidenceRequest{Directory: pathIdentity(t, f.directory), Journal: pathIdentity(t, f.journal),
					From: wireEvidenceBound(f.from), Through: wireEvidenceBound(f.through), SettledChain: 1}) {
				t.Fatalf("wrong extended request: %+v, %v", sent, err)
			}
			if err := os.Remove(f.requestLog); err != nil {
				t.Fatal(err)
			}
			if err := verify(settledChainOperation); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(f.requestLog); !errors.Is(err, os.ErrNotExist) || qualified != 4 || f.calls[2] != 2 {
				t.Fatalf("cache hit changed admission or ran helper: %v, %d, %v", err, qualified, f.calls)
			}
			if err := verify(settledChainDifferentOperation); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(f.requestLog); err != nil {
				t.Fatal("changed slot did not rerun reader", err)
			}
			if err := os.Remove(f.requestLog); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(5, 0)
			if err := os.Chtimes(f.journal, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if err := verify(settledChainDifferentOperation); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(f.requestLog); err != nil {
				t.Fatal("changed source did not rerun reader", err)
			}
			// A matching cached proof cannot replace current request authority.
			admit := reader.Admit
			reader.Admit = func(ctx context.Context, target Target) (EvidenceSource, error) {
				source, err := admit(ctx, target)
				source.Recheck = func(context.Context) error { return ErrHeld }
				return source, err
			}
			if err := verify(settledChainDifferentOperation); !errors.Is(err, ErrHeld) {
				t.Fatalf("cached proof bypassed current authority: %v", err)
			}
			f.assertClosed()
		})
	}
}

func TestSettledChainRefusesUnqualifiedEchoAndStaleProof(t *testing.T) {
	for _, failure := range []string{"no qualifier", "writer", "legacy", "bad echo", "changed source", "changed reader", "cancelled"} {
		t.Run(failure, func(t *testing.T) {
			f := newEvidenceFixture(t)
			f.through = boundary(f.from.Sequence + 2417)
			if err := os.Truncate(f.journal, int64(f.through.End)); err != nil {
				t.Fatal(err)
			}
			writer := f.executable
			passive := filepath.Join(f.root, "passive")
			if failure == "legacy" {
				next := filepath.Join(f.directory, "events.jsonl")
				if err := os.Rename(f.journal, next); err != nil {
					t.Fatal(err)
				}
				f.journal = next
			}
			f.executable = passive
			reply := f.response("", f.through)
			if failure != "bad echo" {
				reply["settled_chain"] = 1
			}
			f.reply(string(mustJSON(t, reply)), 0)
			f.executable = writer
			reader := f.reader()
			var cached atomic.Pointer[SettledRelation]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if failure == "changed source" || failure == "cancelled" {
				original := reader.Admit
				reader.Admit = func(ctx context.Context, target Target) (EvidenceSource, error) {
					source, err := original(ctx, target)
					source.Recheck = func(context.Context) error {
						if failure == "cancelled" {
							cancel()
							return nil
						}
						return os.Truncate(f.journal, int64(f.through.End)+1)
					}
					return source, err
				}
			}
			var calls int
			var open SettledReader = func(context.Context, string) (string, error) {
				calls++
				if failure == "writer" {
					return writer, nil
				}
				if failure == "changed reader" && calls > 1 {
					return filepath.Join(f.root, "other"), nil
				}
				return passive, nil
			}
			if failure == "no qualifier" {
				open = nil
			}
			err := reader.VerifySettledChain(ctx, f.target, settledChainOperation, f.from, f.through, open, &cached)
			if err == nil || cached.Load() != nil || failure == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("unsafe proof: %v, %+v", err, cached.Load())
			}
			if failure == "no qualifier" || failure == "writer" || failure == "legacy" {
				if _, err := os.Stat(f.requestLog); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unqualified helper was used: %v", err)
				}
			}
			f.assertClosed()
		})
	}
}

func TestSettledChainStoppedDoesNotUseLiveMemo(t *testing.T) {
	f := newEvidenceFixture(t)
	f.through = boundary(f.from.Sequence + 2417)
	if err := os.Truncate(f.journal, int64(f.through.End)); err != nil {
		t.Fatal(err)
	}
	writer, passive := f.executable, filepath.Join(f.root, "passive")
	f.executable = passive
	reply := f.response("", f.through)
	reply["settled_chain"] = 1
	f.reply(string(mustJSON(t, reply)), 0)
	f.executable = writer
	open := func(context.Context, string) (string, error) { return passive, nil }
	reader := f.reader()
	var cached atomic.Pointer[SettledRelation]
	if err := reader.VerifySettledChain(t.Context(), f.target, settledChainOperation, f.from, f.through, open, &cached); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.requestLog); err != nil {
		t.Fatal(err)
	}
	admit := reader.Admit
	reader.Admit = func(ctx context.Context, target Target) (EvidenceSource, error) {
		source, err := admit(ctx, target)
		source.Live, source.StoppedThrough = nil, f.through
		return source, err
	}
	if err := reader.VerifySettledChain(t.Context(), f.target, settledChainOperation, f.from, f.through, open, &cached); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.requestLog); err != nil {
		t.Fatal("stopped read did not independently verify", err)
	}
}
