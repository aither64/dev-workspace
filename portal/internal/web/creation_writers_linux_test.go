package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// Seed or replace receipt bytes explicitly in fixture setup. Production
// writers use the exclusive publisher or checked replacement.
func (s *Server) saveCreation(receipt creationReceipt) error {
	return s.writeCreationReceipt(receipt, true)
}

type creationWriterConfig struct {
	managedNewProcessFixture
	Mode, Scope, File, OtherFile string
	PreparationID                string
	Daybreak, PassiveUUIDReplay  bool
	AllowPopulated               bool
	NamingLog, PublishBarrier    string
}

type creationWriterModelCatalog struct {
	daybreakCreationCodex
	lookups atomic.Int32
}

func (c *creationWriterModelCatalog) ListModels(ctx context.Context) ([]codex.Model, error) {
	c.lookups.Add(1)
	return c.daybreakCreationCodex.ListModels(ctx)
}

type creationWriterResult struct {
	State, Receipt string
	Attempt        int
	Grant          bool
	Code           int
}

type creationWriterProcess struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  *bufio.Scanner
}

func startCreationWriter(t *testing.T, config creationWriterConfig) creationWriterProcess {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCreationWriterProcess$")
	command.Env = append(os.Environ(), "PORTAL_CREATION_WRITER_FIXTURE="+string(data))
	command.Stderr = os.Stderr
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	return creationWriterProcess{command, input, bufio.NewScanner(output)}
}

func (p creationWriterProcess) ready(t *testing.T) {
	t.Helper()
	if !p.output.Scan() || p.output.Text() != "stale maps ready" {
		t.Fatalf("writer did not reach barrier: %s (%v)", p.output.Text(), p.output.Err())
	}
}

func (p creationWriterProcess) send(t *testing.T, command string) {
	t.Helper()
	if _, err := fmt.Fprintln(p.input, command); err != nil {
		t.Fatal(err)
	}
}

func (p creationWriterProcess) result(t *testing.T) creationWriterResult {
	t.Helper()
	var result creationWriterResult
	if !p.output.Scan() || json.Unmarshal(p.output.Bytes(), &result) != nil {
		t.Fatalf("writer fixture returned %s (%v)", p.output.Text(), p.output.Err())
	}
	return result
}

func (p creationWriterProcess) run(t *testing.T, command string) creationWriterResult {
	t.Helper()
	p.send(t, command)
	return p.result(t)
}

func (p creationWriterProcess) close(t *testing.T) {
	t.Helper()
	if err := p.input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.command.Wait(); err != nil {
		t.Fatal(err)
	}
}

const creationWriterPayload = "original upload fixture bytes"

func creationWriterUploads(t *testing.T, s *Server, count int) (string, []string) {
	t.Helper()
	ctx := t.Context()
	scope, err := s.uploadStore.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := &uploads.Backend{Store: s.uploadStore, ScopeID: scope.ID}
	s.uploadStore.MinFreeBytes = 0
	files := make([]string, count)
	digest := sha256.Sum256([]byte(creationWriterPayload))
	for index := range files {
		file, err := backend.Create(ctx, conversation.UploadRequest{
			ClientID: preparationTestID(920 + index), Name: fmt.Sprintf("fixture-%d.txt", index), Size: int64(len(creationWriterPayload)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Append(ctx, file.ID, 0, hex.EncodeToString(digest[:]), strings.NewReader(creationWriterPayload)); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.Complete(ctx, file.ID); err != nil {
			t.Fatal(err)
		}
		files[index] = file.ID
	}
	return scope.ID, files
}

func unchangedCreationWriterFile(t *testing.T, path string) func() {
	t.Helper()
	before := readOccupancyFixture(t, path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		assertManagedNewFile(t, path, before)
		current, err := os.Stat(path)
		if err != nil || !os.SameFile(info, current) {
			t.Fatalf("passive replay replaced %s: %v", filepath.Base(path), err)
		}
	}
}

func TestCreationWriterMixedStaleProcesses(t *testing.T) {
	for _, ordinary := range []string{"direct", "preparation"} {
		for _, winner := range []string{ordinary, "managed"} {
			t.Run(ordinary+"/"+winner+"-wins", func(t *testing.T) {
				s, _, runtime := managedNewFixture(t)
				ctx := t.Context()
				const slug = "2026-12-11-contended"
				effects := filepath.Join(t.TempDir(), "ordinary-starts")
				helper := filepath.Join(filepath.Dir(effects), "fixture-command")
				content := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = start ]; then\n  case \" $* \" in *' --daybreak '*) selection=daybreak;; *) selection=ordinary;; esac\n  printf '%%s %%s\\n' \"$2\" \"$selection\" >> '%s'\nfi\nexit 1\n", effects)
				if err := os.WriteFile(helper, []byte(content), 0700); err != nil {
					t.Fatal(err)
				}
				scopeID, files := creationWriterUploads(t, s, 2)
				input := creationWriterConfig{
					managedNewProcessFixture: managedNewProcessFixture{
						Workspace: s.config.Workspace, Authority: s.config.AuthorityDir, Profile: s.config.HostProfile,
						UserState: s.config.UserStateRoot, Transition: s.config.TransitionLock, App: runtime.AppStorePath,
						Runtime: runtime.HostStateRoot, Name: "contended", Request: managedTestRequestID,
						Registration: s.config.RegistrationMarker, Socket: s.config.CodexSocket, DevSession: helper,
					},
					Mode: ordinary, Scope: scopeID, File: files[0], OtherFile: files[1], Daybreak: true,
				}
				left := startCreationWriter(t, input)
				input.Mode = "managed"
				right := startCreationWriter(t, input)
				left.ready(t)
				right.ready(t)
				first, second := left, right
				winnerPrep := ""
				if winner == "managed" {
					first, second = right, left
					winnerPrep = s.preparationPath(managedTestRequestID, false)
				} else if ordinary == "preparation" {
					winnerPrep = s.preparationPath(preparationTestID(810), false)
				}
				won := first.run(t, "compete")
				if won.Receipt == "" || (won.Grant != (winner == "managed")) {
					t.Fatalf("winner result: %+v", won)
				}
				receiptPath := s.creationPath(slug)
				receipt := readOccupancyFixture(t, receiptPath)
				var accepted creationReceipt
				if winner != "managed" {
					if err := json.Unmarshal(receipt, &accepted); err != nil || !accepted.Request.Daybreak {
						t.Fatalf("original ordinary receipt lost its Daybreak selection: %v", err)
					}
				}
				var preparation []byte
				if winnerPrep != "" {
					preparation = readOccupancyFixture(t, winnerPrep)
				}
				if winner == "direct" {
					if err := s.uploadStore.BindCreation(ctx, accepted.Request.Goal, slug, "fixture-thread", accepted.DeletionHistorySHA256); err != nil {
						t.Fatal(err)
					}
				}
				catalog := filepath.Join(s.uploadStore.Directory, "catalog.json")
				checkReceipt := unchangedCreationWriterFile(t, receiptPath)
				checkCatalog := unchangedCreationWriterFile(t, catalog)
				lost := second.run(t, "compete")
				if lost.Grant || lost.Receipt != "" || lost.State != "held" {
					t.Fatalf("loser acquired destination: %+v", lost)
				}
				if winner == "direct" {
					runtimeLock, err := session.LockRuntimeShared(s.config.AuthorityDir, slug)
					if err != nil {
						t.Fatal(err)
					}
					defer runtimeLock.Close()
					if replay := second.run(t, "direct"); replay.Code != http.StatusAccepted || replay.Receipt != won.Receipt {
						t.Fatalf("ordinary exact attached replay = %+v, want %s", replay, won.Receipt)
					}
					if changed := second.run(t, "changed"); changed.Code != http.StatusConflict || changed.Receipt != "" {
						t.Fatalf("changed attachment replay = %+v", changed)
					}
					if changed := second.run(t, "direct-policy-off"); changed.Code != http.StatusConflict || changed.Receipt != "" {
						t.Fatalf("changed direct Daybreak replay = %+v", changed)
					}
				}
				checkReceipt()
				if ordinary == "preparation" && winner == "managed" {
					// The ordinary preparation may claim its input before
					// naming. It cannot bind that scope to the destination.
					var state struct{ Scopes map[string]uploads.Scope }
					if err := json.Unmarshal(readOccupancyFixture(t, catalog), &state); err != nil {
						t.Fatal(err)
					}
					if retained := state.Scopes[scopeID]; retained.Slug != "" || retained.Epoch != "" || !retained.Draft {
						t.Fatalf("losing preparation bound draft: %+v", retained)
					}
				} else {
					checkCatalog()
				}
				if winnerPrep != "" {
					assertManagedNewFile(t, winnerPrep, preparation)
				}
				if _, err := os.Lstat(runtime.HostStateRoot); !os.IsNotExist(err) {
					t.Fatalf("private handoff accessed host state: %v", err)
				}
				starts, err := os.ReadFile(effects)
				if winner == "managed" && !os.IsNotExist(err) ||
					winner != "managed" && (err != nil || string(starts) != slug+" daybreak\n") {
					t.Fatalf("unexpected destination starts: %q, %v", starts, err)
				}
				if unrelated := second.run(t, "unrelated"); unrelated.Code != http.StatusAccepted || unrelated.Receipt == "" {
					t.Fatalf("unrelated creation held: %+v", unrelated)
				}
				var unrelated creationReceipt
				unrelatedPath := s.creationPath("2026-12-11-unrelated")
				if err := readCreationJSON(unrelatedPath, &unrelated); err != nil || unrelated.Request.Daybreak {
					t.Fatalf("ordinary fallback inherited Daybreak: %v", err)
				}
				first.close(t)
				second.close(t)
				config := s.config
				config.DevSession = helper
				reopenManagedNewServer(t, config)
				assertManagedNewFile(t, receiptPath, receipt)
				if winnerPrep != "" {
					assertManagedNewFile(t, winnerPrep, preparation)
				}
			})
		}
	}
}

func TestCreationWriterProcess(t *testing.T) {
	raw := os.Getenv("PORTAL_CREATION_WRITER_FIXTURE")
	if raw == "" {
		t.Skip("subprocess fixture")
	}
	var f creationWriterConfig
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	s := reopenManagedNewServer(t, Config{
		Workspace: f.Workspace, WorkspaceName: "example", BaseURL: "https://workspace.example.test",
		AuthorityDir: f.Authority, TransitionLock: f.Transition, UserStateRoot: f.UserState, PackageRoot: f.App, HostProfile: f.Profile,
		RegistrationMarker: f.Registration, CodexSocket: f.Socket, DevSession: f.DevSession,
		Logger: log.New(io.Discard, "", 0), EnableInternalSnajpagentCreation: true,
		CheckWorkspaceRegistration: func(context.Context, string, string) error { return nil },
	})
	if !f.AllowPopulated && (len(s.creations) != 0 || len(s.preparations) != 0) {
		t.Fatal("fixture loaded populated maps before the race")
	}
	if f.PreparationID == "" {
		f.PreparationID = preparationTestID(810)
	}
	catalog := &creationWriterModelCatalog{}
	s.config.Codex = catalog
	naming := make(chan struct{}, 1)
	if f.NamingLog != "" {
		s.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
			file, err := os.OpenFile(f.NamingLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err != nil {
				return "", err
			}
			_, err = fmt.Fprintln(file, "naming")
			if err := errors.Join(err, file.Close()); err != nil {
				return "", err
			}
			naming <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		}
	}
	if f.PublishBarrier != "" {
		s.preparationSync = func(directory string) error {
			if directory == s.creationDirectory() {
				if err := os.WriteFile(f.PublishBarrier, []byte("receipt linked"), 0600); err != nil {
					return err
				}
				deadline := time.Now().Add(8 * time.Second)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(f.PublishBarrier + ".release"); err == nil {
						return syncPreparationDirectory(directory)
					}
					time.Sleep(10 * time.Millisecond)
				}
				return errors.New("publication barrier expired")
			}
			return syncPreparationDirectory(directory)
		}
	}
	fmt.Println("stale maps ready")
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		command := commands.Text()
		if strings.HasPrefix(command, "status") || command == "collect" || command == "collect-expired" || command == "retry" || command == "name" || command == "delete-draft" {
			var result creationWriterResult
			if strings.HasPrefix(command, "status") {
				w := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodGet, "/api/session-creations/"+f.PreparationID, nil)
				if command != "status" {
					record, _, err := s.readPreparationUUID(f.PreparationID)
					if err != nil {
						t.Fatal(err)
					}
					switch command {
					case "status-progress":
						request.Header.Set("X-Workspace-Preparation-Receipt", record.ReceiptID)
					case "status-wrong":
						request.Header.Set("X-Workspace-Preparation-Receipt", strings.Repeat("f", 64))
					case "status-ambiguous":
						request.Header.Add("X-Workspace-Preparation-Receipt", record.ReceiptID)
						request.Header.Add("X-Workspace-Preparation-Receipt", record.ReceiptID)
					}
				}
				s.Handler().ServeHTTP(w, request)
				var status preparationStatus
				_ = json.Unmarshal(w.Body.Bytes(), &status)
				result = creationWriterResult{Code: w.Code, State: status.State, Receipt: status.ReceiptID, Attempt: status.PreparationAttempt}
			} else if command == "delete-draft" {
				request := httptest.NewRequest(http.MethodDelete, "/uploads/d-"+f.Scope+"/"+f.File, nil)
				request.Header.Set("Origin", s.config.BaseURL)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, request)
				result.Code = w.Code
			} else if command == "retry" || command == "name" {
				record, _, err := s.readPreparationUUID(f.PreparationID)
				if err != nil {
					t.Fatal(err)
				}
				body := fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, record.ReceiptID, record.Attempt)
				if command == "name" {
					body = fmt.Sprintf(`{"receiptId":%q,"attempt":%d,"name":"changed"}`, record.ReceiptID, record.Attempt)
				}
				response := postCreation(t, s, "/api/session-creations/"+f.PreparationID+"/"+command, body, "application/json")
				result.Code = response.Code
			} else {
				if command == "collect-expired" {
					s.uploadStore.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
				}
				ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
				err := s.collectUploads(ctx)
				cancel()
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					result.State = "busy"
				case err != nil:
					result.State = err.Error()
				default:
					result.State = "collected"
				}
			}
			if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
				t.Fatal(err)
			}
			continue
		}
		kind := command
		if command == "compete" || command == "begin-naming" || command == "duplicate-naming" {
			kind = f.Mode
		}
		name, file, goal := f.Name, f.File, "fixture original input"
		daybreak := f.Daybreak
		if command == "changed" {
			kind, file = "direct", f.OtherFile
		} else if command == "prepared-wire-as-text" {
			slug := "2026-12-11-" + f.Name
			slot, err := s.readCreationSlot(slug)
			if err != nil || slot.ordinary == nil {
				t.Fatalf("fixture cannot recover original wire: %v", err)
			}
			kind, name, file, goal = "preparation", "copied-wire", "", slot.ordinary.Request.Goal
		} else if command == "other-upload-slug" {
			kind, name = "direct", "other-upload"
		} else if command == "unrelated" {
			kind, name, file = "direct", "unrelated", ""
			daybreak = false
		} else if strings.HasSuffix(command, "-policy-off") {
			kind = strings.TrimSuffix(command, "-policy-off")
			daybreak = false
		}
		var result creationWriterResult
		if kind == "managed" {
			record, grant, err := s.handoffManagedNew(t.Context(), f.Request, managedNewFixtureInput(name), managedNewFixtureRuntime(f.App, f.Runtime))
			result.State = "held"
			if err == nil {
				result.State, result.Receipt, result.Grant = record.State, record.ReceiptID, grant != nil
			}
		} else {
			input := url.Values{"name": {name}, "creation_date": {"2026-12-11"}, "goal": {goal}}
			if f.Daybreak && command != "unrelated" {
				input.Set("model", "model-1")
				input.Set("effort", "high")
			}
			if daybreak {
				input.Set("daybreak", "true")
			}
			if file != "" {
				input.Set("uploadScope", f.Scope)
				input.Set("attachmentIds", file)
			}
			if kind == "preparation" {
				input.Set("clientRequestId", f.PreparationID)
			}
			request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(input.Encode()))
			request.Header.Set("Origin", s.config.BaseURL)
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			lookups := catalog.lookups.Load()
			s.Handler().ServeHTTP(response, request)
			if command == "begin-naming" {
				if response.Code == http.StatusAccepted {
					select {
					case <-naming:
					case <-time.After(5 * time.Second):
						t.Fatal("naming callback was not entered")
					}
				}
			} else {
				s.operationWG.Wait()
			}
			if (f.PassiveUUIDReplay || command == "direct" || command == "changed" || command == "direct-policy-off") &&
				catalog.lookups.Load() != lookups {
				t.Fatal("an accepted destination or UUID replay consulted the model catalog")
			}
			result.State, result.Code = "held", response.Code
			if response.Code == http.StatusAccepted {
				if kind == "preparation" {
					record, _, err := s.readPreparationUUID(f.PreparationID)
					if err != nil {
						t.Fatal(err)
					}
					if record.Handoff != nil || command == "begin-naming" || command == "duplicate-naming" {
						result.State, result.Receipt, result.Attempt = record.State, record.ReceiptID, record.Attempt
					}
				} else {
					var status creationStatus
					if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
						t.Fatal(err)
					}
					result.State, result.Receipt = status.State, status.ReceiptID
				}
			}
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			t.Fatal(err)
		}
	}
	if err := commands.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCreationWriterStaleProcessUUIDReplay(t *testing.T) {
	s, _, runtime := managedNewFixture(t)
	scopeID, files := creationWriterUploads(t, s, 1)
	helper := filepath.Join(t.TempDir(), "no-runtime")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	input := creationWriterConfig{
		managedNewProcessFixture: managedNewProcessFixture{
			Workspace: s.config.Workspace, Authority: s.config.AuthorityDir, Profile: s.config.HostProfile,
			UserState: s.config.UserStateRoot, Transition: s.config.TransitionLock, App: runtime.AppStorePath,
			Runtime: runtime.HostStateRoot, Name: "uuid-winner", Request: managedTestRequestID,
			Registration: s.config.RegistrationMarker, Socket: s.config.CodexSocket, DevSession: helper,
		},
		Mode: "preparation", PreparationID: managedTestRequestID, Daybreak: true, Scope: scopeID, File: files[0],
	}
	winner := startCreationWriter(t, input)
	input.PassiveUUIDReplay = true
	replay := startCreationWriter(t, input)
	input.Name, input.Mode = "different-destination", "managed"
	foreign := startCreationWriter(t, input)
	winner.ready(t)
	replay.ready(t)
	foreign.ready(t)
	accepted := winner.run(t, "compete")
	if accepted.Receipt == "" || accepted.State != "handed_off" {
		t.Fatalf("ordinary UUID publication: %+v", accepted)
	}
	prep := s.preparationPath(input.Request, false)
	receipt := s.creationPath("2026-12-11-uuid-winner")
	checkPrep := unchangedCreationWriterFile(t, prep)
	checkReceipt := unchangedCreationWriterFile(t, receipt)
	var acceptedPrep sessionPreparation
	if err := json.Unmarshal(readOccupancyFixture(t, prep), &acceptedPrep); err != nil || acceptedPrep.Snapshot == nil || !acceptedPrep.Snapshot.Input.Daybreak ||
		acceptedPrep.InputDigest != versionedPreparationDigest(acceptedPrep.Snapshot.Input, acceptedPrep.InputVersion) {
		t.Fatalf("original UUID does not retain explicit Daybreak: %v", err)
	}
	catalogPath := filepath.Join(s.uploadStore.Directory, "catalog.json")
	checkCatalog := unchangedCreationWriterFile(t, catalogPath)
	if got := replay.run(t, "compete"); got != accepted {
		t.Fatalf("ordinary UUID replay = %+v, want %+v", got, accepted)
	}
	if got := replay.run(t, "preparation-policy-off"); got.Code != http.StatusConflict || got.Receipt != "" {
		t.Fatalf("changed UUID Daybreak replay = %+v", got)
	}
	if got := foreign.run(t, "compete"); got.State != "held" || got.Grant || got.Receipt != "" {
		t.Fatalf("cross-backend UUID reuse = %+v", got)
	}
	checkPrep()
	checkReceipt()
	checkCatalog()
	if _, err := os.Lstat(s.creationPath("2026-12-11-different-destination")); !os.IsNotExist(err) {
		t.Fatalf("foreign UUID published another receipt: %v", err)
	}
	winner.close(t)
	replay.close(t)
	foreign.close(t)
}

