package history

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func TestRoomPagingPinPreservesOnlyProvedAdvance(t *testing.T) {
	for _, cause := range []error{ownerlaunch.ErrRoomBoundaryAdvanced, os.ErrPermission, context.Canceled} {
		source := helperSource{checkPagingPin: func(context.Context) error { return cause }}
		err := source.recheckPagingPin(t.Context())
		if !errors.Is(err, ErrSourceLost) || errors.Is(err, ownerlaunch.ErrRoomBoundaryAdvanced) != (cause == ownerlaunch.ErrRoomBoundaryAdvanced) {
			t.Fatalf("Room recheck for %v returned %v", cause, err)
		}
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--internal-history-v1" {
		os.Exit(fakeHistoryHelper(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func fakeHistoryHelper(args []string) int {
	if len(args) != 3 || len(os.Environ()) != 0 {
		return 2
	}
	dotdir, session, mode := args[0], args[1], args[2]
	if mode == protectedMode {
		return fakeProtectedHelper(dotdir, session)
	}
	if mode == publicDisplayMode {
		return fakePublicRoomDisplay(dotdir, session)
	}
	scenario := filepath.Base(dotdir)
	log, err := os.OpenFile(filepath.Join(dotdir, "traffic"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 2
	}
	defer log.Close()
	input, output := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	if !input.Scan() {
		return 2
	}
	var setup struct{ Redactions []string }
	if json.Unmarshal(input.Bytes(), &setup) != nil || setup.Redactions == nil {
		return 2
	}
	fmt.Fprintf(log, "start %d %s %s\n", os.Getpid(), mode, strings.Join(setup.Redactions, ","))
	readySession := session
	if scenario == "bad-ready" {
		readySession = strings.Repeat("b", 32)
	}
	if mode == forwardMode {
		return fakeForwardHistory(input, output, log, scenario, readySession)
	}
	output.Encode(map[string]any{"type": "ready", "session": readySession})
	var latest uint64
	requests := 0
	for input.Scan() {
		var request struct {
			Watermark *helperWatermark
			Before    uint64
		}
		if json.Unmarshal(input.Bytes(), &request) != nil {
			return 2
		}
		if request.Watermark == nil {
			if mode != "stopped" || requests != 0 || request.Before != 0 {
				return 2
			}
			fmt.Fprintln(log, "discover")
			bound := helperWatermark(testView().Watermark)
			if scenario == "header-only" {
				bound.Sequence, bound.End = 0, 96
			}
			request.Watermark = &bound
		}
		requests++
		if request.Watermark.SHA256 == "" {
			return 2
		}
		fmt.Fprintf(log, "page %d %d\n", request.Watermark.Sequence, request.Before)
		reply := map[string]any{
			"type": "page", "session": session, "watermark": request.Watermark,
			"next_before": 0, "more": false,
			"rows": []map[string]string{{"id": "public/0", "role": "assistant", "text": "finished"}},
		}
		if request.Before == 0 {
			reply["next_before"], reply["more"] = 7, true
		}
		switch scenario {
		case "header-only":
			reply["next_before"], reply["more"], reply["rows"] = 0, false, []Row{}
		case "bad-bound":
			request.Watermark.SHA256 = "unverified"
		case "bad-cut":
			reply["next_before"] = request.Watermark.Sequence + 1
		case "revoked":
			if requests > 1 {
				output.Encode(map[string]string{"type": "error", "code": "reset"})
				return 0
			}
		case "blocked":
			time.Sleep(time.Hour)
			return 2
		case "truncated":
			fmt.Fprint(os.Stdout, "{\"type\":\"page\"")
			return 0
		case "oversized":
			fmt.Fprintln(os.Stdout, strings.Repeat("x", MaxPageBytes))
			return 0
		case "changed-target":
			reply["session"] = strings.Repeat("b", 32)
		case "changed-bound":
			request.Watermark.End++
			reply["watermark"] = request.Watermark
		case "duplicate":
			fmt.Fprintf(os.Stdout, "{\"type\":\"error\",\"code\":\"expired\",\"code\":\"reset\"}\n")
			continue
		case "null":
			reply["rows"] = nil
		case "oversized-row":
			reply["rows"] = []map[string]string{{"id": "row", "role": "assistant", "text": strings.Repeat("x", helperTextBytes+1)}}
		case "too-many":
			rows := make([]map[string]string, MaxEntries+1)
			for i := range rows {
				rows[i] = map[string]string{"id": strconv.Itoa(i), "role": "user", "text": "row"}
			}
			reply["rows"] = rows
		case "reset", "limit":
			output.Encode(map[string]string{"type": "error", "code": scenario})
			return 0
		}
		if request.Watermark.Sequence < latest {
			output.Encode(map[string]string{"type": "error", "code": "expired"})
			continue
		}
		latest = request.Watermark.Sequence
		if output.Encode(reply) != nil {
			return 1
		}
	}
	return 0
}

func fakeAdmission(t *testing.T, scenario string) HelperAdmission {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dotdir := filepath.Join(t.TempDir(), scenario)
	if err := os.Mkdir(dotdir, 0700); err != nil {
		t.Fatal(err)
	}
	return HelperAdmission{
		Conversation: testView().Conversation, Executable: executable, Dotdir: dotdir,
		LiveOwner: "verified-owner", RedactionRevision: "snapshot-1", Redactions: []string{"fixture-token"},
	}
}

func bindHelper(t *testing.T, pool *HelperPool, admission HelperAdmission) Source {
	t.Helper()
	source, err := pool.Source(admission)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func newestRequest(view View) PageRequest {
	return PageRequest{Target: view.Conversation, Watermark: view.Watermark, Before: view.Watermark.Sequence + 1}
}

func traffic(t *testing.T, admission HelperAdmission) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHelperReusesOneChildAcrossOverlappingReaders(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	view := testView()
	reader := testReader(t, view, bindHelper(t, pool, admission))
	ctx := context.Background()
	first, err := reader.ReadPage(ctx, view.Identity, "")
	if err != nil || first.OlderCursor == nil || len(first.Entries) != 1 {
		t.Fatalf("newest failed: %v", err)
	}

	second := testReader(t, view, bindHelper(t, pool, admission))
	var calls sync.WaitGroup
	for _, cursor := range []string{"", string(*first.OlderCursor), string(*first.OlderCursor), ""} {
		calls.Add(1)
		go func() {
			defer calls.Done()
			page, err := second.ReadPage(ctx, view.Identity, backend.HistoryCursor(cursor))
			if err != nil || len(page.Entries) != 1 || page.Entries[0].ItemID != first.Entries[0].ItemID {
				t.Errorf("overlap changed projection: %v", err)
			}
		}()
	}
	calls.Wait()
	log := traffic(t, admission)
	if strings.Count(log, "start ") != 1 || strings.Count(log, "page 10 0\n") != 3 ||
		strings.Count(log, "page 10 7\n") != 2 || !strings.Contains(log, " live fixture-token\n") {
		t.Fatalf("unexpected helper traffic:\n%s", log)
	}

	advanced := view
	advanced.Watermark.Sequence++
	advanced.Watermark.End++
	r := testReader(t, advanced, bindHelper(t, pool, admission))
	if _, err := r.ReadPage(ctx, advanced.Identity, ""); err != nil {
		t.Fatal(err)
	}
	page, err := r.ReadPage(ctx, advanced.Identity, *first.OlderCursor)
	assertCursorError(t, page, err, "transcript_cursor_expired")
	if _, err := r.ReadPage(ctx, advanced.Identity, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Count(traffic(t, admission), "start ") != 1 {
		t.Fatal("expiry evicted the still-valid warm child")
	}
}

func TestHelperRetiresOnAdmissionChangeAndIdleEviction(t *testing.T) {
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	view := testView()
	admission := fakeAdmission(t, "normal")
	source := bindHelper(t, pool, admission)
	admission.Redactions[0] = "changed-before-launch"
	request := newestRequest(view)
	if _, err := source.ReadHistoryPage(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traffic(t, admission), " live fixture-token\n") {
		t.Fatal("source did not retain an immutable snapshot")
	}

	admission.RedactionRevision = "snapshot-2"
	updated := bindHelper(t, pool, admission)
	older := request
	older.Before = 7
	if _, err := updated.ReadHistoryPage(context.Background(), older); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("changed redaction accepted old bound: %v", err)
	}
	if _, err := updated.ReadHistoryPage(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traffic(t, admission), " live changed-before-launch\n") {
		t.Fatal("replacement did not use the updated redaction snapshot")
	}
	if _, err := source.ReadHistoryPage(context.Background(), request); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("retired source replaced current admission: %v", err)
	}

	admission.LiveOwner, admission.Stopped = "", true
	stopped := bindHelper(t, pool, admission)
	if _, err := stopped.ReadHistoryPage(context.Background(), older); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("changed owner admitted an older cursor: %v", err)
	}
	if _, err := stopped.ReadHistoryPage(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(traffic(t, admission), " stopped changed-before-launch\n") {
		t.Fatal("replacement did not use the proved stopped admission")
	}

	other := fakeAdmission(t, "normal")
	other.Conversation.Member = "implementer1"
	otherRequest := request
	otherRequest.Target = other.Conversation
	if _, err := bindHelper(t, pool, other).ReadHistoryPage(context.Background(), otherRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := bindHelper(t, pool, admission).ReadHistoryPage(context.Background(), older); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("evicted older view reopened a helper: %v", err)
	}
	if strings.Count(traffic(t, admission), "start ") != 3 || len(pool.running) != 1 {
		t.Fatal("idle eviction exceeded process capacity or restarted the old source")
	}
}

func TestHelperBadRepliesFailClosedAndJoinChild(t *testing.T) {
	for _, scenario := range []string{"bad-ready", "truncated", "oversized", "changed-target", "changed-bound",
		"duplicate", "null", "oversized-row", "too-many", "reset", "limit"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admission := fakeAdmission(t, scenario)
			view := testView()
			reader := testReader(t, view, bindHelper(t, pool, admission))
			page, err := reader.ReadPage(context.Background(), view.Identity, "")
			if scenario == "limit" {
				if !errors.Is(err, ErrHelperLimit) || page.Entries != nil {
					t.Fatalf("limit returned %v", err)
				}
			} else {
				assertCursorError(t, page, err, "transcript_reset_required")
			}
			if len(pool.running) != 0 {
				t.Fatal("failed exchange returned before child exit")
			}
		})
	}
}

func TestHelperCancellationJoinsActiveChild(t *testing.T) {
	t.Run("explicit", func(t *testing.T) { testHelperCancellation(t, false) })
	t.Run("stopped-discovery", func(t *testing.T) { testHelperCancellation(t, true) })
}

func testHelperCancellation(t *testing.T, discover bool) {
	pool := newHelperPool(1, defaultHelperTimeout)
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "blocked")
	var read func(context.Context) error
	if discover {
		admission.LiveOwner, admission.Stopped = "", true
		read = func(ctx context.Context) error {
			_, _, err := pool.CertifyStopped(ctx, admission)
			return err
		}
	} else {
		source := bindHelper(t, pool, admission)
		request := newestRequest(testView())
		read = func(ctx context.Context) error {
			_, err := source.ReadHistoryPage(ctx, request)
			return err
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		finished <- read(ctx)
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(5 * time.Second)
	pid := 0
	for pid == 0 {
		select {
		case <-tick.C:
			data, _ := os.ReadFile(filepath.Join(admission.Dotdir, "traffic"))
			if strings.Contains(string(data), "page 10 0\n") {
				fmt.Sscanf(string(data), "start %d", &pid)
			}
		case <-deadline:
			t.Fatal("fixture did not enter the exchange")
		}
	}
	waiting, stopWaiting := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stopWaiting()
	if err := read(waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting caller returned %v", err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatal("canceling a waiter killed the active child")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("active caller returned %v", err)
		}
	case <-deadline:
		t.Fatal("cancellation did not join the active child")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) || len(pool.running) != 0 {
		t.Fatalf("canceled child still exists: %v", err)
	}
}

func TestHelperRequiresFreshTrustedInputs(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	for _, change := range []func(*HelperAdmission){
		func(a *HelperAdmission) { a.LiveOwner = "" },
		func(a *HelperAdmission) { a.Stopped = true },
		func(a *HelperAdmission) { a.RedactionRevision = "" },
		func(a *HelperAdmission) { a.Redactions = nil },
		func(a *HelperAdmission) { a.Redactions = []string{strings.Repeat("x", helperTextBytes+1)} },
		func(a *HelperAdmission) { a.Executable = "snajpagent" },
	} {
		admission := fakeAdmission(t, "normal")
		change(&admission)
		if source, err := pool.Source(admission); source != nil || !errors.Is(err, ErrHelperUnavailable) {
			t.Fatalf("unproved admission returned %v", err)
		}
	}
	admission := fakeAdmission(t, "normal")
	admission.Redactions = []string{}
	source := bindHelper(t, pool, admission)
	request := newestRequest(testView())
	request.Target.NativeID = strings.Repeat("b", 32)
	if _, err := source.ReadHistoryPage(context.Background(), request); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("wrong target returned %v", err)
	}
	if len(pool.running) != 0 {
		t.Fatal("wrong target started a helper")
	}
}

func TestStoppedCertificationReusesBoundAndChild(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	admission.LiveOwner, admission.Stopped = "", true
	view := testView()
	ctx := context.Background()

	bound, source, err := pool.CertifyStopped(ctx, admission)
	if err != nil || bound != view.Watermark {
		t.Fatalf("initial certification = %+v, %v", bound, err)
	}
	view.Watermark = bound
	reader := testReader(t, view, source)
	page, err := reader.ReadPage(ctx, view.Identity, "")
	if err != nil || page.OlderCursor == nil || len(page.Entries) != 1 {
		t.Fatalf("newest page: %v", err)
	}
	secondBound, second, err := pool.CertifyStopped(ctx, admission)
	if err != nil || secondBound != bound {
		t.Fatalf("warm certification = %+v, %v", secondBound, err)
	}
	older, err := testReader(t, view, second).ReadPage(ctx, view.Identity, *page.OlderCursor)
	if err != nil || len(older.Entries) != 1 || older.Entries[0].ItemID != page.Entries[0].ItemID {
		t.Fatalf("older page: %v", err)
	}
	log := traffic(t, admission)
	if strings.Count(log, "start ") != 1 || strings.Count(log, "discover\n") != 1 ||
		strings.Count(log, "page 10 0\n") != 3 || strings.Count(log, "page 10 7\n") != 1 {
		t.Fatalf("unexpected warm helper traffic:\n%s", log)
	}

	changed := newestRequest(view)
	changed.Watermark.End++
	if _, err := source.ReadHistoryPage(ctx, changed); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("retained bound was replaced: %v", err)
	}
	if traffic(t, admission) != log || len(pool.running) != 0 {
		t.Fatal("bound mismatch reached the helper or left it running")
	}
}

func TestStoppedCertificationPreservesExistingBound(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	admission.LiveOwner, admission.Stopped = "", true
	view := testView()
	ctx := context.Background()
	source := bindHelper(t, pool, admission)
	if _, err := source.ReadHistoryPage(ctx, newestRequest(view)); err != nil {
		t.Fatal(err)
	}
	bound, _, err := pool.CertifyStopped(ctx, admission)
	if err != nil || bound != view.Watermark {
		t.Fatalf("certification = %+v, %v", bound, err)
	}
	log := traffic(t, admission)
	if strings.Contains(log, "discover") || strings.Count(log, "start ") != 1 ||
		strings.Count(log, "page 10 0\n") != 2 {
		t.Fatalf("reopened an explicitly certified bound:\n%s", log)
	}
}

func TestStoppedCertificationRejectsLiveBeforeLaunch(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "normal")
	if bound, source, err := pool.CertifyStopped(context.Background(), admission); bound != (Watermark{}) ||
		source != nil || !errors.Is(err, ErrHelperUnavailable) {
		t.Fatalf("live discovery returned %+v, %v", bound, err)
	}
	if _, err := os.Stat(filepath.Join(admission.Dotdir, "traffic")); !errors.Is(err, os.ErrNotExist) ||
		len(pool.slots) != 0 || len(pool.running) != 0 {
		t.Fatal("live discovery touched the helper pool")
	}
}

