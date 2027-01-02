package history

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func steppedDisplayFixture(t *testing.T, pool *HelperPool, fixture HelperAdmission, bound Watermark) publicDisplaySource {
	t.Helper()
	helper := pagingTestSource(t, pool, fixture, bound)
	source, err := preparePublicDisplayScope(helper, PublicDisplayAdmission{
		InputSHA256:        strings.Repeat("a", 64),
		ProtectedAdmission: ProtectedAdmission{InitialSequence: 2},
		ReadSteps:          true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func beginFixtureReadStep(t *testing.T, pool *HelperPool, token string, scope [32]byte) *ReadStep {
	t.Helper()
	step, err := pool.BeginReadStep(t.Context(), token, scope)
	if err != nil {
		t.Fatal(err)
	}
	return step
}

func requireFixtureProgress(t *testing.T, err error) *ReadProgress {
	t.Helper()
	var progress *ReadProgress
	if !errors.As(err, &progress) || !lowerHex(progress.Continuation, 64) {
		t.Fatalf("expected a valid advance, got %v", err)
	}
	return progress
}

func publishFixtureProgress(t *testing.T, err error) *ReadProgress {
	t.Helper()
	progress := requireFixtureProgress(t, err)
	if err := progress.FinishPublication(); err != nil {
		t.Fatal(err)
	}
	return progress
}

type readStepWaitContext struct {
	context.Context
	waiting chan<- struct{}
}

func (ctx readStepWaitContext) Done() <-chan struct{} {
	select {
	case ctx.waiting <- struct{}{}:
	default:
	}
	return ctx.Context.Done()
}

func TestReadStepWaitsForPublication(t *testing.T) {
	for _, outcome := range []string{"published", "refused", "waiter canceled"} {
		t.Run(outcome, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, "public-step")
			bound, scope := pagingTestBound(44), [32]byte{1}
			source := steppedDisplayFixture(t, pool, fake, bound)
			page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			_, err := source.ReadHistoryPage(beginFixtureReadStep(t, pool, "1", scope).Context(t.Context()), page)
			progress := requireFixtureProgress(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			waiting, result := make(chan struct{}, 1), make(chan error, 1)
			go func() {
				_, err := pool.BeginReadStep(readStepWaitContext{Context: ctx, waiting: waiting}, progress.Continuation, scope)
				result <- err
			}()
			select {
			case <-waiting:
			case err := <-result:
				t.Fatalf("unpublished continuation returned before waiting: %v", err)
			case <-ctx.Done():
				t.Fatal("continuation did not enter the publication wait")
			}

			var want error
			switch outcome {
			case "published":
				if err := progress.FinishPublication(); err != nil {
					t.Fatal(err)
				}
			case "refused":
				progress.Discard()
				want = ErrReadStepDenied
			case "waiter canceled":
				cancel()
				want = context.Canceled
			}
			if err := <-result; !errors.Is(err, want) {
				t.Fatalf("publication result for waiting continuation: %v, want %v", err, want)
			}
			if outcome == "refused" {
				if err := progress.FinishPublication(); !errors.Is(err, ErrReadStepDenied) {
					t.Fatalf("refused continuation could later publish: %v", err)
				}
			}
			if outcome == "waiter canceled" {
				if err := progress.FinishPublication(); err != nil {
					t.Fatalf("canceled waiter retired the producing read: %v", err)
				}
				beginFixtureReadStep(t, pool, progress.Continuation, scope)
			}
			if log := traffic(t, fake); strings.Count(log, "public-read") != 1 {
				t.Fatalf("waiting for publication reached the helper: %q", log)
			}
		})
	}
}

func TestLiveOlderDisplaySteps(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fake := fakeAdmission(t, "public-step-older")
	bound := pagingTestBound(44)
	source := steppedDisplayFixture(t, pool, fake, bound)
	source.helper.liveOlder = true
	checks := 0
	source.helper.checkPagingPin = func(ctx context.Context) error {
		checks++
		return ctx.Err()
	}
	for _, before := range []uint64{45, 31} {
		checks = 0
		page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: before}
		step := beginFixtureReadStep(t, pool, "1", [32]byte{1})
		result, err := source.ReadHistoryPage(step.Context(t.Context()), page)
		if err != nil || result.Watermark != bound || checks != 4 {
			t.Fatalf("before %d, pin checks %d, err %v, traffic %q", before, checks, err, traffic(t, fake))
		}
	}
	if log := traffic(t, fake); strings.Count(log, "public-read 44 31") != 3 {
		t.Fatalf("older exchanges %q", log)
	}
}

func TestNewestBatchBoundsLiveObservations(t *testing.T) {
	for _, tc := range []struct {
		name, scenario       string
		frames               int
		loseFile, loseWriter bool
	}{
		{"small", "public-step", 3, false, false},
		{"large", "public-step-long", 9, false, false},
		{"file replaced", "public-step-long", 1, true, false},
		{"writer changed", "public-step-long", 9, false, true},
		{"writer changed before continuation", "public-step-bounded", 16, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, tc.scenario)
			bound := pagingTestBound(44)
			source := steppedDisplayFixture(t, pool, fake, bound)
			source.helper.liveOlder = true
			live, files := 0, 0
			source.helper.checkPagingPin = func(ctx context.Context) error {
				live++
				if live == 2 && tc.loseWriter {
					return ErrSourceLost
				}
				return ctx.Err()
			}
			source.checkFiles = func(ctx context.Context) error {
				files++
				if tc.loseFile {
					return ErrSourceLost
				}
				return ctx.Err()
			}
			step := beginFixtureReadStep(t, pool, "1", [32]byte{1})
			result, err := source.ReadHistoryPage(step.Context(t.Context()), PageRequest{Target: fake.Conversation, Watermark: bound, Before: 45})
			if log := traffic(t, fake); strings.Count(log, "public-read 44 0") != tc.frames {
				t.Fatalf("unexpected reads %q", log)
			}
			if tc.loseWriter || tc.loseFile {
				if !errors.Is(err, ErrSourceLost) || len(pool.running) != 0 {
					t.Fatalf("unproved batch retained: %v", err)
				}
			} else if err != nil || result.Watermark != bound {
				t.Fatalf("missing page: %v", err)
			}
			if tc.loseFile {
				if live != 1 || files != 1 {
					t.Fatalf("lost file: %d live, %d file checks", live, files)
				}
			} else if live != 2 || files != tc.frames-1 {
				t.Fatalf("%d frames, %d live, %d file checks", tc.frames, live, files)
			}
		})
	}
}

