//go:build linux

package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestProtectedIntervalPriorSelectsOnlyOverflow(t *testing.T) {
	for _, startup := range []bool{false, true} {
		t.Run(fmt.Sprint(startup), func(t *testing.T) {
			req := intervalTestRequest()
			req.Watermark = Watermark{Sequence: 7654321, End: 881234567, SHA256: req.Watermark.SHA256}
			if startup {
				req.Initial = protectedInitial{}
				req.Startup = sessionview.StartupAnchor{
					Sequence: 1, End: 1300, SHA256: strings.Repeat("a", 64),
					ContextSHA256: strings.Repeat("f", 64),
				}
			}
			req.Interval.Version = 2
			var last protectedIntervalRequest
			for i := uint64(0); ; i++ {
				cut := helperWatermark{23 + i*31, 2300 + i*7541, strings.Repeat("b", 64)}
				req.Interval.Prior = append(req.Interval.Prior, protectedIntervalIssuer{fmt.Sprintf("%032x", i+100), cut})
				probe := req
				probe.Before = req.Watermark.Sequence
				if _, err := probe.MarshalJSON(); errors.Is(err, ErrHelperLimit) {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				last = req
			}
			if len(last.Interval.Prior) < 2 || len(req.Interval.Prior) != len(last.Interval.Prior)+1 {
				t.Fatal("proof did not reach the real fitting boundary")
			}
			expected, err := last.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if err := last.selectPriorWire(); err != nil {
				t.Fatal(err)
			}
			actual, err := last.MarshalJSON()
			if err != nil || string(actual) != string(expected) || last.Interval.Version != 2 {
				t.Fatal("last fitting v2 request changed")
			}
			ordered := req.Interval.Prior
			var lines []byte
			for _, entry := range ordered {
				frame, err := json.Marshal(entry)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(append(lines, frame...), '\n')
			}
			digest := sha256.Sum256(lines)
			if err := req.selectPriorWire(); err != nil {
				t.Fatal(err)
			}
			raw, err := req.MarshalJSON()
			if err != nil || req.Interval.Version != 3 || !req.echoed(raw) ||
				req.Interval.PriorSHA256 != hex.EncodeToString(digest[:]) ||
				req.Interval.PriorCount != uint64(len(ordered)) || len(req.Interval.Prior) != 0 {
				t.Fatalf("overflow header did not bind ordered issuers: %v", err)
			}
			crossed := strings.Replace(string(raw), req.Interval.PriorSHA256, strings.Repeat("0", 64), 1)
			if req.echoed([]byte(crossed)) {
				t.Fatal("crossed prior digest was accepted")
			}
		})
	}
}

func TestProtectedIntervalPriorLiveAndStopped(t *testing.T) {
	fixture, reader := os.Getenv("SNAG_TEST_STREAMED_INTERVAL_FIXTURES"), os.Getenv("SNAG_TEST_RELEASED_INTERVAL_READER")
	if fixture == "" || reader == "" {
		t.Skip("requires matched reader and multi-slice codec fixtures")
	}
	for _, c := range readReleasedIntervalCases(t, fixture) {
		t.Run(c.Role, func(t *testing.T) {
			admission, pin, snapshot := openReleasedIntervalFixture(t, fixture, reader, c)
			pool := NewHelperPool()
			defer pool.Close()
			ctx := t.Context()
			checks := 0
			admission.Check = func(ctx context.Context) error {
				checks++
				return ctx.Err()
			}
			liveAdmission := admission
			liveAdmission.Pin = recoveryIntervalFixturePin{snapshot: snapshot}
			live, err := pool.ProtectedIntervalSource(liveAdmission)
			if err != nil {
				t.Fatal(err)
			}
			stopped, err := pool.StoppedProtectedIntervalSource(ctx, admission, pin)
			if err != nil {
				t.Fatal(err)
			}
			if live.request.Interval.Version != 3 || stopped.request.Interval.Version != 3 ||
				live.CursorKey([32]byte{1}) == stopped.CursorKey([32]byte{1}) {
				t.Fatal("streamed intervals did not retain the custody split")
			}
			bound := live.Watermark()
			request := PageRequest{Target: admission.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			scope := [32]byte{1}
			step := beginFixtureReadStep(t, pool, "1", scope)
			page, err := live.ReadHistoryPage(step.Context(ctx), request)
			if len(page.Rows) != 0 {
				t.Fatal("live progress published rows")
			}
			progress := publishFixtureProgress(t, err)
			for {
				step := beginFixtureReadStep(t, pool, progress.Continuation, scope)
				page, err = live.ReadHistoryPage(step.Context(ctx), request)
				step.Discard()
				if err == nil {
					break
				}
				progress = publishFixtureProgress(t, err)
			}
			if len(page.Rows) != 100 || !page.More || page.Watermark != bound {
				t.Fatalf("live Newest: rows=%d more=%t", len(page.Rows), page.More)
			}
			liveOlder := request
			liveOlder.Before = page.NextBefore
			page, err = live.ReadHistoryPage(ctx, liveOlder)
			if err != nil || len(page.Rows) != 2 || page.More {
				t.Fatalf("live Older: rows=%d: %v", len(page.Rows), err)
			}
			before := checks
			page, err = stopped.ReadHistoryPage(ctx, request)
			if err != nil || len(page.Rows) != 100 || !page.More || page.Watermark != bound || checks-before < 7 {
				t.Fatalf("stopped Newest: rows=%d checks=%d: %v", len(page.Rows), checks-before, err)
			}
			request.Before = page.NextBefore
			page, err = stopped.ReadHistoryPage(ctx, request)
			if err != nil || len(page.Rows) != 2 || page.More || page.Watermark != bound {
				t.Fatalf("stopped Older: rows=%d: %v", len(page.Rows), err)
			}
			path := filepath.Join(snapshot.Dotdir, "sessions", snapshot.Owner.SessionID, "journal.bin")
			if err := os.Rename(path, path+".replaced"); err != nil {
				t.Fatal(err)
			}
			page, err = stopped.ReadHistoryPage(ctx, request)
			if !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
				t.Fatalf("changed physical source exposed a page: %v", err)
			}
		})
	}
}

func TestProtectedIntervalPriorRefusesOldReader(t *testing.T) {
	fixture := os.Getenv("SNAG_TEST_STREAMED_INTERVAL_FIXTURES")
	reader := os.Getenv("SNAG_TEST_OLD_RELEASED_INTERVAL_READER")
	if fixture == "" || reader == "" {
		t.Skip("requires matched overflow fixtures and the pre-v3 reader")
	}
	for _, c := range readReleasedIntervalCases(t, fixture) {
		t.Run(c.Role, func(t *testing.T) {
			ctx := t.Context()
			admission, pin, snapshot := openReleasedIntervalFixture(t, fixture, reader, c)
			pool := NewHelperPool()
			defer pool.Close()
			stopped, err := pool.StoppedProtectedIntervalSource(ctx, admission, pin)
			if err != nil {
				t.Fatal(err)
			}
			admission.Pin = recoveryIntervalFixturePin{snapshot: snapshot}
			live, err := pool.ProtectedIntervalSource(admission)
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range []*ProtectedIntervalSource{live, stopped} {
				if source.request.Interval.Version != 3 {
					t.Fatal("fixture did not cross the v2 frame limit")
				}
				bound := source.Watermark()
				page, err := source.ReadHistoryPage(ctx, PageRequest{
					Target: admission.Conversation, Watermark: bound, Before: bound.Sequence + 1,
				})
				if !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 || page.More || page.NextBefore != 0 {
					t.Fatalf("old reader did not hold the overflowing page: %v, %d rows", err, len(page.Rows))
				}
			}
		})
	}
}
