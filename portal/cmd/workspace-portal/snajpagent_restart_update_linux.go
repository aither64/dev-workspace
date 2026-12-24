package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

type snajpagentRestartUpdateRequest struct {
	Slug            string `json:"slug"`
	Action          string `json:"action"`
	TargetID        string `json:"targetId,omitempty"`
	ReceiptID       string `json:"receiptId,omitempty"`
	AllowInterrupt  bool   `json:"allowInterrupt,omitempty"`
	AllowGoalResume bool   `json:"allowGoalResume,omitempty"`
}

type snajpagentRestartUpdateResult struct {
	Slug              string `json:"slug"`
	Kind              string `json:"kind"`
	State             string `json:"state"`
	ReceiptID         string `json:"receiptId"`
	Attempt           int    `json:"attempt"`
	GoalResumeOutcome string `json:"goalResumeOutcome"`
	Options           struct {
		TargetID  string `json:"targetId"`
		JournalID string `json:"journalId"`
	} `json:"options"`
}

func handleSnajpagentRestartUpdate(args []string) error {
	options, err := parseSnajpagentStartOptions(args)
	if err != nil {
		return err
	}
	input, err := readSnajpagentRestartUpdate(os.Stdin)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, snajpagentStartTimeout)
	defer cancel()
	client, closeClient, err := openSelectedSnajpagentPortal(ctx, options, nil)
	if err != nil {
		return err
	}
	defer closeClient()
	result, err := requestSnajpagentRestartUpdate(ctx, client, options.install.baseURL, input)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

func readSnajpagentRestartUpdate(reader io.Reader) (snajpagentRestartUpdateRequest, error) {
	const limit = 4096
	var input snajpagentRestartUpdateRequest
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || session.DecodePiCreationJSON(data, &input, limit) != nil || !session.ValidSlug(input.Slug) {
		return input, errSnajpagentStartInput
	}
	switch input.Action {
	case "offer", "status":
		if input.TargetID == "" && input.ReceiptID == "" && !input.AllowInterrupt && !input.AllowGoalResume {
			return input, nil
		}
	case "submit":
		if snajpagentStartReceipt.MatchString(input.TargetID) && (!input.AllowGoalResume || input.AllowInterrupt) &&
			(input.ReceiptID == "" || !input.AllowInterrupt && snajpagentStartReceipt.MatchString(input.ReceiptID)) {
			return input, nil
		}
	}
	return input, errSnajpagentStartInput
}

func requestSnajpagentRestartUpdate(ctx context.Context, client *http.Client, origin string, input snajpagentRestartUpdateRequest) (json.RawMessage, error) {
	// Use plain HTTP on the proved Unix socket, keeping the canonical HTTPS origin.
	base := "http://" + strings.TrimPrefix(origin, "https://") + "/api/sessions/" + input.Slug + "/"
	method, endpoint := http.MethodGet, "restart-update"
	var payload []byte
	switch input.Action {
	case "status":
		endpoint = "operation"
	case "submit":
		method = http.MethodPost
		payload, _ = json.Marshal(struct {
			TargetID        string `json:"targetId"`
			ReceiptID       string `json:"receiptId,omitempty"`
			AllowInterrupt  bool   `json:"allowInterrupt,omitempty"`
			AllowGoalResume bool   `json:"allowGoalResume,omitempty"`
		}{input.TargetID, input.ReceiptID, input.AllowInterrupt, input.AllowGoalResume})
	}
	data, code, err := readRestartUpdateResponse(ctx, client, origin, base+endpoint, method, payload, input.Action == "status")
	if err != nil || input.Action != "submit" || code != http.StatusAccepted {
		return data, err
	}
	var accepted snajpagentRestartUpdateResult
	if json.Unmarshal(data, &accepted) != nil || accepted.Slug != input.Slug ||
		accepted.Kind != "restart-update" || accepted.Options.TargetID != input.TargetID ||
		!snajpagentStartReceipt.MatchString(accepted.Options.JournalID) ||
		!snajpagentStartReceipt.MatchString(accepted.ReceiptID) ||
		input.ReceiptID != "" && accepted.ReceiptID != input.ReceiptID {
		return nil, errors.New("invalid restart update receipt")
	}
	if accepted.State != "running" {
		return data, nil
	}
	goalAccepted := input.AllowGoalResume && input.ReceiptID == "" && accepted.Attempt == 1 && accepted.GoalResumeOutcome == "pending"
	ticker := time.NewTicker(snajpagentStartPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return data, nil // The initial receipt remains valid after local interruption.
		case <-ticker.C:
		}
		next, code, err := readRestartUpdateResponse(ctx, client, origin, base+"operation", http.MethodGet, nil, false)
		if err != nil || code != http.StatusOK {
			return data, nil
		}
		var status snajpagentRestartUpdateResult
		if json.Unmarshal(next, &status) != nil || status.Kind != accepted.Kind ||
			status.Slug != accepted.Slug || status.ReceiptID != accepted.ReceiptID || status.Attempt != accepted.Attempt ||
			status.Options != accepted.Options {
			return data, nil
		}
		if status.State != "running" {
			if goalAccepted && status.GoalResumeOutcome == "" {
				// This is an observation for this invocation's display only.
				var projected map[string]json.RawMessage
				if json.Unmarshal(next, &projected) == nil {
					projected["goalResumeOutcome"] = json.RawMessage(`"unconfirmed"`)
					return json.Marshal(projected)
				}
			}
			return next, nil
		}
	}
}

func readRestartUpdateResponse(ctx context.Context, client *http.Client, origin, endpoint, method string, body []byte, explicitStatus bool) (json.RawMessage, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", origin)
	if explicitStatus {
		req.Header.Set("Prefer", "wait=60")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	const limit = 16_384
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(data) > limit || !json.Valid(data) {
		return nil, response.StatusCode, errors.New("invalid restart update response")
	}
	return data, response.StatusCode, nil
}
