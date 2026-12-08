package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

func monitorMCPTool() map[string]any {
	text := func() map[string]any { return map[string]any{"type": "string"} }
	properties := map[string]any{
		"action": map[string]any{"type": "string", "enum": []string{"start", "report", "status", "cancel", "resolve"}},
		"id":     text(), "brief": text(), "cancellationScope": text(),
		"operationId": text(), "resolutionId": text(),
		"source": map[string]any{"type": "object", "properties": map[string]any{
			"kind": map[string]any{"type": "string", "enum": []string{"local", "ci"}},
			"argv": map[string]any{"type": "array", "items": text()}, "cwd": text(),
			"inputIdentity": text(), "revision": text(), "invocationId": text(),
			"environmentReferences": map[string]any{"type": "array", "items": text()},
			"provider":              text(), "repository": text(), "workflowId": text(), "runId": text(),
			"runAttempt": map[string]any{"type": "integer", "minimum": 1}, "commit": text(),
		}, "required": []string{"kind"}, "additionalProperties": false},
		"slot":       map[string]any{"type": "string", "enum": []string{"escalation", "terminal"}},
		"outcome":    map[string]any{"type": "string", "enum": []string{"passed", "failed", "incomplete"}},
		"exitStatus": map[string]any{"type": "integer"}, "conclusion": text(),
		"elapsedMillis": map[string]any{"type": "integer", "minimum": 0},
		"evidence":      map[string]any{"type": "array", "items": text()}, "stillRunning": text(), "detail": text(),
	}
	return map[string]any{"name": "monitor_operation",
		"description": "Observe an exact existing GitHub CI run using bounded runtime reads, or start a native local-command watcher. Verify executionOwner in the acknowledgement; runtime-ci has no native launch. Start/cancel/resolve require the exact lead. Registered utilities execute local source.argv once in source.cwd; launch.state describes the utility, not command execution. Utility status: {action:status}, without selectors. Reports: action report with slot/outcome/evidence, never id or operationId. After cancellation before command launch, report incomplete and finish; do not launch the command. Resolve requires external-effects evidence. Cancel suppresses unsent continuation without interrupting commands or remote CI. Retry unchanged requests with the same identities.",
		"inputSchema": map[string]any{"type": "object", "properties": properties,
			"required": []string{"action"}, "additionalProperties": false}}
}

