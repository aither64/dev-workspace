package monitoroperation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"time"
)

const launchProofOutputLimit = 4096

type launchProofInput struct {
	StateRoot string               `json:"stateRoot"`
	Request   LaunchReceiptRequest `json:"request"`
}

type launchProofOutput struct {
	RequestDigest string              `json:"requestDigest"`
	Result        LaunchReceiptResult `json:"result"`
}

// RunLaunchReceiptProofProcess bounds SDK waits that do not honor caller
// cancellation. Run joins the sole child and its pipes before returning.
func RunLaunchReceiptProofProcess(ctx context.Context, binary string, args []string, stateRoot string, request LaunchReceiptRequest) (LaunchReceiptResult, error) {
	deadline, bounded := ctx.Deadline()
	if err := ctx.Err(); err != nil {
		return LaunchReceiptResult{}, err
	}
	if !bounded {
		return LaunchReceiptResult{}, errors.New("monitor launch proof requires an item deadline")
	}
	input := launchProofInput{StateRoot: stateRoot, Request: request}
	data, err := json.Marshal(input)
	if err != nil || len(data) > maxOperationBytes || !canonicalPath(stateRoot) {
		return LaunchReceiptResult{}, errors.New("monitor launch proof input is invalid")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return LaunchReceiptResult{}, context.DeadlineExceeded
	}
	// Leave part of the original deadline for kill, reap and pipe cleanup.
	cleanup := min(100*time.Millisecond, remaining/5)
	child, stop := context.WithDeadline(ctx, deadline.Add(-cleanup))
	defer stop()
	cmd := exec.CommandContext(child, binary, args...)
	cmd.WaitDelay = cleanup
	cmd.Stdin = bytes.NewReader(data)
	var output launchProofBuffer
	cmd.Stdout = &output
	runErr := cmd.Run()
	if err := ctx.Err(); err != nil {
		return LaunchReceiptResult{}, err
	}
	if err := child.Err(); err != nil {
		return LaunchReceiptResult{}, err
	}
	if runErr != nil {
		return LaunchReceiptResult{}, errors.New("monitor launch proof did not exit cleanly")
	}
	var reply launchProofOutput
	if !decodeLaunchProof(output.data.Bytes(), &reply) || reply.RequestDigest != digest(input) || !reply.Result.validFor(request) {
		return LaunchReceiptResult{}, errors.New("monitor launch proof output is invalid")
	}
	return reply.Result, nil
}

type launchProofBuffer struct {
	data bytes.Buffer
}

func (b *launchProofBuffer) Write(p []byte) (int, error) {
	if len(p) > launchProofOutputLimit-b.data.Len() {
		return 0, errors.New("monitor launch proof output exceeds its limit")
	}
	return b.data.Write(p)
}

// ServeLaunchReceiptProof owns the private pipe protocol. The parent owns
// cancellation, the operation lock and any application of the returned proof.
func ServeLaunchReceiptProof(input io.Reader, output io.Writer, lookup func(string, LaunchReceiptRequest) (LaunchReceiptResult, error)) error {
	data, err := io.ReadAll(io.LimitReader(input, maxOperationBytes+1))
	var request launchProofInput
	if err != nil || len(data) > maxOperationBytes || !decodeLaunchProof(data, &request) ||
		!canonicalPath(request.StateRoot) || request.Request.validate() != nil {
		return errors.New("monitor launch proof input is invalid")
	}
	result, err := lookup(request.StateRoot, request.Request)
	if err != nil || !result.validFor(request.Request) {
		return errors.New("monitor launch proof is uncertain")
	}
	return json.NewEncoder(output).Encode(launchProofOutput{RequestDigest: digest(request), Result: result})
}

// The two ends use the same encoder. Require one canonical value so duplicate,
// unknown or trailing fields cannot be mistaken for an explicit result.
func decodeLaunchProof(data []byte, target any) bool {
	if err := json.Unmarshal(data, target); err != nil {
		return false
	}
	expected, err := json.Marshal(target)
	return err == nil && bytes.Equal(bytes.TrimSpace(data), expected)
}
