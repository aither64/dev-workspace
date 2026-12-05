package web

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type currentRouteFixture struct {
	s                      *Server
	monitor                *activityMonitor
	observer               *routeActivityObserver
	paths                  map[string]string
	state                  codexproviders.State
	authority              session.RuntimeAuthority
	target, address, epoch string
}

type routeActivityObserver struct {
	*testActivityObserver
	reads  int
	mutate func()
}

func (o *routeActivityObserver) ReadActivity(_ context.Context, id string) (codex.ActivitySnapshot, error) {
	o.reads++
	if o.mutate != nil {
		o.mutate()
	}
	return codex.ActivitySnapshot{ThreadID: id, Scope: "sinceFork", CurrentState: "idle", SentMessages: 2, WorkingMS: 19, CountsComplete: true}, nil
}

// Synthetic counterpart of the existing frozen-baseline fixture, usable by
// ordinary Go benchmarks. No native client, observer workers or services run.
func newCurrentRouteFixture(t testing.TB, members int) *currentRouteFixture {
	t.Helper()
	workspace := t.TempDir()
	stateRoot := t.TempDir()
	socketDir, err := os.MkdirTemp("/tmp", "route-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "registered", "app-server.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	pkg := t.TempDir()
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.Symlink(pkg, profile); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: Config{Workspace: workspace, UserStateRoot: stateRoot, CodexSocket: socket, AuthorityDir: filepath.Join(filepath.Dir(socket), "authority"), WorkspaceName: "registered", HostProfile: profile, PackageRoot: pkg, Logger: log.New(io.Discard, "", 0)}}
	s.hostProfile, err = readHostProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	s.operationStore, err = newLifecycleOperationStore(workspace, stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	f := &currentRouteFixture{s: s, paths: map[string]string{}, address: fmt.Sprintf("implementer%d", members-1), target: fmt.Sprintf("child-%d", members-1)}
	if members == 0 {
		f.address = ""
		f.target = "root-child"
	}
	f.paths["manifest"] = filepath.Join(workspace, "work", "bound", "portal.yml")
	f.paths["catalog"] = filepath.Join(t.TempDir(), "catalog.json")
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", f.paths["catalog"])
	f.paths["binding"], err = codexproviders.StatePath(stateRoot, "registered")
	if err != nil {
		t.Fatal(err)
	}
	f.paths["authority"] = filepath.Join(s.config.AuthorityDir, "bound.json")
	f.paths["roster"] = filepath.Join(userstate.WorkspaceDirectory(stateRoot, "codex-teams", workspace), "bound.json")
	f.paths["contract"] = filepath.Join(pkg, "share/workspace-portal/runtime-contract.json")
	op, inc := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", strings.Repeat("a", 64)
	conversations := map[string]codexproviders.ConversationBinding{"origin": {Member: "lead", ThreadID: "root-child", Provider: "openai", OperationID: op}}
	participants := []any{}
	add := func(original, thread, member string) {
		key := codexproviders.BindingKey{Workspace: workspace, Slug: "bound", RootThreadID: "origin", Incarnation: inc, Member: member, OriginalThreadID: original}
		baseline := codex.ActivitySnapshot{ThreadID: original, Scope: "thread", SentMessages: 3, WorkingMS: 11, CountsComplete: true, CoverageComplete: true}
		participants = append(participants, map[string]any{"current": codexproviders.CurrentBinding{Key: key}, "thread": map[string]any{"id": original}, "browserRecords": ProviderForkBrowserRecords{ActivityFinal: &baseline}, "history": map[string]any{"turns": []any{}, "items": []any{map[string]any{"synthetic": strings.Repeat("history ", 128)}}}})
		conversations[original] = codexproviders.ConversationBinding{Member: member, ThreadID: thread, Provider: "openai", OperationID: op}
	}
	add("origin", "root-child", "lead")
	rows := []teamruntime.Member{}
	for i := 0; i < members; i++ {
		address := fmt.Sprintf("implementer%d", i)
		original := fmt.Sprintf("original-%d", i)
		add(original, fmt.Sprintf("child-%d", i), address)
		rows = append(rows, teamruntime.Member{Address: address, Role: "implementer", Index: uint64(i), Thread: original, State: "ready", AddedAt: time.Now().UTC(), Behavior: "implementer", Purpose: "implementation", Access: "workspace_write", Instructions: strings.Repeat("synthetic policy ", 128), ProjectID: "11111111-1111-1111-1111-111111111111"})
	}
	source, _ := json.Marshal(map[string]any{"operationId": op, "root": workspace, "socket": socket, "participants": participants})
	digest := func(data []byte) string { v := sha256.Sum256(data); return hex.EncodeToString(v[:]) }
	verified, _ := json.Marshal(map[string]any{"operationId": op, "sourceSnapshotDigest": digest(source)})
	proofParticipants := []codexproviders.BindingParticipant{}
	for original, entry := range conversations {
		key := codexproviders.BindingKey{Workspace: workspace, Slug: "bound", RootThreadID: "origin", Incarnation: inc, Member: entry.Member, OriginalThreadID: original}
		proofParticipants = append(proofParticipants, codexproviders.BindingParticipant{Key: key, OldThreadID: original, NewThreadID: entry.ThreadID, OldProvider: "openai", NewProvider: "openai"})
	}
	seal, _ := json.Marshal(codexproviders.BindingEvidence{Schema: 1, OperationID: op, Workspace: "registered", Root: workspace, Socket: socket, PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: digest(verified), Participants: proofParticipants})
	for original, entry := range conversations {
		entry.EvidenceDigest = digest(seal)
		conversations[original] = entry
	}
	f.state = codexproviders.State{Schema: 3, Workspace: "registered", Root: workspace, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{"bound": {RootThreadID: "origin", Incarnation: inc, Revision: 2, Conversations: conversations}}}
	f.authority = session.RuntimeAuthority{Schema: 3, State: "ready", Slug: "bound", Workspace: workspace, TmuxSocket: "/run/tmux.sock", TmuxSessionID: "$1", TmuxIdentity: inc, CodexThreadID: "origin", CodexActiveThreadID: "root-child", CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}
	f.paths["baseline"] = filepath.Join(filepath.Dir(f.paths["binding"]), op+".snapshot.json")
	manifest := fmt.Sprintf("schema: 6\nslug: bound\nrepositories: []\ncodex:\n  thread_id: origin\n  socket_path: %s\n  client_version: 0.172.0\n  binding_schema: 3\n  binding_origin_schema: 1\n", socket)
	files := map[string][]byte{f.paths["manifest"]: []byte(manifest), filepath.Join(workspace, "work/bound/state.md"): []byte("---\nlifecycle: active\n---\n"), filepath.Join(workspace, "work/bound/plan.md"): []byte("Route fixture\n"), f.paths["catalog"]: []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`), f.paths["contract"]: []byte(`{"codexProviderBindingStateSchema":3,"codexProviderForkTransitionPolicy":1,"codexRuntimeAuthoritySchema":3}`), f.paths["baseline"]: source, f.paths["baseline"] + ".verified": verified, f.paths["baseline"] + ".evidence": seal}
	files[f.paths["binding"]], _ = json.Marshal(f.state)
	files[f.paths["authority"]], _ = json.Marshal(f.authority)
	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := teamruntime.NewStore(stateRoot, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), "bound", "origin", true, func(r *teamruntime.Roster) error { r.Members = rows; return nil }); err != nil {
		t.Fatal(err)
	}
	f.epoch, err = session.SocketIdentity(socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recoveryStore().Update(context.Background(), "bound", func(r *session.Recovery) error {
		r.Schema = 1
		r.Workspace = workspace
		r.Slug = "bound"
		r.ActiveThreads = []string{}
		r.ThreadID = "origin"
		r.SocketPath = socket
		r.SocketIdentity = f.epoch
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.observer = &routeActivityObserver{testActivityObserver: &testActivityObserver{}}
	f.monitor = &activityMonitor{server: s, observer: f.observer}
	return f
}

func (f *currentRouteFixture) observe(ctx context.Context) (codex.ActivitySnapshot, error) {
	id := teamConversationID("bound", f.address)
	if f.address == "" {
		id = "bound"
	}
	owner, err := f.monitor.lockActivityObservation(ctx, id, f.target)
	if err != nil {
		return codex.ActivitySnapshot{}, err
	}
	defer owner()
	release, err := f.monitor.acquireRead(ctx, f.target)
	if err != nil {
		return codex.ActivitySnapshot{}, err
	}
	defer release()
	return f.monitor.readSnapshotValidated(ctx, f.target, true, func() error { return f.monitor.validateActivityTarget(id, f.target) }, func(v codex.ActivitySnapshot) (codex.ActivitySnapshot, error) {
		return f.monitor.presentBoundActivity(id, f.target, v)
	})
}

// Count kernel file opens and atomic record publication, without a production
// reader hook. OPEN/CLOSE events alternate, preventing repeated-open coalescing.
type routeFileCounts struct {
	fd    int
	names map[int]string
}

func watchRouteFiles(t testing.TB, paths map[string]string) *routeFileCounts {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	w := &routeFileCounts{fd: fd, names: map[int]string{}}
	for name, path := range paths {
		wd, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE|unix.IN_MOVED_TO)
		if err != nil {
			t.Fatal(err)
		}
		w.names[wd] = name
	}
	return w
}
func (w *routeFileCounts) drain(t testing.TB) map[string]int {
	t.Helper()
	counts := map[string]int{}
	buf := make([]byte, 64<<10)
	for {
		n, err := unix.Read(w.fd, buf)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off < n; {
			wd := int(int32(binary.LittleEndian.Uint32(buf[off:])))
			mask := binary.LittleEndian.Uint32(buf[off+4:])
			size := int(binary.LittleEndian.Uint32(buf[off+12:]))
			if mask&unix.IN_Q_OVERFLOW != 0 {
				t.Fatal("file-count queue overflow")
			}
			if mask&unix.IN_OPEN != 0 {
				counts[w.names[wd]]++
			}
			if mask&unix.IN_MOVED_TO != 0 {
				counts[w.names[wd]+"-writes"]++
			}
			off += 16 + size
		}
	}
	return counts
}

func TestCurrentRouteCallersReadOncePerBoundary(t *testing.T) {
	f := newCurrentRouteFixture(t, 8)
	watch := watchRouteFiles(t, map[string]string{"roster": f.paths["roster"], "binding": f.paths["binding"], "authority": f.paths["authority"], "catalog": f.paths["catalog"], "manifest": f.paths["manifest"]})
	if _, err := f.monitor.activityTarget(teamConversationID("bound", f.address)); err != nil {
		t.Fatal(err)
	}
	counts := watch.drain(t)
	for _, name := range []string{"roster", "binding", "authority", "catalog"} {
		if counts[name] != 1 {
			t.Fatalf("single lookup %s=%d", name, counts[name])
		}
	}
	if root, err := f.s.requireRecoveryCurrentThread("bound", "origin", f.target); err != nil || root != "root-child" {
		t.Fatal(root, err)
	}
	counts = watch.drain(t)
	for _, name := range []string{"roster", "binding", "authority", "catalog", "manifest"} {
		if counts[name] != 1 {
			t.Fatalf("batch lookup %s=%d", name, counts[name])
		}
	}
}

func TestCurrentRouteActivityFreshAfterNativeRead(t *testing.T) {
	for _, fault := range []string{"retirement", "removal", "original", "thread", "provider", "incarnation", "revision", "manifest", "authority", "catalog", "baseline", "profile", "reservation"} {
		t.Run(fault, func(t *testing.T) {
			f := newCurrentRouteFixture(t, 3)
			store, _ := teamruntime.NewStore(f.s.config.UserStateRoot, f.s.config.Workspace)
			f.observer.mutate = func() {
				switch fault {
				case "retirement", "removal", "original":
					_, err := store.Update(context.Background(), "bound", "origin", false, func(r *teamruntime.Roster) error {
						m := &r.Members[len(r.Members)-1]
						switch fault {
						case "retirement":
							m.RetireIntent = "remove"
						case "removal":
							m.State = "removed"
						case "original":
							m.Thread = "replacement"
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				case "thread", "provider", "incarnation", "revision":
					b := f.state.Bindings["bound"]
					key := fmt.Sprintf("original-%d", 2)
					m := b.Conversations[key]
					switch fault {
					case "thread":
						m.ThreadID = "changed-child"
					case "provider":
						m.Provider = "missing"
					case "incarnation":
						b.Incarnation = strings.Repeat("d", 64)
					case "revision":
						b.Revision = 1
					}
					b.Conversations[key] = m
					f.state.Bindings["bound"] = b
					data, _ := json.Marshal(f.state)
					os.WriteFile(f.paths["binding"], data, 0600)
				case "manifest":
					data, _ := os.ReadFile(f.paths["manifest"])
					os.WriteFile(f.paths["manifest"], []byte(strings.Replace(string(data), "origin", "replacement-root", 1)), 0600)
				case "authority":
					os.WriteFile(f.paths["authority"], []byte(`{}`), 0600)
				case "catalog":
					os.WriteFile(f.paths["catalog"], []byte(`{}`), 0600)
				case "baseline":
					file, err := os.OpenFile(f.paths["baseline"], os.O_APPEND|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					file.WriteString(" ")
					file.Close()
				case "profile":
					os.Remove(f.s.config.HostProfile)
					os.Symlink(t.TempDir(), f.s.config.HostProfile)
				case "reservation":
					os.WriteFile(f.paths["contract"], []byte(`{}`), 0600)
				}
			}
			_, err := f.observe(context.Background())
			if err == nil && fault != "profile" && fault != "reservation" {
				t.Fatal("stale or malformed input accepted")
			}
			if f.observer.reads != 1 {
				t.Fatalf("native reads=%d", f.observer.reads)
			}
			if _, err := os.Stat(f.s.threadRecordPath("activity-final", f.target)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("stale/fenced observation persisted", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			lock, err := session.LockRuntimeExclusiveContext(ctx, f.s.config.AuthorityDir, "bound")
			if err != nil {
				t.Fatal("runtime ownership leaked", err)
			}
			lock.Close()
		})
	}
}

func TestCurrentRouteRecoveryPublicationRechecksAfterWait(t *testing.T) {
	f := newCurrentRouteFixture(t, 3)
	id := sha256.Sum256([]byte(f.s.config.Workspace))
	path := filepath.Join(f.s.config.UserStateRoot, "session-recovery", hex.EncodeToString(id[:]), "bound.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	// The watched record open proves the outer lookup completed and publication
	// reached the existing update lock, without adding a production callback.
	watch := watchRouteFiles(t, map[string]string{"update-lock": path + ".lock"})
	done := make(chan error, 1)
	go func() { done <- f.s.publishRecovery(context.Background(), "bound", "origin", f.target, f.epoch) }()
	deadline := time.Now().Add(time.Second)
	entered := false
	for time.Now().Before(deadline) {
		if watch.drain(t)["update-lock"] > 0 {
			entered = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !entered {
		unix.Flock(int(file.Fd()), unix.LOCK_UN)
		<-done
		t.Fatal("publication did not reach update lock")
	}
	f.authority.CodexBindingRevision++
	data, _ := json.Marshal(f.authority)
	os.WriteFile(f.paths["authority"], data, 0600)
	unix.Flock(int(file.Fd()), unix.LOCK_UN)
	if err := <-done; err == nil {
		t.Fatal("publication reused outer authority")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("stale grant published", err)
	}
	if f.observer.reads != 0 {
		t.Fatal("recovery read native activity")
	}
}

func BenchmarkCurrentRouteFullCallers(b *testing.B) {
	for _, kind := range []string{"activity", "recovery-publication"} {
		b.Run(kind, func(b *testing.B) {
			f := newCurrentRouteFixture(b, 32)
			paths := map[string]string{"roster": f.paths["roster"], "binding": f.paths["binding"], "authority": f.paths["authority"], "catalog": f.paths["catalog"], "manifest": f.paths["manifest"], "baseline": f.paths["baseline"]}
			paths["display"] = f.s.operationStore.directory
			if err := os.MkdirAll(paths["display"], 0700); err != nil {
				b.Fatal(err)
			}
			hash := sha256.Sum256([]byte(f.s.config.Workspace))
			paths["recovery"] = filepath.Join(f.s.config.UserStateRoot, "session-recovery", hex.EncodeToString(hash[:]))
			watch := watchRouteFiles(b, paths)
			watch.drain(b)
			counts := map[string]int{}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if kind == "activity" {
					v, err := f.observe(context.Background())
					if err != nil || v.SentMessages != 5 {
						b.Fatal(v, err)
					}
				} else if err := f.s.publishRecovery(context.Background(), "bound", "origin", f.target, f.epoch); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				for key, n := range watch.drain(b) {
					counts[key] += n
				}
				b.StartTimer()
			}
			b.StopTimer()
			for _, key := range []string{"roster", "binding", "authority", "catalog", "manifest", "baseline", "display-writes", "recovery-writes"} {
				b.ReportMetric(float64(counts[key])/float64(b.N), key+"/op")
			}
			b.ReportMetric(float64(f.observer.reads)/float64(b.N), "native-reads/op")
			b.ReportMetric(32, "members")
			info, _ := os.Stat(f.paths["roster"])
			b.ReportMetric(float64(info.Size()), "roster-bytes")
			info, _ = os.Stat(f.paths["baseline"])
			b.ReportMetric(float64(info.Size()), "baseline-bytes")
			if kind == "activity" {
				if f.observer.reads != b.N || counts["display-writes"] != b.N {
					b.Fatal("changed native/persistence effects", f.observer.reads, counts)
				}
			} else if f.observer.reads != 0 || counts["recovery-writes"] != b.N {
				b.Fatal("changed recovery effects", counts)
			}
		})
	}
}