func TestCreationWriterGuardsCompactUUIDAndStaleReceipt(t *testing.T) {
	s, _, _ := managedNewFixture(t)
	stale := &Server{
		config: s.config, operationStore: s.operationStore,
		hostProfile: s.hostProfile, operationContext: s.operationContext,
		preparations: map[string]sessionPreparation{}, creations: map[string]creationReceipt{},
	}
	record := ordinaryOccupancyPreparation(t, s)
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	terminal := record
	terminal.State, terminal.Phase, terminal.Terminal = "terminal", "initializing", "ready"
	terminal.Base, terminal.SnapshotDigest, terminal.Snapshot, terminal.Handoff = "", "", nil, nil

	// Report an uncertain active-directory sync after publishing the terminal
	// form but before moving it. UUID publication must refuse at both names.
	active := s.preparationPath(record.RequestID, false)
	s.preparationSync = func(directory string) error {
		if directory == filepath.Dir(active) {
			return fmt.Errorf("fixture interrupted before compact move")
		}
		return syncPreparationDirectory(directory)
	}
	if err := s.savePreparation(terminal); !errors.Is(err, errPreparationPersistenceUnconfirmed) {
		t.Fatalf("interrupted compact = %v", err)
	}
	terminalBytes := readOccupancyFixture(t, active)
	assertFence := func(path string) {
		t.Helper()
		contender := record
		contender.ReceiptID = ""
		if err := stale.publishOrdinaryPreparation(&contender); !os.IsExist(err) || contender.ReceiptID != "" {
			t.Fatalf("existing UUID allocated another ordinary receipt: %q, %v", contender.ReceiptID, err)
		}
		if err := stale.publishManagedPreparation(t.Context(), record); !os.IsExist(err) {
			t.Fatalf("managed metadata publication replaced the UUID: %v", err)
		}
		assertManagedNewFile(t, path, terminalBytes)
	}
	assertFence(active)
	s.preparationSync = nil
	if err := s.confirmPreparationLocked(record.RequestID); err != nil {
		t.Fatal(err)
	}
	assertFence(s.preparationPath(record.RequestID, true))

	previous := creationReceipt{
		Schema: 1, Workspace: s.config.Workspace, Request: *record.Handoff,
		ReceiptID: record.ReceiptID, DeletionHistorySHA256: record.Epoch, Attempt: 1,
		State: "paused", Phase: "stopped", StartedAt: record.StartedAt, UpdatedAt: record.UpdatedAt,
	}
	if err := s.publishCreation(previous); err != nil {
		t.Fatal(err)
	}
	stale.creations[record.Slug], s.creations[record.Slug] = previous, previous
	later := previous
	later.Attempt, later.State = 2, "running"
	if err := s.replaceCreation(later); err != nil {
		t.Fatal(err)
	}
	path := s.creationPath(record.Slug)
	laterBytes := readOccupancyFixture(t, path)
	previous.State = "ready"
	if err := stale.replaceCreation(previous); err != creationIdentityHeld {
		t.Fatalf("stale worker replaced a later attempt: %v", err)
	}
	if err := stale.removeCreationReceipt(stale.creations[record.Slug], true); err != creationIdentityHeld {
		t.Fatalf("stale terminal retire removed a later attempt: %v", err)
	}
	assertManagedNewFile(t, path, laterBytes)

	// Retire the exact current fixture and publish a distinct Daybreak owner.
	// A stale process still sees either the running attempt or its terminal
	// snapshot. Neither can replace or retire the new slot.
	s.creations[record.Slug] = later
	if err := s.removeCreationReceipt(later, true); err != nil {
		t.Fatal(err)
	}
	successor := later
	successor.Attempt, successor.ReceiptID, successor.Request.Daybreak = 1, strings.Repeat("d", 64), true
	if err := s.publishCreation(successor); err != nil {
		t.Fatal(err)
	}
	checkSuccessor := unchangedCreationWriterFile(t, path)
	stale.creations[record.Slug] = later
	stale.creationProgressObserver(later)(creationprogress.Event{Stage: "team_member", Event: "begin", Member: "reviewer0"})
	checkSuccessor()
	later.State = "ready"
	stale.creations[record.Slug] = later
	if err := stale.retireIdleCreation(later); err != creationIdentityHeld {
		t.Fatalf("stale retirement did not hold the later explicit receipt: %v", err)
	}
	checkSuccessor()
}

func newCreationWriterFixture(t *testing.T) (*Server, creationWriterConfig) {
	t.Helper()
	s, _, runtime := managedNewFixture(t)
	helper := filepath.Join(t.TempDir(), "no-runtime")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return s, creationWriterConfig{managedNewProcessFixture: managedNewProcessFixture{
		Workspace: s.config.Workspace, Authority: s.config.AuthorityDir, Profile: s.config.HostProfile,
		UserState: s.config.UserStateRoot, Transition: s.config.TransitionLock, App: runtime.AppStorePath,
		Runtime: runtime.HostStateRoot, Name: "managed-limit", Request: managedTestRequestID,
		Registration: s.config.RegistrationMarker, Socket: s.config.CodexSocket, DevSession: helper,
	}}
}

func TestSnajpagentColdAdmissionRunsUnderBothStartupGuards(t *testing.T) {
	for _, observer := range []bool{false, true} {
		name := "exclusive writer"
		if observer {
			name = "shared observer"
		}
		t.Run(name, func(t *testing.T) {
			s, _ := newCreationWriterFixture(t)
			config := s.config
			s.Close()
			var existing *os.File
			if observer {
				var err error
				existing, err = os.Open(config.AuthorityDir)
				if err != nil {
					t.Fatal(err)
				}
				if err := unix.Flock(int(existing.Fd()), unix.LOCK_SH); err != nil {
					existing.Close()
					t.Fatal(err)
				}
			}
			stop := errors.New("cold admission fixture")
			called := 0
			config.CheckSnajpagentColdAdmission = func(ctx context.Context, transition *os.File) error {
				called++
				if ctx.Err() != nil || transition == nil {
					t.Fatal("cold admission did not receive live startup transition")
				}
				for name, path := range map[string]string{"transition": config.TransitionLock, "creation writer": config.AuthorityDir} {
					probe, err := os.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
					_ = probe.Close()
					if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
						t.Fatalf("%s guard was not held during cold admission: %v", name, err)
					}
				}
				return stop
			}
			application, err := NewContext(t.Context(), config)
			if application != nil {
				application.Close()
				t.Fatal("failed cold admission published an application")
			}
			if !errors.Is(err, stop) || called != 1 {
				t.Fatalf("cold admission result = %v, calls %d", err, called)
			}
			if existing != nil {
				if err := existing.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for name, path := range map[string]string{"transition": config.TransitionLock, "creation writer": config.AuthorityDir} {
				probe, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
				_ = probe.Close()
				if err != nil {
					t.Fatalf("%s guard leaked after failed cold admission: %v", name, err)
				}
			}
		})
	}
}

func writeCreationWriterJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCreationWriterLastDiskSlotAcrossProcesses(t *testing.T) {
	for _, budget := range []string{"unfinished", "compact", "receipts", "clean-full-managed", "clean-full-ordinary"} {
		t.Run(budget, func(t *testing.T) {
			s, fixture := newCreationWriterFixture(t)
			s.Close()
			ordinary := fixture
			ordinary.Name, ordinary.Mode = "", "preparation"
			ordinary.NamingLog = filepath.Join(t.TempDir(), "naming")
			if budget == "receipts" || strings.HasPrefix(budget, "clean-full-") {
				ordinary.Name, ordinary.Mode = "ordinary-limit", "direct"
			}
			ordinary.PreparationID = preparationTestID(maxPreparationMappings + 1)
			left := startCreationWriter(t, ordinary)
			fixture.Mode = "managed"
			right := startCreationWriter(t, fixture)
			left.ready(t)
			right.ready(t)
			switch budget {
			case "receipts", "clean-full-managed", "clean-full-ordinary":
				for n := 1; n < maxCreationReceipts; n++ {
					slug := fmt.Sprintf("retained-%04d", n)
					receipt := creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: fmt.Sprintf("%064x", n),
						DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: slug},
						State: "paused", Attempt: 1}
					writeCreationWriterJSON(t, s.creationPath(slug), receipt)
				}
			default:
				limit := maxUnfinishedPreparations
				if budget == "compact" {
					limit = maxPreparationMappings
				}
				for n := 1; n < limit; n++ {
					record := fixturePreparation(t, s, n, "paused")
					completed := budget == "compact"
					if completed {
						record.State, record.Terminal, record.Phase = "terminal", "conflict", "initializing"
						record.Snapshot, record.SnapshotDigest = nil, ""
						record.Slug, record.Epoch = "2026-10-03-retired", planDigest("")
					}
					writeCreationWriterJSON(t, s.preparationPath(record.RequestID, completed), record)
				}
			}
			command := "begin-naming"
			if budget == "receipts" || strings.HasPrefix(budget, "clean-full-") {
				command = "compete"
			}
			var a, b creationWriterResult
			switch budget {
			case "clean-full-managed":
				a = left.run(t, command)
				b = right.run(t, "compete")
			case "clean-full-ordinary":
				b = right.run(t, "compete")
				a = left.run(t, command)
			default:
				left.send(t, command)
				right.send(t, "compete")
				a, b = left.result(t), right.result(t)
			}
			if (a.Receipt != "") == b.Grant || (a.Code == http.StatusAccepted) != (a.Receipt != "") {
				t.Fatalf("final disk slot must admit exactly one writer: ordinary=%+v managed=%+v", a, b)
			}
			if a.Receipt != "" {
				if budget == "receipts" || strings.HasPrefix(budget, "clean-full-") {
					if replay := left.run(t, "direct"); replay.Receipt != a.Receipt || replay.Code != http.StatusAccepted {
						t.Fatalf("receipt replay at capacity: %+v", replay)
					}
				} else if replay := left.run(t, "status-progress"); replay.Receipt != a.Receipt || replay.Code != http.StatusOK {
					t.Fatalf("UUID observation at capacity: %+v", replay)
				}
			} else if replay := right.run(t, "compete"); replay.Receipt != b.Receipt || replay.Grant {
				t.Fatalf("managed replay at capacity: %+v", replay)
			}
			if budget == "clean-full-managed" {
				path := s.preparationPath(fixture.Request, false)
				if _, err := os.Lstat(path); a.Receipt == "" || !os.IsNotExist(err) {
					t.Fatalf("clean full receipt budget left an orphan at %s: ordinary=%+v managed=%+v", path, a, b)
				}
				// Free one fixture-only receipt. The identical managed UUID
				// must now be admitted with one first-publication grant.
				if err := os.Remove(s.creationPath("retained-0001")); err != nil {
					t.Fatal(err)
				}
				if got := right.run(t, "compete"); !got.Grant || got.Receipt == "" {
					t.Fatalf("clean refusal wedged exact retry: %+v", got)
				}
			}
			if budget == "clean-full-ordinary" {
				if path := s.creationPath("2026-12-11-ordinary-limit"); !b.Grant || a.Receipt != "" {
					t.Fatalf("managed winner did not retain the last slot at %s: ordinary=%+v managed=%+v", path, a, b)
				} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("ordinary clean full refusal published a receipt: %v", err)
				}
				if err := os.Remove(s.creationPath("retained-0001")); err != nil {
					t.Fatal(err)
				}
				if got := left.run(t, command); got.Code != http.StatusAccepted || got.Receipt == "" {
					t.Fatalf("ordinary retry after capacity became available: %+v", got)
				}
			}
			left.close(t)
			right.close(t)
			cold := reopenManagedNewServer(t, s.config)
			if budget == "receipts" || strings.HasPrefix(budget, "clean-full-") {
				count, err := cold.visitCreationSlots(func(string) error { return nil })
				if err != nil || count != maxCreationReceipts {
					t.Fatalf("cold receipt slots=%d err=%v", count, err)
				}
			} else {
				want := maxUnfinishedPreparations
				if budget == "compact" {
					want = maxPreparationMappings
				}
				if got := len(cold.preparations); got != want {
					t.Fatalf("cold preparation slots=%d want=%d", got, want)
				}
			}
		})
	}
}

