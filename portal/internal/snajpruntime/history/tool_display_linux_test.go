package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestProtectedToolDisplay(t *testing.T) {
	const start = `{"id":"event/20/tool_started","role":"tool","text":"Tool started","tool":{"name":"exec_command","start_seq":20}}`
	const finish = `{"id":"event/23/tool_finished","role":"tool","text":"Tool finished","tool":{"name":"exec_command","start_seq":20,"status":"failed","duration_ms":0,"exit_code":7}}`
	rows, err := readHelperRowsWithTools(json.RawMessage("["+start+","+finish+"]"), true, true)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := projectRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].ItemID != "event/20/tool_started" || entries[0].Text != "Tool started" ||
		entries[0].Summary != "exec_command" || entries[0].Activity.Status != "started" ||
		entries[0].Details != `{"startSeq":20}` ||
		entries[1].ItemID != "event/23/tool_finished" || entries[1].Text != "Tool finished" ||
		entries[1].Summary != "exec_command" || entries[1].Activity.Status != "failed" ||
		entries[1].Details != `{"startSeq":20,"status":"failed","durationMs":0,"exitCode":7}` {
		t.Fatalf("unexpected tool projection: %+v", entries)
	}
	if _, err := readHelperRows(json.RawMessage("["+start+"]"), true); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("tool metadata on a legacy read: %v", err)
	}

	for name, row := range map[string]string{
		"crossed start":   strings.Replace(start, `"start_seq":20`, `"start_seq":21`, 1),
		"crossed finish":  strings.Replace(finish, `"start_seq":20`, `"start_seq":23`, 1),
		"unknown builtin": strings.Replace(start, "exec_command", "mcp_example", 1),
		"non-tool role":   strings.Replace(start, `"role":"tool"`, `"role":"assistant"`, 1),
		"extra field":     strings.Replace(start, `"start_seq":20`, `"start_seq":20,"argv":[]`, 1),
		"duplicate field": strings.Replace(start, `"start_seq":20`, `"start_seq":20,"start_seq":20`, 1),
		"null value":      strings.Replace(finish, `"duration_ms":0`, `"duration_ms":null`, 1),
		"unsafe duration": strings.Replace(finish, `"duration_ms":0`, `"duration_ms":9007199254740992`, 1),
		"unexpected exit": strings.Replace(finish, `"status":"failed"`, `"status":"running"`, 1),
		"out of range":    strings.Replace(finish, `"exit_code":7`, `"exit_code":2147483648`, 1),
		"missing exit":    strings.Replace(finish, `,"exit_code":7`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readHelperRowsWithTools(json.RawMessage("["+row+"]"), true, true); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("accepted invalid disclosure: %v", err)
			}
		})
	}
}

func TestProtectedToolDisplayKeepsRunningOutcome(t *testing.T) {
	const wire = `[{"id":"event/23/tool_finished","role":"tool","text":"Tool finished","tool":{"name":"write_stdin","start_seq":20,"status":"running","duration_ms":10}}]`
	rows, err := readHelperRowsWithTools(json.RawMessage(wire), true, true)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := projectRows(rows)
	if err != nil || len(entries) != 1 || entries[0].Activity.Status != "running" ||
		entries[0].Details != `{"startSeq":20,"status":"running","durationMs":10}` {
		t.Fatalf("running outcome changed: %+v %v", entries, err)
	}
}