func TestLiveNewestDisplaySteps(t *testing.T) {
	for _, tc := range []struct {
		name, scenario string
		short, losePin bool
		exchanges      int
	}{
		{name: "complete", scenario: "public-step", exchanges: 3},
		{name: "large journal", scenario: "public-step-long", exchanges: 9},
		{name: "bounded", scenario: "public-step-bounded", exchanges: 16},
		{name: "short deadline", scenario: "public-step", short: true, exchanges: 1},
		{name: "pin lost", scenario: "public-step", losePin: true, exchanges: 1},
		{name: "stalled", scenario: "public-step-stall", exchanges: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, tc.scenario)
			bound, scope := pagingTestBound(44), [32]byte{1}
			source := steppedDisplayFixture(t, pool, fake, bound)
			source.helper.liveOlder = true
			checks := 0
			source.helper.checkPagingPin = func(ctx context.Context) error {
				checks++
				if checks == 1 {
					deadline, ok := ctx.Deadline()
					if !ok || (!tc.short && time.Until(deadline) <= defaultHelperTimeout) ||
						(tc.short && time.Until(deadline) > 4*time.Second) {
						t.Fatalf("unexpected Newest deadline %v", deadline)
					}
				}
				if tc.losePin && checks == 2 {
					return ErrSourceLost
				}
				return ctx.Err()
			}
			page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			ctx := t.Context()
			if tc.short {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
			}
			result, err := source.ReadHistoryPage(beginFixtureReadStep(t, pool, "1", scope).Context(ctx), page)
			if log := traffic(t, fake); strings.Count(log, "public-read 44 0") != tc.exchanges {
				t.Fatalf("first request traffic %q, err %v", log, err)
			}
			if tc.losePin || tc.scenario == "public-step-stall" {
				if !errors.Is(err, ErrSourceLost) || len(pool.running) != 0 {
					t.Fatalf("unproved exchange retained: %v", err)
				}
				return
			}
			if checks != tc.exchanges+1 {
				t.Fatalf("pin checks %d", checks)
			}
			if tc.short || tc.scenario == "public-step-bounded" {
				advance := publishFixtureProgress(t, err)
				if advance.step.cursor.result.checked != uint64(tc.exchanges) {
					t.Fatal("continuation lost progress")
				}
				result, err = source.ReadHistoryPage(beginFixtureReadStep(t, pool, advance.Continuation, scope).Context(t.Context()), page)
			}
			if err != nil || result.Watermark != bound {
				t.Fatalf("terminal page %+v, %v", result, err)
			}
		})
	}
}

