package teamruntime

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aither64/codex-web/codex"
)

type unstartedAssignmentClient struct {
	*testClient
	specialized []string
}

func (c *unstartedAssignmentClient) SendMemberAssignmentWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	c.specialized = append(c.specialized, thread)
	return c.testClient.SendWithOptions(ctx, thread, text, id, action, options)
}

func TestUnstartedAssignmentOnlyMarksStableLockedMember(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		store, err := NewStore(t.TempDir(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		client := &unstartedAssignmentClient{testClient: &testClient{}}
		service := Service{Store: store, Client: client, Workspace: store.workspace}
		member, err := service.Add(context.Background(), "one", "root-one", filepath.Join(store.workspace, "work", "one"), nil, "implementer", "gpt-6-sol", "high")
		if err != nil {
			t.Fatal(err)
		}
		if replacement {
			if _, err := store.Update(context.Background(), "one", "root-one", false, func(r *Roster) error { r.Members[0].RetireIntent = "replace"; return nil }); err != nil {
				t.Fatal(err)
			}
			client.threads = nil
		}
		id := "00000000-0000-4000-8000-000000000099"
		if _, err := service.Assign(context.Background(), "one", "root-one", "lead", member.Address, "original assignment", "", "", id); err != nil {
			t.Fatal(err)
		}
		expected := 1
		if replacement {
			expected = 0
		}
		if len(client.specialized) != expected || len(client.sends) != 1 || len(client.messageIDs) != 1 || client.messageIDs[0] != id {
			t.Fatal("wrong exclusive-recipient marker or changed input", replacement, client.specialized, client.sends, client.messageIDs)
		}
		if _, err := service.Assign(context.Background(), "one", "root-one", member.Address, "lead", "report", "", "", "00000000-0000-4000-8000-000000000100"); err != nil {
			t.Fatal(err)
		}
		if len(client.specialized) != expected {
			t.Fatal("lead got member marker", client.specialized)
		}
	}
}