func TestCreationWriterConcurrentStartupLeavesLiveNamingToItsOwner(t *testing.T) {
	s, fixture := newCreationWriterFixture(t)
	fixture.Name, fixture.Mode, fixture.PreparationID = "", "preparation", preparationTestID(190)
	fixture.NamingLog = filepath.Join(t.TempDir(), "naming")
	var files []string
	fixture.Scope, files = creationWriterUploads(t, s, 1)
	fixture.File = files[0]
	s.Close()
	owner := startCreationWriter(t, fixture)
	owner.ready(t)
	first := owner.run(t, "begin-naming")
	if first.Code != http.StatusAccepted || first.State != "running" || first.Receipt == "" {
		t.Fatalf("initial naming = %+v", first)
	}
	path := s.preparationPath(fixture.PreparationID, false)
	unchanged := unchangedCreationWriterFile(t, path)
	unchangedCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
	fixture.AllowPopulated = true
	observer := startCreationWriter(t, fixture)
	observer.ready(t) // A is inside a real in-flight naming call.
	for _, command := range []string{"status", "status-wrong", "status-ambiguous"} {
		if status := observer.run(t, command); status.Code != http.StatusServiceUnavailable {
			t.Fatalf("foreign unproved draft GET %q cleared recovery: %+v", command, status)
		}
	}
	status := observer.run(t, "status-progress")
	if status.Code != http.StatusOK || status.State != "running" || status.Receipt != first.Receipt {
		t.Fatalf("exact progress poll did not show live naming: %+v", status)
	}
	if duplicate := observer.run(t, "duplicate-naming"); duplicate.Code != http.StatusServiceUnavailable {
		t.Fatalf("foreign POST asserted dispatch of the original request: %+v", duplicate)
	}
	for _, action := range []string{"retry", "name"} {
		if result := observer.run(t, action); result.Code != http.StatusConflict {
			t.Fatalf("foreign %s acquired attempt authority: %+v", action, result)
		}
	}
	if collected := observer.run(t, "collect"); collected.State != "collected" {
		t.Fatalf("collection touched foreign custody or failed: %+v", collected)
	}
	observer.close(t)
	unchanged()
	unchangedCatalog()
	if err := owner.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.command.Wait() // Simulate process death before shutdown bookkeeping.
	unchanged()
	cold := startCreationWriter(t, fixture)
	cold.ready(t)
	status = cold.run(t, "status")
	if status.Code != http.StatusOK || status.State != "paused" || status.Receipt != first.Receipt || status.Attempt != first.Attempt {
		t.Fatalf("cold startup did not pause the original interrupted attempt: %+v", status)
	}
	cold.close(t)
	if got := string(readOccupancyFixture(t, fixture.NamingLog)); got != "naming\n" {
		t.Fatalf("naming dispatched again: %q", got)
	}
}

func TestCreationWriterCollectionWaitsThroughDirectUploadPublication(t *testing.T) {
	s, fixture := newCreationWriterFixture(t)
	fixture.Mode, fixture.Name = "direct", "upload"
	var files []string
	fixture.Scope, files = creationWriterUploads(t, s, 1)
	fixture.File = files[0]
	fixture.PublishBarrier = filepath.Join(t.TempDir(), "linked")
	owner := startCreationWriter(t, fixture)
	owner.ready(t)
	observer := startCreationWriter(t, fixture)
	observer.ready(t)
	owner.send(t, "compete")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(fixture.PublishBarrier); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("publisher did not reach the post-link durability barrier")
		}
		time.Sleep(10 * time.Millisecond)
	}
	unchanged := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
	if got := observer.run(t, "collect"); got.State != "busy" {
		t.Fatalf("foreign collection entered the prepare-to-retention interval: %+v", got)
	}
	unchanged()
	if err := os.WriteFile(fixture.PublishBarrier+".release", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := owner.result(t); got.Code != http.StatusAccepted || got.Receipt == "" {
		t.Fatalf("winner could not confirm original upload receipt: %+v", got)
	}
	if got := observer.run(t, "collect"); got.State != "collected" {
		t.Fatalf("collection could not verify the retained receipt after release: %+v", got)
	}
	owner.close(t)
	observer.close(t)
}

func TestCreationWriterForeignHTTPWaitsForPreparationDurability(t *testing.T) {
	owner := newTestServer(t)
	id := preparationTestID(516)
	var syncs atomic.Int32
	owner.preparationSync = func(directory string) error {
		if directory == owner.preparationDirectory(false) && syncs.Add(1) >= 2 {
			return errors.New("publication directory sync interrupted")
		}
		return syncPreparationDirectory(directory)
	}
	var calls atomic.Int32
	entered := make(chan struct{}, 1)
	owner.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
		calls.Add(1)
		entered <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}
	first := postPreparation(t, owner, id, "Original request", "", nil)
	assertPreparationUnconfirmed(t, first, id)
	path := owner.preparationPath(id, false)
	before := unchangedCreationWriterFile(t, path)
	record, err := readPreparation(path, owner.config.Workspace)
	if err != nil || record.State != "running" {
		t.Fatalf("expected a visible but unconfirmed running preparation: %+v %v", record, err)
	}
	observer := reopenManagedNewServer(t, owner.config)
	observer.preparationSync = func(directory string) error {
		if directory == observer.preparationDirectory(false) {
			return errors.New("observer cannot confirm publication directory")
		}
		return syncPreparationDirectory(directory)
	}
	get := func(server *Server) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/session-creations/"+id, nil))
		return w
	}
	assertPreparationUnconfirmed(t, get(observer), id)
	assertPreparationUnconfirmed(t, postPreparation(t, observer, id, "Original request", "", nil), id)
	before()
	observer.preparationSync = nil
	assertPreparationUnconfirmed(t, get(observer), id)
	assertPreparationUnconfirmed(t, postPreparation(t, observer, id, "Original request", "", nil), id)
	if changed := postPreparation(t, observer, id, "Changed request", "", nil); changed.Code != http.StatusConflict {
		t.Fatalf("unproved foreign POST skipped exact intent check: %d %s", changed.Code, changed.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatal("foreign observation dispatched naming")
	}
	before()
	owner.preparationSync = nil
	assertPreparationUnconfirmed(t, get(owner), id)
	if replay := postPreparation(t, owner, id, "Original request", "", nil); replay.Code != http.StatusAccepted {
		t.Fatalf("original publisher could not dispatch exact confirmed request: %d %s", replay.Code, replay.Body.String())
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("original naming did not start")
	}
	if replay := postPreparation(t, owner, id, "Original request", "", nil); replay.Code != http.StatusAccepted || calls.Load() != 1 {
		t.Fatalf("publisher replay dispatched again: %d calls=%d", replay.Code, calls.Load())
	}
}

func postCreationWriterForm(s *Server, form string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(form))
	request.Header.Set("Origin", s.config.BaseURL)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, request)
	return response
}

func TestCreationWriterOrdinaryLinkAndReplacementConfirmation(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%t", replace), func(t *testing.T) {
			s := newTestServer(t)
			observer := reopenManagedNewServer(t, s.config)
			const slug = "2026-12-11-confirm"
			const form = "name=confirm&creation_date=2026-12-11&goal=Original&model=model-1&effort=high"
			post := func(s *Server) *httptest.ResponseRecorder {
				return postCreationWriterForm(s, form)
			}
			retry := func(s *Server, id string, attempt int) *httptest.ResponseRecorder {
				return postCreation(t, s, "/api/sessions/"+slug+"/creation/retry",
					fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, id, attempt), "application/json")
			}
			path := s.creationPath(slug)
			entered := make(chan struct{}, 2)
			s.config.Codex = &creationTestCodex{browserContractCodex: &browserContractCodex{}, entered: entered, release: make(chan struct{})}
			fault := func(directory string) error {
				if directory == s.creationDirectory() {
					return errors.New("receipt publication sync interrupted")
				}
				return syncPreparationDirectory(directory)
			}
			attempt := 1
			var response *httptest.ResponseRecorder
			if replace {
				receipt := creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: strings.Repeat("b", 64),
					DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: slug, Goal: "Original", Model: "model-1", Effort: "high"},
					Attempt: 1, State: "paused"}
				if err := s.saveCreation(receipt); err != nil {
					t.Fatal(err)
				}
				s.creations[slug] = receipt
				s.preparationSync = fault
				response = retry(s, receipt.ReceiptID, 1)
				attempt++
			} else {
				s.preparationSync = fault
				response = post(s)
			}
			if response.Code == http.StatusAccepted {
				t.Fatal("unconfirmed creation advertised acceptance")
			}
			var visible creationReceipt
			if err := readCreationJSON(path, &visible); err != nil || visible.Attempt != attempt || visible.State != "running" {
				t.Fatalf("visible unconfirmed version: %+v %v", visible, err)
			}
			check := unchangedCreationWriterFile(t, path)
			observer.preparationSync = fault
			if response := post(observer); response.Code == http.StatusAccepted {
				t.Fatal("foreign POST advertised an unconfirmed receipt")
			}
			observer.preparationSync = nil
			response = post(observer)
			var observed creationStatus
			if err := json.Unmarshal(response.Body.Bytes(), &observed); err != nil || response.Code != http.StatusAccepted ||
				observed.ReceiptID != visible.ReceiptID || observed.Attempt != attempt {
				t.Fatalf("foreign exact replay did not confirm the original receipt: %d %s", response.Code, response.Body.String())
			}
			check()
			select {
			case <-entered:
				t.Fatal("unconfirmed attempt dispatched")
			default:
			}
			s.preparationSync = nil
			if current, ok := s.currentCreation(slug); !ok || current.State != "paused" || current.Attempt != attempt {
				t.Fatalf("owner lost retry custody: %+v", current)
			}
			if response := retry(s, visible.ReceiptID, attempt); response.Code != http.StatusAccepted {
				t.Fatalf("explicit exact retry could not advance CAS: %d %s", response.Code, response.Body.String())
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("confirmed replacement never dispatched")
			}
			if response := retry(s, visible.ReceiptID, attempt); response.Code != http.StatusConflict {
				t.Fatalf("stale retry after confirmation returned %d", response.Code)
			}
		})
	}
}

func TestCreationWriterExactReplayWhileOrdinaryJournalsExist(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		s := newTestServer(t)
		observer := reopenManagedNewServer(t, s.config)
		const slug = "2026-12-11-journal"
		receipt := creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: strings.Repeat("a", 64),
			DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: slug, Goal: "Original"}, State: "running", Attempt: 1}
		if err := s.saveCreation(receipt); err != nil {
			t.Fatal(err)
		}
		journal := filepath.Join(s.config.Workspace, "worktrees", ".locks", slug+".start.json")
		writeCreationWriterJSON(t, journal, map[string]any{
			"schema": 1, "slug": slug, "state": "creating", "tmux_identity": strings.Repeat("c", 64),
		})
		checkJournal := unchangedCreationWriterFile(t, journal)
		checkReceipt := unchangedCreationWriterFile(t, s.creationPath(slug))
		// Hold the destination as the ordinary CLI would during initialization.
		lock, err := session.LockRuntimeExclusive(s.config.AuthorityDir, slug)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		for _, test := range []struct {
			goal string
			code int
		}{{"Original", http.StatusAccepted}, {"Changed", http.StatusConflict}} {
			response := postCreationWriterForm(observer, "name=journal&creation_date=2026-12-11&goal="+test.goal)
			if response.Code != test.code {
				t.Fatalf("request %q: %d %s", test.goal, response.Code, response.Body.String())
			}
		}
		checkJournal()
		checkReceipt()
	})

	t.Run("fork", func(t *testing.T) {
		fixture := newAcceptedForkFixture(t, 0)
		fixture.config["failTerminal"] = true
		fixture.writeConfig(t)
		accepted := fixture.accept(t)
		fixture.wait(t)
		journal := fixture.journal(accepted.Request.Slug)
		checkJournal := unchangedCreationWriterFile(t, journal)
		checkReceipt := unchangedCreationWriterFile(t, fixture.server.creationPath(accepted.Request.Slug))
		checkEvents := unchangedCreationWriterFile(t, fixture.config["events"].(string))
		observed := fixture.accept(t)
		if observed.ReceiptID != accepted.ReceiptID || observed.Attempt != accepted.Attempt {
			t.Fatalf("actual bound fork replay changed original identity: %+v", observed)
		}
		fixture.wait(t)
		checkJournal()
		checkReceipt()
		checkEvents()
	})
}

func TestCreationWriterStartupPreservesLiveReceipt(t *testing.T) {
	owner := newTestServer(t)
	const slug = "2026-12-11-live-receipt"
	entered := make(chan struct{}, 2)
	owner.config.Codex = &creationTestCodex{browserContractCodex: &browserContractCodex{}, entered: entered, release: make(chan struct{})}
	response := postCreationWriterForm(owner, "name=live-receipt&creation_date=2026-12-11&goal=Request&model=model-1&effort=high")
	if response.Code != http.StatusAccepted {
		t.Fatalf("publication: %d %s", response.Code, response.Body.String())
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("initializer never reached its validation barrier")
	}
	check := unchangedCreationWriterFile(t, owner.creationPath(slug))
	live, _ := owner.currentCreation(slug)
	observer := reopenManagedNewServer(t, owner.config)
	if receipt, ok := observer.currentCreation(slug); !ok || receipt.State != "running" || receipt.ReceiptID != live.ReceiptID {
		t.Fatalf("contender treated live receipt as interrupted: %+v", receipt)
	}
	request := fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, live.ReceiptID, live.Attempt)
	if response := postCreation(t, observer, "/api/sessions/"+slug+"/creation/retry", request, "application/json"); response.Code != http.StatusConflict {
		t.Fatalf("contender acquired retry authority: %d", response.Code)
	}
	observer.Close()
	check()
	select {
	case <-entered:
		t.Fatal("contender dispatched another validation")
	default:
	}
}

