package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func prepareSixArchivedConversationLocks(t *testing.T) (SnajpagentReceiptScope, session.BackendBinding, *teamruntime.Store, []string) {
	t.Helper()
	f := newArchiveFixture(t)
	scope, original := f.audience.receipt, f.lead.Binding
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	release, err := teams.LockOperation(ctx, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	admit := func(ctx context.Context, _ agentbackend.SessionRef, _ string) error { return ctx.Err() }
	prove := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
	current := teamruntime.NewSnajpagentRoster(original)
	keys := []string{current.SessionIncarnation + "/" + current.LeadIncarnation}
	for i := range 5 {
		address := fmt.Sprintf("implementer%d", i)
		member := teamruntime.SnajpagentRosterMember{
			Selection: teamruntime.MemberSpec{Role: "implementer", Address: address, Model: "fixed-model", Effort: "low",
				Behavior: "implementer", Access: "workspace_write"},
			Index: uint64(i), AddID: fmt.Sprintf("12345678-1234-4234-8234-%012d", i+1),
			Incarnation: planDigest(address), AddedAt: time.Now().UTC(),
			PriorRosterRevision: current.Revision, PriorBindingRevision: current.Revision + 3,
			GrantDigest: planDigest("archive add"), CatalogDigest: planDigest("archive catalog"), ToolPolicyDigest: planDigest("archive member tool"),
			ConfigDigest: planDigest("archive member config"), PackageRoot: f.server.config.PackageRoot, ExecutionAccess: "full_access",
		}
		add := current
		add.Revision++
		add.Members = append(append([]teamruntime.SnajpagentRosterMember(nil), current.Members...), member)
		var previous *teamruntime.SnajpagentRoster
		if i != 0 {
			previous = &current
		}
		if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, previous, add, admit, prove); err != nil {
			t.Fatal("add:", err)
		}
		ready := add
		ready.Revision++
		member.Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: ready.Revision, BindingRevision: ready.Revision + 3,
			MessageID: member.AddID, InputID: planDigest("input " + address)[:32], SessionID: planDigest("session " + address)[:32],
			InstanceID: planDigest("instance " + address)[:32]}
		ready.Members = append([]teamruntime.SnajpagentRosterMember(nil), add.Members...)
		ready.Members[i] = member
		if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, &add, ready, admit, prove); err != nil {
			t.Fatal("ready:", err)
		}
		current = ready
		keys = append(keys, current.SessionIncarnation+"/"+member.Incarnation)
	}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil || !SnajpagentSixWriterBinding(binding) || current.VerifyBinding(original, binding) != nil {
		t.Fatalf("retained six-writer binding: %v", err)
	}
	return scope, binding, teams, keys
}

func TestArchivedSixWriterConversationReadOverlap(t *testing.T) {
	scope, binding, teams, keys := prepareSixArchivedConversationLocks(t)
	ctx := t.Context()
	open := func(ctx context.Context, coldRead bool) (func(), error) {
		_, release, err := openSnajpagentArchiveTeamRead(ctx, scope, binding, coldRead)
		return release, err
	}
	t.Run("two lead proofs and member continuity", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			// Landing has already released its cohort. Browser mount and the
			// explicit lead request can now overlap the explicit member.
			lead, err := open(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer lead()
			mountedCtx, stopMounted := snajpagentTeamThreadContext(ctx, true, binding)
			defer stopMounted()
			mounted, err := open(mountedCtx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer mounted()
			memberCtx, cancel := snajpagentTeamThreadContext(ctx, true, binding)
			defer cancel()
			member, err := open(memberCtx, true)
			if err != nil {
				t.Fatal(err)
			}
			member()
			member, err = teams.LockConversationShared(memberCtx, scope.Slug, keys[1])
			if err != nil {
				t.Fatal(err)
			}
			defer member()

			for _, key := range keys {
				wait, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
				unlock, err := teams.LockConversation(wait, scope.Slug, key)
				cancel()
				if err == nil {
					unlock()
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("exclusive writer was not excluded: %v", err)
				}
			}
		})
	})

	t.Run("last reader releases a waiting destination", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			first, err := open(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			readerCtx, stopReader := snajpagentTeamThreadContext(ctx, true, binding)
			defer stopReader()
			second, err := open(readerCtx, true)
			if err != nil {
				first()
				t.Fatal(err)
			}
			first()
			wait, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
			unlock, err := open(wait, false)
			cancel()
			second()
			if err == nil {
				unlock()
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("writer did not wait for the remaining reader: %v", err)
			}
		})
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		ordinary, err := open(wait, false)
		if err != nil {
			t.Fatal("released cohort did not admit exclusive opener:", err)
		}
		ordinary()
	})

	t.Run("exclusive holder and canceled partial acquisition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			slices.Sort(keys)
			last, err := teams.LockConversation(ctx, scope.Slug, keys[len(keys)-1])
			if err != nil {
				t.Fatal(err)
			}
			defer last()
			wait, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				unlock, err := open(wait, true)
				if err == nil {
					unlock()
				}
				done <- err
			}()
			synctest.Wait()
			reader, err := teams.LockConversationShared(ctx, scope.Slug, keys[0])
			if err != nil {
				t.Fatal(err)
			}
			reader()
			writerCtx, stopWriter := context.WithTimeout(ctx, 25*time.Millisecond)
			writer, err := teams.LockConversation(writerCtx, scope.Slug, keys[0])
			stopWriter()
			if err == nil {
				writer()
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("partial cohort did not retain preceding destination: %v", err)
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("cohort reader crossed an exclusive holder: %v", err)
			}
			for _, key := range keys[:len(keys)-1] {
				writer, err := teams.LockConversation(ctx, scope.Slug, key)
				if err != nil {
					t.Fatal("canceled reader retained an earlier lock:", err)
				}
				writer()
			}
		})
	})
}