func TestReadStepDisplayFrozenCutAndSingleUse(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fake := fakeAdmission(t, "public-step")
	current := pagingTestBound(44)
	scope := [32]byte{1}
	page := PageRequest{Target: fake.Conversation, Watermark: current, Before: current.Sequence + 1}
	read := func(source publicDisplaySource, step *ReadStep, request PageRequest) (NativePage, error) {
		return source.ReadHistoryPage(step.Context(t.Context()), request)
	}
	first := steppedDisplayFixture(t, pool, fake, current)
	_, err := read(first, beginFixtureReadStep(t, pool, "1", scope), page)
	progress := publishFixtureProgress(t, err)
	handle := progress.Continuation
	step := beginFixtureReadStep(t, pool, handle, scope)
	if step.Lane() != ReadStepDisplay || step.Cut() != current {
		t.Fatalf("wrong pending lane or cut: %v, %v", step.Lane(), step.Cut())
	}
	if _, err := pool.BeginReadStep(t.Context(), handle, [32]byte{2}); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("crossed route: %v", err)
	}
	other := NewHelperPool()
	t.Cleanup(other.Close)
	if _, err := other.BeginReadStep(t.Context(), handle, scope); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("crossed grant: %v", err)
	}
	if _, err := read(first, beginFixtureReadStep(t, pool, "1", scope), page); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("competing Newest replaced a progressing slot: %v", err)
	}
	advanced := pagingTestBound(60)
	newest := PageRequest{Target: fake.Conversation, Watermark: advanced, Before: advanced.Sequence + 1}
	source := steppedDisplayFixture(t, pool, fake, advanced)
	checks := 0
	source.helper.checkPagingPin = func(ctx context.Context) error {
		checks++
		return ctx.Err()
	}
	// The separate final case changes the helper identity before it can enter
	// the lane. The original slot remains available to the genuine request.
	wrong := steppedDisplayFixture(t, pool, fake, advanced)
	wrong.helper.key.redactionRevision = "different-admission"
	if _, err := read(wrong, step, newest); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("crossed source accepted: %v", err)
	}
	_, err = read(source, step, newest)
	progress = publishFixtureProgress(t, err)
	if progress.Continuation == handle || checks != 2 {
		t.Fatalf("advance reused handle or lost its current pin checks: %d", checks)
	}
	if _, err := read(source, step, newest); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("duplicate request reached native pipe: %v", err)
	}
	done, err := read(source, beginFixtureReadStep(t, pool, progress.Continuation, scope), newest)
	if err != nil || done.Watermark != current || len(done.Rows) != 0 {
		t.Fatalf("terminal page didn't preserve the frozen cut: %+v, %v", done, err)
	}
	log := traffic(t, fake)
	if strings.Count(log, "display-messages") != 1 || strings.Count(log, "public-read 44 0") != 3 ||
		strings.Contains(log, "public-read 60") || checks != 4 {
		t.Fatalf("unexpected helper traffic or fresh checks: %q, %d", log, checks)
	}
}

func TestReadStepDisplayRejectsUnprovedProgress(t *testing.T) {
	for _, scenario := range []string{"public-step-cross", "public-step-stall"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, scenario)
			bound := pagingTestBound(44)
			source := steppedDisplayFixture(t, pool, fake, bound)
			page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			scope := [32]byte{1}
			_, err := source.ReadHistoryPage(beginFixtureReadStep(t, pool, "1", scope).Context(t.Context()), page)
			if scenario == "public-step-stall" {
				handle := publishFixtureProgress(t, err).Continuation
				_, err = source.ReadHistoryPage(beginFixtureReadStep(t, pool, handle, scope).Context(t.Context()), page)
			}
			if !errors.Is(err, ErrSourceLost) || len(pool.running) != 0 {
				t.Fatalf("bad progress kept a lane: %v", err)
			}
		})
	}
}