func TestProtectedToolOperation(t *testing.T) {
	const wire = `[{"id":"event/20/tool_started","role":"tool","text":"Tool started","tool":{"name":"exec_command","start_seq":20,"operation":{"command_prefix":"git status","yield_ms":0,"timeout_ms":1000}}}]`
	rows, err := readHelperRowsWithTools(json.RawMessage(wire), true, true)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := projectRows(rows)
	if err != nil || len(entries) != 1 ||
		entries[0].Details != `{"startSeq":20,"operation":{"commandPrefix":"git status","timeoutMs":1000,"yieldMs":0}}` {
		t.Fatalf("unexpected operation projection: %+v %v", entries, err)
	}

	for _, test := range []struct {
		name, details string
		valid         bool
	}{
		{"read_file", `{"start_line":2,"end_line":4,"file_name":"README.md"}`, true},
		{"read_file", `{"paths":["./fixture-dir/file name.txt"],"start_line":2,"end_line":4}`, true},
		{"list_files", `{"recursive":false,"limit":1000}`, true},
		{"write_stdin", `{"stdin_action":"inputAndClose"}`, true},
		{"apply_patch", `{"added_files":0,"updated_files":1,"deleted_files":0}`, true},
		{"apply_patch", `{"added_files":1,"updated_files":0,"deleted_files":1,"paths":["nest/old","./nest/new"]}`, true},
		{"apply_patch", `{"added_files":1,"updated_files":0,"deleted_files":1,"paths":["nest/only"]}`, false},
		{"read_file", `{"start_line":4,"end_line":2}`, false},
		{"read_file", `{"file_name":"private.txt"}`, false},
		{"read_file", `{"paths":[""]}`, false},
		{"read_file", `{"paths":["a","b"]}`, false},
		{"read_file", `{"paths":["a\nb"]}`, false},
		{"exec_command", `{"command":["printf","fixture"]}`, false},
		{"exec_command", `{"command":"printf\u001b"}`, false},
		{"exec_command", `{"command":"a","command":"b"}`, false},
		{"write_stdin", `{"command":"not a recorded command"}`, false},
		{"grep", `{"pattern":"private"}`, false},
		{"read_file", `{"file_name":"README.md","file_type":"markdown"}`, false},
		{"exec_command", `{"command_prefix":"git status; secret"}`, false},
		{"exec_command", `{"yield_ms":4294967296}`, false},
		{"write_stdin", `{"stdin_action":"secret"}`, false},
		{"apply_patch", `{"added_files":256,"updated_files":1,"deleted_files":0}`, false},
		{"apply_patch", `{"added_files":1}`, false},
		{"apply_patch", `{"added_files":0,"updated_files":0,"deleted_files":0}`, false},
	} {
		if got := decodeToolOperation(json.RawMessage(test.details), test.name); (got != nil) != test.valid {
			t.Errorf("%s %s: accepted=%t want=%t", test.name, test.details, got != nil, test.valid)
		}
	}
}

func TestProtectedToolDisplayLiteralBudget(t *testing.T) {
	const command = "sed -n p /dev/null && printf '%s' '<fixture>'; exit 7"
	for _, test := range []struct {
		name, command string
		show          bool
	}{
		{"compound", command, true},
		{"unicode", "printf '%s' 'café\u2028🌿'", true},
		{"inner JSON exceeds budget", "printf '%s' '" + strings.Repeat("é", 104) + "'", false},
		{"outer JSON exceeds budget", "printf '%s' '" + strings.Repeat("&", 85) + "'", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Represent native compact JSON, which does not escape HTML scalars.
			wireCommand, err := json.Marshal(test.command)
			if err != nil {
				t.Fatal(err)
			}
			wire := fmt.Sprintf(`[{"id":"event/23/tool_finished","role":"tool","text":"Tool finished",
				"tool":{"name":"exec_command","start_seq":20,"status":"failed","duration_ms":42,
				"exit_code":7,"operation":{"command":%s,"timeout_ms":1500}}}]`, wireCommand)
			rows, err := readHelperRowsWithTools(json.RawMessage(wire), true, true)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := projectRows(rows)
			if err != nil {
				t.Fatal(err)
			}
			got := entries[0]
			want := `{"startSeq":20,"status":"failed","durationMs":42,"exitCode":7,"operation":{`
			if test.show {
				text := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(wireCommand))
				want += `"command":` + text + ","
			}
			want += `"timeoutMs":1500}}`
			if got.ItemID != "event/23/tool_finished" || got.Details != want {
				t.Fatalf("unexpected details projection: %+v", got)
			}
		})
	}
}