func TestCreationWriterStartupCancellationAndMissingAuthority(t *testing.T) {
	s := newTestServer(t)
	id := preparationTestID(701)
	original := fixturePreparation(t, s, 701, "paused")
	if err := s.savePreparation(original); err != nil {
		t.Fatal(err)
	}
	check := unchangedCreationWriterFile(t, s.preparationPath(id, false))
	s.Close()
	t.Run("cancel while another opener has EX", func(t *testing.T) {
		fd, cold, err := openCreationWriter(t.Context(), s.config.AuthorityDir)
		if err != nil || !cold {
			t.Fatalf("fixture exclusive lease: %v", err)
		}
		defer fd.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		if opened, err := NewContext(ctx, s.config); !errors.Is(err, context.DeadlineExceeded) {
			if opened != nil {
				opened.Close()
			}
			t.Fatalf("startup ignored its exclusion deadline: %v", err)
		}
		check()
	})
	t.Run("passive startup without authority", func(t *testing.T) {
		config := s.config
		config.AuthorityDir = ""
		observer := reopenManagedNewServer(t, config)
		w := httptest.NewRecorder()
		observer.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/session-creations/"+id, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("passive startup could not observe: %d %s", w.Code, w.Body.String())
		}
		fresh := preparationTestID(702)
		if response := postPreparation(t, observer, fresh, "Unadmitted request", "", nil); response.Code == http.StatusAccepted {
			t.Fatal("missing authority allowed unnamed preparation")
		}
		if _, err := os.Lstat(observer.preparationPath(fresh, false)); !os.IsNotExist(err) {
			t.Fatalf("missing authority published a new UUID: %v", err)
		}
		if err := observer.collectUploads(t.Context()); !errors.Is(err, creationAdmissionHeld) {
			t.Fatalf("missing authority entered collection: %v", err)
		}
		check()
	})
}

func TestCreationWriterDirectAttachmentFailuresAcrossProcesses(t *testing.T) {
	for _, fault := range []string{"receipt-sync", "retention-before-catalog-write"} {
		t.Run(fault, func(t *testing.T) {
			s, fixture := newCreationWriterFixture(t)
			fixture.Mode, fixture.Name = "direct", "original-upload"
			s.config.Codex = &creationWriterModelCatalog{}
			effects := filepath.Join(t.TempDir(), "ordinary-starts")
			if err := os.WriteFile(fixture.DevSession, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = start ]; then printf '%%s\\n' \"$2\" >> '%s'; fi\nexit 1\n", effects)), 0700); err != nil {
				t.Fatal(err)
			}
			s.config.DevSession = fixture.DevSession
			var files []string
			fixture.Scope, files = creationWriterUploads(t, s, 1)
			fixture.File = files[0]
			observer := startCreationWriter(t, fixture)
			observer.ready(t)
			lock := filepath.Join(s.uploadStore.Directory, "catalog.lock")
			staged := lock + ".fixture"
			var restore bool
			t.Cleanup(func() {
				if restore {
					_ = os.Remove(lock)
					_ = os.Rename(staged, lock)
				}
			})
			injected := false
			s.preparationSync = func(directory string) error {
				if directory != s.creationDirectory() || injected {
					return syncPreparationDirectory(directory)
				}
				injected = true
				if fault == "receipt-sync" {
					return errors.New("injected first receipt directory sync failure")
				}
				if err := syncPreparationDirectory(directory); err != nil {
					return err
				}
				// The receipt survived. Break only the next catalog open, so
				// no retention rename can make the prepared draft durable.
				if err := os.Rename(lock, staged); err != nil {
					return err
				}
				restore = true
				return os.Symlink(staged, lock)
			}
			form := url.Values{"name": {fixture.Name}, "creation_date": {"2026-12-11"},
				"goal": {"fixture original input"}, "uploadScope": {fixture.Scope}, "attachmentIds": {fixture.File}}.Encode()
			if failed := postCreationWriterForm(s, form); failed.Code < 400 || !injected {
				t.Fatalf("first publication fault not exercised: %d %s", failed.Code, failed.Body.String())
			}
			s.operationWG.Wait()
			slug := "2026-12-11-" + fixture.Name
			receiptPath := s.creationPath(slug)
			var original creationReceipt
			if err := readCreationJSON(receiptPath, &original); err != nil || original.Request.Slug != slug || original.ReceiptID == "" {
				t.Fatalf("original exact intent missing after fault: %+v %v", original, err)
			}
			retry := func(attempt int) *httptest.ResponseRecorder {
				return postCreation(t, s, "/api/sessions/"+slug+"/creation/retry",
					fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, original.ReceiptID, attempt), "application/json")
			}
			if fault == "receipt-sync" {
				s.preparationSync = func(directory string) error {
					if directory == s.creationDirectory() {
						return errors.New("receipt still unconfirmed")
					}
					return syncPreparationDirectory(directory)
				}
			}
			if response := retry(original.Attempt); response.Code == http.StatusAccepted {
				t.Errorf("explicit retry accepted before upload and receipt proof: %s", response.Body.String())
			}
			if restore {
				if err := os.Rename(staged, lock); err != nil {
					t.Fatal(err)
				}
				restore = false
			}
			s.preparationSync = nil
			checkReceipt := unchangedCreationWriterFile(t, receiptPath)
			if replay := observer.run(t, "direct"); replay.Code == http.StatusAccepted {
				// Positive passive replay is safe only with original durable
				// upload custody. A visible prepared draft is insufficient.
				scope, err := s.uploadStore.Scope(t.Context(), fixture.Scope)
				if err != nil || scope.Slug != slug || scope.Epoch != original.DeletionHistorySHA256 {
					t.Errorf("foreign replay accepted unproved upload custody: %+v, %+v, %v", replay, scope, err)
				}
			}
			// A second portal pastes the original generated wire into a
			// real preparation form without any upload scope or file IDs.
			if copied := observer.run(t, "prepared-wire-as-text"); copied.Code == http.StatusAccepted {
				t.Errorf("copied wire accepted as a text-only preparation: %+v", copied)
			}
			for _, path := range []string{s.preparationPath(preparationTestID(810), false), s.creationPath("2026-12-11-copied-wire")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("copied wire published %s: %v", filepath.Base(path), err)
				}
			}
			if other := observer.run(t, "other-upload-slug"); other.Code == http.StatusAccepted {
				t.Errorf("different slug accepted the original draft: %+v", other)
			}
			if deleted := observer.run(t, "delete-draft"); deleted.Code < 400 {
				t.Errorf("competing HTTP DELETE accepted original file deletion: %+v", deleted)
			}
			_ = observer.run(t, "collect-expired") // Holds or retains the original; never reclaims its bytes.
			checkReceipt()
			if _, err := os.Lstat(s.creationPath("2026-12-11-other-upload")); !os.IsNotExist(err) {
				t.Errorf("competing slug published a durable receipt: %v", err)
			}
			if _, err := os.Lstat(effects); !os.IsNotExist(err) {
				starts, _ := os.ReadFile(effects)
				t.Errorf("pre-proof worker dispatch: %q, %v", starts, err)
			}
			scope, err := s.uploadStore.Scope(t.Context(), fixture.Scope)
			if err != nil || scope.Slug != "" && (scope.Slug != slug || scope.Epoch != original.DeletionHistorySHA256) {
				t.Fatalf("original scope replaced: %+v %v", scope, err)
			}
			backend := &uploads.Backend{Store: s.uploadStore, ScopeID: fixture.Scope}
			contents, err := backend.Open(t.Context(), fixture.File)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(contents.File)
			contents.File.Close()
			if err != nil || string(data) != creationWriterPayload {
				t.Fatalf("original bytes lost: %q %v", data, err)
			}
			// Once the original receipt can establish custody, only its
			// explicit attempt can dispatch, even with either failure history.
			if response := retry(original.Attempt); response.Code != http.StatusAccepted {
				t.Fatalf("confirmed original retry: %d %s", response.Code, response.Body.String())
			}
			s.operationWG.Wait()
			if starts, err := os.ReadFile(effects); err != nil || string(starts) != slug+"\n" {
				t.Fatalf("expected one original dispatch after proof, got %q %v", starts, err)
			}
			if response := retry(original.Attempt); response.Code != http.StatusConflict {
				t.Fatalf("stale original attempt replay returned %d", response.Code)
			}
			observer.close(t)
		})
	}
}

func TestCreationWriterReclaimsExactOrdinaryReceiptAtMixedDiskCap(t *testing.T) {
	s, fixture := newCreationWriterFixture(t)
	record, grant, err := s.handoffManagedNew(t.Context(), fixture.Request, managedNewFixtureInput(fixture.Name), managedNewFixtureRuntime(fixture.App, fixture.Runtime))
	if err != nil || grant == nil {
		t.Fatalf("fixture managed receipt: %+v %v", record, err)
	}
	checkManaged := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
	for n := 1; n < maxCreationReceipts-1; n++ {
		slug := fmt.Sprintf("retained-%04d", n)
		writeCreationWriterJSON(t, s.creationPath(slug), creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: fmt.Sprintf("%064x", n),
			DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: slug}, State: "paused", Attempt: 1})
	}
	terminal := creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: strings.Repeat("c", 64),
		DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: "terminal", Goal: "old"}, State: "conflict", Attempt: 1}
	latest := terminal
	latest.ReceiptID, latest.State, latest.Request.Goal = strings.Repeat("d", 64), "paused", "replacement"
	writeCreationWriterJSON(t, s.creationPath(terminal.Request.Slug), latest)
	s.creations[terminal.Request.Slug] = terminal
	checkReplacement := unchangedCreationWriterFile(t, s.creationPath(terminal.Request.Slug))
	const form = "name=fresh&creation_date=2026-12-11&goal=Request"
	if response := postCreationWriterForm(s, form); response.Code == http.StatusAccepted {
		t.Fatal("stale capacity cache retired the successor")
	}
	checkReplacement()
	checkManaged()
	writeCreationWriterJSON(t, s.creationPath(terminal.Request.Slug), terminal)
	if response := postCreationWriterForm(s, form); response.Code != http.StatusAccepted {
		t.Fatalf("exact ordinary retirement did not free the mixed disk slot: %d %s", response.Code, response.Body.String())
	}
	if _, err := os.Lstat(s.creationPath(terminal.Request.Slug)); !os.IsNotExist(err) {
		t.Fatalf("old exact receipt was not reclaimed: %v", err)
	}
	if response := postCreationWriterForm(s, form); response.Code != http.StatusAccepted {
		t.Fatalf("exact replay at capacity was refused: %d %s", response.Code, response.Body.String())
	}
	checkManaged()
}

func TestCreationWriterRejectsDuplicateLiveUploadOwners(t *testing.T) {
	s := newTestServer(t)
	scope, files := creationWriterUploads(t, s, 1)
	wire, err := s.prepareCreationAttachments(t.Context(), scope, "original", files)
	if err != nil {
		t.Fatal(err)
	}
	for i, slug := range []string{"2026-12-11-original", "2026-12-11-foreign"} {
		writeCreationWriterJSON(t, s.creationPath(slug), creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: fmt.Sprintf("%064x", i+1),
			DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: slug, Goal: wire}, State: "paused", Attempt: 1})
	}
	checkCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
	form := url.Values{"name": {"original"}, "creation_date": {"2026-12-11"}, "goal": {"original"}, "uploadScope": {scope}, "attachmentIds": files}
	if response := postCreationWriterForm(s, form.Encode()); response.Code == http.StatusAccepted {
		t.Fatal("duplicate live wire owners returned positive replay")
	}
	if err := s.collectUploads(t.Context()); err == nil {
		t.Fatal("duplicate live wire owners allowed collection")
	}
	checkCatalog()
}

func catalogAccesses(t *testing.T, directory string, operation func()) (int, int) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, directory, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE|unix.IN_CLOSE_WRITE); err != nil {
		t.Fatal(err)
	}
	operation()
	var reads, directories int
	buffer := make([]byte, 65536)
	for {
		n, err := unix.Read(fd, buffer)
		if errors.Is(err, unix.EAGAIN) {
			return reads, directories
		}
		if err != nil {
			t.Fatal(err)
		}
		for records := buffer[:n]; len(records) != 0; {
			mask, nameLen := binary.NativeEndian.Uint32(records[4:8]), int(binary.NativeEndian.Uint32(records[12:16]))
			name := strings.TrimRight(string(records[16:16+nameLen]), "\x00")
			if mask&unix.IN_OPEN != 0 {
				switch {
				case name == "catalog.json":
					reads++
				case name == "" && mask&unix.IN_ISDIR != 0:
					directories++
				}
			}
			records = records[16+nameLen:]
		}
	}
}

func TestCreationWriterCleanupBatchesAcceptedUploadClaims(t *testing.T) {
	var work [2][4]int
	for i, n := range []int{1, 24} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := newTestServer(t)
			var lastScope, lastFile string
			for j := 0; j < n; j++ {
				scope, files := creationWriterUploads(t, s, 1)
				record := fixturePreparation(t, s, j+1, "paused")
				input := &record.Snapshot.Input
				input.UploadScope, input.Attachments = scope, files
				wire, err := s.uploadStore.ClaimPreparation(t.Context(), record.RequestID, scope, input.RawPrompt, files)
				if err != nil {
					t.Fatal(err)
				}
				record.Snapshot.Goal = wire
				record.InputDigest = inputPreparationDigest(*input)
				record.SnapshotDigest = preparationDigest(record.Snapshot)
				if err := s.savePreparation(record); err != nil {
					t.Fatal(err)
				}
				lastScope, lastFile = scope, files[0]
			}
			deleteFile := func() int {
				request := httptest.NewRequest(http.MethodDelete, "/uploads/d-"+lastScope+"/"+lastFile, nil)
				request.Header.Set("Origin", s.config.BaseURL)
				response := httptest.NewRecorder()
				s.Handler().ServeHTTP(response, request)
				return response.Code
			}
			work[i][0], work[i][1] = catalogAccesses(t, s.uploadStore.Directory, func() {
				if code := deleteFile(); code != http.StatusConflict {
					t.Fatalf("pending draft DELETE returned %d", code)
				}
			})
			work[i][2], work[i][3] = catalogAccesses(t, s.uploadStore.Directory, func() {
				if err := s.collectUploads(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
			t.Logf("catalog reads/directory opens for DELETE and collect: %v", work[i])
			// Change the actual durable claim after that observation. The
			// next destructive operation must make a fresh check and hold.
			path := filepath.Join(s.uploadStore.Directory, "catalog.json")
			var data map[string]json.RawMessage
			if err := json.Unmarshal(readOccupancyFixture(t, path), &data); err != nil {
				t.Fatal(err)
			}
			var submissions map[string]map[string]json.RawMessage
			if err := json.Unmarshal(data["submissions"], &submissions); err != nil {
				t.Fatal(err)
			}
			key := lastScope + "/initial/preparation:" + preparationTestID(n)
			submissions[key]["state"] = json.RawMessage(`"cancelled"`)
			data["submissions"], _ = json.Marshal(submissions)
			writeCreationWriterJSON(t, path, data)
			if code := deleteFile(); code < 400 {
				t.Fatalf("DELETE reused earlier proof after claim change: %d", code)
			}
			if err := s.collectUploads(t.Context()); !errors.Is(err, errPreparationPersistenceUnconfirmed) {
				t.Fatalf("collection reused an earlier proof after claim change: %v", err)
			}
			backend := &uploads.Backend{Store: s.uploadStore, ScopeID: lastScope}
			content, err := backend.Open(t.Context(), lastFile)
			if err != nil {
				t.Fatal(err)
			}
			content.File.Close()
		})
	}
	if work[0] != work[1] || work[0][0] == 0 || work[0][2] == 0 {
		t.Fatalf("cleanup catalog work scaled with claims: one=%v 24=%v", work[0], work[1])
	}
}

