package history

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestDisplayInputWindowExactFit(t *testing.T) {
	entry := PublicDisplayPrivateInput{Sequence: 10, PrivateInput: sessionview.PrivateInput{
		Literals: []string{"x"},
	}}
	frame, _, err := encodeDisplayInputWindow("private_inputs", 0, []PublicDisplayPrivateInput{entry})
	if err != nil {
		t.Fatal(err)
	}
	entry.PrivateInput.Literals[0] = strings.Repeat("x", helperSetupBytes-len(frame)+1)
	second := PublicDisplayPrivateInput{Sequence: 11, PrivateInput: sessionview.PrivateInput{Literals: []string{"y"}}}
	entries := []PublicDisplayPrivateInput{entry, second}
	frame, next, err := encodeDisplayInputWindow("private_inputs", 0, entries)
	if err != nil || len(frame) != helperSetupBytes || next != 1 {
		t.Fatalf("exact fit produced %d bytes for %d entries: %v", len(frame), next, err)
	}
	entries[0].PrivateInput.Literals[0] += "x"
	if frame, _, err := encodeDisplayInputWindow("private_inputs", 0, entries); err == nil || frame != nil {
		t.Fatal("sent a frame exceeding the exact line limit")
	}
}

func TestDisplayInputSetupKeepsExactFitInline(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	fake := fakeAdmission(t, "window-setup-boundary")
	bound := pagingTestBound(44)
	prepare := func(input sessionview.PrivateInput) publicDisplaySource {
		t.Helper()
		digest, err := input.Digest("synthetic original input")
		if err != nil {
			t.Fatal(err)
		}
		source, err := preparePublicDisplayScope(pagingTestSource(t, pool, fake, bound), PublicDisplayAdmission{
			ProtectedAdmission: ProtectedAdmission{Conversation: fake.Conversation, InitialSequence: 2},
			ReadSteps:          true, InputSHA256: strings.Repeat("a", 64),
			PrivateInputs: []PublicDisplayPrivateInput{{Sequence: 10, PrivateInput: input, SHA256: digest}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	input := sessionview.PrivateInput{Literals: []string{strings.Repeat("a", 16000), strings.Repeat("b", 16000), "c"}}
	start := prepare(input)
	input.Literals[2] = strings.Repeat("c", helperSetupBytes-len(start.helper.startup)+1)
	fit := prepare(input)
	if len(fit.helper.startup) != helperSetupBytes || !fit.windows.empty() {
		t.Fatalf("exact setup fit used a window: %d bytes", len(fit.helper.startup))
	}
	input.Literals[2] += "c"
	overflow := prepare(input)
	if len(overflow.windows.private) != 1 || len(overflow.helper.startup) >= helperSetupBytes {
		t.Fatal("first overflow did not commit the complete private annotation")
	}
}

func windowFixtureInputs(t *testing.T) ([]uint64, []PublicDisplayPrivateInput) {
	t.Helper()
	managed := make([]uint64, 7000)
	for i := range managed {
		managed[i] = 10000 + uint64(i)*2
	}
	private := make([]PublicDisplayPrivateInput, MaxPublicDisplayPrivateInputs+1)
	for i := range private {
		input := sessionview.PrivateInput{VisibleBytes: 4, Literals: []string{fmt.Sprintf("/test/fixture/uploads/%032x.txt", i)}}
		if i == 0 {
			input.Literals = make([]string, 50)
			for j := range input.Literals {
				input.Literals[j] = fmt.Sprintf("/home/test/.local/state/dev-workspaces/portal/workspace/uploads/%032x/%032x.abcdefghijklmnop", i, j)
			}
		}
		digest, err := input.Digest("text\nprivate generated paths")
		if err != nil {
			t.Fatal(err)
		}
		private[i] = PublicDisplayPrivateInput{Sequence: uint64(i) + 10, PrivateInput: input, SHA256: digest}
	}
	return managed, private
}

func TestReadStepDisplayWindowsRetainOffsetsAcrossCertifiedAppend(t *testing.T) {
	for _, scenario := range []string{"window-complete", "window-replay", "window-wrong-request", "window-digest", "window-premature"} {
		t.Run(scenario, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			fake := fakeAdmission(t, scenario)
			bound, later := pagingTestBound(24000), pagingTestBound(24002)
			managed, private := windowFixtureInputs(t)
			if scenario == "window-digest" {
				private[len(private)-1].SHA256 = strings.Repeat("a", 64)
			}
			admission := PublicDisplayAdmission{
				ProtectedAdmission: ProtectedAdmission{Conversation: fake.Conversation, InitialSequence: 2},
				ReadSteps:          true, TimerWakes: true, InputSHA256: strings.Repeat("a", 64),
				ManagedPlain: managed, PrivateInputs: private,
			}
			bind := func(cut Watermark) publicDisplaySource {
				t.Helper()
				source, err := preparePublicDisplayScope(pagingTestSource(t, pool, fake, cut), admission, nil)
				if err != nil {
					t.Fatal(err)
				}
				source.timerWakes = 1
				var setup publicDisplaySetup
				if err := json.Unmarshal(source.helper.startup, &setup); err != nil ||
					setup.PrivateInputsWindow == nil || setup.PrivateInputsWindow.Count != 529 ||
					setup.ManagedPlainWindow == nil || setup.ManagedPlainWindow.Count != 7000 ||
					setup.PrivateInputs != nil || setup.ManagedPlain != nil {
					t.Fatal("qualified overflow lost an inventory or retained an inline alternative")
				}
				return source
			}
			scope := [32]byte{1}
			first := beginFixtureReadStep(t, pool, "1", scope)
			_, err := bind(bound).ReadHistoryPage(first.Context(t.Context()), PageRequest{
				Target: fake.Conversation, Watermark: bound, Before: bound.Sequence + 1,
			})
			if scenario == "window-wrong-request" || scenario == "window-premature" {
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("invalid first native exchange: %v", err)
				}
				return
			}
			progress := publishFixtureProgress(t, err)
			resume := beginFixtureReadStep(t, pool, progress.Continuation, scope)
			page, err := bind(later).ReadHistoryPage(resume.Context(t.Context()), PageRequest{
				Target: fake.Conversation, Watermark: later, Before: later.Sequence + 1,
			})
			if scenario != "window-complete" {
				if !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
					t.Fatalf("invalid window produced rows: %v", err)
				}
				return
			}
			if err != nil || page.Watermark != bound || len(page.Rows) != 0 {
				t.Fatalf("windowed terminal page did not retain the cut: %+v, %v", page, err)
			}
			if log := traffic(t, fake); strings.Count(log, "display-messages") != 1 ||
				strings.Count(log, "public-read 24000 0") != 2 || !strings.Contains(log, "window-digests-ok") {
				t.Fatalf("windowed exchange restarted or skipped validation: %q", log)
			}
		})
	}
}

func TestDisplayInputSetupPreservesEmptyManagedInventory(t *testing.T) {
	empty := []uint64{}
	setup := publicDisplaySetup{
		ManagedPlain: &empty, PrivateInputs: []PublicDisplayPrivateInput{{
			Sequence: 10, SHA256: strings.Repeat("a", 64), PrivateInput: sessionview.PrivateInput{Literals: []string{"/test/file"}},
		}},
	}
	if windows, err := windowDisplayInputs(&setup); err != nil || setup.ManagedPlain == nil || setup.ManagedPlainWindow != nil ||
		len(*setup.ManagedPlain) != 0 || len(windows.private) != 1 || setup.PrivateInputsWindow == nil {
		t.Fatalf("window setup did not preserve the explicit empty managed inventory: %+v, %v", setup, err)
	}
}

type fixtureInputWindowState struct {
	offsets displayInputOffsets
	managed bytes.Buffer
	private bytes.Buffer
}

func (state *fixtureInputWindowState) read(input *bufio.Scanner, output *json.Encoder, log io.Writer,
	setup publicDisplaySetup, scenario, session string, request publicDisplayRequest, reads uint64,
) bool {
	echo := request
	if scenario == "window-wrong-request" {
		echo.Through--
	}
	if scenario == "window-premature" {
		return true
	}
	for _, kind := range []string{"private_inputs", "managed_plain"} {
		offset, commitment, material := &state.offsets.private, setup.PrivateInputsWindow, &state.private
		if kind == "managed_plain" {
			offset, commitment, material = &state.offsets.managed, setup.ManagedPlainWindow, &state.managed
		}
		for commitment != nil && *offset < commitment.Count {
			replay := *offset
			if scenario == "window-replay" && reads == 2 {
				replay = 0
			}
			if err := output.Encode(map[string]any{"type": "display_inputs_needed", "session": session, "request": echo, "kind": kind, "offset": replay}); err != nil ||
				!input.Scan() || len(input.Bytes())+1 > helperSetupBytes {
				return false
			}
			var received struct {
				Type, Kind string
				Offset     int
				Entries    []json.RawMessage
			}
			if json.Unmarshal(input.Bytes(), &received) != nil || received.Type != "display_inputs" ||
				received.Kind != kind || received.Offset != *offset || len(received.Entries) == 0 {
				return false
			}
			for _, entry := range received.Entries {
				if kind == "managed_plain" {
					var sequence uint64
					if json.Unmarshal(entry, &sequence) != nil {
						return false
					}
					material.Write(strconv.AppendUint(nil, sequence, 10))
				} else {
					var private PublicDisplayPrivateInput
					if json.Unmarshal(entry, &private) != nil {
						return false
					}
					digest, err := private.PrivateInput.Digest("text\nprivate generated paths")
					if err != nil {
						return false
					}
					fmt.Fprintf(material, "%d:%s", private.Sequence, digest)
				}
				material.WriteByte('\n')
			}
			*offset += len(received.Entries)
			if reads == 1 {
				break
			}
		}
		if commitment != nil && *offset > commitment.Count {
			return false
		}
	}
	if reads == 1 {
		return true
	}
	check := func(body []byte, commitment *displayInputCommitment) bool {
		digest := sha256.Sum256(body)
		return commitment != nil && commitment.SHA256 == hex.EncodeToString(digest[:])
	}
	if !check(state.managed.Bytes(), setup.ManagedPlainWindow) || !check(state.private.Bytes(), setup.PrivateInputsWindow) {
		_ = output.Encode(map[string]any{"type": "coverage_hold", "reason": "contradiction", "rows": []Row{}})
		return false
	}
	fmt.Fprintln(log, "window-digests-ok")
	return true
}
