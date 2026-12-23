//go:build linux

package web

import (
	"context"
	"errors"
	"testing"
)

func TestSnajpagentRoomRecoverySelectsOnlyMatchedApp(t *testing.T) {
	ctx := t.Context()
	const capable = "/nix/store/capable-room"
	const legacy = "/nix/store/legacy-room"
	refused := errors.New("retained selection changed")
	config := SnajpagentTeamConfig{PackageRoot: capable}
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatal("unconfigured legacy installation acquired authority")
	}
	config.CheckRoomRecoveryPackage = func(_ context.Context, app string) (bool, error) {
		switch app {
		case capable:
			return true, nil
		case legacy:
			return false, nil
		default:
			return false, refused
		}
	}
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) == nil {
		t.Fatal("exact capable app did not bind authority")
	}
	config.PackageRoot = legacy
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatal("qualified app leaked authority to a legacy app")
	}
	config.PackageRoot = "/nix/store/crossed-room"
	if err := config.SelectSnajpagentRoomRecovery(ctx); !errors.Is(err, refused) || snajpagentRoomRecoveryAuthority(config) != nil {
		t.Fatalf("crossed app did not hold: %v", err)
	}
}
