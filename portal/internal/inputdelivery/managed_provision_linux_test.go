//go:build linux

package inputdelivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func managedProvisionFixture(t *testing.T) (string, ManagedProvisionScope) {
	t.Helper()
	root, scope := t.TempDir(), ManagedProvisionScope{
		WorkspaceName: "managed-fixture",
		Workspace:     t.TempDir(),
	}
	if err := os.MkdirAll(filepath.Dir(ManagedProvisionPath(root, scope.Workspace)), 0o700); err != nil {
		t.Fatal(err)
	}
	return root, scope
}

func managedFirstUseAllow(ctx context.Context, _ ManagedProvisionScope) error {
	return ctx.Err()
}

func TestProvisionManagedPublishesExactRecordAndReopensBoth(t *testing.T) {
	root, scope := managedProvisionFixture(t)
	var inside, gates, admissions atomic.Int64
	gate := func(ctx context.Context, run func() error) error {
		if !inside.CompareAndSwap(0, 1) {
			return errors.New("nested managed provisioning gate")
		}
		defer inside.Store(0)
		gates.Add(1)
		if err := ctx.Err(); err != nil {
			return err
		}
		return run()
	}
	firstUse := func(ctx context.Context, got ManagedProvisionScope) error {
		if inside.Load() != 1 || got != scope {
			return errors.New("first-use proof ran outside its exact gate")
		}
		admissions.Add(1)
		return ctx.Err()
	}
	if _, err := OpenProvisionedManaged(t.Context(), root, scope, gate); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open created missing provisioning: %v", err)
	}
	store, err := ProvisionManaged(t.Context(), root, scope, gate, firstUse)
	if err != nil {
		t.Fatal(err)
	}
	if gates.Load() < 8 || admissions.Load() < 5 {
		t.Fatalf("provisioning skipped fresh checks: gates=%d first-use=%d", gates.Load(), admissions.Load())
	}
	record := managedProvisionRecord{WorkspaceName: scope.WorkspaceName,
		Workspace: scope.Workspace, StoreVersion: 1}
	want, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(ManagedProvisionPath(root, scope.Workspace))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("provisioning record = %q, want %q: %v", got, want, err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(got, &fields) != nil || len(fields) != 3 || fields["workspaceName"] == nil ||
		fields["workspace"] == nil || fields["storeVersion"] == nil {
		t.Fatalf("provisioning record fields = %v", fields)
	}
	for _, path := range []string{ManagedProvisionPath(root, scope.Workspace), ManagedPath(root, scope.Workspace)} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("private file %q = %+v, %v", path, info, err)
		}
	}
	row := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, row, managedAllow); err != nil || !won {
		t.Fatalf("final reopened store is not writable: %t, %v", won, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, err = OpenProvisionedManaged(t.Context(), root, scope, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if got, err := store.Load(t.Context(), row.Key); err != nil || !reflect.DeepEqual(got, row) {
		t.Fatalf("cold provisioned row = %+v, %v", got, err)
	}
	if _, err := ProvisionManaged(t.Context(), root, scope, gate, firstUse); !errors.Is(err, ErrConflict) {
		t.Fatalf("repeated setup did not refuse: %v", err)
	}
	if _, err := os.Stat(Path(root, scope.Workspace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisioning changed Pi state: %v", err)
	}
}

func TestOpenProvisionedManagedRequiresExactPrivatePair(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, string, ManagedProvisionScope)
		open   func(ManagedProvisionScope) ManagedProvisionScope
		want   error
	}{
		{"record removed", func(t *testing.T, root string, scope ManagedProvisionScope) {
			if err := os.Remove(ManagedProvisionPath(root, scope.Workspace)); err != nil {
				t.Fatal(err)
			}
		}, nil, os.ErrNotExist},
		{"database removed", func(t *testing.T, root string, scope ManagedProvisionScope) {
			if err := os.Remove(ManagedPath(root, scope.Workspace)); err != nil {
				t.Fatal(err)
			}
		}, nil, os.ErrNotExist},
		{"wrong registered name", nil, func(scope ManagedProvisionScope) ManagedProvisionScope {
			scope.WorkspaceName = "other-name"
			return scope
		}, ErrConflict},
		{"unsafe record mode", func(t *testing.T, root string, scope ManagedProvisionScope) {
			if err := os.Chmod(ManagedProvisionPath(root, scope.Workspace), 0o644); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrInvalid},
		{"unsafe record directory", func(t *testing.T, root string, scope ManagedProvisionScope) {
			if err := os.Chmod(filepath.Dir(ManagedProvisionPath(root, scope.Workspace)), 0o755); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrInvalid},
		{"wrong store version", func(t *testing.T, root string, scope ManagedProvisionScope) {
			path := ManagedProvisionPath(root, scope.Workspace)
			foreign := managedProvisionRecord{WorkspaceName: scope.WorkspaceName,
				Workspace: scope.Workspace, StoreVersion: 2}
			data, _ := json.Marshal(foreign)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrConflict},
		{"wrong canonical root", func(t *testing.T, root string, scope ManagedProvisionScope) {
			path := ManagedProvisionPath(root, scope.Workspace)
			foreign := managedProvisionRecord{WorkspaceName: scope.WorkspaceName,
				Workspace: t.TempDir(), StoreVersion: 1}
			data, _ := json.Marshal(foreign)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrConflict},
		{"partial record", func(t *testing.T, root string, scope ManagedProvisionScope) {
			if err := os.WriteFile(ManagedProvisionPath(root, scope.Workspace), []byte(`{"workspaceName":"managed-fixture"`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if test.change != nil {
				test.change(t, root, scope)
			}
			selected := scope
			if test.open != nil {
				selected = test.open(scope)
			}
			if store, err := OpenProvisionedManaged(t.Context(), root, selected, testGate); !errors.Is(err, test.want) {
				if store != nil {
					store.Close(context.Background())
				}
				t.Fatalf("open error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestManagedStoreScopeBindingUsesActualOpener(t *testing.T) {
	t.Run("provisioned v1", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.Background())
		if !store.MatchesManagedScope(root, scope) {
			t.Fatal("provisioned v1 did not match its zero-version scope")
		}
		explicit := scope
		explicit.StoreVersion = 1
		if !store.MatchesManagedScope(root, explicit) {
			t.Fatal("provisioned v1 did not match its explicit scope")
		}
		for _, change := range []func(*string, *ManagedProvisionScope){
			func(root *string, _ *ManagedProvisionScope) { *root = t.TempDir() },
			func(_ *string, scope *ManagedProvisionScope) { scope.WorkspaceName = "other-name" },
			func(_ *string, scope *ManagedProvisionScope) { scope.Workspace = t.TempDir() },
			func(_ *string, scope *ManagedProvisionScope) { scope.StoreVersion = 2 },
			func(_ *string, scope *ManagedProvisionScope) { scope.WorkspaceName = "" },
		} {
			selectedRoot, selected := root, explicit
			change(&selectedRoot, &selected)
			if store.MatchesManagedScope(selectedRoot, selected) {
				t.Fatalf("provisioned v1 matched foreign scope: root=%q scope=%+v", selectedRoot, selected)
			}
		}
	})

	t.Run("provisioned v2", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		scope.StoreVersion = 2
		store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.Background())
		if !store.MatchesManagedScope(root, scope) {
			t.Fatal("provisioned v2 did not match its exact scope")
		}
		for _, version := range []int{0, 1} {
			selected := scope
			selected.StoreVersion = version
			if store.MatchesManagedScope(root, selected) {
				t.Fatalf("provisioned v2 matched version %d", version)
			}
		}
		empty := ManagedProvisionScope{Workspace: scope.Workspace, StoreVersion: 1}
		if store.MatchesManagedScope(root, empty) {
			t.Fatal("provisioned v2 matched the raw v1 scope")
		}
	})

	t.Run("raw v1", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		if err := os.MkdirAll(filepath.Dir(ManagedPath(root, scope.Workspace)), 0o700); err != nil {
			t.Fatal(err)
		}
		store, err := CreateManaged(t.Context(), root, scope.Workspace, testGate)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.Background())
		raw := ManagedProvisionScope{Workspace: scope.Workspace, StoreVersion: 1}
		if !store.MatchesManagedScope(root, raw) {
			t.Fatal("raw v1 did not match its empty-name fixture scope")
		}
		if store.MatchesManagedScope(root, scope) {
			t.Fatal("raw v1 matched a provisioned scope")
		}
		raw.StoreVersion = 2
		if store.MatchesManagedScope(root, raw) {
			t.Fatal("raw v1 matched v2")
		}
	})
}

func createOrdinaryDatabaseAtManagedPath(t *testing.T, root string, scope ManagedProvisionScope) {
	t.Helper()
	pool, connection, err := openPrivateSQLite(t.Context(), ManagedPath(root, scope.Workspace), privateSQLiteCreate)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{workspace: scope.Workspace, pool: pool, db: connection}
	if err := store.initialize(t.Context()); err != nil {
		connection.Close()
		pool.Close()
		t.Fatal(err)
	}
	if err := errors.Join(connection.Close(), pool.Close()); err != nil {
		t.Fatal(err)
	}
}

func writeManagedProvisionRecord(t *testing.T, root string, scope ManagedProvisionScope) {
	t.Helper()
	data, err := json.Marshal(scope.record())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ManagedProvisionPath(root, scope.Workspace), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func alterManagedSchema(t *testing.T, root string, scope ManagedProvisionScope, statements ...string) {
	t.Helper()
	pool, connection, err := openPrivateSQLite(t.Context(), ManagedPath(root, scope.Workspace), privateSQLiteExisting)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err := connection.ExecContext(t.Context(), statement); err != nil {
			connection.Close()
			pool.Close()
			t.Fatal(err)
		}
	}
	if err := errors.Join(connection.Close(), pool.Close()); err != nil {
		t.Fatal(err)
	}
}

func openManagedTestConnection(t *testing.T, path string) (*sql.DB, *sql.Conn) {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path}
	pool, err := sql.Open("sqlite", u.String()+"?mode=rw&_pragma=busy_timeout(1000)&_pragma=synchronous(FULL)")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	connection, err := pool.Conn(t.Context())
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	return pool, connection
}

func requireManagedJournalMode(t *testing.T, connection *sql.Conn, want string) {
	t.Helper()
	var got string
	if err := connection.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("journal mode = %q, want %q", got, want)
	}
}

func setManagedJournalMode(t *testing.T, root string, scope ManagedProvisionScope, mode string) {
	t.Helper()
	pool, connection := openManagedTestConnection(t, ManagedPath(root, scope.Workspace))
	var got string
	if err := connection.QueryRowContext(t.Context(), "PRAGMA journal_mode="+mode).Scan(&got); err != nil {
		connection.Close()
		pool.Close()
		t.Fatal(err)
	}
	if got != strings.ToLower(mode) {
		connection.Close()
		pool.Close()
		t.Fatalf("set journal mode = %q, want %q", got, strings.ToLower(mode))
	}
	if err := errors.Join(connection.Close(), pool.Close()); err != nil {
		t.Fatal(err)
	}
}

func requireInvalidManagedOpenWithoutWrite(t *testing.T, root string, scope ManagedProvisionScope) {
	t.Helper()
	path := ManagedPath(root, scope.Workspace)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("precondition companion %q = %v", suffix, err)
		}
	}
	store, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if store != nil {
		store.Close(context.Background())
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid managed schema opened: %v", err)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("invalid managed database changed: %v", readErr)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid open created companion %q: %v", suffix, err)
		}
	}
}

