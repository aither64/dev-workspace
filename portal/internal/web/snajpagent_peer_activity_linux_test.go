//go:build linux

package web

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestSnajpagentPeerRowsKeepIndependentSamples(t *testing.T) {
	rows := []snajpagentPeerActivityRow{
		{Address: "lead", State: "ready"},
		{Address: "implementer0", State: "ready"},
		{Address: "implementer1", State: "ready"},
		{Address: "reviewer0", State: "creating"},
	}
	started := make(chan struct{})
	var calls atomic.Int32
	sampleSnajpagentTeamSeats(t.Context(), len(rows), func(index int) string {
		if rows[index].State == "ready" {
			return rows[index].Address
		}
		return ""
	}, func(ctx context.Context, index int, address string) {
		calls.Add(1)
		switch address {
		case "lead":
			close(started)
			<-ctx.Done()
			// A late positive is no longer a fresh sample.
		case "implementer0":
			<-started
		case "implementer1":
			rows[index].Snapshot = &snajpagentPeerState{CurrentState: "idle", ObservedAtMS: 1}
			return
		default:
			t.Errorf("opened a non-ready peer: %s", address)
		}
		if ctx.Err() == nil {
			rows[index].Snapshot = &snajpagentPeerState{CurrentState: "working", ObservedAtMS: 1}
		}
	})
	if calls.Load() != 3 || rows[0].Snapshot != nil || rows[1].Snapshot == nil ||
		rows[1].Snapshot.CurrentState != "working" || rows[2].Snapshot == nil ||
		rows[2].Snapshot.CurrentState != "idle" || rows[3].Snapshot != nil {
		t.Fatalf("unexpected peer results: %+v", rows)
	}
}