func TestReadStepCanceledExchangeRetiresChild(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fake := fakeAdmission(t, "public-step-cancel")
	bound := pagingTestBound(44)
	source := steppedDisplayFixture(t, pool, fake, bound)
	page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1}
	scope := [32]byte{1}
	_, err := source.ReadHistoryPage(beginFixtureReadStep(t, pool, "1", scope).Context(t.Context()), page)
	handle := publishFixtureProgress(t, err).Continuation
	step := beginFixtureReadStep(t, pool, handle, scope)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := source.ReadHistoryPage(step.Context(ctx), page)
		finished <- err
	}()
	awaitPagingTest(t, func() bool {
		return strings.Count(traffic(t, fake), "public-read") == 2
	})
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) || len(pool.running) != 0 {
		t.Fatalf("canceled step survived: %v", err)
	}
	if _, err := pool.BeginReadStep(t.Context(), handle, scope); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("canceled handle could be replayed: %v", err)
	}
}

func TestReadStepStrictTypedCoverageAndInvalidation(t *testing.T) {
	for _, stop := range []string{"complete", "discard", "expiry", "eviction"} {
		t.Run(stop, func(t *testing.T) {
			pool := newHelperPool(1, defaultHelperTimeout)
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, "paging-step-coverage")
			bound := pagingTestBound(40)
			source := pagingTestSource(t, pool, fake, bound)
			source.key.protected.turns, source.liveOlder = true, true
			scope := [32]byte{1}
			page := PageRequest{Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1}
			_, err := source.readProtectedPaging(beginFixtureReadStep(t, pool, "1", scope).Context(t.Context()), page)
			progress := publishFixtureProgress(t, err)
			step := beginFixtureReadStep(t, pool, progress.Continuation, scope)
			if step.Lane() != ReadStepStrict {
				t.Fatal("strict advance did not retain strict")
			}
			switch stop {
			case "complete":
				_, err = source.readProtectedPaging(step.Context(t.Context()), page)
				if !errors.Is(err, ErrProtectedUnsupported) {
					t.Fatalf("strict terminal coverage changed: %v", err)
				}
			case "discard":
				progress.Discard()
			case "expiry":
				pool.mu.Lock()
				step.slot.step.timer.Reset(time.Millisecond)
				pool.mu.Unlock()
				awaitPagingTest(t, func() bool {
					_, err := pool.BeginReadStep(t.Context(), progress.Continuation, scope)
					return errors.Is(err, ErrReadStepDenied)
				})
			case "eviction":
				if _, err := bindHelper(t, pool, fake).ReadHistoryPage(t.Context(), newestRequest(testView())); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := pool.BeginReadStep(t.Context(), progress.Continuation, scope); !errors.Is(err, ErrReadStepDenied) {
				t.Fatalf("old handle survived %s: %v", stop, err)
			}
		})
	}
}

func TestPublicDisplayReadyBindsReadStepOptIn(t *testing.T) {
	const session = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	prefix := `{"type":"display_ready","session":"` + session + `","timer_wakes":1`
	for _, tc := range []struct {
		name, fields string
		optedIn, ok  bool
	}{
		{name: "legacy", ok: true},
		{name: "matched pair", fields: `,"read_steps":1,"timer_due":1`, optedIn: true, ok: true},
		{name: "missing echo", fields: `,"timer_due":1`, optedIn: true},
		{name: "unsolicited echo", fields: `,"read_steps":1`},
		{name: "wrong type", fields: `,"read_steps":"1","timer_due":1`, optedIn: true},
		{name: "duplicate", fields: `,"read_steps":1,"read_steps":1,"timer_due":1`, optedIn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup, err := os.CreateTemp(t.TempDir(), "setup")
			if err != nil {
				t.Fatal(err)
			}
			defer setup.Close()
			child := historyChild{input: setup, output: bufio.NewReader(strings.NewReader(prefix + tc.fields + "}\n"))}
			err = child.readyPublicDisplay([]byte("{}\n"), session, tc.optedIn, tc.optedIn)
			if (err == nil) != tc.ok {
				t.Fatalf("display ready accepted=%t, want %t: %v", err == nil, tc.ok, err)
			}
		})
	}
}