func TestOpenProvisionedManagedRequiresExactManagedSchema(t *testing.T) {
	t.Run("ordinary v1 database", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		createOrdinaryDatabaseAtManagedPath(t, root, scope)
		writeManagedProvisionRecord(t, root, scope)
		requireInvalidManagedOpenWithoutWrite(t, root, scope)
	})
	for _, test := range []struct {
		name       string
		statements []string
	}{
		{"missing native claim", []string{"DROP INDEX managed_native_claim"}},
		{"nonunique native claim", []string{
			"DROP INDEX managed_native_claim",
			"CREATE INDEX managed_native_claim ON managed_attempts(native_session,native_instance,native_id) WHERE native_session IS NOT NULL",
		}},
		{"wrong native claim predicate", []string{
			"DROP INDEX managed_native_claim",
			"CREATE UNIQUE INDEX managed_native_claim ON managed_attempts(native_session,native_instance,native_id) WHERE native_instance IS NOT NULL",
		}},
		{"suppressing managed attempt trigger", []string{
			"CREATE TRIGGER managed_attempts_suppress BEFORE INSERT ON managed_attempts BEGIN SELECT RAISE(IGNORE); END",
		}},
		{"removing managed attempt trigger", []string{
			"CREATE TRIGGER managed_attempts_remove AFTER INSERT ON managed_attempts BEGIN DELETE FROM managed_attempts WHERE rowid=NEW.rowid; END",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			alterManagedSchema(t, root, scope, test.statements...)
			requireInvalidManagedOpenWithoutWrite(t, root, scope)
		})
	}
	t.Run("delete journal with matching schema", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		setManagedJournalMode(t, root, scope, "DELETE")
		requireInvalidManagedOpenWithoutWrite(t, root, scope)
	})
	t.Run("governed managed database", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
		if err != nil {
			t.Fatal(err)
		}
		attempt := managedFixture(scope.Workspace, ManagedDirect)
		if won, err := store.CAS(t.Context(), nil, attempt, managedAllow); err != nil || !won {
			t.Fatalf("populate governed database = %t, %v", won, err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		store, err = OpenProvisionedManaged(t.Context(), root, scope, testGate)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := store.Load(t.Context(), attempt.Key); err != nil || !reflect.DeepEqual(got, attempt) {
			t.Fatalf("governed row = %+v, %v", got, err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestOpenProvisionedManagedUsesLiveWALAndOwningConnection(t *testing.T) {
	root, scope := managedProvisionFixture(t)
	store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	alterManagedSchema(t, root, scope,
		"DROP INDEX managed_native_claim",
		"CREATE UNIQUE INDEX managed_native_claim ON managed_attempts(native_session,native_instance,native_id) WHERE native_instance IS NOT NULL")

	path := ManagedPath(root, scope.Workspace)
	pool, writer := openManagedTestConnection(t, path)
	defer pool.Close()
	defer writer.Close()
	requireManagedJournalMode(t, writer, "wal")
	if _, err := writer.ExecContext(t.Context(), "PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(t.Context(), "DROP INDEX managed_native_claim"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(t.Context(), managedNativeClaimSchema); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("hot WAL = %+v, %v", info, err)
	}

	piPath := Path(root, scope.Workspace)
	if err := os.MkdirAll(filepath.Dir(piPath), 0o700); err != nil {
		t.Fatal(err)
	}
	piBefore := []byte("pre-existing Pi bytes")
	if err := os.WriteFile(piPath, piBefore, 0o600); err != nil {
		t.Fatal(err)
	}

	opened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatalf("open with live canonical schema in WAL: %v", err)
	}
	defer opened.Close(context.Background())
	var busy, logFrames, checkpointed int
	if err := writer.QueryRowContext(t.Context(), "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if busy != 0 || logFrames == 0 || checkpointed == 0 {
		t.Fatalf("concurrent checkpoint = busy %d, log %d, checkpointed %d", busy, logFrames, checkpointed)
	}
	piAfter, err := os.ReadFile(piPath)
	if err != nil || !reflect.DeepEqual(piAfter, piBefore) {
		t.Fatalf("Pi bytes changed: %q, %v", piAfter, err)
	}
}

func TestOpenProvisionedManagedHoldsOnBusyWAL(t *testing.T) {
	root, scope := managedProvisionFixture(t)
	store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	pool, writer := openManagedTestConnection(t, ManagedPath(root, scope.Workspace))
	defer pool.Close()
	defer writer.Close()
	requireManagedJournalMode(t, writer, "wal")
	if _, err := writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if opened != nil {
		opened.Close(context.Background())
		t.Fatal("busy managed database returned a store")
	}
	if err == nil {
		t.Fatal("busy managed database opened without an error")
	}
	if _, rollbackErr := writer.ExecContext(context.Background(), "ROLLBACK"); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}

	opened, err = OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatalf("open after original writer release: %v", err)
	}
	if err := opened.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func runManagedSharedLockProbe(t *testing.T, root string, scope ManagedProvisionScope, wantLocked bool) {
	t.Helper()
	spec := managedProvisionProcessSpec{Root: root, WorkspaceName: scope.WorkspaceName,
		Workspace: scope.Workspace, Action: "shared_lock"}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "provision.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestManagedProvisionProcess$", "-test.count=1")
	command.Env = append(os.Environ(), "MANAGED_PROVISION_PROCESS_SPEC="+path)
	err = command.Run()
	var exit *exec.ExitError
	locked := errors.As(err, &exit) && exit.ExitCode() == 74
	if wantLocked && !locked {
		t.Fatalf("cross-process SQLite shared-byte range was not locked: %v", err)
	}
	if !wantLocked && err != nil {
		t.Fatalf("cross-process SQLite shared-byte range after release: %v", err)
	}
}

func TestOpenProvisionedManagedPreservesProcessSQLiteLocks(t *testing.T) {
	root, scope := managedProvisionFixture(t)
	store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	store, err = OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if _, err := store.db.ExecContext(t.Context(), "BEGIN"); err != nil {
		t.Fatal(err)
	}
	defer store.db.ExecContext(context.Background(), "ROLLBACK")
	var attempts int
	if err := store.db.QueryRowContext(t.Context(), "SELECT count(*) FROM managed_attempts").Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	runManagedSharedLockProbe(t, root, scope, true)

	additional, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if err := additional.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	runManagedSharedLockProbe(t, root, scope, true)

	if _, err := store.db.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	runManagedSharedLockProbe(t, root, scope, false)
}

func TestProvisionManagedRejectsInvalidDestinationBeforeDatabaseCreation(t *testing.T) {
	for _, test := range []struct {
		name    string
		fixture func(*testing.T) (string, ManagedProvisionScope)
	}{
		{"missing marker leaf under public parent", func(t *testing.T) (string, ManagedProvisionScope) {
			root, scope := managedProvisionFixture(t)
			parent := filepath.Dir(ManagedProvisionPath(root, scope.Workspace))
			if err := os.Remove(parent); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Dir(parent), 0o755); err != nil {
				t.Fatal(err)
			}
			return root, scope
		}},
		{"unsafe marker leaf", func(t *testing.T) (string, ManagedProvisionScope) {
			root, scope := managedProvisionFixture(t)
			if err := os.Chmod(filepath.Dir(ManagedProvisionPath(root, scope.Workspace)), 0o755); err != nil {
				t.Fatal(err)
			}
			return root, scope
		}},
		{"oversized canonical record", func(t *testing.T) (string, ManagedProvisionScope) {
			root := t.TempDir()
			parts := make([]string, 32)
			for i := range parts {
				parts[i] = strings.Repeat(`"`, 100)
			}
			scope := ManagedProvisionScope{WorkspaceName: "managed-fixture", Workspace: filepath.Join(append([]string{"/workspace"}, parts...)...)}
			if err := os.MkdirAll(filepath.Dir(ManagedProvisionPath(root, scope.Workspace)), 0o700); err != nil {
				t.Fatal(err)
			}
			return root, scope
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, scope := test.fixture(t)
			if _, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow); err == nil {
				t.Fatal("invalid destination was provisioned")
			}
			for _, path := range []string{ManagedPath(root, scope.Workspace), ManagedProvisionPath(root, scope.Workspace)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("invalid destination created %q: %v", path, err)
				}
			}
		})
	}
}

