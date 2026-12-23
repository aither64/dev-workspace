package hostcontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

const (
	instance         = "11111111-2222-4333-8444-555555555555"
	request          = "11111111-2222-4333-8444-aaaaaaaaaaaa"
	previous         = "11111111-2222-4333-8444-bbbbbbbbbbbb"
	boot             = "11111111-2222-4333-8444-cccccccccccc"
	group            = "/system.slice/workspace-snajpagent-session@" + instance + ".service"
	updateHelperPath = "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-addon/bin/workspace-snajpagent-update-host"
)

func testLayout(t *testing.T) (*Controller, supervisor.Descriptor, string) {
	t.Helper()
	root := t.TempDir()
	store := filepath.Join(root, "store")
	app := filepath.Join(store, strings.Repeat("a", 32)+"-fixture")
	dir := filepath.Join(root, "instances", instance)
	requestDir := filepath.Join(dir, "requests", request)
	for _, path := range []string{app, requestDir, filepath.Join(dir, "tmp"), filepath.Join(dir, "var-tmp")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	d := supervisor.Descriptor{Schema: 1, Workspace: root, Slug: "2026-12-11-fixture",
		Incarnation: strings.Repeat("b", 64), BindingRevision: 1, InstanceID: instance, RequestID: request, AppStorePath: app}
	c := &Controller{stateRoot: root, storeDir: store, helper: "/not-executed"}
	if err := os.Symlink(app, c.packageRoot(d)); err != nil {
		t.Fatal(err)
	}
	return c, d, filepath.Join(requestDir, "launch.json")
}

func testPrepare(t *testing.T, c *Controller, d supervisor.Descriptor) RequestRef {
	t.Helper()
	ref, err := c.Prepare(d, c.packageRoot(d))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestPrepareRetriesKeepExactSnapshot(t *testing.T) {
	c, d, path := testLayout(t)
	ref := testPrepare(t, c, d)
	data, expected, err := c.descriptorBytes(d)
	if err != nil || ref != expected {
		t.Fatalf("unexpected request ref: %v %v", ref, err)
	}
	original, err := os.Stat(path)
	if err != nil || original.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot permissions: %v %v", original, err)
	}
	if got := testPrepare(t, c, d); got != ref {
		t.Fatalf("same request changed ref: %v", got)
	}
	changed := d
	changed.BindingRevision++
	if _, err := c.Prepare(changed, c.packageRoot(d)); !errors.Is(err, ErrIdentity) {
		t.Fatalf("same ID with different descriptor: %v", err)
	}
	if err := c.ValidateRequest(d, ref); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(original, after) {
		t.Fatalf("retry replaced snapshot inode: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, data) {
		t.Fatalf("snapshot differs: %v", err)
	}
	if err := os.WriteFile(path, append(raw, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateRequest(d, ref); !errors.Is(err, ErrIdentity) {
		t.Fatalf("reopened differently hashed bytes: %v", err)
	}
}

func TestConcurrentPrepareCannotClobberARequest(t *testing.T) {
	c, d, path := testLayout(t)
	requests := []supervisor.Descriptor{d, d}
	requests[1].BindingRevision++
	start := make(chan struct{})
	type result struct {
		ref RequestRef
		err error
	}
	results := make(chan result, len(requests))
	for _, req := range requests {
		go func() {
			<-start
			ref, err := c.Prepare(req, c.packageRoot(req))
			results <- result{ref: ref, err: err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, ErrIdentity) {
		t.Fatalf("expected one winner and one scope refusal: %+v %+v", a, b)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var winner supervisor.Descriptor
	if err := json.Unmarshal(data, &winner); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateRequest(winner, a.ref); err != nil {
		t.Fatalf("winning request does not match the retained file: %v", err)
	}
}

func TestPrepareChecksCallerPackageRootAndOwnedDirectories(t *testing.T) {
	c, d, path := testLayout(t)
	if _, err := c.Prepare(d, d.AppStorePath); !errors.Is(err, ErrIdentity) {
		t.Fatalf("unverified root path accepted: %v", err)
	}
	link := c.packageRoot(d)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(d.Workspace, link); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prepare(d, link); !errors.Is(err, ErrIdentity) {
		t.Fatalf("wrong package-root target accepted: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight condition created a snapshot: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(d.AppStorePath, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prepare(d, link); !errors.Is(err, ErrIdentity) {
		t.Fatalf("nonprivate request directory accepted: %v", err)
	}
}

func invocation(ref RequestRef) InvocationRef {
	return InvocationRef{RequestRef: ref, BootID: boot, InvocationID: strings.Repeat("1", 32), ControlGroup: group}
}

func wire(t *testing.T, o HostObservation) []byte {
	t.Helper()
	data, err := json.Marshal(struct {
		Schema       int     `json:"schema"`
		InstanceID   string  `json:"instance_id"`
		RequestID    string  `json:"request_id"`
		Digest       string  `json:"digest"`
		Outcome      Outcome `json:"outcome"`
		BootID       string  `json:"boot_id,omitempty"`
		InvocationID string  `json:"invocation_id,omitempty"`
		ControlGroup string  `json:"control_group,omitempty"`
		MainPID      int     `json:"main_pid,omitempty"`
		ErrorCode    string  `json:"error_code,omitempty"`
	}{1, o.InstanceID, o.RequestID, o.Digest, o.Outcome, o.BootID, o.InvocationID, o.ControlGroup, o.MainPID, o.ErrorCode})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestStartInspectAndStopUseExactHelperReference(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := testPrepare(t, c, d)
	run := HostObservation{InvocationRef: invocation(ref), Outcome: Running, MainPID: 42}
	stopped := HostObservation{InvocationRef: invocation(ref), Outcome: Stopped}
	var calls [][]string
	c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
		if helper != c.helper {
			t.Fatalf("unexpected helper %s", helper)
		}
		calls = append(calls, args)
		if args[0] == "stop" {
			return wire(t, stopped), 0, nil
		}
		return wire(t, run), 0, nil
	}
	if got, err := c.Start(t.Context(), d, ref, nil); err != nil || got != run {
		t.Fatalf("host start: %v %v", got, err)
	}
	if got, err := c.Stop(t.Context(), invocation(ref)); err != nil || got != stopped {
		t.Fatalf("host stop: %v %v", got, err)
	}
	flags := []string{"--instance", instance, "--request", request, "--digest", ref.Digest}
	want := [][]string{append([]string{"start"}, flags...), append([]string{"inspect"}, flags...),
		append(append([]string{"stop"}, flags...), "--boot-id", boot, "--invocation-id", run.InvocationID)}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("helper arguments = %v, want %v", calls, want)
	}
	stale := invocation(ref)
	stale.InvocationID = strings.Repeat("2", 32)
	if _, err := c.Stop(t.Context(), stale); !errors.Is(err, ErrIdentity) {
		t.Fatalf("stale stop reference: %v", err)
	}
	if len(calls) != 4 || calls[3][0] != "inspect" {
		t.Fatalf("stale stop should only inspect: %v", calls)
	}

	run.Outcome, run.MainPID = Unknown, 0
	if _, err := c.Stop(t.Context(), invocation(ref)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unproved stop target: %v", err)
	}
	if len(calls) != 5 || calls[4][0] != "inspect" {
		t.Fatalf("unproved stop should only inspect: %v", calls)
	}
}

func TestSuccessorNeedsExactStoppedPredecessor(t *testing.T) {
	c, d, _ := testLayout(t)
	d.ReplacesRequestID = previous
	ref := testPrepare(t, c, d)
	prior := invocation(RequestRef{instance, previous, strings.Repeat("c", 64)})
	old := HostObservation{InvocationRef: prior, MainPID: 123, Outcome: Running}
	calls := []string{}
	c.run = func(_ context.Context, _ string, args []string) ([]byte, int, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "inspect":
			if args[4] != previous {
				t.Fatalf("inspected the wrong request: %v", args)
			}
			return wire(t, old), 0, nil
		case "start":
			return wire(t, HostObservation{InvocationRef: InvocationRef{RequestRef: ref, BootID: boot}, Outcome: Starting}), 0, nil
		default:
			t.Fatalf("unexpected args %v", args)
			return nil, 0, nil
		}
	}
	if _, err := c.Start(t.Context(), d, ref, &prior); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("live predecessor accepted: %v", err)
	}
	old.Outcome, old.MainPID = Stopped, 0
	old.InvocationID = strings.Repeat("2", 32)
	if _, err := c.Start(t.Context(), d, ref, &prior); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unrelated stopped predecessor accepted: %v", err)
	}
	old.InvocationRef = prior
	if got, err := c.Start(t.Context(), d, ref, &prior); err != nil || got.Outcome != Starting {
		t.Fatalf("exact stopped predecessor refused: %v %v", got, err)
	}
	if want := []string{"inspect", "inspect", "inspect", "start"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("successor helper calls = %v, want %v", calls, want)
	}
}

func TestInspectIsPassiveEvenWhenLaunchIsAbsent(t *testing.T) {
	c, d, path := testLayout(t)
	_, ref, err := c.descriptorBytes(d)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.run = func(_ context.Context, _ string, args []string) ([]byte, int, error) {
		calls++
		if args[0] != "inspect" {
			t.Fatalf("unexpected mutation: %v", args)
		}
		return wire(t, HostObservation{InvocationRef: InvocationRef{RequestRef: ref}, Outcome: Rejected, ErrorCode: "unknown_request"}), 1, nil
	}
	if got, err := c.Inspect(t.Context(), ref); err != nil || got.Outcome != Rejected || got.ErrorCode != "unknown_request" {
		t.Fatalf("inspect refusal: %v %v", got, err)
	}
	if _, err := os.Lstat(path); calls != 1 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspect was not passive: %d %v", calls, err)
	}
}

func TestInspectCurrentUsesOneExactPassiveRequest(t *testing.T) {
	c, d, path := testLayout(t)
	_, request, err := c.descriptorBytes(d)
	if err != nil {
		t.Fatal(err)
	}
	ref := invocation(request)
	running := HostObservation{InvocationRef: ref, Outcome: Running, MainPID: 42}
	stopped := HostObservation{InvocationRef: ref, Outcome: Stopped}
	want := []string{"inspect-current", "--instance", ref.InstanceID, "--request", ref.RequestID,
		"--digest", ref.Digest, "--boot-id", ref.BootID, "--invocation-id", ref.InvocationID}
	for _, expected := range []HostObservation{running, stopped} {
		calls := 0
		c.run = func(ctx context.Context, helper string, args []string) ([]byte, int, error) {
			calls++
			deadline, ok := ctx.Deadline()
			if helper != c.helper || !reflect.DeepEqual(args, want) ||
				!ok || time.Until(deadline) <= 0 || time.Until(deadline) > HelperTimeout {
				t.Fatalf("unexpected helper request: %s %v", helper, args)
			}
			return wire(t, expected), 0, nil
		}
		if got, err := c.InspectCurrent(t.Context(), ref); err != nil || got != expected {
			t.Fatalf("inspect current: %v %v", got, err)
		}
		if _, err := os.Lstat(path); calls != 1 || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inspect current was not passive: %d %v", calls, err)
		}
	}

	bad := ref
	bad.ControlGroup = "/system.slice/other.service"
	c.run = func(context.Context, string, []string) ([]byte, int, error) {
		t.Fatal("invalid or cancelled inspection reached the helper")
		return nil, 0, nil
	}
	if _, err := c.InspectCurrent(t.Context(), bad); !errors.Is(err, ErrIdentity) {
		t.Fatalf("invalid cgroup reference: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.InspectCurrent(ctx, ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled inspection: %v", err)
	}
}

func TestInspectCurrentRefusesUnprovedAndOlderHelperReplies(t *testing.T) {
	c, _, _ := testLayout(t)
	ref := invocation(RequestRef{instance, request, strings.Repeat("a", 64)})
	stopped := HostObservation{InvocationRef: ref, Outcome: Stopped}
	raw := wire(t, stopped)
	inexact := stopped
	inexact.InvocationID = strings.Repeat("2", 32)
	noInvocation := InvocationRef{RequestRef: ref.RequestRef}
	starting := HostObservation{InvocationRef: InvocationRef{RequestRef: ref.RequestRef, BootID: ref.BootID},
		Outcome: Starting}
	busy := HostObservation{InvocationRef: noInvocation, Outcome: Unknown, ErrorCode: "instance_busy"}
	superseded := HostObservation{InvocationRef: noInvocation, Outcome: Rejected, ErrorCode: "noncurrent_request"}
	for _, tc := range []struct {
		name string
		data []byte
		exit int
		want HostObservation
	}{
		{"older helper", []byte(`{"schema":1,"outcome":"rejected","error_code":"invalid_host_request"}`), 1, HostObservation{}},
		{"starting", wire(t, starting), 0, starting},
		{"busy", wire(t, busy), 0, busy},
		{"superseded", wire(t, superseded), 1, superseded},
		{"wrong boot", bytes.Replace(raw, []byte(ref.BootID), []byte(instance), 1), 0, HostObservation{}},
		{"wrong invocation", wire(t, inexact), 0, HostObservation{}},
		{"wrong digest", bytes.Replace(raw, []byte(ref.Digest), []byte(strings.Repeat("f", 64)), 1), 0, HostObservation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c.run = func(_ context.Context, _ string, args []string) ([]byte, int, error) {
				calls++
				if args[0] != "inspect-current" {
					t.Fatalf("unexpected fallback verb: %v", args)
				}
				return tc.data, tc.exit, nil
			}
			got, err := c.InspectCurrent(t.Context(), ref)
			if !errors.Is(err, ErrUnavailable) || calls != 1 {
				t.Fatalf("accepted unproved inspection: calls %d, error %v", calls, err)
			}
			if got != tc.want {
				t.Fatalf("unproved inspection result = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestInspectColdSeparatesSavedReadyFromHostProof(t *testing.T) {
	c, _, _ := testLayout(t)
	old := invocation(RequestRef{instance, previous, strings.Repeat("a", 64)})
	want := []string{"inspect-cold", "--instance", instance, "--request", previous,
		"--digest", old.Digest, "--boot-id", boot, "--invocation-id", old.InvocationID}
	for _, tc := range []struct {
		name        string
		fields      map[string]string
		exit        int
		unavailable bool
		recorded    bool
	}{
		{name: "boot-only ledger"},
		{name: "recorded", fields: map[string]string{"invocation_id": old.InvocationID, "control_group": group}, recorded: true},
		{name: "partial", fields: map[string]string{"invocation_id": old.InvocationID}, unavailable: true},
		{name: "empty pair", fields: map[string]string{"invocation_id": "", "control_group": ""}, unavailable: true},
		{name: "wrong invocation", fields: map[string]string{"invocation_id": strings.Repeat("2", 32), "control_group": group}, unavailable: true},
		{name: "same boot", fields: map[string]string{"current_boot_id": boot}, unavailable: true},
		{name: "wrong digest", fields: map[string]string{"digest": strings.Repeat("f", 64)}, unavailable: true},
		{name: "ordinary result", fields: map[string]string{"outcome": "stopped"}, unavailable: true},
		{name: "unexpected field", fields: map[string]string{"extra": "value"}, unavailable: true},
		{name: "helper rejection", fields: map[string]string{"outcome": "rejected"}, exit: 1, unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := map[string]any{
				"schema": 1, "instance_id": instance, "request_id": previous, "digest": old.Digest,
				"boot_id": boot, "outcome": "cold", "current_boot_id": instance,
			}
			for key, value := range tc.fields {
				reply[key] = value
			}
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c.run = func(ctx context.Context, helper string, args []string) ([]byte, int, error) {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > HelperTimeout || helper != c.helper || !reflect.DeepEqual(args, want) {
					t.Fatalf("unexpected cold inspection: %q %v", helper, args)
				}
				return raw, tc.exit, nil
			}
			got, err := c.InspectCold(t.Context(), old)
			if calls != 1 {
				t.Fatalf("cold inspection performed %d calls", calls)
			}
			if tc.unavailable {
				if !errors.Is(err, ErrUnavailable) || got != (ColdObservation{}) {
					t.Fatalf("unproved cold result: %+v %v", got, err)
				}
			} else if err != nil || got != (ColdObservation{old, instance, tc.recorded}) {
				t.Fatalf("cold result: %+v %v", got, err)
			}
		})
	}
}

func TestStartColdUsesOneFencedIssueAndPassiveReconciliation(t *testing.T) {
	c, d, _ := testLayout(t)
	d.ReplacesRequestID = previous
	ref := testPrepare(t, c, d)
	old := invocation(RequestRef{instance, previous, strings.Repeat("a", 64)})
	cold := ColdObservation{Predecessor: old, CurrentBootID: instance}
	expected := HostObservation{
		InvocationRef: InvocationRef{ref, instance, strings.Repeat("2", 32), group},
		Outcome:       Running, MainPID: 42,
	}
	want := []string{"start-cold", "--instance", instance, "--request", request, "--digest", ref.Digest,
		"--boot-id", boot, "--invocation-id", old.InvocationID, "--predecessor-request", previous,
		"--predecessor-digest", old.Digest, "--current-boot-id", instance}
	calls, admissions := 0, 0
	refusal := errors.New("caller admission refused")
	admitted := false
	c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
		calls++
		if helper != c.helper || admissions != 2 {
			t.Fatalf("helper was not invoked after admission: %d %v", admissions, args)
		}
		if calls == 1 {
			if !reflect.DeepEqual(args, want) {
				t.Fatalf("unexpected issue: %v", args)
			}
			return nil, 0, errors.New("reply lost")
		}
		if calls != 2 || !reflect.DeepEqual(args, []string{"inspect", "--instance", instance, "--request", request, "--digest", ref.Digest}) {
			t.Fatalf("unexpected continuation: %v", args)
		}
		return wire(t, expected), 0, nil
	}
	bound, err := c.WithStartAdmission(func(context.Context) error {
		admissions++
		if !admitted {
			return refusal
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.StartCold(t.Context(), d, ref, ColdObservation{Predecessor: old, CurrentBootID: boot}); !errors.Is(err, ErrIdentity) {
		t.Fatalf("accepted same boot: %v", err)
	}
	bad := ref
	bad.Digest = old.Digest
	if _, err := bound.StartCold(t.Context(), d, bad, cold); !errors.Is(err, ErrIdentity) {
		t.Fatalf("accepted unstaged request: %v", err)
	}
	if calls != 0 || admissions != 0 {
		t.Fatal("invalid start reached admission or helper")
	}
	if _, err := bound.StartCold(t.Context(), d, ref, cold); !errors.Is(err, refusal) || calls != 0 {
		t.Fatalf("start ignored caller refusal: %v", err)
	}
	admitted = true
	if _, err := bound.StartCold(t.Context(), d, ref, cold); !errors.Is(err, ErrUnavailable) || calls != 1 {
		t.Fatalf("lost reply retried or accepted: %v", err)
	}
	if got, err := bound.Inspect(t.Context(), ref); err != nil || got != expected {
		t.Fatalf("passive reconciliation: %+v %v", got, err)
	}
}

func TestStartUpdateUsesExactStoppedPredecessorAndFencesIssue(t *testing.T) {
	c, descriptor, _ := testLayout(t)
	descriptor.ReplacesRequestID = previous
	ref := testPrepare(t, c, descriptor)
	old := invocation(RequestRef{instance, previous, strings.Repeat("a", 64)})
	stopped := HostObservation{InvocationRef: old, Outcome: Stopped}
	running := HostObservation{InvocationRef: InvocationRef{ref, instance, strings.Repeat("2", 32), group},
		Outcome: Running, MainPID: 42}
	inspect := []string{"inspect-current", "--instance", instance, "--request", previous,
		"--digest", old.Digest, "--boot-id", boot, "--invocation-id", old.InvocationID}
	issue := []string{"start-update", "--instance", instance, "--request", request, "--digest", ref.Digest,
		"--boot-id", boot, "--invocation-id", old.InvocationID, "--predecessor-request", previous, "--predecessor-digest", old.Digest}
	var calls []string
	stillRunning := HostObservation{InvocationRef: old, Outcome: Running, MainPID: 42}
	observed := stillRunning
	c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "inspect-current":
			if helper != c.helper || !reflect.DeepEqual(args, inspect) {
				t.Fatalf("inspect-current = %v", args)
			}
			return wire(t, observed), 0, nil
		case "start-update":
			if helper != updateHelperPath || !reflect.DeepEqual(args, issue) {
				t.Fatalf("start-update = %v", args)
			}
			return nil, 0, errors.New("lost start response")
		case "inspect":
			if helper != c.helper {
				t.Fatal("successor read used the additive helper")
			}
			return wire(t, running), 0, nil
		default:
			t.Fatalf("unplanned helper call %v", args)
			return nil, 0, nil
		}
	}
	refused := errors.New("caller fence withdrawn")
	var admissionErr error
	bound, err := c.WithStartAdmission(func(context.Context) error { return admissionErr })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.StartUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, ErrUnavailable) || len(calls) != 0 {
		t.Fatalf("missing additive helper: %v, %v", err, calls)
	}
	bound, err = bound.WithRecoveryHelper("/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-fixture/bin/workspace-snajpagent-update-host")
	if err != nil {
		t.Fatal(err)
	}
	bound, err = bound.WithUpdateHelper(updateHelperPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bound.StartUpdate(t.Context(), descriptor, ref, invocation(ref)); !errors.Is(err, ErrIdentity) || len(calls) != 0 {
		t.Fatalf("crossed predecessor: %v, %v", err, calls)
	}
	if _, err := bound.StartUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, ErrUnavailable) ||
		!slices.Equal(calls, []string{"inspect-current"}) {
		t.Fatalf("running predecessor: %v, %v", err, calls)
	}
	observed, admissionErr = stopped, refused
	if _, err := bound.StartUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, refused) ||
		!slices.Equal(calls, []string{"inspect-current", "inspect-current"}) {
		t.Fatalf("withdrawn authority: %v, %v", err, calls)
	}
	admissionErr = nil
	if _, err := bound.StartUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, ErrUnavailable) ||
		!slices.Equal(calls, []string{"inspect-current", "inspect-current", "inspect-current", "start-update"}) {
		t.Fatalf("lost response: %v, %v", err, calls)
	}
	if out, err := bound.Inspect(t.Context(), ref); out != running || err != nil {
		t.Fatalf("exact successor inspect: %+v, %v", out, err)
	}
	issue = append(issue, "--repair-snapshot")
	socket := filepath.Join(c.stateRoot, "instances", instance, "control.sock")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if _, err := bound.RepairUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, ErrUnavailable) ||
		!slices.Equal(calls, []string{"inspect-current"}) {
		t.Fatalf("repair with a socket should hold before the helper: %v, %v", calls, err)
	}
	if err := os.Remove(socket); err != nil {
		t.Fatalf("repair altered the socket: %v", err)
	}
	if _, err := bound.RepairUpdate(t.Context(), descriptor, ref, old); !errors.Is(err, ErrUnavailable) ||
		!slices.Equal(calls, []string{"inspect-current", "inspect-current", "start-update"}) {
		t.Fatalf("repair should send the exact guarded invocation once: %v, %v", calls, err)
	}
}

func TestUpdateHelperReadinessRequiresExactPrivilegedReply(t *testing.T) {
	c, _, _ := testLayout(t)
	c, err := c.WithUpdateHelper(updateHelperPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []struct {
		data string
		exit int
		ok   bool
	}{
		{`{"schema":2,"outcome":"update_ready"}`, 0, true},
		{`{"schema":1,"outcome":"update_ready"}`, 0, false},
		{`{"schema":1,"outcome":"invalid_host_request"}`, 1, false},
		{`{"schema":2,"outcome":"update_ready","request_id":"unexpected"}`, 0, false},
		{"", 1, false},
	} {
		c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
			if helper != updateHelperPath || !slices.Equal(args, []string{"start-update"}) {
				t.Fatalf("readiness may not address an instance: %s %v", helper, args)
			}
			return []byte(response.data), response.exit, nil
		}
		if err := c.CheckUpdateHelper(t.Context()); (err == nil) != response.ok {
			t.Fatalf("readiness for %q/%d: %v", response.data, response.exit, err)
		}
	}
}

func TestHostReplyRefusesMalformedOrUnboundResult(t *testing.T) {
	ref := RequestRef{instance, request, strings.Repeat("a", 64)}
	active := HostObservation{InvocationRef: invocation(ref), Outcome: Running, MainPID: 42}
	raw := wire(t, active)
	for _, tc := range []struct {
		name string
		data []byte
		exit int
	}{
		{"duplicate", bytes.Replace(raw, []byte(`"schema":1`), []byte(`"schema":1,"schema":1`), 1), 0},
		{"case alias", bytes.Replace(raw, []byte(`"schema"`), []byte(`"Schema"`), 1), 0},
		{"wrong request", bytes.Replace(raw, []byte(request), []byte(previous), 1), 0},
		{"foreign cgroup", bytes.Replace(raw, []byte(group), []byte("/system.slice/other.service"), 1), 0},
		{"absent process", bytes.Replace(raw, []byte(`"main_pid":42`), []byte(`"main_pid":0`), 1), 0},
		{"null", bytes.Replace(raw, []byte(`"main_pid":42`), []byte(`"main_pid":null`), 1), 0},
		{"trailing data", append(append([]byte(nil), raw...), []byte("{}")...), 0},
		{"output too large", bytes.Repeat([]byte(" "), replyLimit+1), 0},
		{"unexpected exit", raw, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeHostReply(tc.data, tc.exit, ref); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("accepted inexact result: %v", err)
			}
		})
	}
}

