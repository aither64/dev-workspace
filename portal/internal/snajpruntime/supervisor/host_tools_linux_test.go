//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

func TestHostToolDefinitions(t *testing.T) {
	first := HostTool{Name: "build", Description: "Check one build.", Parameters: map[string]any{"type": "object"},
		Call: func(context.Context, Observation, WorkerRequestRef, ownerlaunch.Owner, json.RawMessage) HostResult {
			t.Fatal("invoked an idle tool")
			return HostResult{}
		}}
	second := first
	second.Name = "weather"
	invalid := first
	invalid.Name = "host_nested"
	badSchema := second
	badSchema.Parameters = map[string]any{"type": "array"}
	legacy := first
	legacy.Name, legacy.LegacyTasks = "session_tasks", true
	for _, tc := range []struct {
		tools []HostTool
		valid bool
	}{
		{[]HostTool{first, second}, true}, {[]HostTool{first, first}, false},
		{[]HostTool{invalid}, false}, {[]HostTool{badSchema}, false},
		{[]HostTool{legacy}, true}, {[]HostTool{legacy, first}, false},
	} {
		native := ownerlaunch.Request{}
		channels, err := prepareHostTools(t.Context(), &native, tc.tools)
		started := startedWriterChannels{tools: channels}
		defer started.close()
		for i, c := range native.HostTools {
			defer c.File.Close()
			data := make([]byte, 32<<10)
			n, err := c.File.Read(data)
			want, _ := tc.tools[i].definition()
			if err != nil || c.Digest != sumHex(want) || !bytes.Equal(data[:n], want) || channels[i].tool.Name != tc.tools[i].Name {
				t.Fatal("channel order or digest changed", i, err)
			}
		}
		if (err == nil) != tc.valid || tc.valid && len(channels) != len(tc.tools) {
			t.Fatalf("definition admission %v: %v", tc.tools, err)
		}
	}
}

func TestHostToolReply(t *testing.T) {
	tool := HostTool{}
	object := json.RawMessage(`{"ok":true}`)
	for _, tc := range []struct {
		result HostResult
		want   string
	}{
		{HostResult{Status: "committed", Object: object}, `"output":{"ok":true}`},
		{HostResult{Status: "unknown", Text: "inspect first"}, `"output":"inspect first"`},
		{HostResult{Status: "committed", Text: strings.Repeat("x", reportCallBytes)}, `"status":"unknown"`},
		{HostResult{Status: "rejected", Object: object}, `"status":"unknown"`},
		{HostResult{Status: "committed", Object: json.RawMessage("[]")}, `"status":"unknown"`},
	} {
		packet := tool.reply(strings.Repeat("a", 32), tc.result)
		if len(packet) > reportCallBytes || !bytes.Contains(packet, []byte(tc.want)) {
			t.Fatalf("expected %s", tc.want)
		}
	}
}

func TestHostToolRefusalAndCancellation(t *testing.T) {
	for _, mode := range []string{"wrong owner", "wrong instance", "wrong tool", "bad turn", "arguments", "unexpected field", "cancel", "interrupted reply"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			parent, child, err := newWriterChannel()
			if err != nil {
				t.Fatal(err)
			}
			defer child.Close()
			owner := ownerlaunch.Owner{PID: int32(os.Getpid()), SessionID: "session", InstanceID: "instance"}
			call := map[string]any{"v": 2, "type": "call", "session": "session", "instance": "instance", "name": "read",
				"turn": strings.Repeat("a", 32), "call_id": strings.Repeat("b", 32), "arguments": map[string]any{}}
			switch mode {
			case "wrong owner":
				owner.PID++
			case "wrong instance":
				call["instance"] = "other"
			case "wrong tool":
				call["name"] = "other"
			case "bad turn":
				call["turn"] = "unverified"
			case "arguments":
				call["arguments"] = []string{}
			case "unexpected field":
				call["Name"] = "read"
			case "cancel":
				cancel()
			}
			if mode != "cancel" {
				packet, _ := json.Marshal(call)
				if _, err := child.Write(packet); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			witness := workerOutcomeWitness{receipt: WorkerReceipt{State: WorkerReady, Owner: owner}}
			serveHostCalls(ctx, hostChannel{HostTool{Name: "read"}, parent}, witness, func(ctx context.Context, _ string, _ json.RawMessage) HostResult {
				calls++
				child.Close()
				return HostResult{Status: "committed", Text: "saved"}
			})
			want := 0
			if mode == "interrupted reply" {
				want = 1
			}
			if calls != want {
				t.Fatalf("calls %d, want %d", calls, want)
			}
		})
	}
}