func TestProvisionManagedRetainsInterruptedEvidenceWithoutRecreation(t *testing.T) {
	for _, phase := range []string{"after database", "after record"} {
		t.Run(phase, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			withdrawn := errors.New("first-use proof withdrawn")
			firstUse := func(ctx context.Context, got ManagedProvisionScope) error {
				if got != scope {
					return ErrInvalid
				}
				database := fileExists(ManagedPath(root, scope.Workspace))
				record := fileExists(ManagedProvisionPath(root, scope.Workspace))
				if (phase == "after database" && database && !record) || (phase == "after record" && record) {
					return withdrawn
				}
				return ctx.Err()
			}
			if _, err := ProvisionManaged(t.Context(), root, scope, testGate, firstUse); !errors.Is(err, withdrawn) {
				t.Fatalf("interrupted provision = %v", err)
			}
			if !fileExists(ManagedPath(root, scope.Workspace)) ||
				(phase == "after record") != fileExists(ManagedProvisionPath(root, scope.Workspace)) {
				t.Fatalf("wrong retained halves after %s", phase)
			}
			if _, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow); !errors.Is(err, ErrConflict) {
				t.Fatalf("interrupted setup recreated state: %v", err)
			}
			store, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
			if phase == "after database" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("database-only setup opened: %v", err)
				}
			} else if err != nil {
				t.Fatalf("completed durable pair did not recover: %v", err)
			} else if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProvisionManagedRequiresLivePositiveFirstUse(t *testing.T) {
	for _, test := range []struct {
		name     string
		context  func(context.Context) context.Context
		firstUse ManagedFirstUse
		want     error
	}{
		{"denied", func(ctx context.Context) context.Context { return ctx },
			func(context.Context, ManagedProvisionScope) error { return ErrConflict }, ErrConflict},
		{"canceled", func(ctx context.Context) context.Context {
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			return canceled
		}, managedFirstUseAllow, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			if _, err := ProvisionManaged(test.context(t.Context()), root, scope, testGate, test.firstUse); !errors.Is(err, test.want) {
				t.Fatalf("provision error = %v, want %v", err, test.want)
			}
			for _, path := range []string{ManagedPath(root, scope.Workspace), ManagedProvisionPath(root, scope.Workspace)} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused first use created %q: %v", path, err)
				}
			}
		})
	}
}

