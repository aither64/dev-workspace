//go:build linux

package supervisor

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	reportTool        = "report_to_lead"
	reportCallBytes   = 128 * 1024
	reportToolWait    = 5 * time.Second
	reportMessageSize = 20_000
)

// MemberReportTool freezes the exact definition staged for a member. Native
// never receives the role, access policy, assignment ID, or authority token
// through this channel. Only the original supervisor routes a call.
func MemberReportTool(instructions string) ([]byte, string, error) {
	if !utf8.ValidString(instructions) || strings.TrimSpace(instructions) == "" ||
		strings.ContainsRune(instructions, 0) {
		return nil, "", ErrIdentity
	}
	instructions += "\n\nUse host_report_to_lead to send reports and blocking questions about your assignment."
	if len(instructions) > 16*1024 {
		return nil, "", ErrIdentity
	}
	definition := struct {
		Version      int    `json:"v"`
		Type         string `json:"type"`
		Instructions string `json:"instructions"`
		Tool         struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"tool"`
	}{Version: 1, Type: "host_tool", Instructions: instructions}
	definition.Tool.Name = reportTool
	definition.Tool.Description = "Send your Team lead a report or a blocking question about your assignment."
	definition.Tool.Parameters = json.RawMessage(`{"type":"object","properties":{"message_id":{"type":"string"},"message":{"type":"string"}},"required":["message_id","message"],"additionalProperties":false}`)
	data, err := json.Marshal(definition)
	if err != nil || len(data) > 32*1024 {
		return nil, "", ErrIdentity
	}
	return data, sumHex(data), nil
}

func prepareMemberReportTool(ctx context.Context, instructions, digest string) (*net.UnixConn, *os.File, error) {
	body, exact, err := MemberReportTool(instructions)
	if err != nil || exact != digest {
		return nil, nil, ErrIdentity
	}
	conn, child, err := newWriterChannel()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, reportToolWait)
	defer cancel()
	if err := writeWriterPacket(ctx, conn, body); err != nil {
		child.Close()
		conn.Close()
		return nil, nil, err
	}
	return conn, child, nil
}

type memberReportCall struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	Session   string `json:"session"`
	Instance  string `json:"instance"`
	Turn      string `json:"turn"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments struct {
		MessageID string `json:"message_id"`
		Message   string `json:"message"`
	} `json:"arguments"`
}

type MemberReportResult string

const (
	MemberReportCommitted MemberReportResult = "committed"
	MemberReportRejected  MemberReportResult = "rejected"
	MemberReportUnknown   MemberReportResult = "unknown"
)

// MemberReport receives host-captured identity and the two public arguments.
// The callback independently admits the current roster, exact first assignment,
// writer and report grant. It returns Committed only on the exact native proof.
type MemberReport func(ctx context.Context, host Observation, worker WorkerRequestRef, owner ownerlaunch.Owner,
	turn, messageID, message string) MemberReportResult

func serveMemberReports(ctx context.Context, conn *net.UnixConn, host Observation, witness workerOutcomeWitness, report MemberReport) error {
	defer conn.Close()
	if witness.receipt.State != WorkerReady || witness.receipt.RequestID != witness.ref.RequestID || report == nil {
		return ErrIdentity
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	body := make([]byte, reportCallBytes)
	owner := witness.receipt.Owner
	var lastCall string
	for {
		n, err := readWriterPacket(ctx, conn, body, owner)
		if err != nil {
			return err
		}
		var call memberReportCall
		if err := monitoroperation.DecodePiRecord(body[:n], &call, reportCallBytes); err != nil ||
			call.Version != 1 || call.Type != "call" || call.Name != reportTool ||
			call.Session != owner.SessionID || call.Instance != owner.InstanceID ||
			!invocationPattern.MatchString(call.Turn) || !invocationPattern.MatchString(call.CallID) || lastCall == call.CallID ||
			(!idPattern.MatchString(call.Arguments.MessageID) && !invocationPattern.MatchString(call.Arguments.MessageID)) ||
			len(call.Arguments.Message) > reportMessageSize || strings.TrimSpace(call.Arguments.Message) == "" ||
			strings.ContainsRune(call.Arguments.Message, 0) {
			return ErrIdentity
		}
		lastCall = call.CallID
		callCtx, cancel := context.WithTimeout(ctx, reportToolWait)
		status := report(callCtx, host, witness.ref, owner, call.Turn, call.Arguments.MessageID, call.Arguments.Message)
		if status != MemberReportCommitted && status != MemberReportRejected && status != MemberReportUnknown {
			status = MemberReportUnknown
		}
		reply, err := json.Marshal(struct {
			Version int                `json:"v"`
			Type    string             `json:"type"`
			CallID  string             `json:"call_id"`
			Status  MemberReportResult `json:"status"`
		}{1, "result", call.CallID, status})
		if err == nil {
			err = writeWriterPacket(callCtx, conn, reply)
		}
		cancel()
		if err != nil {
			return err
		}
	}
}
