package history

import (
	"bytes"
	"encoding/json"
	"math"
)

const maxToolDisplayInteger = 1<<53 - 1
const maxToolDetailsBytes = 256

// The native reader reserves 512 bytes for the projected tool fields.
const maxToolDisplayWireBytes = 512

func toolDisplayName(name string) bool {
	switch name {
	case "exec_command", "write_stdin", "apply_patch", "read_file", "edit_file", "list_files", "grep":
		return true
	}
	return false
}

func decodeToolDisplay(raw json.RawMessage, row Row) *toolDisplay {
	sequence, event, ok := protectedTurnEventID(row.ID)
	if !ok || sequence > maxToolDisplayInteger || row.Role != "tool" {
		return nil
	}
	fields := readHelperObject(raw)
	var tool toolDisplay
	var details struct {
		StartSequence uint64                `json:"startSeq"`
		Status        string                `json:"status,omitempty"`
		DurationMS    *uint64               `json:"durationMs,omitempty"`
		ExitCode      *int32                `json:"exitCode,omitempty"`
		Signal        *int32                `json:"signal,omitempty"`
		Operation     *toolOperationDisplay `json:"operation,omitempty"`
	}
	if !fields.read("name", &tool.name) || !toolDisplayName(tool.name) ||
		!fields.read("start_seq", &details.StartSequence) || details.StartSequence == 0 {
		return nil
	}
	tool.startSequence = details.StartSequence
	operationFields := 0
	if raw := fields["operation"]; raw != nil {
		details.Operation = decodeToolOperation(raw, tool.name)
		if details.Operation == nil {
			return nil
		}
		operationFields++
	}
	switch event {
	case "tool_started":
		if len(fields) != 2+operationFields || row.Text != "Tool started" || tool.startSequence != sequence {
			return nil
		}
		tool.status = "started"
	case "tool_finished":
		if row.Text != "Tool finished" || tool.startSequence >= sequence ||
			!fields.read("status", &details.Status) || !fields.read("duration_ms", &details.DurationMS) ||
			*details.DurationMS > maxToolDisplayInteger {
			return nil
		}
		count := 4 + operationFields
		switch details.Status {
		case "succeeded", "failed":
			var exit int64
			if !fields.read("exit_code", &exit) || exit < 0 || exit > math.MaxInt32 {
				return nil
			}
			value := int32(exit)
			details.ExitCode = &value
			count++
		case "signaled":
			var signal int64
			if !fields.read("signal", &signal) || signal <= 0 || signal > math.MaxInt32 {
				return nil
			}
			value := int32(signal)
			details.Signal = &value
			count++
		case "running", "timed_out", "patch_rejected", "io_failed", "not_run", "denied", "cancelled", "outcome_unknown":
		default:
			return nil
		}
		if len(fields) != count {
			return nil
		}
		tool.status = details.Status
	default:
		return nil
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	// Details is a JSON string inside the HTTP JSON response. Keep literals
	// intact in the inner JSON so the browser can verify its canonical form.
	encoder.SetEscapeHTML(false)
	const toolFieldBytes = len(`,"summary":"","activity":{"status":""},"details":`)
	wireBudget := maxToolDisplayWireBytes - toolFieldBytes - len(tool.name) - len(tool.status)
	for {
		buffer.Reset()
		if encoder.Encode(details) != nil {
			return nil
		}
		encoded := buffer.Bytes()[:buffer.Len()-1]
		wire, err := json.Marshal(string(encoded))
		if err != nil {
			return nil
		}
		if len(encoded) <= maxToolDetailsBytes && len(wire) <= wireBudget {
			tool.details = string(encoded)
			return &tool
		}
		operation := details.Operation
		if operation == nil || operation.Command == nil && operation.Paths == nil {
			return nil
		}
		operation.Command = nil
		operation.Paths = nil
		if *operation == (toolOperationDisplay{}) {
			details.Operation = nil
		}
	}
}
