package monitoroperation

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The immutable assignment selects the launch protocol. Older assignments
// retained their direct argv instructions and have no process receipt.
const sourceInstruction = "Invoke this exact launcher once with your command tool:\n"

var errSourceAttempted = errors.New("monitor source launch already attempted")

func (s *Store) sourceCommand(op Operation) string {
	args := []string{filepath.Join(op.UtilityPolicy.PackageRoot, "bin", "workspace-portal"), "monitor-source", s.root, s.workspace, op.ID}
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
	}
	return strings.Join(args, " ")
}

func (s *Store) hasFrozenSourceLauncher(op Operation) bool {
	return strings.HasPrefix(op.Launch.Envelope, sourceInstruction+s.sourceCommand(op)+"\n")
}

func (s *Store) sourceState(op Operation) (string, error) {
	if op.Source.Kind != "local" {
		return "", nil
	}
	if !strings.HasPrefix(op.Launch.Envelope, sourceInstruction) {
		if op.Launch.Receipt == nil && op.Launch.State != "submitting" {
			return "not_launched", nil
		}
		return "unknown", nil
	}
	path, err := s.path(op.ID)
	if err != nil {
		return "", err
	}
	data, _, err := s.readOperationBytes(path + ".source")
	if errors.Is(err, os.ErrNotExist) {
		return "not_launched", nil
	}
	if err != nil {
		return "", err
	}
	return decodeSourceReceipt(data, op.RequestDigest)
}

func decodeSourceReceipt(data []byte, requestDigest string) (string, error) {
	for _, state := range []string{"launching", "launched", "failed_to_start"} {
		if string(data) == requestDigest+" "+state+"\n" {
			return state, nil
		}
	}
	return "", errors.New("invalid monitor source receipt")
}

// ValidateRetainedSourceReceipt binds the source receipt to its original
// local operation. Package preflight supplies private, bounded bytes.
func (s *Store) ValidateRetainedSourceReceipt(id string, operation, receipt []byte) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	op, err := s.decodeOperation(path, operation)
	launch := op.Launch
	if err != nil || op.Pi != nil || op.Source.Kind != "local" || !s.hasFrozenSourceLauncher(op) ||
		launch.ThreadID == "" || launch.ThreadID == op.Owner.RootThreadID || launch.ThreadID == op.Owner.LeadTarget() ||
		launch.Receipt == nil || launch.Receipt.ClientUserMessageID != launch.MessageID || launch.Receipt.TurnID == "" ||
		launch.Receipt.QueuedSubmissionID != "" || launch.Receipt.Steered {
		return errors.New("invalid retained monitor source owner")
	}
	_, err = decodeSourceReceipt(receipt, op.RequestDigest)
	return err
}

// StartSource runs in the assigned utility's shell. The same lock protects
// cancellation, duplicate invocations and the process launch boundary. Never
// hold it while waiting for the child. An interrupted attempt stays fenced.
func (service *Service) StartSource(ctx context.Context, id, thread string) (*exec.Cmd, error) {
	s := service.Store
	tx, err := s.Lock(ctx, id)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	op := tx.Operation
	if thread == "" || op.Pi != nil || op.Launch.ThreadID != thread || op.Source.Kind != "local" ||
		!s.hasFrozenSourceLauncher(*op) ||
		op.Launch.TerminatedAt != nil || op.CanceledAt != nil || op.Disposition != "" || len(op.Events) != 0 {
		return nil, errors.New("monitor source has no active launch assignment")
	}
	// A lost submission reply can let this utility reach its assignment
	// before the lead recovers the receipt. Only reconcile the original send.
	if op.Launch.Receipt == nil {
		if op.Launch.State != "submitting" {
			return nil, errors.New("monitor source has no submitted assignment")
		}
		if err := reconcileLaunchAssignment(ctx, tx, service.Client, false); err != nil {
			return nil, err
		}
		if op.Launch.Receipt == nil {
			return nil, errors.New("monitor source has no confirmed utility turn")
		}
	}
	state, err := s.sourceState(*op)
	if err != nil {
		return nil, err
	}
	if state != "not_launched" {
		return nil, errSourceAttempted
	}
	path, _ := s.path(id)
	record := func(state string) error { return s.writeRecord(path+".source", []byte(op.RequestDigest+" "+state)) }
	if err := record("launching"); err != nil {
		return nil, err
	}
	cmd := exec.Command(op.Source.Argv[0], op.Source.Argv[1:]...)
	cmd.Dir = op.Source.Cwd
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, record("failed_to_start"))
	}
	// Even a receipt write failure must return the actual child to be joined.
	return cmd, record("launched")
}
