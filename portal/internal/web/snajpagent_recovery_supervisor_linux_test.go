package web

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestRecoverySupervisorRefusesMissingOrCrossedAuthority(t *testing.T) {
	stage := supervisor.WorkerRequest{Action: supervisor.WorkerResume}
	stage.ManagedResume.RecoveryOperation = strings.Repeat("a", 32)
	config := SnajpagentTeamConfig{}
	if _, err := SnajpagentSupervisorTeam(config, "").Member(t.Context(), supervisor.Observation{},
		supervisor.WorkerWireRequest{}, stage); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("recovery member fell into another admission arm: %v", err)
	}
	var closes int
	config.OpenRecovery = func(context.Context, supervisor.Observation) (SnajpagentRecoverySupervisorProof, bool, error) {
		return SnajpagentRecoverySupervisorProof{Close: func() { closes++ }}, true, nil
	}
	found, err := trySnajpagentRecoveryRoom(t.Context(), config, supervisor.Observation{}, supervisor.IRCWireRequest{},
		func(supervisor.IRCRoomGrant) error {
			t.Fatal("unproved recovery Room reached issue")
			return nil
		})
	if !found || !errors.Is(err, sessionlaunch.ErrHeld) || closes != 1 {
		t.Fatalf("unproved recovery Room fell into another arm: %t, %v, closes %d", found, err, closes)
	}
}
