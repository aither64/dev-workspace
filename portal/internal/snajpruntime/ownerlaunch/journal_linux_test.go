package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestJournalPinJoinsOriginalWriterDescriptors(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{
		"exact", "exact descriptor aliases", "changed bound", "journal replaced", "directory replaced",
		"old writer inode", "read-only journal", "missing directory descriptor", "descriptor limit",
		"active", "wrong cgroup", "wrong birth", "wrong owner instance",
	} {
		t.Run(mode, func(t *testing.T) {
			dotdir := t.TempDir()
			dir := filepath.Join(dotdir, "sessions", observeSession)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(dir, "journal.bin")
			if err := os.WriteFile(journal, make([]byte, 256), 0o600); err != nil {
				t.Fatal(err)
			}
			owner := startJournalFixture(t, executable, dir, mode, boot)
			ownerGroup := group
			switch mode {
			case "wrong cgroup":
				ownerGroup += "/other"
			case "wrong birth":
				owner.StartTicks++
			case "wrong owner instance":
				owner.InstanceID = "09090909090909090909090909090909"
			}

			pin, initial, err := PinJournalWithState(t.Context(), dotdir, executable, owner, ownerGroup)
			switch mode {
			case "exact", "exact descriptor aliases", "changed bound", "journal replaced", "directory replaced":
				if err != nil {
					t.Fatal(err)
				}
			default:
				if pin != nil || !errors.Is(err, errJournalCustody) {
					t.Fatalf("invalid source admitted: %v, %v", pin != nil, err)
				}
				return
			}
			defer pin.Close()
			snapshot, err := pin.Snapshot()
			if err != nil || snapshot.Owner != owner || snapshot.Dotdir != dotdir || snapshot.Executable != executable ||
				snapshot.Directory.Inode == 0 || snapshot.Journal.Inode == 0 ||
				snapshot.Sequence != 4 || snapshot.End != 128 || snapshot.SHA256 != observeDigest {
				t.Fatalf("unexpected journal snapshot: %+v, %v", snapshot, err)
			}
			if initial.Sequence != snapshot.Sequence || initial.End != snapshot.End || initial.SHA256 != snapshot.SHA256 || initial.Active {
				t.Fatalf("initial observation differs from its pin: %+v", initial)
			}
			for _, file := range []*os.File{pin.directory, pin.journal} {
				flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFL, 0)
				if err != nil || flags&unix.O_ACCMODE != unix.O_RDONLY || flags&unix.O_PATH != 0 {
					t.Fatalf("descriptor is not read-only: %o, %v", flags, err)
				}
			}
			switch mode {
			case "exact", "exact descriptor aliases":
				state, err := pin.RecheckState(t.Context())
				if err != nil || state != initial {
					t.Fatalf("recheck observation = %+v, %v", state, err)
				}
				if err := pin.Recheck(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if err := pin.Recheck(ctx); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled recheck: %v", err)
				}
			case "changed bound":
				if err := pin.Recheck(t.Context()); !errors.Is(err, errJournalCustody) {
					t.Fatalf("advanced bound survived: %v", err)
				}
			case "journal replaced", "directory replaced":
				path := journal
				if mode == "directory replaced" {
					path = dir
				}
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if mode == "directory replaced" {
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(journal, make([]byte, 256), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := pin.Recheck(t.Context()); !errors.Is(err, errJournalCustody) {
					t.Fatalf("replaced source survived: %v", err)
				}
			}
			pin.Close()
			if _, err := pin.Snapshot(); !errors.Is(err, errJournalCustody) {
				t.Fatalf("closed pin still has a usable snapshot: %v", err)
			}
		})
	}
}

func startJournalFixture(t *testing.T, executable, directory, mode, boot string) Owner {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, executable, "-test.run=^TestJournalPinOwnerProcess$")
	child.Env = []string{"SNAJP_TEST_JOURNAL_DIR=" + directory, "SNAJP_TEST_JOURNAL_MODE=" + mode}
	child.Stderr = os.Stderr
	release, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	status, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = release.Close()
		diagnostic, readErr := io.ReadAll(status)
		if err := child.Wait(); err != nil || readErr != nil {
			t.Errorf("journal fixture exited: %v, %v, %s", err, readErr, diagnostic)
		}
	})
	fixtureSignal(t, status)
	pid := int32(child.Process.Pid)
	_, start, err := identifyProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	return Owner{SessionID: observeSession, InstanceID: observeInstance, BootID: boot, PID: pid, StartTicks: start}
}

