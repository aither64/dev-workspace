package web

import (
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	mo "github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"strings"
	"testing"
	"time"
)

func TestManagedMonitorCI(t *testing.T) {
	s := new(Server)
	source := ciTestClaim("").Source
	m := mo.Managed{Request: mo.StartRequest{ID: directHTTPBrowserID, Source: source}, Created: time.Now()}
	for _, status := range []string{"queued", "completed"} {
		conclusion := ""
		if status == "completed" {
			conclusion = "failure"
		}
		s.config.GH = ciTestExecutable(t, "printf '%s' '"+string(ciTestResponse(source, status, conclusion))+"'")
		if err := s.pollManagedMonitor(t.Context(), &m, time.Now()); err != nil {
			t.Fatal(err)
		}
		if status == "queued" && (m.Result != nil || time.Until(m.Next) < 14*time.Second) {
			t.Fatal(m)
		}
	}
	if m.Result == nil || m.Result.Outcome != "failed" || m.Result.Conclusion != "failure" {
		t.Fatal(m)
	}
}
func TestManagedMonitorIntake(t *testing.T) {
	for _, turn := range []string{"", strings.Repeat("a", 32)} {
		t.Run("turn-"+turn, func(t *testing.T) {
			f := newDurableFullComposerFixture(t)
			s := f.server
			ctx := t.Context()
			f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })
			installDurableFullComposerPeer(t, f, turn, true, []string{"observe", "control", "receipts", "steer", "queue", "queue_read"}, (*initialInputWirePeer).closed)
			ref := f.audience.handle.Conversation
			m := mo.Managed{Request: mo.StartRequest{ID: directHTTPBrowserID, Source: ciTestClaim("").Source}, Recipient: ref}
			if err := m.Complete(mo.ReportRequest{Slot: "terminal", Outcome: "passed", Conclusion: "success"}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if turn != "" {
				for _, tc := range []struct {
					attempt                 int
					composer, steer, writer bool
				}{{1, true, true, true}, {0, true, false, true}, {0, false, true, true}, {0, true, true, false}} {
					m.Attempt = tc.attempt
					s.config.SnajpagentNew.DurableSendComposer = tc.composer
					s.config.SnajpagentNew.PairedWriter.AllowsFreshDurableComposer = tc.writer
					features := []string{"observe", "control", "receipts"}
					if tc.steer {
						features = append(features, "steer")
					}
					installDurableFullComposerPeer(t, f, turn, true, features, (*initialInputWirePeer).closed)
					if err := s.notifyManagedMonitor(ctx, &m, func(*mo.Managed) error { t.Fatal("unusable steer admitted", tc); return nil }); err != nil {
						t.Fatal(err)
					}
					if err := <-f.done; err != nil {
						t.Fatal(err)
					}
				}
				s.config.SnajpagentNew.DurableSendComposer = true
				s.config.SnajpagentNew.PairedWriter.AllowsFreshDurableComposer = true
				installDurableFullComposerPeer(t, f, turn, true, []string{"observe", "control", "receipts", "steer"}, (*initialInputWirePeer).closed)
			}
			connections := f.connects.Load()
			original := m
			for range 2 {
				m = original
				if err := s.notifyManagedMonitor(ctx, &m, func(m *mo.Managed) error { m.Notification = "submitting"; return nil }); err != nil || m.Notification != "submitting" {
					t.Fatal(err, m.Notification)
				}
			}
			if f.connects.Load() != connections+1 || f.pins.Load() != 0 {
				t.Fatal("replay contacted native owner or loaded history")
			}
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: "lead", Conversation: ref.Incarnation, ID: m.MessageID()}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.LoadIntake(ctx, key)
				if err != nil {
					return err
				}
				if row.Request.TurnID != turn || (row.Request.Mode == inputdelivery.ManagedIntakeSend) != (turn == "") {
					t.Fatal(row)
				}
				if _, ok := parseMonitorTranscript(row.Request.Message); !ok {
					t.Fatal("unrecognized result envelope")
				}
				if turn != "" {
					if err := <-f.done; err != nil {
						return err
					}
					lead, err := s.openProtectedHistoryLead(ctx, f.audience.receipt)
					if err != nil {
						return err
					}
					defer lead.release()
					unlock, err := lead.lockDeliveryDestination(ctx, s, ref)
					if err != nil {
						return err
					}
					defer unlock()
					installDurableFullComposerPeer(t, f, "", true, []string{"observe", "receipts", "control", "steer"}, (*initialInputWirePeer).closed)
					if err := s.advanceSnajpagentDurableSend(ctx, lead, store, row); err != nil {
						return err
					}
					if err := <-f.done; err != nil {
						return err
					}
					row, err = store.LoadIntake(ctx, key)
					if err != nil {
						return err
					}
					if busy, err := store.HasRecipientIntakeWork(ctx, key); err != nil || busy || row.State != inputdelivery.ManagedIntakeNotSent {
						t.Fatal("steer head did not clear", err, row.State)
					}
					if err := reconcileMonitorDelivery(&m, row.Request.Message, row); err != nil || m.Notification != "pending" || m.MessageID() == key.ID {
						t.Fatal(err, m)
					}
					return nil
				}
				row.State = inputdelivery.ManagedIntakeSent
				if err := reconcileMonitorDelivery(&m, row.Request.Message, row); err != nil || m.Notification != "accepted" {
					t.Fatal(err, m)
				}
				return nil
			})
			if turn != "" {
				installDurableFullComposerPeer(t, f, "", true, []string{"observe", "control", "receipts"}, (*initialInputWirePeer).closed)
				if err := s.notifyManagedMonitor(ctx, &m, func(m *mo.Managed) error { m.Notification = "submitting"; return nil }); err != nil || m.Notification != "submitting" {
					t.Fatal(err, m)
				}
				key.ID = m.MessageID()
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					row, err := store.LoadIntake(ctx, key)
					if err != nil || row.Request.Mode != inputdelivery.ManagedIntakeSend || row.Request.TurnID != "" {
						t.Fatal(err, row.State)
					}
					return nil
				})
			}
		})
	}
}

func TestManagedMonitorCIErrors(t *testing.T) {
	s := new(Server)
	source := ciTestClaim("").Source
	m := mo.Managed{Request: mo.StartRequest{ID: directHTTPBrowserID, Source: source}, Created: time.Now()}
	s.config.GH = ciTestExecutable(t, "echo private-error >&2; exit 1")
	for range 3 {
		if err := s.pollManagedMonitor(t.Context(), &m, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if m.CIFailures != 3 || m.CIError == "" || strings.Contains(m.CIError, "private-error") || m.Result != nil || m.Next.IsZero() {
		t.Fatal(m)
	}
	other := source
	other.RunAttempt++
	s.config.GH = ciTestExecutable(t, "printf '%s' '"+string(ciTestResponse(other, "completed", "success"))+"'")
	if err := s.pollManagedMonitor(t.Context(), &m, time.Now()); err != nil || m.Result == nil || m.Result.Outcome != "incomplete" || !m.Next.IsZero() {
		t.Fatal(m, err)
	}
}