func (binding teamMCPBinding) monitor(ctx context.Context, raw, meta json.RawMessage, run func(context.Context, teamMCPInvocation) error, diagnostics io.Writer) any {
	if binding.slug != "" {
		return teamMCPToolResult("Legacy member reporting cannot manage monitor operations.", true)
	}
	thread, err := teamMCPNativeThread(meta)
	if err != nil {
		return teamMCPToolResult("Valid native caller metadata is required.", true)
	}
	request, err := decodeMonitorRequest(raw)
	if err != nil {
		return teamMCPToolResult(monitorRequestHint(raw), true)
	}
	store, err := monitoroperation.NewStore(binding.stateRoot, binding.workspace)
	if err != nil {
		return teamMCPToolResult("Monitor operation state is unavailable.", true)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	owner, err := monitorCaller(bounded, store, binding.workspace, thread, request, monitoroperation.NativeAuthority{Workspace: binding.workspace, StateRoot: binding.stateRoot})
	if errors.Is(err, monitoroperation.ErrLeadInventory) {
		return teamMCPToolResult("Monitor session inventory could not be verified. No monitor action was submitted. Check the reporting helper against the selected package.", true)
	}
	if err == nil && request.Action == "start" && monitoroperation.ValidateStart(request.Start) != nil {
		return teamMCPToolResult("Invalid monitor start. Use source kind local or ci with the required fields. No monitor action was submitted.", true)
	}
	if err != nil {
		return teamMCPToolResult("This caller does not own the requested monitor action.", true)
	}
	binding.slug, binding.rootThreadID = owner.Slug, owner.RootThreadID
	binding.workDir = filepath.Join(binding.workspace, "work", owner.Slug)
	invocation := binding.invocation("", "")
	invocation.args = []string{"monitor", request.Action, owner.Slug, "--as-is", "--request-stdin", "--json"}
	environment := []string{}
	for _, entry := range invocation.environment {
		if !strings.HasPrefix(entry, "DEV_SESSION_MEMBER_ADDRESS=") && !strings.HasPrefix(entry, "DEV_SESSION_EXPECTED_MEMBER_THREAD_ID=") {
			environment = append(environment, entry)
		}
	}
	invocation.environment = append(environment, "DEV_SESSION_EXPECTED_MONITOR_THREAD_ID="+thread)
	invocation.message, invocation.receipt, invocation.outputLimit = string(raw), new(bytes.Buffer), 1024*1024
	invocation.monitorStderr = true
	if err := run(bounded, invocation); err != nil {
		return monitorFailureResult("Monitor action was not confirmed. Inspect status and retry the unchanged start or report; do not launch another watcher or rerun the command.", monitorInvocationDiagnostic(err), diagnostics)
	}
	var header struct {
		ExecutionOwner string `json:"executionOwner"`
		Driver         string `json:"driver"`
	}
	if json.Unmarshal(invocation.receipt.Bytes(), &header) != nil {
		return monitorFailureResult("Monitor acknowledgement could not be verified. Inspect status before retrying.", "stage=acknowledgement kind=decode reason=unknown", diagnostics)
	}
	var operation monitoroperation.Operation
	valid := false
	if header.ExecutionOwner == "runtime-ci" {
		var direct monitoroperation.ObserverStatus
		if teamMCPDecode(invocation.receipt.Bytes(), &direct) == nil {
			operation = monitoroperation.Operation{Schema: direct.Schema, ID: direct.ID, Workspace: direct.Workspace, Owner: direct.Owner}
			valid = header.ExecutionOwner == "runtime-ci" && direct.Driver == "direct-ci" && (request.Action == "start" || request.Action == "status" && request.ID != "" || request.Action == "cancel")
		}
	} else if header.ExecutionOwner == "native" {
		var native monitoroperation.NativeStatus
		if teamMCPDecode(invocation.receipt.Bytes(), &native) == nil {
			operation = native.Operation
			valid = true
		}
	}
	if !valid || operation.Schema != monitoroperation.Schema ||
		operation.Workspace != binding.workspace || operation.Owner.Slug != owner.Slug || operation.Owner.RootThreadID != owner.RootThreadID || operation.Owner.LeadTarget() != owner.LeadTarget() ||
		(request.Action == "start" && operation.ID != request.Start.ID) ||
		((request.Action == "status" || request.Action == "cancel") && request.ID != "" && operation.ID != request.ID) ||
		(request.Action == "status" && request.ID == "" && operation.Launch.ThreadID != thread) ||
		(request.Action == "report" && operation.Launch.ThreadID != thread) ||
		(request.Action == "resolve" && operation.ID != request.Resolution.OperationID) {
		return monitorFailureResult("Monitor acknowledgement could not be verified. Inspect status before retrying.", "stage=acknowledgement kind=identity reason=unknown", diagnostics)
	}
	return teamMCPToolResult(strings.TrimSpace(invocation.receipt.String()), false)
}

// Hints describe the action shape without accepting selectors or exposing state.
func monitorRequestHint(raw json.RawMessage) string {
	var header struct {
		Action string `json:"action"`
	}
	if len(raw) <= monitorRequestLimit && json.Unmarshal(raw, &header) == nil {
		switch header.Action {
		case "report":
			return "Invalid monitor report. Omit id, operationId, threadId and recipient; the registered utility caller selects its operation. Use action report, slot terminal or escalation, outcome, elapsedMillis and evidence/detail; passed or failed requires the source exitStatus or conclusion. An unlaunched command reports incomplete without an invented exitStatus. No report was submitted."
		case "status":
			return "Invalid monitor status request. Use action status with id for the lead, or only {\"action\":\"status\"} for the registered utility. Do not use operationId. For native operations, status describes the utility; it does not launch or observe the source command. No action was submitted."
		}
	}
	return "Invalid monitor operation request."
}

// Never publish stderr, argv, request text or a partial acknowledgement. Only
// exact fixed CLI refusals are named; every other child diagnostic stays private.
func monitorInvocationDiagnostic(err error) string {
	stage, kind, reason := "completion", "unknown", "unknown"
	status := ""
	var failure *monitorInvocationError
	if errors.As(err, &failure) {
		switch {
		case errors.Is(failure.contextErr, context.DeadlineExceeded):
			kind = "deadline"
		case errors.Is(failure.contextErr, context.Canceled):
			kind = "cancelled"
		case failure.missingReceipt:
			stage, kind = "acknowledgement", "missing_receipt"
		default:
			var exited *exec.ExitError
			if errors.As(failure.cause, &exited) {
				kind = "exit"
				if wait, ok := exited.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
					kind, status = "signal", fmt.Sprintf(" signal=%d", wait.Signal())
				} else {
					status = fmt.Sprintf(" status=%d", exited.ExitCode())
				}
			} else {
				var pathErr *os.PathError
				var execErr *exec.Error
				if errors.As(failure.cause, &pathErr) || errors.As(failure.cause, &execErr) {
					stage, kind = "dispatch", "launch"
					var errno syscall.Errno
					if errors.As(failure.cause, &errno) {
						status = fmt.Sprintf(" errno=%d", errno)
					}
				}
			}
		}
		if !failure.truncated {
			switch strings.TrimPrefix(strings.TrimSpace(failure.stderr), "error: ") {
			case "monitor action requires an exact native caller and session binding":
				reason = "native_binding_required"
			case "monitor caller does not own this session":
				reason = "owner_rejected"
			case "monitor owner lead changed":
				reason = "owner_changed"
			}
		}
	}
	return "stage=" + stage + " kind=" + kind + status + " reason=" + reason
}

func monitorFailureResult(message, safe string, diagnostics io.Writer) any {
	if diagnostics != nil {
		fmt.Fprintln(diagnostics, "team-mcp: monitor "+safe)
	}
	return teamMCPToolResult(message+" ("+safe+")", true)
}