func TestReadStepFreshGoalScopeRetiresAbandonedRead(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fake := fakeAdmission(t, "public-goal-step")
	bound := pagingTestBound(44)
	scope := [32]byte{1}
	bind := func(revision byte) publicDisplaySource {
		source := steppedDisplayFixture(t, pool, fake, bound)
		source.helper.member.objective = true
		source.helper.goalRead = goalReadIdentity{proof: [32]byte{revision}}
		return source
	}
	read := func(source publicDisplaySource) error {
		step := beginFixtureReadStep(t, pool, "1", scope)
		ctx := step.Context(t.Context())
		_, err := runPublicDisplayStep(ctx, source, false, step,
			readStepCursor{cut: bound, goal: source.helper.goalRead},
			publicDisplayRequest{Watermark: helperWatermark(bound), Through: bound.Sequence, InputSHA: source.inputSHA256},
			0, func(helperFields, publicDisplayRequest) (struct{}, error) { return struct{}{}, ErrSourceLost })
		return err
	}
	stale := bind(3)
	original := publishFixtureProgress(t, read(bind(1)))
	if err := read(stale); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("older admission evicted current Goal work: %v", err)
	}
	if err := read(bind(1)); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("competing read of the same Goal set evicted current work: %v", err)
	}
	current := requireFixtureProgress(t, read(bind(2)))
	if current.Continuation == original.Continuation {
		t.Fatal("fresh Goal revision reused an abandoned handle")
	}
	if _, err := pool.BeginReadStep(t.Context(), original.Continuation, scope); !errors.Is(err, ErrReadStepDenied) {
		t.Fatalf("abandoned Goal scope could still advance: %v", err)
	}
	if log := traffic(t, fake); strings.Count(log, "display-messages") != 2 || strings.Count(log, "public-read") != 2 {
		t.Fatalf("an invalid scope reached the helper: %q", log)
	}
}

func TestRoomReadProgressValidatesEarlierPrefix(t *testing.T) {
	bound := pagingTestBound(44)
	parked := pagingProgress{staged: 44, checked: 30}
	probing := pagingProgress{staged: 44, checked: 30, roomChecked: 5}
	for _, tc := range []struct {
		name, fields string
		prior        pagingProgress
		room         bool
		want         pagingProgress
	}{
		{name: "Room begins at same main cut", fields: `"staged":44,"checked":30,"room_checked":5`, prior: parked, room: true, want: probing},
		{name: "Room continues at same main cut", fields: `"staged":44,"checked":30,"room_checked":12`, prior: probing, room: true,
			want: pagingProgress{staged: 44, checked: 30, roomChecked: 12}},
		{name: "new candidate resets probe", fields: `"staged":44,"checked":31,"room_checked":1`, prior: probing, room: true,
			want: pagingProgress{staged: 44, checked: 31, roomChecked: 1}},
		{name: "ordinary advance omits completed probe", fields: `"staged":44,"checked":31`, prior: probing, room: true,
			want: pagingProgress{staged: 44, checked: 31}},
		{name: "ordinary Room progress", fields: `"staged":40,"checked":20`, room: true, want: pagingProgress{staged: 40, checked: 20}},
		{name: "ordinary non-Room progress", fields: `"staged":40,"checked":20`, want: pagingProgress{staged: 40, checked: 20}},
		{name: "strict or other display", fields: `"staged":44,"checked":30,"room_checked":5`},
		{name: "stationary", fields: `"staged":44,"checked":30,"room_checked":5`, prior: probing, room: true},
		{name: "regression", fields: `"staged":44,"checked":30,"room_checked":4`, prior: probing, room: true},
		{name: "dropped probe", fields: `"staged":44,"checked":30`, prior: probing, room: true},
		{name: "main cut moved backwards", fields: `"staged":44,"checked":29,"room_checked":12`, prior: probing, room: true},
		{name: "staging incomplete", fields: `"staged":43,"checked":30,"room_checked":5`, room: true},
		{name: "beyond cut", fields: `"staged":45,"checked":30,"room_checked":5`, room: true},
		{name: "candidate included", fields: `"staged":44,"checked":30,"room_checked":30`, room: true},
		{name: "zero", fields: `"staged":44,"checked":30,"room_checked":0`, room: true},
		{name: "null", fields: `"staged":44,"checked":30,"room_checked":null`, room: true},
		{name: "negative", fields: `"staged":44,"checked":30,"room_checked":-1`, room: true},
		{name: "decimal", fields: `"staged":44,"checked":30,"room_checked":1.5`, room: true},
		{name: "string", fields: `"staged":44,"checked":30,"room_checked":"1"`, room: true},
		{name: "extra key", fields: `"staged":44,"checked":30,"room_checked":5,"extra":1`, room: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := []byte(`{"type":"protected_progress","session":"fixture","request":{},"rows":[],` + tc.fields + "}")
			var fields helperFields
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			got, err := decodePagingProgressFrame(fields, bound, tc.prior, tc.room)
			if tc.want == (pagingProgress{}) {
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("invalid progress continued: %+v, %v", got, err)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("decoded progress = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