func TestCreationWriterColdReopensWithAnUnavailableOwnedUpload(t *testing.T) {
	for _, fault := range []string{"missing", "changed-size"} {
		t.Run(fault, func(t *testing.T) {
			s, fixture := newCreationWriterFixture(t)
			effects := filepath.Join(t.TempDir(), "ordinary-starts")
			if err := os.WriteFile(fixture.DevSession, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = start ]; then printf '%%s\\n' \"$2\" >> '%s'; fi\nexit 1\n", effects)), 0700); err != nil {
				t.Fatal(err)
			}
			s.config.DevSession = fixture.DevSession
			s.config.Codex = &creationWriterModelCatalog{}
			scope, files := creationWriterUploads(t, s, 1)
			file := filepath.Join(s.uploadStore.Directory, "files", files[0], "file.txt")
			if data := readOccupancyFixture(t, file); string(data) != creationWriterPayload {
				t.Fatal("fixture did not use an actual completed file")
			}
			const name, date = "damaged-upload", "2026-12-11"
			const slug = date + "-" + name
			form := url.Values{"name": {name}, "creation_date": {date}, "goal": {"actual attachment"},
				"uploadScope": {scope}, "attachmentIds": files}.Encode()
			s.preparationSync = func(directory string) error {
				if directory == s.creationDirectory() {
					return errors.New("injected first receipt directory sync failure")
				}
				return syncPreparationDirectory(directory)
			}
			if response := postCreationWriterForm(s, form); response.Code < 400 {
				t.Fatalf("fault did not prevent direct launch: %d %s", response.Code, response.Body.String())
			}
			s.operationWG.Wait()
			path := s.creationPath(slug)
			var original creationReceipt
			if err := readCreationJSON(path, &original); err != nil || original.Request.Slug != slug {
				t.Fatalf("original creation missing: %+v %v", original, err)
			}
			other := creationReceipt{Schema: 1, Workspace: s.config.Workspace, ReceiptID: strings.Repeat("b", 64),
				DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"},
				State: "paused", Attempt: 1}
			writeCreationWriterJSON(t, s.creationPath(other.Request.Slug), other)
			checkOther := unchangedCreationWriterFile(t, s.creationPath(other.Request.Slug))
			s.Close()

			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if fault == "changed-size" {
				if err := os.WriteFile(file, []byte("changed length"), 0400); err != nil {
					t.Fatal(err)
				}
			}
			checkCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
			// Payload loss must not turn a second owner into a tolerable
			// failure. Keep the competing receipt as contradictory evidence
			// for this control, then remove only that synthetic record.
			conflict := original
			conflict.Request.Slug, conflict.ReceiptID = "competing-owner", strings.Repeat("c", 64)
			conflictPath := s.creationPath(conflict.Request.Slug)
			writeCreationWriterJSON(t, conflictPath, conflict)
			if opened, err := New(s.config); err == nil {
				opened.Close()
				t.Fatal("local payload fault obscured a conflicting live owner")
			} else {
				var unavailable *uploads.InitialUploadPayloadError
				if errors.As(err, &unavailable) {
					t.Fatalf("conflicting receipt was projected as a local payload failure: %v", err)
				}
			}
			checkCatalog()
			if err := os.Remove(conflictPath); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(s.config)
			if err != nil {
				t.Fatalf("one damaged submitted file prevented cold startup: %v", err)
			}
			defer reopened.Close()
			status := func(slug string) creationStatus {
				t.Helper()
				response := httptest.NewRecorder()
				reopened.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+slug+"/creation", nil))
				var result creationStatus
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
					t.Fatalf("status %q: %d %s", slug, response.Code, response.Body.String())
				}
				return result
			}
			if got := status(slug); got.ReceiptID != original.ReceiptID || got.Attempt != original.Attempt || got.State != "paused" {
				t.Fatalf("cold status lost original held request: %+v", got)
			}
			if got := status(other.Request.Slug); got.ReceiptID != other.ReceiptID || got.State != "paused" {
				t.Fatalf("unrelated ordinary status changed: %+v", got)
			}
			checkOther()
			checkCatalog()
			retry := func() *httptest.ResponseRecorder {
				return postCreation(t, reopened, "/api/sessions/"+slug+"/creation/retry",
					fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, original.ReceiptID, original.Attempt), "application/json")
			}
			if response := retry(); response.Code == http.StatusAccepted {
				t.Errorf("missing file reached retry admission: %s", response.Body.String())
			}
			if response := postCreationWriterForm(reopened, form); response.Code == http.StatusAccepted {
				t.Errorf("missing file returned positive exact replay: %s", response.Body.String())
			}
			deleteRequest := httptest.NewRequest(http.MethodDelete, "/uploads/d-"+scope+"/"+files[0], nil)
			deleteRequest.Header.Set("Origin", reopened.config.BaseURL)
			deleted := httptest.NewRecorder()
			reopened.Handler().ServeHTTP(deleted, deleteRequest)
			if deleted.Code < 400 {
				t.Errorf("unsafe DELETE accepted: %d %s", deleted.Code, deleted.Body.String())
			}
			if err := reopened.collectUploads(t.Context()); err == nil {
				t.Error("unsafe collection did not hold")
			}
			reopened.operationWG.Wait()
			if _, err := os.Lstat(effects); !os.IsNotExist(err) {
				t.Fatalf("damaged upload dispatched a worker: %v", err)
			}
			checkCatalog()
			var retained creationReceipt
			if err := readCreationJSON(path, &retained); err != nil || retained.ReceiptID != original.ReceiptID ||
				retained.DeletionHistorySHA256 != original.DeletionHistorySHA256 || !sameCreationRequest(retained.Request, original.Request) {
				t.Fatalf("cold reopen changed the original identity or wire: %+v %v", retained, err)
			}
			if fault == "changed-size" {
				if data := readOccupancyFixture(t, file); string(data) != "changed length" {
					t.Fatalf("cold reopen modified the damaged payload: %q", data)
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(file, []byte(creationWriterPayload), 0400); err != nil {
				t.Fatal(err)
			}
			if response := retry(); response.Code != http.StatusAccepted {
				t.Fatalf("restored original input could not retry: %d %s", response.Code, response.Body.String())
			}
			reopened.operationWG.Wait()
			if data, err := os.ReadFile(effects); err != nil || string(data) != slug+"\n" {
				t.Fatalf("expected one original start after restored proof: %q %v", data, err)
			}
		})
	}
}

func TestCreationWriterRetainedTextPreparationCannotClaimUploadWire(t *testing.T) {
	for _, handedOff := range []bool{false, true} {
		t.Run(fmt.Sprintf("handed-off=%t", handedOff), func(t *testing.T) {
			s, fixture := newCreationWriterFixture(t)
			effects := filepath.Join(t.TempDir(), "ordinary-starts")
			if err := os.WriteFile(fixture.DevSession, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = start ]; then printf '%%s\\n' \"$2\" >> '%s'; fi\nexit 1\n", effects)), 0700); err != nil {
				t.Fatal(err)
			}
			s.config.DevSession = fixture.DevSession
			s.config.Codex = &creationWriterModelCatalog{}
			scope, files := creationWriterUploads(t, s, 1)
			wire, err := s.prepareCreationAttachments(t.Context(), scope, "original attached input", files)
			if err != nil {
				t.Fatal(err)
			}
			record := fixturePreparation(t, s, 111, "paused")
			record.Snapshot.Goal = wire // An old frozen goal may differ from the raw prompt.
			record.SnapshotDigest = preparationDigest(record.Snapshot)
			if handedOff {
				record.Base, record.NamingOutcome = "retained-copy", "custom"
				record.Slug, record.Epoch = "2026-10-03-retained-copy", planDigest("")
				record.State, record.Phase = "handed_off", "initializing"
				handoff := preparationCreationRequest(record)
				record.Handoff = &handoff
			}
			if err := s.savePreparation(record); err != nil {
				t.Fatal(err)
			}
			checkPrep := unchangedCreationWriterFile(t, s.preparationPath(record.RequestID, false))
			checkCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
			if handedOff {
				receipt := creationReceipt{Schema: 1, Workspace: record.Workspace, ReceiptID: record.ReceiptID,
					DeletionHistorySHA256: record.Epoch, Request: *record.Handoff,
					Attempt: 1, State: "paused", Validated: true, Goal: wire}
				if err := s.saveCreation(receipt); err != nil {
					t.Fatal(err)
				}
				s.creations[record.Slug] = receipt
				checkReceipt := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
				body := fmt.Sprintf(`{"receiptId":%q,"attempt":1}`, receipt.ReceiptID)
				response := postCreation(t, s, "/api/sessions/"+record.Slug+"/creation/retry", body, "application/json")
				if response.Code != http.StatusConflict {
					t.Fatalf("ordinary receipt retry bypassed the preparation guard: %d %s", response.Code, response.Body.String())
				}
				// Exercise the actual worker boundary independently of the
				// guard in Retry, then the path that finds CLI success.
				if err := s.initializeCreation(&receipt); err == nil || !strings.Contains(err.Error(), "initial attachment selection is missing") {
					t.Fatalf("initializer did not require the frozen selection: %v", err)
				}
				writeCreationProof(t, s, receipt)
				if err := s.initializeCreation(&receipt); err == nil || !strings.Contains(err.Error(), "initial attachment selection is missing") {
					t.Fatalf("proved-success path let a copied goal bind files: %v", err)
				}
				if _, err := s.sessionUploads(t.Context(), record.Slug, "created-thread", true); err == nil {
					t.Fatal("retained Web receipt took the manifest-only adoption path")
				}
				if err := s.collectUploads(t.Context()); err == nil {
					t.Fatal("retained text-only receipt supplied direct binding authority")
				}
				checkReceipt()
			} else {
				config := s.config
				s.Close()
				s = reopenManagedNewServer(t, config)
				checkPrep() // Cold startup preserved the original invalid intent.
			}
			if response := postPreparation(t, s, record.RequestID, record.Snapshot.Input.RawPrompt, "", nil); response.Code != http.StatusConflict {
				t.Fatalf("positive replay of retained text-only goal: %d %s", response.Code, response.Body.String())
			}
			for _, action := range []string{"retry", "name"} {
				body := fmt.Sprintf(`{"receiptId":%q,"attempt":1}`, record.ReceiptID)
				if action == "name" {
					body = fmt.Sprintf(`{"receiptId":%q,"attempt":1,"name":"retry-copy"}`, record.ReceiptID)
				}
				response := postCreation(t, s, "/api/session-creations/"+record.RequestID+"/"+action, body, "application/json")
				if response.Code != http.StatusConflict {
					t.Fatalf("retained %s accepted a copied wire: %d %s", action, response.Code, response.Body.String())
				}
			}
			checkCatalog()
			checkPrep()
			if _, err := os.Lstat(effects); !os.IsNotExist(err) {
				t.Fatalf("saved copied wire dispatched a CLI: %v", err)
			}
		})
	}
}

func savedWriterPreparation(t *testing.T, s *Server, state string) (sessionPreparation, creationReceipt, string) {
	t.Helper()
	ctx := t.Context()
	scope, files := creationWriterUploads(t, s, 1)
	record := fixturePreparation(t, s, 117, "paused")
	input := &record.Snapshot.Input
	input.UploadScope, input.Attachments = scope, files
	wire, err := s.uploadStore.ClaimPreparation(ctx, record.RequestID, scope, input.RawPrompt, files)
	if err != nil {
		t.Fatal(err)
	}
	record.Snapshot.Goal = wire
	record.InputDigest = inputPreparationDigest(*input)
	record.SnapshotDigest = preparationDigest(record.Snapshot)
	var receipt creationReceipt
	if state != "paused" {
		record.Base, record.NamingOutcome = "retained-file", "custom"
		record.Slug, record.Epoch = input.Date+"-"+record.Base, planDigest("")
		record.State, record.Phase = "handed_off", "initializing"
		request := preparationCreationRequest(record)
		record.Handoff = &request
		if err := s.uploadStore.BindPreparation(ctx, record.RequestID, scope, wire, record.Slug, record.Epoch); err != nil {
			t.Fatal(err)
		}
		receipt = creationReceipt{Schema: 1, Workspace: record.Workspace, ReceiptID: record.ReceiptID,
			DeletionHistorySHA256: record.Epoch, Request: request, Attempt: 1, State: "paused", Validated: true, Goal: wire}
		if err := s.saveCreation(receipt); err != nil {
			t.Fatal(err)
		}
		s.creations[record.Slug] = receipt
	}
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	if state == "ready" {
		// Stop at the durable boundary after successful attachment binding
		// and ready receipt replacement, before UUID compaction.
		writeCreationProof(t, s, receipt)
		if err := s.initializeCreation(&receipt); err != nil {
			t.Fatal(err)
		}
		receipt.State = "ready"
		if err := s.replaceCreation(receipt); err != nil {
			t.Fatal(err)
		}
		s.creations[record.Slug] = receipt
	}
	return record, receipt, filepath.Join(s.uploadStore.Directory, "files", files[0], "file.txt")
}

func damageWriterPayload(t *testing.T, path, fault string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if fault == "changed-size" {
		if err := os.WriteFile(path, []byte("changed length"), 0400); err != nil {
			t.Fatal(err)
		}
	}
}

type idleUploadDeletionCodex struct{ browserContractCodex }

func (*idleUploadDeletionCodex) ListQueue(_ context.Context, thread string) ([]codex.QueueEntry, error) {
	if thread != "created-thread" {
		return nil, errors.New("unexpected queue thread")
	}
	return nil, nil
}

func interactiveWriterPreparation(t *testing.T) (*Server, sessionPreparation, creationReceipt, string) {
	t.Helper()
	owner := newTestServer(t)
	record, receipt, file := savedWriterPreparation(t, owner, "ready")
	writeWebRuntimeAuthority(t, owner, record.Slug)
	for _, path := range []string{owner.config.Tmux, filepath.Join(owner.config.AuthorityDir, record.Slug+".json")} {
		data := readOccupancyFixture(t, path)
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), "thread-1", "created-thread")), 0600); err != nil {
			t.Fatal(err)
		}
	}
	owner.config.VerifyThread = func(_ context.Context, thread, cwd string) error {
		if thread != "created-thread" || cwd != filepath.Join(owner.config.Workspace, "work", record.Slug) {
			return errors.New("unexpected thread identity")
		}
		return nil
	}
	manifest := filepath.Join(owner.config.Workspace, "work", record.Slug, "portal.yml")
	data := strings.Replace(string(readOccupancyFixture(t, manifest)), "  thread_id: created-thread\n",
		"  thread_id: created-thread\n  socket_path: "+owner.config.CodexSocket+"\n  client_version: 0.152.1\n", 1)
	if err := os.WriteFile(manifest, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	owner.config.Codex = &idleUploadDeletionCodex{}
	return owner, record, receipt, file
}

