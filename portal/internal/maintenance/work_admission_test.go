package maintenance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkReadAdmissionRequiresExactTerminalPointerOrEmptyStore(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "profile")
	if err := RequireWorkReadAdmission(t.Context(), root, profile); err != nil {
		t.Fatalf("empty store held: %v", err)
	}
	store := Store{Root: root, Profile: profile}
	if err := store.locked(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := RequireWorkReadAdmission(t.Context(), root, profile); err != nil {
		t.Fatalf("empty initialized store held: %v", err)
	}
	if err := store.StageStartup(t.Context(), testAck, "/candidate", "profile-token", true); err != nil {
		t.Fatal(err)
	}
	if err := RequireWorkReadAdmission(t.Context(), root, profile); err == nil {
		t.Fatal("pending startup allowed Work reads")
	}

	c, _ := fixture(t)
	store = c.Store
	if err := RequireWorkReadAdmission(t.Context(), store.Root, store.Profile); err == nil {
		t.Fatal("active operation allowed Work reads")
	}
	if _, err := store.Update(t.Context(), testID, 0, func(operation *Operation) error {
		operation.CancelRequested = true
		operation.Phase = "cancelled"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := RequireWorkReadAdmission(t.Context(), store.Root, store.Profile); err != nil {
		t.Fatalf("exact terminal operation held: %v", err)
	}
	if err := os.Remove(store.Path(testID)); err != nil {
		t.Fatal(err)
	}
	if err := RequireWorkReadAdmission(t.Context(), store.Root, store.Profile); err == nil {
		t.Fatal("missing pointer target allowed Work reads")
	}
}

func TestWorkReadAdmissionNeverReplaysOlderMaintenance(t *testing.T) {
	for _, size := range []int{1, 64} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			store, owner, output, requests := legacyFixture(t)
			legacyStatus(t, store, owner, output, "complete")
			if err := RequireWorkReadAdmission(t.Context(), store.Root, store.Profile); err == nil {
				t.Fatal("old owner pointer allowed optional Work")
			}
			if err := os.Remove(filepath.Join(store.directory(), "active.json")); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(store.Path(testID))
			if err != nil {
				t.Fatal(err)
			}
			for index := 1; index < size; index++ {
				id := fmt.Sprintf("11111111-1111-4111-8111-%012x", index)
				path := store.Path(id)
				if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := RequireWorkReadAdmission(t.Context(), store.Root, store.Profile); err == nil {
				t.Fatal("unpointed operations allowed optional Work")
			}
			if _, err := os.Lstat(requests); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("optional Work called a retained owner: %v", err)
			}
		})
	}
}