func TestHelperOutputBoundsReaderCopy(t *testing.T) {
	var out boundedOutput
	source := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", replyLimit*2))}
	if _, err := io.Copy(&out, source); err != nil {
		t.Fatal(err)
	}
	if !out.overflow || out.buffer.Len() != replyLimit {
		t.Fatalf("oversized helper reply retained %d bytes; overflow flag=%v", out.buffer.Len(), out.overflow)
	}
}

func TestReadinessRequiresAuthenticatedExactSupervisor(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := testPrepare(t, c, d)
	host := HostObservation{InvocationRef: invocation(ref), Outcome: Running, MainPID: 42}
	peer := AuthenticatedPeer{UID: 1000, PID: 42, PIDStart: "12345"}
	observation := supervisor.Observation{Version: 1, Descriptor: d, Digest: ref.Digest, BootID: boot,
		InvocationID: host.InvocationID, ControlGroup: group, PID: peer.PID, PIDStart: peer.PIDStart}
	if err := c.VerifyReady(d, host, observation, peer, 1000); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyReady(d, host, supervisor.Observation{}, peer, 1000); !errors.Is(err, ErrIdentity) {
		t.Fatalf("native running alone gave readiness: %v", err)
	}
	for name, modify := range map[string]func(*supervisor.Observation, *AuthenticatedPeer){
		"descriptor drift": func(o *supervisor.Observation, _ *AuthenticatedPeer) { o.Descriptor.BindingRevision++ },
		"invocation drift": func(o *supervisor.Observation, _ *AuthenticatedPeer) { o.InvocationID = strings.Repeat("2", 32) },
		"pid reuse":        func(_ *supervisor.Observation, p *AuthenticatedPeer) { p.PIDStart = "12346" },
		"unexpected uid":   func(_ *supervisor.Observation, p *AuthenticatedPeer) { p.UID++ },
	} {
		t.Run(name, func(t *testing.T) {
			o, p := observation, peer
			modify(&o, &p)
			if err := c.VerifyReady(d, host, o, p, 1000); !errors.Is(err, ErrIdentity) {
				t.Fatalf("accepted inexact supervisor readiness: %v", err)
			}
		})
	}
}

