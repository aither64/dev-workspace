package session

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
)

func TestRecoveryWorkerBindingProjection(t *testing.T) {
	for _, test := range []struct {
		name, fault  string
		active, want []string
		transfer     bool
	}{
		{"member", "", []string{"root", "member", "sibling"}, []string{"root", "sibling", "child"}, true},
		{"lead", "lead", []string{"lead-source", "sibling"}, []string{"sibling", "child"}, true},
		{"manual", "", []string{"root", "member", "sibling"}, []string{"root", "sibling"}, false},
		{"stop-before", "", []string{"root", "member", "sibling"}, []string{"root", "sibling"}, false},
		{"selection-only", "noop", []string{"root", "member", "sibling"}, []string{"root", "member", "sibling"}, false},
		{"source-revoked", "", []string{"root", "sibling"}, []string{"root", "sibling"}, true},
		{"uncertain-write-retry", "", []string{"root", "sibling", "child"}, []string{"root", "sibling", "child"}, true},
		{"stop-after-publication", "", []string{"root", "sibling", "child"}, []string{"root", "sibling", "child"}, false},
		{"old-record-epoch", "old-epoch", []string{"root", "member", "sibling"}, []string{"root", "sibling"}, true},
		{"changed-socket", "bad-epoch", []string{"root", "member"}, nil, true},
		{"wrong-root", "bad-root", []string{"root", "member"}, nil, true},
		{"wrong-key", "bad-key", []string{"root", "member"}, nil, true},
		{"duplicate-child", "duplicate", []string{"root", "member"}, nil, true},
		{"missing-record", "missing", nil, nil, true},
		{"retained-fork-v1", "legacy", []string{"root", "member", "sibling"}, []string{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			socketDirectory, err := os.MkdirTemp("/tmp", "recovery-grant-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(socketDirectory) })
			socket := filepath.Join(socketDirectory, "native.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			store := RecoveryStore{Root: filepath.Join(root, "state"), Workspace: root}
			ctx := context.Background()
			epoch, err := SocketIdentity(socket)
			if err != nil {
				t.Fatal(err)
			}
			if test.fault != "missing" {
				if err := store.Set(ctx, "example", "root", socket, true, false); err != nil {
					t.Fatal(err)
				}
				if err := store.Update(ctx, "example", func(r *Recovery) error {
					r.ActiveThreads = append([]string{}, test.active...)
					if test.fault == "old-epoch" {
						r.SocketIdentity = "old-epoch"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			key := codexproviders.BindingKey{Workspace: root, Slug: "example", Incarnation: strings.Repeat("a", 64), RootThreadID: "root", Member: "implementer0", OriginalThreadID: "member"}
			source := codexproviders.ResolvedBinding{Key: key, ThreadID: "member", Provider: "pool", Revision: 0, Socket: socket}
			if test.fault == "lead" {
				source.Key.Member, source.Key.OriginalThreadID, source.ThreadID = "lead", "root", "lead-source"
			}
			destination := source
			destination.ThreadID, destination.Provider, destination.Revision = "child", "openai", 7
			changes := []CodexBindingChange{{Source: source, Destination: destination}}
			origin := "root"
			switch test.fault {
			case "noop":
				changes = nil
			case "bad-key":
				changes[0].Destination.Key.Incarnation = strings.Repeat("b", 64)
			case "bad-root":
				origin = "another-root"
			case "bad-epoch":
				epoch = "another-socket-epoch"
			case "duplicate":
				changes = append(changes, changes[0])
			}
			before, _ := store.Load("example")
			project := func() error {
				return store.ProjectCodexWorkerBindings(ctx, "example", origin, socket, epoch, changes, test.transfer)
			}
			if test.fault == "legacy" {
				project = func() error { return store.ProjectCodexBinding(ctx, "example", "root", socket) }
			}
			err = project()
			if strings.HasPrefix(test.fault, "bad-") || test.fault == "duplicate" {
				after, _ := store.Load("example")
				if err == nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("invalid mapping changed permission: %v %+v", err, after)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := store.Load("example")
			if test.fault == "missing" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("projection created missing recovery authority", err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(after.ActiveThreads, test.want) || after.SocketIdentity != before.SocketIdentity || !after.Automatic || after.ThreadID != "root" {
				t.Fatalf("projection changed authority: error=%v record=%+v want=%v", err, after, test.want)
			}
			if err := project(); err != nil {
				t.Fatal(err)
			}
			retried, _ := store.Load("example")
			if !reflect.DeepEqual(after, retried) {
				t.Fatal("exact projection retry changed grants")
			}
		})
	}
}

func TestRecoverySurvivesRuntimeLossWithoutExecutionPermission(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "codex.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	store := RecoveryStore{Root: filepath.Join(root, "state"), Workspace: filepath.Join(root, "workspace")}
	ctx := context.Background()
	if err := store.Set(ctx, "example", "root", socket, true, true); err != nil {
		t.Fatal(err)
	}
	old, err := store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := SocketIdentity(socket)
	if err != nil || !old.Active("root", epoch) {
		t.Fatal("live root lost permission")
	}
	listener.Close()
	listener, err = net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	epoch, err = SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	if old.Active("root", epoch) || !old.Automatic {
		t.Fatal("restart either executed work or lost restoration intent")
	}
	if err := store.Set(ctx, "example", "root", socket, true, false); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Load("example")
	if err != nil || restored.Active("root", epoch) {
		t.Fatal("runtime restore activated Codex")
	}
	if err := store.Set(ctx, "example", "other-root", socket, true, false); err == nil {
		t.Fatal("recovery replaced the exact root")
	}
	if err := store.Set(ctx, "example", "root", socket, false, false); err != nil {
		t.Fatal(err)
	}
	stopped, err := store.Load("example")
	if err != nil || stopped.Automatic {
		t.Fatal("stop retained automatic restoration")
	}
}

func TestRecoveryPortalRestartPreservesActiveRootAndMemberHold(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "codex.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	store := RecoveryStore{Root: filepath.Join(root, "state"), Workspace: root}
	if err := store.Set(context.Background(), "example", "root", socket, true, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(context.Background(), "example", "root", socket, true, false); err != nil {
		t.Fatal(err)
	}
	record, err := store.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	epoch, _ := SocketIdentity(socket)
	if !record.Active("root", epoch) || record.Active("member", epoch) {
		t.Fatal("portal restart changed execution permissions")
	}
	if err := store.Retire(context.Background(), "example", "root", socket, false); err != nil {
		t.Fatal(err)
	}
	record, _ = store.Load("example")
	if record.Automatic || len(record.ActiveThreads) != 0 {
		t.Fatal("archive retained execution intent")
	}
	if err := store.Retire(context.Background(), "example", "root", socket, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("example"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete retained sidecar: %v", err)
	}
}

func TestRecoveryRefusesForeignOrUnversionedState(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(root, "codex.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	store := RecoveryStore{Root: filepath.Join(root, "state"), Workspace: root}
	if err := store.Set(context.Background(), "example", "root", socket, true, false); err != nil {
		t.Fatal(err)
	}
	path, _ := store.path("example")
	for _, body := range []string{`{"schema":2}`, `{"schema":1,"workspace":"foreign"}`, `{"schema":1,"unknown":true}`} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Load("example"); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}