func TestCreationWriterConfirmedSessionDeleteWaitsForPreparationCompaction(t *testing.T) {
	for _, state := range []string{"ready", "proved-paused"} {
		t.Run(state, func(t *testing.T) {
			owner, record, receipt, file := interactiveWriterPreparation(t)
			if state == "proved-paused" {
				receipt.State = "paused"
				if err := owner.replaceCreation(receipt); err != nil {
					t.Fatal(err)
				}
				owner.creations[record.Slug] = receipt
				// The current owner can reconcile a proved paused receipt to
				// ready without compacting its preparation. A peer can then
				// resolve the same session through ordinary admission.
				response := httptest.NewRecorder()
				owner.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+record.Slug+"/creation", nil))
				var status creationStatus
				if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || status.State != "ready" {
					t.Fatalf("proved paused receipt did not become ready: %d %s", response.Code, response.Body.String())
				}
			}
			other := creationReceipt{Schema: 1, Workspace: receipt.Workspace, ReceiptID: strings.Repeat("b", 64), DeletionHistorySHA256: planDigest(""),
				Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"}, State: "paused", Attempt: 1}
			writeCreationWriterJSON(t, owner.creationPath(other.Request.Slug), other)
			peer := reopenManagedNewServer(t, owner.config)
			active := owner.preparationPath(record.RequestID, false)
			checkPreparation := unchangedCreationWriterFile(t, active)
			deleteFile := func(s *Server) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodDelete, "/uploads/s-"+record.Slug+"/"+record.Snapshot.Input.Attachments[0]+"?confirmed=true", nil)
				request.Header.Set("Origin", s.config.BaseURL)
				response := httptest.NewRecorder()
				s.Handler().ServeHTTP(response, request)
				return response
			}
			if response := deleteFile(peer); response.Code != http.StatusConflict {
				t.Errorf("confirmed session DELETE with active UUID: %d %s", response.Code, response.Body.String())
			}
			if bytes, err := os.ReadFile(file); err != nil || string(bytes) != creationWriterPayload {
				t.Errorf("active original payload changed: %q, %v", bytes, err)
			}
			checkPreparation()
			peer.Close()
			owner.Close()

			cold, err := New(owner.config)
			if err != nil {
				t.Fatalf("sole cold startup after confirmed session DELETE: %v", err)
			}
			defer cold.Close()
			response := httptest.NewRecorder()
			cold.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+other.Request.Slug+"/creation", nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), other.ReceiptID) {
				t.Fatalf("unrelated read after cold reopen: %d %s", response.Code, response.Body.String())
			}
			if compact, err := readPreparation(cold.preparationPath(record.RequestID, true), record.Workspace); err != nil || compact.Terminal != "ready" {
				t.Fatalf("healthy original was not durably compacted: %+v %v", compact, err)
			}
			checkFile := unchangedCreationWriterFile(t, file)
			cold.preparationSync = func(directory string) error {
				if directory == cold.preparationDirectory(true) {
					return errors.New("fixture unconfirmed completed preparation move")
				}
				return syncPreparationDirectory(directory)
			}
			if response := deleteFile(cold); response.Code != http.StatusConflict {
				t.Fatalf("unconfirmed compaction allowed deletion: %d %s", response.Code, response.Body.String())
			}
			checkFile()
			cold.preparationSync = nil
			if state == "proved-paused" {
				cold.operationMu.Lock()
				err := cold.retireCreation(cold.creations[record.Slug])
				cold.operationMu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			if response := deleteFile(cold); response.Code >= 300 {
				t.Fatalf("confirmed session DELETE after compaction: %d %s", response.Code, response.Body.String())
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("post-compaction deletion left the selected file: %v", err)
			}
		})
	}
}

func deleteLegacyCreationWriterFile(t *testing.T, owner *Server, record sessionPreparation, file string) string {
	t.Helper()
	peer := reopenManagedNewServer(t, owner.config)
	target, err := peer.resolveUploads(t.Context(), "s-"+record.Slug, true)
	if err != nil || !target.Writable {
		t.Fatalf("predecessor-compatible upload admission: %v", err)
	}
	backend := target.Store.(*uploads.Backend)
	// Reproduce the predecessor's confirmed delete through the actual
	// session scope, idle checks, tombstone transaction and byte reclamation.
	backend.CheckPreparedDelete = nil
	err = backend.Delete(t.Context(), record.Snapshot.Input.Attachments[0], true)
	target.Release()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatalf("legacy delete did not reclaim the tombstoned file's directory: %v", err)
	}
	peer.Close()
	return backend.ScopeID
}

