package workspacecodex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/coder/websocket"
)

func TestObservationPreservesTemporaryTransportDiagnostic(t *testing.T) {
	client := NewWithOptions(filepath.Join(t.TempDir(), "missing.sock"), "", codex.ClientOptions{})
	defer client.Close()
	_, err := client.ObserveThreadIdentity(context.Background(), "root", "/workspace/work/example", "", ArchiveActive)
	var failure *ObservationError
	if !errors.As(err, &failure) || failure.Code != "transport_unavailable" {
		t.Fatal("transport became identity refusal", err)
	}
}

func TestLatestTurnObservationValidatesSemanticBoundaries(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, test := range []struct {
		name, payload string
		valid         bool
		date          bool
	}{
		{"empty", `{"data":[]}`, true, false},
		{"empty incomplete", `{"data":[],"nextCursor":"more"}`, false, false},
		{"historical missing times", `{"data":[{"id":"turn","status":"completed"}]}`, true, false},
		{"terminal failure", `{"data":[{"id":"turn","status":"failed","startedAt":900,"completedAt":950}]}`, true, true},
		{"interrupted", `{"data":[{"id":"turn","status":"interrupted","startedAt":900,"completedAt":950}]}`, true, true},
		{"null data", `{"data":null}`, false, false},
		{"missing data", `{}`, false, false},
		{"duplicate", `{"data":[],"data":[]}`, false, false},
		{"null row", `{"data":[null]}`, false, false},
		{"no identity", `{"data":[{"id":"","status":"completed"}]}`, false, false},
		{"unknown status", `{"data":[{"id":"turn","status":"unknown"}]}`, false, false},
		{"future", `{"data":[{"id":"turn","status":"completed","startedAt":1001}]}`, false, false},
		{"fractional", `{"data":[{"id":"turn","status":"completed","startedAt":950.5}]}`, false, false},
		{"reverse times", `{"data":[{"id":"turn","status":"completed","startedAt":950,"completedAt":900}]}`, false, false},
		{"busy completion", `{"data":[{"id":"turn","status":"inProgress","completedAt":950}]}`, false, false},
		{"oversized page", `{"data":[{"id":"one","status":"completed"},{"id":"two","status":"completed"}]}`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			turn, err := decodeLatestTurn([]byte(test.payload), now)
			if (err == nil) != test.valid {
				t.Fatalf("turn=%#v, error=%v", turn, err)
			}
			if test.date && (turn.StartedAt == nil || turn.CompletedAt == nil || *turn.CompletedAt != 950) {
				t.Fatalf("lost terminal boundaries: %#v", turn)
			}
		})
	}
}

func TestObserveArchivedSemanticActivityPreservesColdQueueBoundary(t *testing.T) {
	identity, _, path := archiveProofFixture(t)
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", identity.CodexHome)
	loadedReads, turnReads := 0, 0
	// Repeated reads describe the same unchanged archived thread.
	updatedAt := time.Now().Unix()
	socket := serveUnixWebsocket(t, func(connection *websocket.Conn) error {
		if err := handshake(connection); err != nil {
			return err
		}
		for {
			request, err := readObject(connection)
			if err != nil {
				return nil
			}
			var result any
			switch request["method"] {
			case "thread/read":
				result = map[string]any{"thread": map[string]any{"id": identity.ThreadID, "cwd": identity.Cwd, "projectId": identity.ProjectID, "source": "vscode", "path": path, "status": map[string]any{"type": "notLoaded"}, "updatedAt": updatedAt}}
			case "thread/turns/list":
				turnReads++
				result = map[string]any{"data": []any{map[string]any{"id": "terminal-turn", "status": "completed", "startedAt": 900, "completedAt": 950}}, "nextCursor": nil, "backwardsCursor": nil}
			case "thread/loaded/list":
				loadedReads++
				result = map[string]any{"data": []any{}, "nextCursor": nil}
			case "thread/queue/list":
				return fmt.Errorf("cold archived queue API must never be called")
			default:
				return fmt.Errorf("unexpected archived observation request %#v", request)
			}
			if err := writeObject(connection, map[string]any{"id": request["id"], "result": result}); err != nil {
				return err
			}
		}
	})
	client := NewWithOptions(socket, "/workspace", codex.ClientOptions{SubmissionLedgerPath: filepath.Join(t.TempDir(), "attempts.json")})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := client.ObserveThreadIdentity(ctx, identity.ThreadID, identity.Cwd, identity.ProjectID, ArchiveArchived)
	if err != nil || !result.ActivityKnown || !result.Idle || result.LastActivityAt == nil || *result.LastActivityAt != 950 {
		t.Fatalf("archived observation=%#v %v", result, err)
	}
	if loadedReads < 2 || turnReads < 4 {
		t.Fatalf("archived reads not bracketed: loaded=%d turns=%d", loadedReads, turnReads)
	}
}