func TestStoppedCertificationHeaderOnly(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "header-only")
	admission.LiveOwner, admission.Stopped = "", true
	view := testView()
	bound, source, err := pool.CertifyStopped(context.Background(), admission)
	if err != nil || bound.Sequence != 0 || bound.End != 96 || bound.SHA256 != view.Watermark.SHA256 {
		t.Fatalf("header-only bound = %+v, %v", bound, err)
	}
	view.Watermark = bound
	page, err := testReader(t, view, source).ReadPage(context.Background(), view.Identity, "")
	if err != nil || page.OlderCursor != nil || page.HasOlder || page.Entries == nil || len(page.Entries) != 0 {
		t.Fatalf("header-only page = %+v, %v", page, err)
	}
	if strings.Count(traffic(t, admission), "discover\n") != 1 {
		t.Fatal("header-only bound was rediscovered")
	}
}

func TestStoppedCertificationRefusesUnprovedBounds(t *testing.T) {
	for _, scenario := range []string{"bad-ready", "changed-target", "bad-bound", "bad-cut", "reset", "revoked"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admission := fakeAdmission(t, scenario)
			admission.LiveOwner, admission.Stopped = "", true
			ctx := context.Background()
			bound, source, err := pool.CertifyStopped(ctx, admission)
			if scenario == "revoked" {
				if err != nil {
					t.Fatal(err)
				}
				bound, source, err = pool.CertifyStopped(ctx, admission)
			}
			if bound != (Watermark{}) || source != nil || !errors.Is(err, ErrSourceLost) {
				t.Fatalf("unproved stopped certification = %+v, %v", bound, err)
			}
			if len(pool.running) != 0 {
				t.Fatal("failed certification left the helper running")
			}
		})
	}
}
