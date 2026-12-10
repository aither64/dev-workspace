package web

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomaticGoalCreationPredecessorBodyAndChoiceIdentity(t *testing.T) {
	// This literal is the predecessor encoding, including order. Omission must
	// preserve its digest exactly; false is a distinct immutable new choice.
	old := `{"kind":"new","slug":"destination","goal":"request"}`
	var request creationRequest
	if err := json.Unmarshal([]byte(old), &request); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(request)
	if err != nil || string(data) != old {
		t.Fatal("predecessor body changed", string(data), err)
	}
	yes, no := true, false
	for _, choice := range []*bool{&yes, &no} {
		chosen := request
		chosen.AutomaticGoals = choice
		data, _ := json.Marshal(chosen)
		var retained creationRequest
		if err := json.Unmarshal(data, &retained); err != nil || !sameCreationRequest(chosen, retained) {
			t.Fatal("same-choice retry lost preference", string(data), err)
		}
		if sameCreationRequest(request, retained) {
			t.Fatal("new choice retroactively matched absent predecessor")
		}
		retained.AutomaticGoals = new(bool)
		*retained.AutomaticGoals = !*choice
		if sameCreationRequest(chosen, retained) {
			t.Fatal("different retry choice accepted")
		}
	}
	input := preparationInput{RawPrompt: "request", Attachments: []string{}}
	before := inputPreparationDigest(input)
	encoded, _ := json.Marshal(input)
	if strings.Contains(string(encoded), "automaticGoals") {
		t.Fatal("absent predecessor acquired field")
	}
	input.AutomaticGoals = &no
	if inputPreparationDigest(input) == before {
		t.Fatal("explicit off not frozen in preparation digest")
	}
}
func TestAutomaticGoalForkPreparationFailureKeepsAcceptedChild(t *testing.T) {
	f := newAcceptedForkFixture(t, 0)
	f.config["failGoalPolicy"] = true
	f.writeConfig(t)
	accepted := f.accept(t)
	f.wait(t)
	failed := f.receipt(t)
	if failed.State != "failed" || !strings.Contains(failed.Error, "fixture goal policy ACK lost") {
		t.Fatal("missing post-acceptance fault", failed.State, failed.Error, string(f.events(t)))
	}
	if f.count(t, "native_fork") != 1 || f.count(t, "tmux_create") != 0 || f.count(t, "native_send") != 0 {
		t.Fatal("policy failure escaped before-input boundary", string(f.events(t)))
	}
	data, err := os.ReadFile(filepath.Join(f.server.config.Workspace, "work", accepted.Request.Slug, "portal.yml"))
	if err != nil || !strings.Contains(string(data), "thread-fork") {
		t.Fatal("accepted child identity lost", string(data), err)
	}
	f.config["failGoalPolicy"] = false
	f.writeConfig(t)
	f.retry(t, failed, http.StatusAccepted)
	f.wait(t)
	ready := f.assertReady(t, accepted)
	if f.count(t, "native_fork") != 1 || f.count(t, "native_goal_policy") != 2 || f.count(t, "native_send") != 0 {
		t.Fatal("retry created another child or input", string(f.events(t)))
	}
	f.assertReplay(t, ready)
}
