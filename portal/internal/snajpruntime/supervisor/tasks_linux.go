//go:build linux

package supervisor

import (
	"context"
	"encoding/json"
	"net"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// TaskTool is installed only with a qualified native writer. Keep task
// traffic separate from the retained report definition and IRC receipts.
type TaskTool struct {
	Definition []byte
	Call       func(context.Context, Observation, WorkerRequestRef, ownerlaunch.Owner, json.RawMessage) (string, bool)
}

func (s *workerServer) serveTasks(conn *net.UnixConn, witness workerOutcomeWitness, dotdir string) {
	serveTaskCalls(s.teamContext, conn, witness, func(ctx context.Context, turn string, args json.RawMessage) (string, bool) {
		owner := witness.receipt.Owner
		view, check, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, owner, s.scope.Host.ControlGroup)
		if err == nil {
			state, err := view.NextState(ctx)
			valid := err == nil && state.Active && state.ActiveTurnID == turn && check(ctx) == nil
			view.Close()
			if valid {
				return s.team.Tasks.Call(ctx, s.scope.Host, witness.ref, owner, args)
			}
		}
		return "The current session could not be verified.", true
	})
}

func serveTaskCalls(ctx context.Context, conn *net.UnixConn, witness workerOutcomeWitness, handle func(context.Context, string, json.RawMessage) (string, bool)) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if witness.receipt.State != WorkerReady || witness.receipt.RequestID != witness.ref.RequestID {
		return
	}
	var lastCall string
	owner := witness.receipt.Owner
	data := make([]byte, reportCallBytes)
	for {
		n, err := readWriterPacket(ctx, conn, data, owner)
		if err != nil {
			return
		}
		var call struct {
			Version   int             `json:"v"`
			Type      string          `json:"type"`
			Session   string          `json:"session"`
			Instance  string          `json:"instance"`
			Turn      string          `json:"turn"`
			Call      string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if monitoroperation.DecodePiRecord(data[:n], &call, reportCallBytes) != nil || call.Version != 1 || call.Type != "call" ||
			call.Name != "session_tasks" || call.Session != owner.SessionID || call.Instance != owner.InstanceID ||
			!invocationPattern.MatchString(call.Turn) || !invocationPattern.MatchString(call.Call) || lastCall == call.Call {
			return
		}
		lastCall = call.Call
		callCtx, cancel := context.WithTimeout(ctx, 125*time.Second)
		text, failed := handle(callCtx, call.Turn, call.Arguments)
		status := "committed"
		if failed {
			status = "rejected"
		}
		reply := map[string]any{"v": 1, "type": "result", "call_id": call.Call, "status": status, "text": text}
		body, err := json.Marshal(reply)
		if len(body) > reportCallBytes {
			reply["status"], reply["text"] = "rejected", "The result is too large. Filter the list by owner, status or milestone."
			body, err = json.Marshal(reply)
		}
		if err == nil {
			err = writeWriterPacket(callCtx, conn, body)
		}
		cancel()
		if err != nil {
			return
		}
	}
}
