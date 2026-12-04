package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const testID = "11111111-1111-4111-8111-111111111111"
const testAck = "22222222-2222-4222-8222-222222222222"

func fixture(t *testing.T) (Controller, Request) {
	t.Helper()
	root := t.TempDir()
	profile := filepath.Join(root, "profile")
	workspace := filepath.Join(root, "workspace")
	c := Controller{Store: Store{Root: root, Profile: profile}}
	o := Operation{Schema: Schema, OperationID: testID, Revision: 1, Phase: "pausing", Profile: profile, SourceProfileToken: "source", SourcePackage: "/source", CandidatePackage: "/candidate", PlansDigest: "plans", Services: []Service{{Workspace: workspace, Unit: "workspace-codex@test.service", Native: "/native", PID: 123, ProcessIdentity: "123:1", Socket: "/socket", SocketEpoch: "epoch"}}, Participants: []Participant{{Workspace: workspace, Slug: "session", Incarnation: "inode", Root: "root", Thread: "thread", Cwd: filepath.Join(workspace, "work/session"), SourceTurn: "turn", SocketEpoch: "epoch", NoticeID: testID, NoticeText: "maintenance", NoticeAction: "notice", NoticeDisposition: "accepted", ContinuationID: testAck, ContinuationDisposition: "pending"}}, Blockers: []string{}}
	if err := c.Store.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return c, Request{Schema: 1, Action: "status", OperationID: testID, ThreadID: "thread"}
}

