package monitoroperation

import (
	"context"
	"strings"
	"testing"
)

func TestCanceledUnsentReleasesOnlyUnsubmittedCapacity(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	f.lostBootstrap = true
	if _, err := s.Start(ctx, "lead", req); err == nil {
		t.Fatal("missing fault")
	}
	if _, err := s.Cancel(ctx, "lead", req.ID); err != nil {
		t.Fatal(err)
	}
	old, err := s.Status(ctx, "lead", req.ID)
	if err != nil || old.Launch.State != "canceled-unsent" || old.Launch.Receipt != nil {
		t.Fatal(old.Launch.State, err)
	}
	req.ID = strings.Repeat("3", 32)
	req.Source.InvocationID, f.opID, f.lostBootstrap = req.ID, req.ID, false
	if _, err := s.Start(ctx, "lead", req); err != nil {
		t.Fatal(err)
	}
	if f.sends != 1 {
		t.Fatalf("sent %d turns", f.sends)
	}
}