// The fixture owns real Linux directory and journal descriptors and a POSIX
// writer lock. Its socket supports passive hello and state only.
func TestJournalPinOwnerProcess(t *testing.T) {
	directory := os.Getenv("SNAJP_TEST_JOURNAL_DIR")
	if directory == "" {
		t.Skip("subprocess fixture")
	}
	mode := os.Getenv("SNAJP_TEST_JOURNAL_MODE")
	dir, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	lock, err := os.OpenFile(filepath.Join(directory, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	writer := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}
	if err := unix.FcntlFlock(lock.Fd(), unix.F_SETLK, &writer); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(directory, "journal.bin")
	flags := os.O_RDWR | os.O_APPEND
	if mode == "read-only journal" {
		flags = os.O_RDONLY
	}
	journal, err := os.OpenFile(path, flags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	switch mode {
	case "old writer inode":
		if err := os.Rename(path, path+".stale"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, 256), 0o600); err != nil {
			t.Fatal(err)
		}
	case "exact descriptor aliases":
		// Native terminal and view listeners each retain a duplicate session
		// directory. Its history reader also duplicates the writer's journal.
		for _, file := range []*os.File{dir, dir, journal} {
			duplicate, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(duplicate)
		}
	case "descriptor limit":
		for range maxWriterDescriptors {
			other, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
		}
	}
	address := fmt.Sprintf("/proc/self/fd/%d/view.sock", dir.Fd())
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(address, 0o600); err != nil {
		t.Fatal(err)
	}
	if mode == "missing directory descriptor" {
		dir.Close()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = listener.Close()
	}()
	_, _ = os.Stdout.WriteString("R")
	for observation := 0; ; observation++ {
		conn, err := listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			<-done
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		serveJournalFixture(t, conn, mode, observation)
	}
}

func serveJournalFixture(t *testing.T, conn *net.UnixConn, mode string, observation int) {
	t.Helper()
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	hello := fixtureStateFrame(`{"type":"hello","version":1}`)
	request := make([]byte, len(hello))
	if _, err := io.ReadFull(conn, request); err != nil || string(request) != string(hello) {
		t.Fatalf("unexpected passive request: %v", err)
	}
	capabilities := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
		observeSession, observeInstance)
	if _, err := conn.Write(fixtureStateFrame(capabilities)); err != nil {
		t.Fatal(err)
	}
	sequence, end := 4, 128
	if mode == "changed bound" && observation > 0 {
		sequence, end = 5, 192
	}
	state := fmt.Sprintf(`{"type":"state","state":{"seq":%d,"end":%d,"schema":4,"sha256":%q,"active":%t,"provider":"fixture","model":"none","effort":"low","service_tier":""}}`,
		sequence, end, observeDigest, mode == "active")
	if _, err := conn.Write(fixtureStateFrame(state)); err != nil && !errors.Is(err, unix.EPIPE) {
		t.Fatal(err)
	}
	var extra [1]byte
	n, err := conn.Read(extra[:])
	// Refusal may close the socket while its initial state is unread.
	if n != 0 || (!errors.Is(err, io.EOF) && !errors.Is(err, unix.ECONNRESET)) {
		t.Fatalf("observer did not close the passive connection: %d bytes, %v", n, err)
	}
}
