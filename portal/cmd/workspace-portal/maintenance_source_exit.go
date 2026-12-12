package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

// sourceStopState is passive. The caller owns cutover/worker exclusion; neither
// this proof nor a failed systemctl return consumes or reconciles a launch grant.
func (m maintenanceControl) sourceStopState(ctx context.Context, source maintenance.Service) (string, error) {
	identity, processErr := processIdentity(source.PID)
	if processErr != nil && !errors.Is(processErr, os.ErrNotExist) {
		return "", processErr
	}
	unit, err := readStartupUnit(ctx, source.Unit)
	if err != nil {
		return "", err
	}
	if processErr == nil {
		if identity != source.ProcessIdentity || unit.PID != source.PID || unit.Active != "active" || unit.ControlPID != 0 || unit.Job != "" {
			return "", errors.New("source process or unit changed")
		}
		exe, exeErr := os.Readlink(fmt.Sprintf("/proc/%d/exe", source.PID))
		epoch, epochErr := session.SocketIdentity(source.Socket)
		group, groupErr := processCgroup(source.PID)
		if exeErr != nil || epochErr != nil || groupErr != nil || exe != source.Native || epoch != source.SocketEpoch || group != unit.Cgroup {
			return "", errors.New("source native, socket or cgroup changed")
		}
		freshIdentity, err := processIdentity(source.PID)
		if err != nil || freshIdentity != source.ProcessIdentity {
			return "", errors.New("source process changed during stop admission")
		}
		return "source-current", nil
	}

	clean := unit.Active == "inactive" && unit.Result == "success"
	var attempt maintenance.StartupAttempt
	if !clean {
		attempt, err = m.sourceReadyAttempt(source)
		if err != nil {
			return "", err
		}
	}
	if err := proveSourceExit(ctx, source, attempt, unit, processErr, clean); err != nil {
		return "", err
	}
	// Repeat the unit, PID, group and listener observations after the proof. A
	// different invocation or an unknown observation must not inherit this exit.
	freshUnit, err := readStartupUnit(ctx, source.Unit)
	if err != nil {
		return "", err
	}
	if freshUnit != unit {
		return "", errors.New("source unit changed during exit proof")
	}
	_, processErr = processIdentity(source.PID)
	if err := proveSourceExit(ctx, source, attempt, freshUnit, processErr, clean); err != nil {
		return "", err
	}
	return "source-stopped", nil
}

func (m maintenanceControl) sourceReadyAttempt(source maintenance.Service) (maintenance.StartupAttempt, error) {
	state, err := m.store.Startup()
	if err != nil {
		return maintenance.StartupAttempt{}, err
	}
	for _, grant := range state.LaunchGrants {
		if grant.Unit != source.Unit || grant.Workspace != source.Workspace {
			continue
		}
		if len(grant.Attempts) == 0 {
			break
		}
		attempt := grant.Attempts[len(grant.Attempts)-1]
		if attempt.Disposition != "ready" || attempt.Invocation == "" || attempt.Invocation != grant.Invocation || attempt.Sequence != grant.Sequence ||
			attempt.PID != source.PID || attempt.ProcessIdentity != source.ProcessIdentity || attempt.NativeExecutable != source.Native || attempt.SocketEpoch != source.SocketEpoch {
			break
		}
		return attempt, nil
	}
	return maintenance.StartupAttempt{}, errors.New("forced source exit lacks its exact ready invocation")
}

func proveSourceExit(ctx context.Context, source maintenance.Service, attempt maintenance.StartupAttempt, unit startupUnitState, processErr error, clean bool) error {
	if !errors.Is(processErr, os.ErrNotExist) {
		return errors.New("source process absence unproved")
	}
	if unit.PID != 0 || unit.ControlPID != 0 || unit.Job != "" {
		return errors.New("source unit still owns unfinished work")
	}
	if clean {
		// Legacy successful stops did not save a ready grant. Keep that contract,
		// while checking any remaining current group and listener for survivors.
		if unit.Active != "inactive" || unit.Result != "success" {
			return errors.New("source shutdown was not successful")
		}
		if unit.Cgroup != "" {
			if err := emptyStartupCgroup(unit.Cgroup); err != nil {
				return err
			}
		}
		return noStartupListener(ctx, source.Socket)
	}
	if unit.Active != "failed" || unit.Sub != "failed" || unit.Result != "timeout" || unit.ExecMainCode != 2 || unit.ExecMainStatus != 9 || unit.Invocation != attempt.Invocation {
		return errors.New("source shutdown is not its owned systemd forced stop")
	}
	if unit.Cgroup != "" && unit.Cgroup != attempt.Cgroup {
		return errors.New("source shutdown cgroup changed")
	}
	return proveFailedStartup(ctx, attempt, unit, source.Socket, processErr)
}