func TestCreationWriterColdHoldsLegacyObservedPreparationTombstone(t *testing.T) {
	owner, record, receipt, file := interactiveWriterPreparation(t)
	scope := deleteLegacyCreationWriterFile(t, owner, record, file)
	owner.Close()
	other := creationReceipt{Schema: 1, Workspace: receipt.Workspace, ReceiptID: strings.Repeat("b", 64), DeletionHistorySHA256: planDigest(""),
		Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"}, State: "paused", Attempt: 1}
	writeCreationWriterJSON(t, owner.creationPath(other.Request.Slug), other)
	creationPath := owner.creationPath(record.Slug)
	catalogPath := filepath.Join(owner.uploadStore.Directory, "catalog.json")
	ready := readOccupancyFixture(t, creationPath)
	tombstone := readOccupancyFixture(t, catalogPath)
	for _, variant := range []string{"missing-receipt", "paused-receipt", "wrong-thread", "changed-claim", "invalid-completion"} {
		t.Run(variant, func(t *testing.T) {
			switch variant {
			case "missing-receipt":
				if err := os.Remove(creationPath); err != nil {
					t.Fatal(err)
				}
			case "paused-receipt":
				paused := receipt
				paused.State = "paused"
				writeCreationWriterJSON(t, creationPath, paused)
			default:
				var catalog map[string]json.RawMessage
				if err := json.Unmarshal(tombstone, &catalog); err != nil {
					t.Fatal(err)
				}
				group, id, key, value := "scopes", scope, "thread", json.RawMessage(`"wrong-thread"`)
				switch variant {
				case "changed-claim":
					group, id, key, value = "submissions", scope+"/initial/preparation:"+record.RequestID, "text", json.RawMessage(`"changed original"`)
				case "invalid-completion":
					group, id, key, value = "files", record.Snapshot.Input.Attachments[0], "offset", json.RawMessage(`0`)
				}
				var records map[string]map[string]json.RawMessage
				if err := json.Unmarshal(catalog[group], &records); err != nil || records[id] == nil {
					t.Fatalf("missing fixture record %s: %v", id, err)
				}
				records[id][key] = value
				catalog[group], _ = json.Marshal(records)
				writeCreationWriterJSON(t, catalogPath, catalog)
			}
			if opened, err := New(owner.config); err == nil {
				opened.Close()
				t.Error("legacy tombstone masked conflicting durable metadata")
			}
			for path, bytes := range map[string][]byte{creationPath: ready, catalogPath: tombstone} {
				if err := os.WriteFile(path, bytes, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	checkCatalog := unchangedCreationWriterFile(t, catalogPath)
	checkReceipt := unchangedCreationWriterFile(t, creationPath)
	checkPreparation := unchangedCreationWriterFile(t, owner.preparationPath(record.RequestID, false))
	checkColdHold := func(t *testing.T) {
		t.Helper()
		cold := reopenManagedNewServer(t, owner.config)
		defer cold.Close()
		for route, id := range map[string]string{
			"/api/session-creations/" + record.RequestID:        record.ReceiptID,
			"/api/sessions/" + other.Request.Slug + "/creation": other.ReceiptID,
		} {
			response := httptest.NewRecorder()
			cold.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), id) {
				t.Errorf("passive status after exact tombstone %q: %d %s", route, response.Code, response.Body.String())
			}
		}
		input := record.Snapshot.Input
		if response := postPreparation(t, cold, record.RequestID, input.RawPrompt, "", url.Values{
			"uploadScope": {input.UploadScope}, "attachmentIds": input.Attachments,
		}); response.Code < 400 {
			t.Errorf("legacy tombstone conferred positive replay: %d %s", response.Code, response.Body.String())
		}
		if err := cold.collectUploads(t.Context()); err == nil {
			t.Error("legacy tombstone conferred cleanup")
		}
	}
	checkColdHold(t)
	checkPreparation()
	checkReceipt()
	checkCatalog()
	t.Run("live-delete-prepared", func(t *testing.T) {
		portal := os.Getenv("WRITER_REMOVAL_FIXTURE_PORTAL")
		if portal == "" {
			t.Skip("requires the disposable workspace-portal fixture binary")
		}
		repository, err := filepath.Abs("../../..")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "ruby", "-e", creationWriterRemovalScript, repository, owner.config.Workspace,
			owner.config.UserStateRoot, portal, record.Slug, owner.config.AuthorityDir, "live-prepared")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("disposable ordinary removal before tracking moves: %v\n%s", err, output)
		}
		journal := filepath.Join(record.Workspace, "worktrees", ".locks", record.Slug+".removal.json")
		var deletion struct{ Recovery string }
		if err := json.Unmarshal(readOccupancyFixture(t, journal), &deletion); err != nil || deletion.Recovery == "" {
			t.Fatalf("read disposable original Delete owner: %v", err)
		}
		checkJournal := unchangedCreationWriterFile(t, journal)
		checkMarker := unchangedCreationWriterFile(t, filepath.Join(deletion.Recovery, "recovery.json"))
		checkEvidence := unchangedCreationWriterFile(t, owner.creationEvidencePath(receipt))
		checkColdHold(t)
		checkJournal()
		checkMarker()
		checkEvidence()
	})
	checkPreparation()
	checkReceipt()
	checkCatalog()
	t.Run("live-delete-removed-scope", func(t *testing.T) {
		if os.Getenv("WRITER_REMOVAL_FIXTURE_PORTAL") == "" {
			t.Skip("requires the interrupted ordinary removal fixture")
		}
		// Whole-session removal cannot have reclaimed the claim while its
		// original tracking is still live. Force that contradictory catalog.
		if err := owner.uploadStore.RemoveSession(t.Context(), record.Slug, "created-thread", record.Epoch); err != nil {
			t.Fatal(err)
		}
		opened, err := New(owner.config)
		if err == nil {
			opened.Close()
		}
		if !errors.Is(err, creationIdentityHeld) {
			t.Fatalf("live original tracking did not hold the removed upload scope: %v", err)
		}
	})
}

const creationWriterRemovalScript = `
require File.join(ARGV.fetch(0), 'test/dev_session/lifecycle_commands_test')
repository, workspace, state, portal, slug, authority, mode = ARGV
ARGV.clear
wrapper = File.join(workspace, 'writer-upload-tail.rb')
calls = File.join(workspace, 'writer-upload-tail.log')
File.write(wrapper, <<~RUBY)
  if ARGV[0,2] == ['uploads', 'remove-session']
    if #{mode.dump} == 'busy'
      File.write(File.join(#{workspace.dump}, 'writer-delete-busy'), '')
      sleep 0.02 until File.exist?(File.join(#{workspace.dump}, 'writer-delete-release'))
      exit 19
    end
    output, status = Open3.capture2e(#{portal.dump}, *ARGV)
    abort 'real upload helper failed: ' + output unless status.success?
    File.open(#{calls.dump}, 'a') { |f| f.puts ARGV.shelljoin }
    exit 19 if #{mode.dump} == 'interrupt'
  end
RUBY
body = File.read(wrapper)
File.write(wrapper, "require 'open3'\nrequire 'shellwords'\n" + body)
fixture = DevSessionTest.new('fixture')
runner = fixture.send(:runner_for, workspace, authority_dir: authority, env: {
  'DEV_WORKSPACES_STATE' => state,
  DevSession::ENV_PORTAL_COMMAND => [RbConfig.ruby, wrapper].shelljoin,
  DevSession::ENV_CODEX_SOCKET => '/run/test/codex.sock'
})
operation = (mode == 'neighbor' ? 'b' : 'a') * 64
journal = runner.send(:lifecycle_journal_file, slug, 'delete')
if mode == 'before-journal'
  runner.define_singleton_method(:write_removal_journal!) do |_, removal|
    marker = JSON.parse(File.read(File.join(removal.fetch('recovery'), 'recovery.json')))
    fixture.assert_equal(removal, marker)
    fixture.assert_equal('prepared', marker.fetch('phase'))
    raise DevSession::Error, 'fixture interrupted after the first marker'
  end
  problem = fixture.assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  fixture.assert_equal('fixture interrupted after the first marker', problem.message)
  fixture.refute(File.exist?(journal))
  fixture.refute(File.exist?(calls))
elsif mode == 'resume-first-journal'
  owner = runner.send(:pending_removal_metadata, slug)
  fixture.assert_equal(operation, owner.fetch('operation_id'))
  runner.delete(slug, as_is: true, force: true, operation_id: operation)
  finished = JSON.parse(File.read(File.join(owner.fetch('recovery'), 'recovery.json')))
  keys = %w[operation_id slug workspace tracking recovery created_at force codex_targets]
  fixture.assert_equal(owner.slice(*keys), finished.slice(*keys))
  fixture.assert_equal('removed', finished.fetch('phase'))
  fixture.refute(File.exist?(journal))
  fixture.assert_equal(1, File.readlines(calls).length)
elsif mode == 'marker-ahead'
  write = runner.method(:write_removal_journal!)
  runner.define_singleton_method(:write_removal_journal!) do |name, removal|
    raise DevSession::Error, 'fixture interrupted after the runtime-retired marker' if removal.fetch('phase') == 'runtime_retired'
    write.call(name, removal)
  end
  fixture.assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  saved = JSON.parse(File.read(journal))
  fixture.assert_equal('worktrees_removed', saved.fetch('phase'))
  fixture.assert_equal('runtime_retired', JSON.parse(File.read(File.join(saved.fetch('recovery'), 'recovery.json'))).fetch('phase'))
elsif mode.start_with?('live-')
  phase = mode.delete_prefix('live-')
  announce = runner.method(:announce_lifecycle_phase)
  runner.define_singleton_method(:announce_lifecycle_phase) do |command, observed|
    announce.call(command, observed)
    raise DevSession::Error, 'fixture interrupted before tracking rename' if observed == phase
  end
  fixture.assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  fixture.assert_equal(phase, JSON.parse(File.read(journal)).fetch('phase'))
  fixture.assert(File.directory?(File.join(workspace, 'work', slug)))
elsif mode == 'neighbor'
  runner.delete(slug, as_is: true, force: true, operation_id: operation)
  fixture.refute(File.exist?(journal))
  File.unlink(calls)
elsif mode == 'renamed'
  preserve = runner.method(:preserve_removed_state!)
  runner.define_singleton_method(:preserve_removed_state!) do |*args|
    preserve.call(*args)
    raise DevSession::Error, 'fixture interrupted after tracking rename'
  end
  fixture.assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  fixture.assert_equal('runtime_retired', JSON.parse(File.read(journal)).fetch('phase'))
elsif mode == 'preserved'
  runner.define_singleton_method(:commit_removed_tracking!) { |*| raise DevSession::Error, 'fixture interrupted before tracking commit' }
  fixture.assert_raises(DevSession::Error) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  fixture.assert_equal('tracking_preserved', JSON.parse(File.read(journal)).fetch('phase'))
elsif mode != 'resume'
  fixture.assert_raises(DevSession::CommandError) { runner.delete(slug, as_is: true, force: true, operation_id: operation) }
  fixture.assert_equal('tracking_committed', JSON.parse(File.read(journal)).fetch('phase'))
  fixture.assert_equal(1, File.readlines(calls).length) if mode == 'interrupt'
else
  runner.delete(slug, as_is: true, force: true, operation_id: operation)
  fixture.refute(File.exist?(journal))
  attempts = File.readlines(calls)
  fixture.assert_equal(2, attempts.length)
  fixture.assert_equal(attempts.first, attempts.last)
end
STDOUT.flush
exit! 0
`

func TestCreationWriterColdReopensBeforeFirstRemovalJournal(t *testing.T) {
	portal := os.Getenv("WRITER_REMOVAL_FIXTURE_PORTAL")
	if portal == "" {
		t.Skip("requires the disposable workspace-portal fixture binary")
	}
	repository, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range []string{"intact", "observed-tombstone"} {
		t.Run(variant, func(t *testing.T) {
			s, record, receipt, file := interactiveWriterPreparation(t)
			if variant == "observed-tombstone" {
				deleteLegacyCreationWriterFile(t, s, record, file)
			}
			s.Close()
			other := creationReceipt{Schema: 1, Workspace: receipt.Workspace, ReceiptID: strings.Repeat("b", 64), DeletionHistorySHA256: planDigest(""),
				Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"}, State: "paused", Attempt: 1}
			writeCreationWriterJSON(t, s.creationPath(other.Request.Slug), other)
			run := func(mode string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "ruby", "-e", creationWriterRemovalScript, repository, s.config.Workspace,
					s.config.UserStateRoot, portal, record.Slug, s.config.AuthorityDir, mode)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("disposable ordinary removal (%s): %v\n%s", mode, err, output)
				}
			}
			run("before-journal")
			root := userstate.WorkspaceDirectory(s.config.UserStateRoot, "removed", s.config.Workspace)
			markers, err := filepath.Glob(filepath.Join(root, "*-"+record.Slug+"-*", "recovery.json"))
			if err != nil || len(markers) != 1 {
				t.Fatalf("expected the original private marker: %v %v", markers, err)
			}
			checkMarker := unchangedCreationWriterFile(t, markers[0])
			checkReceipt := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
			checkEvidence := unchangedCreationWriterFile(t, s.creationEvidencePath(receipt))
			catalog := filepath.Join(s.uploadStore.Directory, "catalog.json")
			var checkCatalog, checkSelection func()
			if variant == "intact" {
				// Ordinary compaction can atomically replace an equal catalog.
				original := readOccupancyFixture(t, catalog)
				checkCatalog = func() { assertManagedNewFile(t, catalog, original) }
				checkSelection = unchangedCreationWriterFile(t, file)
			} else {
				checkCatalog = unchangedCreationWriterFile(t, catalog)
				checkSelection = unchangedCreationWriterFile(t, s.preparationPath(record.RequestID, false))
			}
			effects := filepath.Join(t.TempDir(), "creation-cli")
			s.config.DevSession = effects + ".sh"
			if err := os.WriteFile(s.config.DevSession, []byte("#!/bin/sh\ntouch '"+effects+"'\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			cold, err := New(s.config)
			if err != nil {
				t.Fatalf("sole cold startup at the first removal marker: %v", err)
			}
			defer cold.Close()
			response := httptest.NewRecorder()
			cold.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+other.Request.Slug+"/creation", nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), other.ReceiptID) {
				t.Errorf("unrelated status at the first removal marker: %d %s", response.Code, response.Body.String())
			}
			if variant == "intact" {
				if original, err := readPreparation(cold.preparationPath(record.RequestID, true), record.Workspace); err != nil || original.Terminal != "ready" {
					t.Errorf("intact ready UUID did not compact normally: %+v %v", original, err)
				}
			} else {
				input := record.Snapshot.Input
				response := postPreparation(t, cold, record.RequestID, input.RawPrompt, "", url.Values{
					"uploadScope": {input.UploadScope}, "attachmentIds": input.Attachments,
				})
				if response.Code < 400 {
					t.Errorf("first-marker tombstone admitted replay: %d %s", response.Code, response.Body.String())
				}
				if err := cold.collectUploads(t.Context()); err == nil {
					t.Error("first-marker tombstone conferred cleanup")
				}
			}
			cold.Close()
			checkMarker()
			checkReceipt()
			checkEvidence()
			checkCatalog()
			checkSelection()
			if _, err := os.Lstat(effects); !os.IsNotExist(err) {
				t.Fatalf("first-marker observation dispatched a creation CLI: %v", err)
			}
			journal := filepath.Join(record.Workspace, "worktrees", ".locks", record.Slug+".removal.json")
			if _, err := os.Lstat(journal); !os.IsNotExist(err) || session.RequireNoPendingRemoval(record.Workspace, record.Slug, s.config.UserStateRoot) == nil {
				t.Errorf("first marker did not retain exclusive retry admission: %v", err)
			}
			run("resume-first-journal")
		})
	}
}

func TestCreationWriterFirstMarkerWaitsForRosterOwner(t *testing.T) {
	s, store, summary, _ := lifecycleBoundCaptureFixture(t)
	ctx := t.Context()
	workspace, slug, thread := summary.Workspace, summary.Slug, summary.Codex.ThreadID
	runtime, err := session.LockRuntimeShared(s.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	releaseWriter, err := store.LockOperation(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	writer := sync.OnceFunc(releaseWriter)
	defer writer()
	capture, err := store.CaptureLifecycleTargets(slug, thread, "delete")
	if err != nil || capture == nil || len(capture.Members) != 1 {
		t.Fatalf("original bound capture unavailable: %v", err)
	}
	short, cancelShort := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelShort()
	if err := s.validatePreparedRemovalTargets(short, workspace, slug, thread, nil); err != nil {
		t.Fatalf("legacy absent capture waited on a Team writer: %v", err)
	}
	if err := s.validatePreparedRemovalTargets(short, workspace, slug, thread, capture); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("capture entered validation with an exclusive Team writer: %v", err)
	}
	// Publish the roster shape of a pending Add while its owning writer
	// still has the operation lock. The old capture cannot validate it.
	if _, err := store.Update(ctx, slug, thread, false, func(roster *teamruntime.Roster) error {
		roster.Members = append(roster.Members, teamruntime.Member{
			Address: "implementer1", Role: "implementer", Index: 1, Behavior: "general", Purpose: "general",
			Instructions: "Pending member task.", Access: "workspace_write", State: "creating", AddedAt: time.Now().UTC(),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writer()
	if err := s.validatePreparedRemovalTargets(ctx, workspace, slug, thread, capture); err == nil {
		t.Fatal("original capture accepted the changed roster")
	}
	restore, err := store.LockOperation(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(ctx, slug, thread, false, func(roster *teamruntime.Roster) error {
		roster.Members = roster.Members[:1]
		return nil
	}); err != nil {
		restore()
		t.Fatal(err)
	}
	restore()
	if err := s.validatePreparedRemovalTargets(ctx, workspace, slug, thread, capture); err != nil {
		t.Fatalf("exact original capture after writer exit: %v", err)
	}
}

func TestCreationWriterColdReopensAcrossOrdinaryRemovalUploadTail(t *testing.T) {
	portal := os.Getenv("WRITER_REMOVAL_FIXTURE_PORTAL")
	if portal == "" {
		t.Skip("requires the disposable workspace-portal fixture binary")
	}
	s := newTestServer(t)
	record, receipt, file := savedWriterPreparation(t, s, "ready")
	other := creationReceipt{Schema: 1, Workspace: receipt.Workspace, ReceiptID: strings.Repeat("b", 64), DeletionHistorySHA256: planDigest(""),
		Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"}, State: "paused", Attempt: 1}
	writeCreationWriterJSON(t, s.creationPath(other.Request.Slug), other)
	s.Close()
	repository, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	neighbor := record.Slug + "-extra"
	neighborReceipt := receipt
	neighborReceipt.Request.Slug, neighborReceipt.ReceiptID = neighbor, strings.Repeat("e", 64)
	writeCreationProof(t, s, neighborReceipt)
	removeCommand := func(ctx context.Context, mode string) *exec.Cmd {
		slug := record.Slug
		if mode == "neighbor" {
			slug = neighbor
		}
		return exec.CommandContext(ctx, "ruby", "-e", creationWriterRemovalScript, repository, s.config.Workspace, s.config.UserStateRoot, portal, slug, s.config.AuthorityDir, mode)
	}
	remove := func(mode string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		command := removeCommand(ctx, mode)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("disposable ordinary removal (%s): %v\n%s", mode, err, output)
		}
	}
	checkCold := func(phase string, completed bool) {
		t.Helper()
		cold, err := New(s.config)
		if err != nil {
			t.Errorf("sole cold startup %s: %v", phase, err)
			return
		}
		defer cold.Close()
		response := httptest.NewRecorder()
		cold.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+other.Request.Slug+"/creation", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), other.ReceiptID) {
			t.Errorf("unrelated read %s: %d %s", phase, response.Code, response.Body.String())
		}
		if !completed {
			if active, err := readPreparation(cold.preparationPath(record.RequestID, false), record.Workspace); err != nil || !samePreparationVersion(active, record) {
				t.Errorf("pending deletion changed the original UUID: %+v %v", active, err)
			}
			return
		}
		response = httptest.NewRecorder()
		cold.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/session-creations/"+record.RequestID, nil))
		var status preparationStatus
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || response.Code != http.StatusOK || status.State != "gone" || status.ReceiptID != record.ReceiptID {
			t.Fatalf("original removed UUID did not settle: %d %s", response.Code, response.Body.String())
		}
		if err := cold.collectUploads(t.Context()); err != nil {
			t.Fatalf("ordinary collection remained fenced after exact removal: %v", err)
		}
		cold.operationMu.Lock()
		err = cold.retireAbsentCreation(record.Slug)
		cold.operationMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(cold.creationPath(record.Slug)); !os.IsNotExist(err) {
			t.Errorf("the old receipt remained after terminal removal: %v", err)
		}
		occupancy, err := cold.readCreationOccupancy(t.Context(), record.Slug, nil, cold.admitOrdinaryCreation)
		if err != nil || occupancy.State != creationFree || occupancy.Epoch == record.Epoch {
			t.Errorf("original removal did not free the new generation: %+v %v", occupancy, err)
		}
		otherOccupancy, err := cold.readCreationOccupancy(t.Context(), neighbor, nil, cold.admitOrdinaryCreation)
		if err != nil || otherOccupancy.State != creationFree || otherOccupancy.Epoch == record.Epoch || otherOccupancy.Epoch == occupancy.Epoch {
			t.Errorf("neighbor removal did not keep its own generation: %+v %v", otherOccupancy, err)
		}
	}
	checkLiveFile := unchangedCreationWriterFile(t, file)
	checkLiveReceipt := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
	checkLiveEvidence := unchangedCreationWriterFile(t, s.creationEvidencePath(receipt))
	remove("live-prepared")
	remove("neighbor")
	checkLiveCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
	for _, phase := range []string{"prepared", "validated", "thread_retiring", "thread_retired", "clusters_released", "worktrees_removed", "marker-ahead", "runtime_retired"} {
		mode := "live-" + phase
		if phase == "marker-ahead" {
			mode = phase
		}
		if phase != "prepared" {
			remove(mode)
		}
		journal := filepath.Join(s.config.Workspace, "worktrees", ".locks", record.Slug+".removal.json")
		var owner struct{ Recovery string }
		if err := json.Unmarshal(readOccupancyFixture(t, journal), &owner); err != nil || owner.Recovery == "" {
			t.Fatalf("read disposable original Delete owner: %v", err)
		}
		checkJournal := unchangedCreationWriterFile(t, journal)
		checkMarker := unchangedCreationWriterFile(t, filepath.Join(owner.Recovery, "recovery.json"))
		checkCold("before tracking rename at "+phase, false)
		checkJournal()
		checkMarker()
		checkLiveCatalog()
		checkLiveFile()
		checkLiveReceipt()
		checkLiveEvidence()
	}
	conflict := filepath.Join(s.config.Workspace, "worktrees", ".locks", record.Slug+".start.json")
	writeCreationWriterJSON(t, conflict, map[string]string{"slug": record.Slug, "phase": "prepared"})
	if opened, err := New(s.config); err == nil {
		opened.Close()
		t.Error("an unrelated start journal was accepted as part of the original Delete")
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	remove("renamed")
	checkCold("after the original tracking inode moved", false)
	remove("preserved")
	checkCold("at tracking preserved before commit", false)
	checkFile := unchangedCreationWriterFile(t, file)
	checkReceipt := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
	checkEvidence := unchangedCreationWriterFile(t, s.creationEvidencePath(receipt))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	busy := removeCommand(ctx, "busy")
	busyRelease := filepath.Join(s.config.Workspace, "writer-delete-release")
	var output bytes.Buffer
	busy.Stdout, busy.Stderr = &output, &output
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.WriteFile(busyRelease, nil, 0600)
		if busy.ProcessState == nil {
			_ = busy.Wait()
		}
	}()
	started := filepath.Join(s.config.Workspace, "writer-delete-busy")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("original Delete did not reach its live upload tail")
		}
		time.Sleep(5 * time.Millisecond)
	}
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, record.Slug)
	if lock != nil {
		lock.Close()
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("disposable Delete did not retain the real runtime EX: %v", err)
	}
	checkCold("while Delete holds runtime EX in the upload tail", false)
	checkFile()
	checkReceipt()
	checkEvidence()
	if err := os.WriteFile(busyRelease, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := busy.Wait(); err != nil {
		t.Fatalf("live disposable Delete tail: %v\n%s", err, output.Bytes())
	}
	checkCold("after tracking preservation, before upload removal", false)
	_, heldFiles := creationWriterUploads(t, s, 1)
	heldFile := filepath.Join(s.uploadStore.Directory, "files", heldFiles[0], "file.txt")
	catalogPath := filepath.Join(s.uploadStore.Directory, "catalog.json")
	var catalog map[string]json.RawMessage
	var files map[string]map[string]json.RawMessage
	if err := json.Unmarshal(readOccupancyFixture(t, catalogPath), &catalog); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(catalog["files"], &files); err != nil {
		t.Fatal(err)
	}
	files[heldFiles[0]]["state"] = json.RawMessage(`"deleted"`)
	catalog["files"], _ = json.Marshal(files)
	writeCreationWriterJSON(t, catalogPath, catalog)
	remove("interrupt")
	if data, err := os.ReadFile(heldFile); err != nil || string(data) != creationWriterPayload {
		t.Fatalf("actual removal helper reclaimed an unrelated tombstone: %q, %v", data, err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("actual upload helper did not remove the file: %v", err)
	}
	checkCold("after upload removal, before finalizing journal", false)
	remove("resume")
	checkCold("after original removal completed", true)
}

func TestCreationWriterColdBatchAcceptsTrackingMovedBeforeCatalogRead(t *testing.T) {
	s := newTestServer(t)
	record, receipt, file := savedWriterPreparation(t, s, "ready")
	checkUUID := unchangedCreationWriterFile(t, s.preparationPath(record.RequestID, false))
	checkFile := unchangedCreationWriterFile(t, file)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime, err := session.LockRuntimeExclusive(s.config.AuthorityDir, record.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	lockPath := filepath.Join(s.uploadStore.Directory, "catalog.lock")
	catalog, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	if err := unix.Flock(int(catalog.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(watch)
	if _, err := unix.InotifyAddWatch(watch, lockPath, unix.IN_OPEN); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		s.creationColdAuthority = true
		defer func() { s.creationColdAuthority = false }()
		result <- s.reconcilePreparationsLocked(ctx)
	}()
	poll := []unix.PollFd{{Fd: int32(watch), Events: unix.POLLIN}}
	if n, err := unix.Poll(poll, 2500); err != nil || n != 1 {
		t.Fatalf("cold batch did not open the held catalog lock: %d %v", n, err)
	}
	// This is the exact moved tracking and catalog shape from the real
	// deletion fixture. Publish it between the observer's lock open and
	// its catalog read so the race has no process scheduling assumption.
	destination := filepath.Join(userstate.WorkspaceDirectory(s.config.UserStateRoot, "removed", record.Workspace), "20261212T154501.123456Z-"+record.Slug+"-177")
	locks := filepath.Join(record.Workspace, "worktrees", ".locks")
	for _, path := range []string{locks, destination} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(record.Workspace, "work", record.Slug), filepath.Join(destination, "work")); err != nil {
		t.Fatal(err)
	}
	marker := map[string]any{"schema": 1, "slug": record.Slug, "workspace": record.Workspace, "operation_id": strings.Repeat("d", 64),
		"state": "prepared", "phase": "tracking_committed", "tracking": "work", "recovery": destination,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "force": true}
	writeCreationWriterJSON(t, filepath.Join(destination, "recovery.json"), marker)
	writeCreationWriterJSON(t, filepath.Join(locks, record.Slug+".removal.json"), marker)
	var data map[string]json.RawMessage
	path := filepath.Join(s.uploadStore.Directory, "catalog.json")
	if err := json.Unmarshal(readOccupancyFixture(t, path), &data); err != nil {
		t.Fatal(err)
	}
	for group, key := range map[string]string{
		"scopes": record.Snapshot.Input.UploadScope, "files": record.Snapshot.Input.Attachments[0],
		"submissions": record.Snapshot.Input.UploadScope + "/initial/preparation:" + record.RequestID,
	} {
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(data[group], &entries); err != nil || entries[key] == nil {
			t.Fatalf("missing original catalog %s entry: %v", group, err)
		}
		delete(entries, key)
		data[group], _ = json.Marshal(entries)
	}
	writeCreationWriterJSON(t, path, data)
	if err := catalog.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("cold batch rejected tracking moved before the catalog read: %v", err)
	}
	checkUUID()
	checkFile()
	if current, err := s.readCreationSlot(record.Slug); err != nil || current.ordinary == nil || !sameCreationReceiptOwner(*current.ordinary, receipt) {
		t.Fatalf("interrupted deletion changed the original receipt: %v", err)
	}
	// An observer may instead have read the still-intact catalog and missed
	// the deletion before gaining runtime SH. Only a fresh removed snapshot
	// may settle, even if the exact lifecycle proof now shows completion.
	marker["state"], marker["phase"], marker["removed_at"] = "removed", "removed", time.Now().UTC().Format(time.RFC3339Nano)
	writeCreationWriterJSON(t, filepath.Join(destination, "recovery.json"), marker)
	if err := os.Remove(filepath.Join(locks, record.Slug+".removal.json")); err != nil {
		t.Fatal(err)
	}
	runtime.Close()
	s.operationMu.Lock()
	err = s.reconcileColdReadyPreparation(ctx, record, receipt, nil)
	s.operationMu.Unlock()
	if err != nil {
		t.Fatalf("stale intact snapshot should hold the completed removal: %v", err)
	}
	checkUUID()
}

func TestCreationWriterColdUsesSavedHandoffAfterLostStateWrite(t *testing.T) {
	s := newTestServer(t)
	record, _, file := savedWriterPreparation(t, s, "paused")
	record.State, record.Phase, record.Base, record.NamingOutcome = "running", "reserving", "lost-handoff", "custom"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	slug := record.Snapshot.Input.Date + "-" + record.Base
	fixture := t.TempDir()
	started, release, helper := filepath.Join(fixture, "started"), filepath.Join(fixture, "release"), filepath.Join(fixture, "cli")
	command := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = start ] || exit 1\nprintf '%%s' \"$2\" > '%s'\nwhile [ ! -e '%s' ]; do sleep 0.02; done\nprintf '{\"slug\":\"%%s\"}\\n' \"$2\"\n", started, release)
	if err := os.WriteFile(helper, []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
	s.config.DevSession = helper
	s.config.Codex = &creationWriterModelCatalog{}
	lost := errors.New("fixture failed preparation save after scheduling")
	var injected atomic.Bool
	s.preparationSync = func(directory string) error {
		if directory == s.operationStore.directory {
			var receipt creationReceipt
			if readCreationJSON(s.creationPath(slug), &receipt) == nil {
				if !injected.Swap(true) {
					return lost
				}
				if receipt.State == "ready" {
					return errors.New("fixture stops at ready before compaction")
				}
			}
		}
		return syncPreparationDirectory(directory)
	}
	if err := s.mutatePreparation(t.Context(), record.RequestID, 1, s.reservePreparationLocked); !errors.Is(err, lost) {
		t.Fatalf("lost handoff state fault was not reached: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if data, err := os.ReadFile(started); err == nil && string(data) == slug {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("original scheduled initializer did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	retained, err := readPreparation(s.preparationPath(record.RequestID, false), record.Workspace)
	if err != nil || retained.State != "running" || retained.Phase != "reserving" || retained.Handoff == nil {
		t.Fatalf("original handoff was not retained across the lost save: %+v %v", retained, err)
	}
	var receipt creationReceipt
	if err := readCreationJSON(s.creationPath(slug), &receipt); err != nil || !preparationReceiptMatches(retained, receipt) || !receipt.Validated {
		t.Fatalf("scheduled initializer did not use the exact persisted Handoff: %+v %v", receipt, err)
	}
	writeCreationProof(t, s, receipt)
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.operationWG.Wait()
	if err := readCreationJSON(s.creationPath(slug), &receipt); err != nil || receipt.State != "ready" {
		t.Fatalf("original initializer did not reach ready: %+v %v", receipt, err)
	}
	// The predecessor's confirmed file deletion could leave this observed
	// tombstone despite the original Handoff still reserving the UUID.
	backend := &uploads.Backend{Store: s.uploadStore, ScopeID: record.Snapshot.Input.UploadScope,
		CheckIdle: func(context.Context, []uploads.Scope) error { return nil }}
	if err := backend.Delete(t.Context(), record.Snapshot.Input.Attachments[0], true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("predecessor deletion did not remove the observed file: %v", err)
	}
	checkPreparation := unchangedCreationWriterFile(t, s.preparationPath(record.RequestID, false))
	s.Close()
	checkPreparation()
	cold, err := New(s.config)
	if err != nil {
		t.Fatalf("cold open rejected the proved original Handoff after lost state save: %v", err)
	}
	cold.Close()
	checkPreparation()
}

func TestCreationWriterColdKeepsUncompactedReadyPreparationWithDamagedFile(t *testing.T) {
	for _, fault := range []string{"missing", "changed-size"} {
		t.Run(fault, func(t *testing.T) {
			s, _ := newCreationWriterFixture(t)
			record, receipt, path := savedWriterPreparation(t, s, "ready")
			other := creationReceipt{Schema: 1, Workspace: receipt.Workspace, ReceiptID: strings.Repeat("b", 64),
				DeletionHistorySHA256: planDigest(""), Request: creationRequest{Kind: "new", Slug: "unrelated", Goal: "ordinary text"},
				State: "paused", Attempt: 1}
			writeCreationWriterJSON(t, s.creationPath(other.Request.Slug), other)
			s.Close()
			damageWriterPayload(t, path, fault)
			checkPreparation := unchangedCreationWriterFile(t, s.preparationPath(record.RequestID, false))
			checkReceipt := unchangedCreationWriterFile(t, s.creationPath(record.Slug))
			checkCatalog := unchangedCreationWriterFile(t, filepath.Join(s.uploadStore.Directory, "catalog.json"))
			reopened, err := New(s.config)
			if err != nil {
				t.Fatalf("uncompacted ready claim prevented cold open: %v", err)
			}
			defer reopened.Close()
			for route, wanted := range map[string]string{
				"/api/session-creations/" + record.RequestID:        receipt.ReceiptID,
				"/api/sessions/" + record.Slug + "/creation":        receipt.ReceiptID,
				"/api/sessions/" + other.Request.Slug + "/creation": other.ReceiptID,
			} {
				response := httptest.NewRecorder()
				reopened.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), wanted) {
					t.Errorf("passive status %q: %d %s", route, response.Code, response.Body.String())
				}
			}
			if err := reopened.collectUploads(t.Context()); err == nil {
				t.Error("collection accepted unavailable prepared payload")
			}
			input := record.Snapshot.Input
			deleteRequest := httptest.NewRequest(http.MethodDelete, "/uploads/d-"+input.UploadScope+"/"+input.Attachments[0], nil)
			deleteRequest.Header.Set("Origin", reopened.config.BaseURL)
			deleted := httptest.NewRecorder()
			reopened.Handler().ServeHTTP(deleted, deleteRequest)
			if deleted.Code < 400 {
				t.Errorf("unsafe DELETE acknowledged: %d %s", deleted.Code, deleted.Body.String())
			}
			body := fmt.Sprintf(`{"receiptId":%q,"attempt":1}`, record.ReceiptID)
			if response := postCreation(t, reopened, "/api/sessions/"+record.Slug+"/creation/retry", body, "application/json"); response.Code < 400 {
				t.Errorf("ready receipt retry acknowledged lost files: %d %s", response.Code, response.Body.String())
			}
			if response := postPreparation(t, reopened, record.RequestID, input.RawPrompt, "", url.Values{
				"uploadScope": {input.UploadScope}, "attachmentIds": input.Attachments,
			}); response.Code < 400 {
				t.Errorf("ready uncompact replay acknowledged lost files: %d %s", response.Code, response.Body.String())
			}
			reopened.operationMu.Lock()
			err = reopened.retireCreation(receipt)
			reopened.operationMu.Unlock()
			if err == nil {
				t.Error("retirement removed a receipt with unavailable prepared payload")
			}
			checkPreparation()
			checkReceipt()
			checkCatalog()
		})
	}
}

func TestCreationWriterSavedPreparationRequiresCurrentFiles(t *testing.T) {
	for _, state := range []string{"paused", "handed_off"} {
		for _, fault := range []string{"missing", "changed-size"} {
			t.Run(state+"/"+fault, func(t *testing.T) {
				owner, fixture := newCreationWriterFixture(t)
				effects := filepath.Join(t.TempDir(), "starts")
				if err := os.WriteFile(fixture.DevSession, []byte(fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = start ]; then printf '%%s\\n' \"$2\" >> '%s'; fi\nexit 1\n", effects)), 0700); err != nil {
					t.Fatal(err)
				}
				owner.config.DevSession = fixture.DevSession
				owner.config.Codex = &creationWriterModelCatalog{}
				var names atomic.Int32
				owner.config.SessionNamer = func(context.Context, string, string) (string, error) {
					names.Add(1)
					return "unexpected-name", nil
				}
				record, _, file := savedWriterPreparation(t, owner, state)
				observer := reopenManagedNewServer(t, owner.config)
				input := record.Snapshot.Input
				replay := func(s *Server) *httptest.ResponseRecorder {
					return postPreparation(t, s, record.RequestID, input.RawPrompt, "", url.Values{
						"uploadScope": {input.UploadScope}, "attachmentIds": input.Attachments,
					})
				}
				for i, s := range []*Server{owner, observer} {
					if response := replay(s); response.Code != http.StatusAccepted {
						t.Fatalf("intact exact replay %d: %d %s", i, response.Code, response.Body.String())
					}
				}
				damageWriterPayload(t, file, fault)
				checkPreparation := unchangedCreationWriterFile(t, owner.preparationPath(record.RequestID, false))
				checkCatalog := unchangedCreationWriterFile(t, filepath.Join(owner.uploadStore.Directory, "catalog.json"))
				for i, s := range []*Server{owner, observer} {
					if response := replay(s); response.Code < 400 {
						t.Errorf("damaged exact replay %d: %d %s", i, response.Code, response.Body.String())
					}
					progress := httptest.NewRequest(http.MethodGet, "/api/session-creations/"+record.RequestID, nil)
					progress.Header.Set("X-Workspace-Preparation-Receipt", record.ReceiptID)
					response := httptest.NewRecorder()
					s.Handler().ServeHTTP(response, progress)
					if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), record.ReceiptID) {
						t.Errorf("passive progress %d: %d %s", i, response.Code, response.Body.String())
					}
				}
				actions := []string{"name", "retry"}
				if fault == "missing" {
					actions = []string{"retry", "name"}
				}
				for _, action := range actions {
					body := fmt.Sprintf(`{"receiptId":%q,"attempt":1,"name":"replacement"}`, record.ReceiptID)
					if action == "retry" {
						body = fmt.Sprintf(`{"receiptId":%q,"attempt":1}`, record.ReceiptID)
					}
					response := postCreation(t, owner, "/api/session-creations/"+record.RequestID+"/"+action, body, "application/json")
					if response.Code < 400 {
						t.Errorf("damaged saved %s: %d %s", action, response.Code, response.Body.String())
					}
					owner.operationWG.Wait()
				}
				if _, err := owner.uploadStore.ClaimPreparation(t.Context(), record.RequestID, input.UploadScope, input.RawPrompt, input.Attachments); err == nil {
					t.Error("saved claim replay missed unavailable payload")
				}
				if state == "handed_off" {
					owner.operationMu.Lock()
					_, err := owner.withCreationDestination(record.Slug, func() (creationReceipt, error) {
						return creationReceipt{}, owner.handoffPreparationLocked(&record, record.Slug)
					})
					owner.operationMu.Unlock()
					var payload *uploads.InitialUploadPayloadError
					if !errors.As(err, &payload) {
						t.Errorf("existing receipt bypassed handoff payload proof: %v", err)
					}
				}
				if names.Load() != 0 {
					t.Errorf("damaged preparation called naming %d times", names.Load())
				}
				if data, err := os.ReadFile(effects); !os.IsNotExist(err) {
					t.Errorf("damaged preparation reached CLI: %q, %v", data, err)
				}
				checkPreparation()
				checkCatalog()
			})
		}
	}
}

