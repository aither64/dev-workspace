package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestSnajpagentProviderObservationsStayWithOriginalWriter(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(dir, &stat); err != nil {
		t.Fatal(err)
	}
	menu := testSnajpagentSelectionMenu()
	menu.Profiles[0].KeyFile = filepath.Join(dir, "synthetic-gateway")
	if err := os.WriteFile(menu.Profiles[0].KeyFile, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	menu.Fallback = &providerconfig.SubscriptionFallback{
		Model: providerconfig.Model{ID: "subscription-model", Effort: "high"}, Daybreak: true,
	}
	calls := 0
	installed := &SnajpagentNewServices{
		AuthDirectory: dir,
		CheckSubscriptionEnrollment: func(context.Context) (EnrollmentState, error) {
			calls++
			return EnrollmentExpired, nil
		},
	}
	turn, response := strings.Repeat("a", 32), strings.Repeat("b", 32)
	state := sessionview.State{
		AuthDirectory: sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino},
		LastCompleted: sessionview.CompletedResponseRoute{Turn: turn, Response: response, Sequence: 7, Fallback: true,
			Provider: "codex", Model: "subscription-model", Effort: "high"},
		FallbackDaybreak: sessionview.FallbackDaybreakObservation{Turn: turn, Response: response, Status: "accepted", Program: "daybreak_blue"},
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	got, err := snajpagentProviderObservations(t.Context(), installed, menu, "", state, check)
	if err != nil || got == nil || len(got.Profiles) != 2 || calls != 1 ||
		got.Profiles[0].State != "key_readable" || got.Profiles[1].State != "expired" ||
		got.LastCompleted == nil || got.LastCompleted.ProviderID != "openai" || !got.LastCompleted.Fallback ||
		got.FallbackStatus == nil || got.FallbackStatus.Status != "accepted" {
		t.Fatalf("observations = %+v, %v; enrollment calls = %d", got, err, calls)
	}
	state.FallbackDaybreak.Response = strings.Repeat("c", 32)
	got, err = snajpagentProviderObservations(t.Context(), installed, menu, "", state, check)
	if err != nil || got.LastCompleted == nil || got.FallbackStatus != nil {
		t.Fatalf("unrelated response was joined: %+v, %v", got, err)
	}
	installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
		installed.AuthDirectory = t.TempDir()
		return EnrollmentValid, nil
	}
	if got, err = snajpagentProviderObservations(t.Context(), installed, menu, "", state, check); got != nil || !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("replacement auth directory inherited observations: %+v, %v", got, err)
	}
}
