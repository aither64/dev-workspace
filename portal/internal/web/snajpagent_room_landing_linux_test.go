//go:build linux

package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestIRCRoomLandingPhaseRequiresCurrentFullProof(t *testing.T) {
	digest := strings.Repeat("a", 64)
	roster := teamruntime.SnajpagentRoster{
		Schema: 6, Backend: "snajpagent", BackendContract: 1, Workspace: t.TempDir(), Slug: "2026-12-23-room-fixture",
		RootCreationID: digest, SessionIncarnation: strings.Repeat("b", 64), LeadIncarnation: strings.Repeat("c", 64), Revision: 2,
		Members: []teamruntime.SnajpagentRosterMember{{
			Selection: teamruntime.MemberSpec{Role: "implementer", Address: "implementer0", Model: "model", Effort: "high",
				Behavior: "implementer", Access: "workspace_write"},
			AddID: "12345678-1234-4234-8234-123456789abc", Incarnation: strings.Repeat("d", 64),
			AddedAt: time.Now().UTC(), PriorBindingRevision: 3, GrantDigest: digest,
			CatalogDigest: digest, PackageRoot: "/nix/store/fixture", ExecutionAccess: "full_access",
			HostContextSHA256: digest, ConfigDigest: digest,
			Ready: &teamruntime.SnajpagentRosterReady{RosterRevision: 2, BindingRevision: 5, SessionID: strings.Repeat("1", 32),
				InstanceID: strings.Repeat("2", 32), Startup: &sessionview.StartupAnchor{
					Sequence: 1, End: 235, SHA256: digest, ContextSHA256: digest}},
		}},
	}
	var host supervisor.Observation
	host.Descriptor.Incarnation = roster.SessionIncarnation
	base := teamruntime.SnajpagentIRCRoom{
		Generation: strings.Repeat("e", 32), State: "enabled", RosterRevision: 2, Endpoint: "team/" + strings.Repeat("a", 32),
		SupervisorSHA256: inputdelivery.Digest(host.WorkerHost()),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{
			{Address: "lead", WorkerSHA256: digest, Session: strings.Repeat("3", 32), Instance: strings.Repeat("4", 32)},
			{Address: "implementer0", WorkerSHA256: digest, Session: strings.Repeat("1", 32), Instance: strings.Repeat("2", 32)},
		},
	}
	current, err := teamruntime.NextSnajpagentIRCRoomEpoch(roster, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, state, want string
		proof             func(supervisor.IRCWireRequest) (supervisor.IRCWireReply, error)
	}{
		{"missing", "enabled", "joining", nil},
		{"exact", "enabled", "ready", func(r supervisor.IRCWireRequest) (supervisor.IRCWireReply, error) {
			return supervisor.IRCWireReply{Request: r, Outcome: "running"}, nil
		}},
		{"stale generation", "enabled", "joining", func(r supervisor.IRCWireRequest) (supervisor.IRCWireReply, error) {
			r.Generation = strings.Repeat("e", 32)
			return supervisor.IRCWireReply{Request: r, Outcome: "running"}, nil
		}},
		{"unsigned", "enabled", "joining", func(r supervisor.IRCWireRequest) (supervisor.IRCWireReply, error) {
			return supervisor.IRCWireReply{Request: r, Outcome: "running"}, errors.New("signed route unavailable")
		}},
		{"closing", "closing", "closing", nil},
		{"revoked", "revoked", "revoked", nil},
		{"withdrawn", "revoked", "withdrawn", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			room, recovery := current, *current.Recovery
			room.State, room.Recovery = tt.state, &recovery
			if tt.name == "withdrawn" {
				recovery.Desired = teamruntime.SnajpagentRoomWithdrawn
			}
			roster.RoomIRC = &room
			got, err := admittedSnajpagentRoomLandingEpoch(t.Context(), roster, host, func(_ context.Context, req supervisor.IRCWireRequest) (supervisor.IRCWireReply, error) {
				if tt.proof == nil {
					if tt.state != "enabled" {
						t.Error("closed Room asked for a live reading")
					}
					return supervisor.IRCWireReply{}, teamruntime.ErrSnajpagentTeamHeld
				}
				if req.Operation != supervisor.IRCRoomStatus {
					t.Error("landing checked less than full Status")
				}
				return tt.proof(req)
			})
			if err != nil || got.Phase != tt.want || got.Epoch != 1 || got.Generation != current.Generation || got.PreviousGeneration != "" {
				t.Fatalf("phase = %+v, %v, want %s and persisted generation", got, err, tt.want)
			}
		})
	}
}