func TestCreationWriterPreparationChecksFilesAfterNamingWait(t *testing.T) {
	s, _ := newCreationWriterFixture(t)
	scope, files := creationWriterUploads(t, s, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	s.config.SessionNamer = func(ctx context.Context, _, _ string) (string, error) {
		close(entered)
		select {
		case <-release:
			return "file-changed-during-naming", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	id := preparationTestID(119)
	response := postPreparation(t, s, id, "accepted original", "", url.Values{
		"uploadScope": {scope}, "attachmentIds": files,
	})
	if response.Code != http.StatusAccepted {
		t.Fatalf("intact preparation: %d %s", response.Code, response.Body.String())
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("intact preparation never reached naming")
	}
	checkPreparation := unchangedCreationWriterFile(t, s.preparationPath(id, false))
	damageWriterPayload(t, filepath.Join(s.uploadStore.Directory, "files", files[0], "file.txt"), "missing")
	release <- struct{}{}
	s.operationWG.Wait()
	checkPreparation()
	if _, err := os.Lstat(s.creationPath("2026-10-03-file-changed-during-naming")); !os.IsNotExist(err) {
		t.Fatalf("stale naming result reached destination publication: %v", err)
	}
}

func TestCreationWriterRejectsCopiedWireOnStrippedPreparationReplay(t *testing.T) {
	s, _ := newCreationWriterFixture(t)
	scope, ids := creationWriterUploads(t, s, 1)
	wire, err := s.prepareCreationAttachments(t.Context(), scope, "original files", ids)
	if err != nil {
		t.Fatal(err)
	}
	record := fixturePreparation(t, s, 118, "terminal")
	record.Snapshot.Input.RawPrompt = wire
	record.InputDigest = inputPreparationDigest(record.Snapshot.Input)
	record.Snapshot, record.SnapshotDigest = nil, ""
	record.Slug, record.Epoch = "2026-10-03-old-copy", planDigest("")
	record.Terminal, record.Phase = "conflict", "initializing"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	if response := postPreparation(t, s, record.RequestID, wire, "", nil); response.Code < 400 {
		t.Fatalf("stripped mapping acknowledged copied wire: %d %s", response.Code, response.Body.String())
	}
}