type managedProvisionProcessSpec struct {
	Root, WorkspaceName, Workspace, Crash, Action string
}

func TestManagedProvisionProcess(t *testing.T) {
	path := os.Getenv("MANAGED_PROVISION_PROCESS_SPEC")
	if path == "" {
		t.Skip("subprocess fixture")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec managedProvisionProcessSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Action == "shared_lock" {
		file, err := os.OpenFile(ManagedPath(spec.Root, spec.Workspace), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		// These are SQLite's unix VFS SHARED_FIRST and SHARED_SIZE. A writer
		// over the full range conflicts with any byte held by a SHARED lock.
		lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0x40000002, Len: 510}
		if err := syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &lock); errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EAGAIN) {
			os.Exit(74)
		} else if err != nil {
			t.Fatal(err)
		}
		lock.Type = syscall.F_UNLCK
		if err := syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &lock); err != nil {
			t.Fatal(err)
		}
		return
	}
	scope := ManagedProvisionScope{WorkspaceName: spec.WorkspaceName, Workspace: spec.Workspace}
	firstUse := func(ctx context.Context, _ ManagedProvisionScope) error {
		database := fileExists(ManagedPath(spec.Root, spec.Workspace))
		record := fileExists(ManagedProvisionPath(spec.Root, spec.Workspace))
		if (spec.Crash == "after_database" && database && !record) || (spec.Crash == "after_record" && record) {
			os.Exit(73)
		}
		return ctx.Err()
	}
	store, err := ProvisionManaged(t.Context(), spec.Root, scope, testGate, firstUse)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionManagedProcessCrashRetainsOriginalEvidence(t *testing.T) {
	for _, crash := range []string{"after_database", "after_record"} {
		t.Run(crash, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			spec := managedProvisionProcessSpec{Root: root, WorkspaceName: scope.WorkspaceName,
				Workspace: scope.Workspace, Crash: crash}
			data, _ := json.Marshal(spec)
			path := filepath.Join(t.TempDir(), "provision.json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(os.Args[0], "-test.run=^TestManagedProvisionProcess$", "-test.count=1")
			command.Env = append(os.Environ(), "MANAGED_PROVISION_PROCESS_SPEC="+path)
			err := command.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 73 {
				t.Fatalf("crash process = %v", err)
			}
			if !fileExists(ManagedPath(root, scope.Workspace)) ||
				(crash == "after_record") != fileExists(ManagedProvisionPath(root, scope.Workspace)) {
				t.Fatalf("wrong retained halves after %s", crash)
			}
			if _, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow); !errors.Is(err, ErrConflict) {
				t.Fatalf("crashed provisioning recreated state: %v", err)
			}
			store, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
			if crash == "after_database" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("database-only crash opened: %v", err)
				}
			} else if err != nil {
				t.Fatalf("durable pair did not recover after crash: %v", err)
			} else if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProvisionManagedRefusesOrphanSQLiteCompanions(t *testing.T) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			root, scope := managedProvisionFixture(t)
			path := ManagedPath(root, scope.Workspace) + suffix
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("retained companion"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow); !errors.Is(err, ErrConflict) {
				t.Fatalf("companion %q accepted: %v", suffix, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "retained companion" {
				t.Fatalf("companion changed: %q, %v", got, err)
			}
			if fileExists(ManagedProvisionPath(root, scope.Workspace)) {
				t.Fatal("refused provision published a record")
			}
		})
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