func TestObservationReadFailureSafeMetadataPreservesErrorContract(t *testing.T) {
	secret := "secret-thread /private/path token=NEVER_LOG"
	for _, tc := range []struct {
		name        string
		err         error
		cause, code string
	}{
		{"deadline", context.DeadlineExceeded, "deadline", "submission_unverified"},
		{"canceled", context.Canceled, "canceled", "submission_unverified"},
		{"transport deadline", &codex.TransportError{Err: context.DeadlineExceeded}, "deadline", "transport_unavailable"},
		{"transport", &codex.TransportError{Err: errors.New(secret)}, "transport", "transport_unavailable"},
		{"observation", &ObservationError{Code: "identity_unverified", Message: secret}, "observation", "submission_unverified"},
		{"opaque", errors.New(secret), "unclassified", "submission_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := observationReadFailure(tc.err, "submission_unverified", "safe existing message")
			var got *ObservationError
			if !errors.As(err, &got) || got.Code != tc.code {
				t.Fatal("existing error classification changed", err)
			}
			expectedMessage := "safe existing message"
			if tc.code == "transport_unavailable" {
				expectedMessage = "Conversation transport is temporarily unavailable."
			}
			if err.Error() != expectedMessage {
				t.Fatal("existing error text changed")
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Fatal("metadata added error unwrapping")
			}
			var transport *codex.TransportError
			if errors.As(err, &transport) {
				t.Fatal("metadata changed errors.As")
			}
			details := ObservationFailureOf(err)
			if details.Code != "submission_unverified" || details.Cause != tc.cause || details.Stage != "" {
				t.Fatal(details)
			}
			encoded, _ := json.Marshal(details)
			if string(encoded) != "{}" || strings.Contains(string(encoded), secret) {
				t.Fatal("metadata entered JSON", string(encoded))
			}
			again := observationReadFailure(err, "identity_changed", "another safe message")
			if ObservationFailureOf(again) != details {
				t.Fatal("first diagnostic facts overwritten")
			}
		})
	}
	invalid := ObservationFailureOf(&ObservationError{Code: secret, Message: secret})
	if invalid.Code != "unclassified" || !ValidObservationFailure(invalid) {
		t.Fatal("dynamic observation code retained", invalid)
	}
}

func TestObservationSubmissionTimeoutKeepsSafeSubstageWithoutExtraCalls(t *testing.T) {
	calls := []string{}
	cwd := "/workspace/work/example"
	socket := serveUnixWebsocket(t, func(conn *websocket.Conn) error {
		if err := handshake(conn); err != nil {
			return err
		}
		for _, method := range []string{"thread/read", "thread/turns/list", "thread/queue/list"} {
			req, err := readObject(conn)
			if err != nil {
				return err
			}
			actual, _ := req["method"].(string)
			calls = append(calls, actual)
			if actual != method {
				return fmt.Errorf("unexpected method %s", actual)
			}
			result := map[string]any{"data": []any{}, "nextCursor": nil}
			if method == "thread/read" {
				result = map[string]any{"thread": map[string]any{"id": "root", "cwd": cwd, "source": "vscode", "updatedAt": 100, "ephemeral": false}}
			}
			if err := writeObject(conn, map[string]any{"id": req["id"], "result": result}); err != nil {
				return err
			}
		}
		return nil
	})
	client := NewWithOptions(socket, "", codex.ClientOptions{ObserverOnly: true})
	defer client.Close()
	known := 0
	_, err := client.observeThreadIdentity(context.Background(), "root", cwd, "", ArchiveActive, func(context.Context, string) error {
		known++
		return &codex.TransportError{Err: context.DeadlineExceeded}
	})
	details := ObservationFailureOf(err)
	if details.Code != "submission_unverified" || details.Cause != "deadline" || known != 1 {
		t.Fatal(details, known, err)
	}
	if !reflect.DeepEqual(calls, []string{"thread/read", "thread/turns/list", "thread/queue/list"}) {
		t.Fatal("new native proof calls", calls)
	}
}