func TestCancelBeforeAndAfterIrreversibleIntent(t *testing.T) {
	c, _ := fixture(t)
	if r, e := c.Cancel(context.Background(), testID); e != nil || r.Status != "cancelled" {
		t.Fatalf("%+v %v", r, e)
	}
	_, e := c.Store.Update(context.Background(), testID, 0, func(o *Operation) error {
		o.CancelRequested = false
		o.CutoverIntent = true
		o.Phase = "stopping-native"
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if r, e := c.Cancel(context.Background(), testID); e != nil || r.Status != "too-late" {
		t.Fatalf("%+v %v", r, e)
	}
}
func TestPrivateStatusDoesNotDiscloseNoticeInputs(t *testing.T) {
	c, _ := fixture(t)
	r, e := c.Status(testID)
	if e != nil {
		t.Fatal(e)
	}
	p := r.Operation.Participants[0]
	if p.NoticeText != "" || p.NoticeAction != "" {
		t.Fatal("status leaked private notice")
	}
	o, e := c.Store.Load(testID)
	if e != nil || o.Participants[0].NoticeText == "" {
		t.Fatal("status mutated journal")
	}
}
func TestStoreRejectsCorruptionAndStaleRevision(t *testing.T) {
	c, _ := fixture(t)
	o, _ := c.Store.Load(testID)
	if _, e := c.Store.Update(context.Background(), testID, o.Revision+1, func(*Operation) error { return nil }); e == nil {
		t.Fatal("stale update accepted")
	}
	if e := os.WriteFile(c.Store.Path(testID), []byte(`{"schema":1,"schema":1}`), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := c.Store.Load(testID); e == nil {
		t.Fatal("duplicate field accepted")
	}
}
func TestStoreSerializesConcurrentStopIntent(t *testing.T) {
	c, r := fixture(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := c.SuppressResume(context.Background(), r); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	o, _ := c.Store.Load(testID)
	if o.Participants[0].StopRevision != 8 {
		t.Fatal(o.Participants[0].StopRevision)
	}
}

func TestContinuationAdmissionLinearizesStop(t *testing.T) {
	for _, stopBefore := range []bool{true, false} {
		t.Run(map[bool]string{true: "before", false: "after"}[stopBefore], func(t *testing.T) {
			c, r := fixture(t)
			ctx := context.Background()
			_, e := c.Store.Update(ctx, testID, 0, func(o *Operation) error {
				o.Phase = "resuming"
				o.CancelRequested = true
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
			if stopBefore {
				if _, e = c.SuppressResume(ctx, r); e != nil {
					t.Fatal(e)
				}
			}
			result, e := c.AdmitContinuation(ctx, testID, "thread", "inode")
			if e != nil {
				t.Fatal(e)
			}
			if stopBefore && result.Status != "suppressed" || !stopBefore && result.Status != "admitted" {
				t.Fatal(result)
			}
			if !stopBefore {
				if _, e = c.SuppressResume(ctx, r); e != nil {
					t.Fatal(e)
				}
			}
			o, _ := c.Store.Load(testID)
			p := o.Participants[0]
			expected := "suppressed"
			if !stopBefore {
				expected = "submitting"
			}
			if p.ContinuationDisposition != expected {
				t.Fatal("Stop intent or admitted uncertainty lost")
			}
		})
	}
}

func TestMissingActivePointerFencesUntilExactCreateRetry(t *testing.T) {
	c, _ := fixture(t)
	o, e := c.Store.Load(testID)
	if e != nil {
		t.Fatal(e)
	}
	// Original immutable create identity is retained while ordinary status changes.
	original := o
	original.CreateDigest = ""
	if e = os.Remove(filepath.Join(c.Store.directory(), "active.json")); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Store.Active(); e == nil || errors.Is(e, os.ErrNotExist) {
		t.Fatal("orphan operation treated as absent")
	}
	if e = c.Store.Create(context.Background(), original); e != nil {
		t.Fatal(e)
	}
	if active, e := c.Store.Active(); e != nil || active.OperationID != testID {
		t.Fatalf("%+v %v", active, e)
	}
	changed := original
	changed.SourcePackage = "/other"
	if e = c.Store.Create(context.Background(), changed); e == nil {
		t.Fatal("create accepted changed source")
	}
}

func TestBoundParticipantPrivateProofAndCorrectedControl(t *testing.T) {
	c, _ := fixture(t)
	_, err := c.Store.Update(context.Background(), testID, 0, func(o *Operation) error {
		p := &o.Participants[0]
		p.Binding = &ParticipantBinding{Current: codexproviders.ResolvedBinding{Key: codexproviders.BindingKey{Workspace: p.Workspace, Slug: p.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: p.Root, Member: "lead", OriginalThreadID: p.Root}, ThreadID: p.Thread, Provider: "openai", Revision: 0, Socket: o.Services[0].Socket}, BindingRequired: true}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(c.Store.Path(testID))
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.Store.Load(testID)
	if err != nil || o.Participants[0].Binding == nil || o.Participants[0].Binding.Current.Revision != 0 {
		t.Fatal(o, err)
	}
	status, err := c.Status(testID)
	if err != nil || status.Operation.Participants[0].Binding == nil {
		t.Fatal(status, err)
	}
	if _, err := c.SuppressResume(context.Background(), Request{OperationID: testID, ThreadID: "thread"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Cancel(context.Background(), testID); err != nil {
		t.Fatal(err)
	}
	o, err = c.Store.Load(testID)
	if err != nil || o.Participants[0].StopRevision != 1 || !o.CancelRequested {
		t.Fatal(o, err)
	}
	for _, fault := range []string{"partial", "revision", "required", "key", "member", "target", "socket", "provider", "incarnation"} {
		t.Run(fault, func(t *testing.T) {
			var raw map[string]any
			if err := json.Unmarshal(original, &raw); err != nil {
				t.Fatal(err)
			}
			p := raw["participants"].([]any)[0].(map[string]any)
			b := p["binding"].(map[string]any)
			current := b["current"].(map[string]any)
			switch fault {
			case "partial":
				p["binding"] = map[string]any{}
			case "revision":
				delete(current, "revision")
			case "required":
				delete(b, "bindingRequired")
			case "key":
				delete(current, "key")
			case "member":
				current["key"].(map[string]any)["member"] = "implementer0"
			case "target":
				current["threadId"] = "later"
			case "socket":
				current["socket"] = "/other"
			case "provider":
				current["provider"] = ""
			case "incarnation":
				current["key"].(map[string]any)["incarnation"] = ""
			}
			data, _ := json.Marshal(raw)
			if err := os.WriteFile(c.Store.Path(testID), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Store.Load(testID); err == nil {
				t.Fatal("malformed binding accepted")
			}
		})
	}
	// The predecessor's Participant fields are exactly the same except Binding.
	// Its strict decoder must refuse the new field despite the retained schema2.
	oldFields := []reflect.StructField{}
	typ := reflect.TypeOf(Participant{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Name != "Binding" {
			oldFields = append(oldFields, field)
		}
	}
	var raw map[string]json.RawMessage
	json.Unmarshal(original, &raw)
	var actors []json.RawMessage
	json.Unmarshal(raw["participants"], &actors)
	decoder := json.NewDecoder(bytes.NewReader(actors[0]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(reflect.New(reflect.StructOf(oldFields)).Interface()); err == nil || !strings.Contains(err.Error(), "binding") {
		t.Fatal("old strict reader did not reject", err)
	}
	if err := os.WriteFile(c.Store.Path(testID), original, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBoundParticipantStopMatchesFrozenOriginAndCurrent(t *testing.T) {
	for _, target := range []string{"root", "thread", "same"} {
		for _, admission := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/admission=%t", target, admission), func(t *testing.T) {
				c, _ := fixture(t)
				_, err := c.Store.Update(context.Background(), testID, 0, func(o *Operation) error {
					p := &o.Participants[0]
					if target == "same" {
						p.Root, p.Thread = "same", "same"
					}
					p.Binding = &ParticipantBinding{Current: codexproviders.ResolvedBinding{Key: codexproviders.BindingKey{Workspace: p.Workspace, Slug: p.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: p.Root, Member: "lead", OriginalThreadID: p.Root}, ThreadID: p.Thread, Provider: "openai", Socket: o.Services[0].Socket}, BindingRequired: true}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				before, _ := c.Store.Load(testID)
				if admission {
					err = SuppressActive(context.Background(), c.Store.Root, c.Store.Profile, before.Services[0].Workspace, target)
				} else {
					_, err = c.SuppressResume(context.Background(), Request{OperationID: testID, ThreadID: target})
				}
				after, loadErr := c.Store.Load(testID)
				if err != nil || loadErr != nil || after.Participants[0].StopRevision != 1 || after.Participants[0].ContinuationDisposition != "suppressed" || after.Participants[0].Thread != before.Participants[0].Thread || !reflect.DeepEqual(after.Participants[0].Binding, before.Participants[0].Binding) {
					t.Fatal(after, err, loadErr)
				}
			})
		}
	}
	for _, admission := range []bool{false, true} {
		c, _ := fixture(t)
		_, err := c.Store.Update(context.Background(), testID, 0, func(o *Operation) error {
			p := &o.Participants[0]
			p.Binding = &ParticipantBinding{Current: codexproviders.ResolvedBinding{Key: codexproviders.BindingKey{Workspace: p.Workspace, Slug: p.Slug, Incarnation: strings.Repeat("a", 64), RootThreadID: p.Root, Member: "lead", OriginalThreadID: p.Root}, ThreadID: p.Thread, Provider: "openai", Socket: o.Services[0].Socket}, BindingRequired: true}
			second := *p
			second.Binding = nil
			second.Root = "other"
			second.Thread = p.Root
			second.NoticeID = testAck
			second.ContinuationID = testID
			o.Participants = append(o.Participants, second)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(c.Store.Path(testID))
		if admission {
			err = SuppressActive(context.Background(), c.Store.Root, c.Store.Profile, filepath.Join(c.Store.Root, "workspace"), "root")
		} else {
			_, err = c.SuppressResume(context.Background(), Request{OperationID: testID, ThreadID: "root"})
		}
		after, _ := os.ReadFile(c.Store.Path(testID))
		if err == nil || !bytes.Equal(before, after) {
			t.Fatal("ambiguous Stop changed operation", err)
		}
	}
}
