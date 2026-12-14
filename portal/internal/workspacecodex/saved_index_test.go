package workspacecodex

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

const scopeTarget = "/workspace/work/example"

func (idx *savedIndex) probe(cwd string) (map[string]string, error) {
	proof := &savedProof{cwd: cwd}
	defer idx.release(proof)
	return idx.sample(proof)
}

func testIndex(t *testing.T, home string) *savedIndex {
	t.Helper()
	idx, err := openSavedIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(idx.fd) })
	return idx
}

func writeScope(t *testing.T, path, cwd string) {
	t.Helper()
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":"%s","cwd":%q}}`+"\n", proofThreadID, cwd)
	if err := os.WriteFile(path, []byte(header), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSavedIndexFollowsImportsAndMoves(t *testing.T) {
	home := t.TempDir()
	idx := testIndex(t, home)
	client := &Client{CodexHome: home}
	check := func(want bool) {
		t.Helper()
		fallback, err := idx.probe(scopeTarget)
		full, strict := client.savedConversationScopes(context.Background(), scopeTarget)
		if strict == nil {
			strict = full.recheck(context.Background(), client)
		}
		if (err == nil) != want || (strict == nil) != want || len(fallback) != 0 {
			t.Fatalf("want clear=%v, incremental %v, full %v, fallback %v", want, err, strict, fallback)
		}
	}
	check(true)
	path := savedAbsenceFile(t, home, "/unrelated")
	check(true)
	writeScope(t, path, scopeTarget)
	check(false)
	writeScope(t, path, "/unrelated")
	check(true)
	if err := os.Mkdir(filepath.Join(home, "archived_sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(home, "archived_sessions", filepath.Base(path))
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.WriteFile(path, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := idx.probe(scopeTarget); err != nil || f[path] != proofThreadID {
		t.Fatalf("empty write bypassed metadata: %v %v", f, err)
	}
	writeScope(t, path, scopeTarget)
	check(false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(true)
	tmp := filepath.Join(home, "incoming")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	writeScope(t, filepath.Join(tmp, filepath.Base(path)), scopeTarget)
	if err := os.Rename(tmp, filepath.Join(home, "sessions", "import")); err != nil {
		t.Fatal(err)
	}
	check(false)
	writeScope(t, filepath.Join(home, "sessions", "import", filepath.Base(path)), "/unrelated")
	check(true)
	if err := os.Rename(moved, moved+".zst"); err != nil {
		t.Fatal(err)
	}
	if f, err := idx.probe(scopeTarget); err != nil || f[moved+".zst"] != proofThreadID {
		t.Fatal(f, err)
	}
	writeScope(t, moved, "/unrelated")
	check(true)
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if f, err := idx.probe(scopeTarget); err != nil || f[moved+".zst"] != proofThreadID {
		t.Fatal(f, err)
	}
	if err := os.Remove(moved + ".zst"); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestSavedIndexLostCoverage(t *testing.T) {
	for _, name := range []string{"watch removed", "home replaced", "directory moved"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			path := savedAbsenceFile(t, home, "/other")
			idx := testIndex(t, home)
			switch name {
			case "watch removed":
				for wd, dir := range idx.watches {
					if dir == filepath.Dir(path) {
						if _, err := unix.InotifyRmWatch(idx.fd, uint32(wd)); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "home replaced":
				if err := os.Rename(home, home+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(home, 0700); err != nil {
					t.Fatal(err)
				}
			case "directory moved":
				if err := os.Rename(filepath.Dir(path), filepath.Dir(path)+".old"); err != nil {
					t.Fatal(err)
				}
			}
			_ = savedAbsenceFile(t, home, scopeTarget)
			if _, err := idx.probe(scopeTarget); !errors.Is(err, errSavedCoverage) {
				t.Fatalf("stale coverage: %v", err)
			}
			fresh := testIndex(t, home)
			if _, err := fresh.probe(scopeTarget); err == nil {
				t.Fatal("missed import on rebuild")
			}
		})
	}
}

func TestSavedIndexWarmCost(t *testing.T) {
	for _, size := range []int{0, 100, 10000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "sessions")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for i := range size {
				id := fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012d", i)
				path := filepath.Join(dir, "rollout-2026-10-05T10-00-00-"+id+".jsonl")
				header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":"%s","cwd":"/other"}}`+"\n", id)
				if err := os.WriteFile(path, []byte(header), 0600); err != nil {
					t.Fatal(err)
				}
			}
			idx := testIndex(t, home)
			for range 10 {
				if f, err := idx.probe(scopeTarget); err != nil || len(f) != 0 || idx.readCount != size {
					t.Fatal(err, idx.readCount)
				}
			}
			path := savedAbsenceFile(t, home, "/other")
			if _, err := idx.probe(scopeTarget); err != nil || idx.readCount != size+1 {
				t.Fatal(err, idx.readCount)
			}
			writeScope(t, path, scopeTarget)
			if _, err := idx.probe(scopeTarget); err == nil || idx.readCount != size+2 {
				t.Fatal(err, idx.readCount)
			}
			t.Logf("%d initial files, 10 warm checks with no reads, 2 changes, %d total header reads", size, idx.readCount)
		})
	}
}

func TestSavedIndexSocketProof(t *testing.T) {
	for _, scenario := range []string{"wrong package", "unrelated move", "observed then removed", "same directory", "lost connection", "reader absent", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			path := savedAbsenceFile(t, home, "/unrelated")
			idx := testIndex(t, home)
			root, err := os.MkdirTemp("", "scope-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(root)
			c := &Client{workspace: "/workspace", socket: filepath.Join(root, "server.sock"), CodexHome: home, PackageRoot: "/fixture"}
			server := &Client{workspace: c.workspace, socket: c.socket, CodexHome: home, PackageRoot: c.PackageRoot}
			if scenario == "wrong package" {
				server.PackageRoot = "/other"
			}
			served := make(chan error, 1)
			if scenario != "reader absent" {
				l, err := net.Listen("unix", c.savedSocket())
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				go func() {
					conn, err := l.Accept()
					if err == nil {
						err = server.serveScope(conn, idx)
					}
					served <- err
				}()
			}
			called := false
			err = c.withSavedScope(t.Context(), scopeTarget, func() error {
				called = true
				switch scenario {
				case "observed then removed":
					writeScope(t, path, scopeTarget)
					if _, err := idx.probe("/unrelated"); err != nil {
						t.Fatal(err)
					}
					return os.Remove(path)
				case "same directory":
					writeScope(t, path, scopeTarget)
				case "unrelated move":
					dest := filepath.Join(home, "archived_sessions")
					if err := os.Mkdir(dest, 0700); err != nil {
						return err
					}
					return os.Rename(path, filepath.Join(dest, filepath.Base(path)))
				case "lost connection":
					idx.mu.Lock()
					idx.identity = nil
					idx.mu.Unlock()
				case "unknown":
					return os.WriteFile(filepath.Join(home, "sessions", "invalid"), nil, 0600)
				}
				return nil
			})
			if scenario != "reader absent" {
				<-served
			}
			if (err == nil) != (scenario == "unrelated move") || called != (scenario != "reader absent" && scenario != "wrong package") {
				t.Fatalf("called %v err %v", called, err)
			}
		})
	}
}

func TestSavedIndexOverflow(t *testing.T) {
	idx := testIndex(t, t.TempDir())
	var event [unix.SizeofInotifyEvent]byte
	binary.NativeEndian.PutUint32(event[:], ^uint32(0))
	binary.NativeEndian.PutUint32(event[4:], unix.IN_Q_OVERFLOW)
	if !errors.Is(idx.consume(event[:]), errSavedCoverage) {
		t.Fatal("overflow did not invalidate coverage")
	}
}

func TestSavedIndexAppendCoalescing(t *testing.T) {
	home := t.TempDir()
	path := savedAbsenceFile(t, home, "/unrelated")
	idx := testIndex(t, home)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		if _, err := f.WriteString("{}\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		if _, err := idx.probe(fmt.Sprintf("/workspace/work/session-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if idx.readCount != 2 || len(idx.observing) != 0 {
		t.Fatal(idx.readCount, len(idx.observing))
	}
}

func TestSavedIndexReplacedFallbackInvalidatesProof(t *testing.T) {
	for _, suffix := range []string{"", ".zst"} {
		t.Run("replacement"+suffix, func(t *testing.T) {
			home := t.TempDir()
			path := savedAbsenceFile(t, home, "/other")
			if suffix != "" {
				if err := os.Rename(path, path+suffix); err != nil {
					t.Fatal(err)
				}
				path += suffix
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			idx := testIndex(t, home)
			proof := &savedProof{cwd: scopeTarget}
			defer idx.release(proof)
			if f, err := idx.sample(proof); err != nil || f[path] != proofThreadID {
				t.Fatal(f, err)
			}
			replacement := filepath.Join(home, "replacement")
			if err := os.WriteFile(replacement, []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
			// A separate client may reconcile the replacement first.
			if f, err := idx.probe("/other"); err != nil || f[path] != proofThreadID {
				t.Fatal(f, err)
			}
			var failure *ObservationError
			if _, err := idx.sample(proof); !errors.As(err, &failure) || failure.Code != "saved_inventory_changed" {
				t.Fatalf("replacement reused old native metadata: %v", err)
			}
			edit := &savedProof{cwd: scopeTarget}
			defer idx.release(edit)
			if _, err := idx.sample(edit); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := idx.sample(edit); !errors.As(err, &failure) || failure.Code != "saved_inventory_changed" {
				t.Fatalf("in-place edit reused old native metadata: %v", err)
			}
		})
	}
}