// The fixture holds the same caller-owned lock order through synchronous calls.
func holdStartFixtureLocks(t *testing.T, slug string) (*os.File, func() error, func()) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "transition.lock")
	transition, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transition.Close() })
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	authority := filepath.Join(root, "authority")
	if err := os.Mkdir(authority, 0o700); err != nil {
		t.Fatal(err)
	}
	creation, err := session.LockCreation(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = creation.Close() })
	runtime, err := session.LockRuntimeExclusive(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	check := func() error {
		if err := unix.Flock(int(writer.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("transition EX was not excluded: %v", err)
		}
		for _, take := range []func(string, string) (*session.RuntimeLock, error){session.LockCreation, session.LockRuntimeExclusive} {
			lock, err := take(authority, slug)
			if lock != nil {
				_ = lock.Close()
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				return fmt.Errorf("destination EX was not excluded: %v", err)
			}
		}
		return nil
	}
	release := func() {
		_ = runtime.Close()
		_ = creation.Close()
		_ = transition.Close()
	}
	return writer, check, release
}

func TestBoundHostStartRechecksAtHelperRunner(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := testPrepare(t, c, d)
	if bound, err := c.WithStartAdmission(nil); !errors.Is(err, ErrIdentity) || bound != nil {
		t.Fatalf("nil admission returned a bound controller: %v", err)
	}
	writer, checkLocks, release := holdStartFixtureLocks(t, d.Slug)
	admissionDenied := errors.New("fixture admission withdrawn")
	run := HostObservation{InvocationRef: invocation(ref), Outcome: Running, MainPID: 42}
	stopped := HostObservation{InvocationRef: invocation(ref), Outcome: Stopped}
	var calls []string
	var checkCount int
	var permit, loseReply bool
	c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "start":
			if helper != c.helper || !reflect.DeepEqual(args, []string{"start", "--instance", ref.InstanceID,
				"--request", ref.RequestID, "--digest", ref.Digest}) {
				t.Fatalf("changed helper scope: %s %v", helper, args)
			}
			if err := checkLocks(); err != nil {
				t.Fatal(err)
			}
			if loseReply {
				return nil, -1, io.ErrUnexpectedEOF
			}
		case "stop":
			return wire(t, stopped), 0, nil
		}
		return wire(t, run), 0, nil
	}
	bound, err := c.WithStartAdmission(func(ctx context.Context) error {
		checkCount++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("runner admission lacks the helper budget")
		}
		if !permit {
			return admissionDenied
		}
		return checkLocks()
	})
	if err != nil {
		t.Fatal(err)
	}
	stale := ref
	stale.Digest = strings.Repeat("b", 64)
	if _, err := bound.Start(t.Context(), d, stale, nil); !errors.Is(err, ErrIdentity) || checkCount != 0 {
		t.Fatalf("runner admission ran before exact request validation: %v", err)
	}
	if _, err := bound.Start(t.Context(), d, ref, nil); !errors.Is(err, admissionDenied) || len(calls) != 0 || checkCount != 1 {
		t.Fatalf("denied helper was invoked: calls=%v checks=%d err=%v", calls, checkCount, err)
	}
	if _, err := bound.Stop(t.Context(), invocation(ref)); err != nil || checkCount != 1 ||
		!reflect.DeepEqual(calls, []string{"inspect", "stop"}) {
		t.Fatalf("Start guard altered Inspect or Stop: calls=%v checks=%d err=%v", calls, checkCount, err)
	}
	permit = true
	if got, err := bound.Start(t.Context(), d, ref, nil); err != nil || got != run || checkCount != 2 {
		t.Fatalf("admitted helper result: %+v, checks=%d, %v", got, checkCount, err)
	}
	loseReply = true
	if _, err := bound.Start(t.Context(), d, ref, nil); !errors.Is(err, ErrUnavailable) || checkCount != 3 {
		t.Fatalf("lost helper reply became known: %v", err)
	}
	if !reflect.DeepEqual(calls, []string{"inspect", "stop", "start", "start"}) || c.admitStart != nil {
		t.Fatalf("helper was retried or the original controller changed: %v", calls)
	}
	release()
	if err := unix.Flock(int(writer.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("writer did not acquire EX after dispatch release: %v", err)
	}
	// Reverse order: the writer has EX before a new caller takes SH.
	transition, err := os.OpenFile(writer.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("dispatch acquired SH ahead of the writer: %v", err)
	}
	permit = false
	if err := unix.Flock(int(writer.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	authority := filepath.Join(filepath.Dir(writer.Name()), "authority")
	creation, err := session.LockCreation(authority, d.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer creation.Close()
	runtime, err := session.LockRuntimeExclusive(authority, d.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if _, err := bound.Start(t.Context(), d, ref, nil); !errors.Is(err, admissionDenied) ||
		len(calls) != 4 || checkCount != 4 {
		t.Fatalf("earlier withdrawal reached the helper: calls=%v checks=%d err=%v", calls, checkCount, err)
	}
}

func TestUpdateStopChecksExactInvocationBeforeIssue(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := invocation(testPrepare(t, c, d))
	running := HostObservation{InvocationRef: ref, Outcome: Running, MainPID: 42}
	lost := errors.New("lost Stop reply")
	failedWrite := errors.New("could not establish durable Stop intent")
	for _, tc := range []struct {
		name      string
		admitErr  error
		cancel    bool
		stopCalls int
		want      error
	}{
		{name: "could not publish", admitErr: failedWrite, want: failedWrite},
		{name: "canceled after durable publication", cancel: true, want: context.Canceled},
		{name: "lost reply after possible issue", stopCalls: 1, want: ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			c.run = func(_ context.Context, helper string, args []string) ([]byte, int, error) {
				if helper != c.helper || !reflect.DeepEqual(args, hostArgs(args[0], ref.RequestRef, &ref)) {
					t.Fatalf("changed conditional Stop reference: %v", args)
				}
				calls = append(calls, args[0])
				if args[0] == "inspect-current" {
					return wire(t, running), 0, nil
				}
				return nil, 0, lost
			}
			admitted := 0
			_, err := c.StopChecked(ctx, t.Context(), ref, func(_ context.Context, got HostObservation) error {
				admitted++
				if !reflect.DeepEqual(calls, []string{"inspect-current"}) || got != running {
					t.Fatalf("admission ran without fresh exact inspection: %v", calls)
				}
				if tc.cancel {
					cancel()
				}
				return tc.admitErr
			})
			if admitted != 1 || !errors.Is(err, tc.want) || len(calls) != 1+tc.stopCalls ||
				tc.stopCalls == 1 && calls[1] != "stop" {
				t.Fatalf("admission=%d, calls=%v, error=%v", admitted, calls, err)
			}
		})
	}
}

type pendingStopDeadline struct {
	context.Context
	deadline time.Time
}

func (c pendingStopDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

func TestUpdateStopFencesDeadlineBeforeTimerDelivery(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := invocation(testPrepare(t, c, d))
	expired := pendingStopDeadline{Context: t.Context(), deadline: time.Now()}
	c.run = func(context.Context, string, []string) ([]byte, int, error) {
		t.Fatal("expired admission reached the installed helper")
		return nil, 1, nil
	}
	_, err := c.StopChecked(expired, t.Context(), ref, func(context.Context, HostObservation) error {
		t.Fatal("expired admission reached Stop intent publication")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired admission = %v", err)
	}
}

func TestUpdateStopAdmissionClock(t *testing.T) {
	c, d, _ := testLayout(t)
	ref := invocation(testPrepare(t, c, d))
	running := HostObservation{InvocationRef: ref, Outcome: Running, MainPID: 42}
	stopped := HostObservation{InvocationRef: ref, Outcome: Stopped}
	for _, tc := range []struct {
		name                                      string
		fromStart, inspect, publication, teardown time.Duration
		admissions, issues                        int
		want                                      error
	}{
		{name: "natural early", fromStart: 2 * time.Second, admissions: 1, issues: 1},
		{name: "late permitted issue completes after cap", fromStart: 299 * time.Second,
			teardown: 2 * time.Second, admissions: 1, issues: 1},
		{name: "exact hard cap", fromStart: 300 * time.Second, want: context.DeadlineExceeded},
		{name: "Inspect crosses cap", fromStart: 285 * time.Second,
			inspect: 15 * time.Second, want: context.DeadlineExceeded},
		{name: "publication crosses cap", fromStart: 285 * time.Second,
			publication: 15 * time.Second, admissions: 1, want: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				admission, cancel := context.WithDeadline(t.Context(), time.Now().Add(300*time.Second))
				defer cancel()
				time.Sleep(tc.fromStart)
				admissions, issues := 0, 0
				c.run = func(ctx context.Context, helper string, args []string) ([]byte, int, error) {
					if helper != c.helper || !slices.Equal(args, hostArgs(args[0], ref.RequestRef, &ref)) {
						t.Fatal("conditional Stop changed helper or invocation")
					}
					switch args[0] {
					case "inspect-current":
						time.Sleep(tc.inspect)
						return wire(t, running), 0, nil
					case "stop":
						if admission.Err() != nil {
							t.Fatal("expired live Stop reached the runner")
						}
						issues++
						time.Sleep(tc.teardown)
						if ctx.Err() != nil {
							t.Fatal("admission deadline canceled admitted teardown")
						}
						return wire(t, stopped), 0, nil
					default:
						t.Fatal("unexpected helper")
						return nil, 1, nil
					}
				}
				_, err := c.StopChecked(admission, t.Context(), ref, func(ctx context.Context, got HostObservation) error {
					if ctx != admission || got != running {
						t.Fatal("publication received a different context or host")
					}
					admissions++
					time.Sleep(tc.publication)
					return nil
				})
				if !errors.Is(err, tc.want) || admissions != tc.admissions || issues != tc.issues {
					t.Fatalf("admissions=%d issues=%d err=%v", admissions, issues, err)
				}
			})
		})
	}
}
