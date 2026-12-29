//go:build linux

package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

// HostTool is registered locally for an admitted worker. A call can only
// reach the handler bound to its socket, never a tool selected by arguments.
type HostTool struct {
	Name, Description string
	Parameters        map[string]any
	LegacyTasks       bool
	Call              func(context.Context, Observation, WorkerRequestRef, ownerlaunch.Owner, json.RawMessage) HostResult
}

type HostResult struct {
	Status string
	Text   string
	Object json.RawMessage
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,58}$`)

func (tool HostTool) version() int {
	if tool.LegacyTasks {
		return 1
	}
	return 2
}

func (tool HostTool) definition() ([]byte, error) {
	if tool.Call == nil || !hostName.MatchString(tool.Name) || strings.HasPrefix(tool.Name, "host_") ||
		len(tool.Description) == 0 || len(tool.Description) > 4096 || !utf8.ValidString(tool.Description) ||
		strings.ContainsRune(tool.Description, 0) || tool.Parameters["type"] != "object" {
		return nil, ErrIdentity
	}
	packet := map[string]any{"v": tool.version(), "type": "host_tool", "tool": map[string]any{
		"name": tool.Name, "description": tool.Description, "parameters": tool.Parameters,
	}}
	if tool.LegacyTasks {
		if tool.Name != "session_tasks" {
			return nil, ErrIdentity
		}
		packet["instructions"] = tool.Description
	}
	data, err := json.Marshal(packet)
	if err != nil || len(data) > 32*1024 {
		return nil, ErrIdentity
	}
	return data, nil
}

type hostChannel struct {
	tool HostTool
	conn *net.UnixConn
}

func prepareHostTools(ctx context.Context, native *ownerlaunch.Request, tools []HostTool) ([]hostChannel, error) {
	var channels []hostChannel
	names := map[string]bool{reportTool: native.HostToolSHA256 != ""}
	for _, tool := range tools {
		definition, err := tool.definition()
		if err != nil || names[tool.Name] || tool.LegacyTasks && len(tools) != 1 {
			return channels, ErrIdentity
		}
		names[tool.Name] = true
		parent, child, err := newWriterChannel()
		if err != nil {
			return channels, err
		}
		channels = append(channels, hostChannel{tool, parent})
		native.HostTools = append(native.HostTools, ownerlaunch.HostTool{
			File: child, Digest: sumHex(definition), LegacyTasks: tool.LegacyTasks,
		})
		if err := writeWriterPacket(ctx, parent, definition); err != nil {
			return channels, err
		}
	}
	return channels, nil
}

type hostTurnKey struct{}

// HostTurn is set only after checking the socket owner and its active turn.
func HostTurn(ctx context.Context) string {
	turn, _ := ctx.Value(hostTurnKey{}).(string)
	return turn
}

func (s *workerServer) serveHostTool(channel hostChannel, witness workerOutcomeWitness, dotdir string) {
	serveHostCalls(s.teamContext, channel, witness, func(ctx context.Context, turn string, args json.RawMessage) HostResult {
		owner := witness.receipt.Owner
		view, check, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, owner, s.scope.Host.ControlGroup)
		if err == nil {
			state, err := view.NextState(ctx)
			valid := err == nil && state.Active && state.ActiveTurnID == turn && check(ctx) == nil
			view.Close()
			if valid && ctx.Err() == nil {
				return channel.tool.Call(context.WithValue(ctx, hostTurnKey{}, turn), s.scope.Host, witness.ref, owner, args)
			}
		}
		return HostResult{Status: "rejected", Text: "The current session could not be verified."}
	})
}

// A bad or oversized handler reply says nothing about whether a write
// committed. Never translate a formatting failure to a refusal.
func (tool HostTool) reply(id string, result HostResult) []byte {
	key := "output"
	if tool.LegacyTasks {
		key = "text"
	}
	encode := func(status string, output any) []byte {
		data, err := json.Marshal(map[string]any{"v": tool.version(), "type": "result", "call_id": id, "status": status, key: output})
		if err != nil || len(data) > reportCallBytes {
			return nil
		}
		return data
	}
	var data []byte
	if len(result.Object) > 0 {
		if result.Status == "committed" && result.Text == "" && result.Object[0] == '{' && utf8.Valid(result.Object) && json.Valid(result.Object) {
			if tool.LegacyTasks {
				data = encode(result.Status, string(result.Object))
			} else {
				data = encode(result.Status, result.Object)
			}
		}
	} else if (result.Status == "committed" || result.Status == "rejected" || result.Status == "unknown") &&
		result.Text != "" && utf8.ValidString(result.Text) && !strings.ContainsRune(result.Text, 0) {
		data = encode(result.Status, result.Text)
	}
	if data == nil {
		return encode("unknown", "Check the original operation before retrying.")
	}
	return data
}

func serveHostCalls(ctx context.Context, channel hostChannel, witness workerOutcomeWitness, handle func(context.Context, string, json.RawMessage) HostResult) {
	conn, tool := channel.conn, channel.tool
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
		// The decoder requires each field by its exact spelling. Also
		// reject aliases that encoding/json would match case-insensitively.
		var fields map[string]json.RawMessage
		if monitoroperation.DecodeMixedPiRecord(data[:n], &call, reportCallBytes) != nil ||
			json.Unmarshal(data[:n], &fields) != nil || len(fields) != 8 || call.Version != tool.version() || call.Type != "call" ||
			call.Name != tool.Name || !bytes.HasPrefix(call.Arguments, []byte("{")) || call.Session != owner.SessionID || call.Instance != owner.InstanceID ||
			!invocationPattern.MatchString(call.Turn) || !invocationPattern.MatchString(call.Call) || lastCall == call.Call {
			return
		}
		lastCall = call.Call
		callCtx, cancel := context.WithTimeout(ctx, 125*time.Second)
		result := handle(callCtx, call.Turn, call.Arguments)
		err = writeWriterPacket(callCtx, conn, tool.reply(call.Call, result))
		cancel()
		if err != nil {
			return
		}
	}
}
