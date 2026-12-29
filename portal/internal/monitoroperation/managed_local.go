package monitoroperation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// RunLocal is the one-shot entry point of a registered user service.
// Save the execution fence before Start. A lost acknowledgement must
// never cause the source to run again, even after a portal restart.
func (s ManagedStore) RunLocal(k ManagedKey, serviceID string) error {
	ctx := context.Background()
	var source Source
	started := time.Now().UTC()
	log := s.Log(k)
	err := s.Update(ctx, k, false, func(m *Managed) error {
		if m.Launch.IsZero() || !m.Started.IsZero() || m.Done() || m.Result != nil || m.Request.Source.Kind != "local" || serviceID != m.ID("service") {
			return errors.New("no pending monitor command")
		}
		m.Started = started
		m.Observed = started
		source = m.Request.Source
		return nil
	})
	if err != nil {
		return err
	}
	r := ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "Could not create the command log."}
	f, err := os.OpenFile(log, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err == nil {
		cmd := exec.Command(source.Argv[0], source.Argv[1:]...)
		cmd.Dir = source.Cwd
		cmd.Stdout = f
		cmd.Stderr = f
		r.Evidence = []string{log}
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
	wait:
		for {
			select {
			case err = <-done:
				break wait
			case now := <-tick.C:
				_ = s.Update(ctx, k, false, func(m *Managed) error {
					if !m.Done() && m.Result == nil {
						m.Observed = now.UTC()
					}
					return nil
				})
			}
		}
		_ = f.Close()
		if cmd.ProcessState == nil {
			r.Detail = "Could not start the command."
			if err != nil {
				r.Detail = fmt.Sprintf("Could not start %q. Check the executable and working directory.", source.Argv[0])
				if len(r.Detail) > 4096 {
					r.Detail = "Could not start the command."
				}
			}
		} else {
			status := cmd.ProcessState.ExitCode()
			r.Outcome = "passed"
			r.ExitStatus = &status
			r.Detail = ""
			if status != 0 {
				r.Outcome = "failed"
				r.Detail = fmt.Sprintf("Command exited with status %d.", status)
				if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					r.Detail = "Command terminated by " + ws.Signal().String() + "."
				}
			}
		}
	}
	now := time.Now().UTC()
	r.ElapsedMillis = max(0, now.Sub(started).Milliseconds())
	return s.Update(ctx, k, false, func(m *Managed) error {
		if m.Detached {
			return nil
		}
		m.Retire = true
		if m.Result != nil {
			return nil
		}
		return m.Complete(r, now)
	})
}
