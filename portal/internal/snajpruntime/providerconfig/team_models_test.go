package providerconfig

import (
	"bytes"
	"strings"
	"testing"
)

func TestTeamModelsExpandOnlyLimits(t *testing.T) {
	config, original := selectableFixture()
	original.Fallback = &SubscriptionFallback{Daybreak: true, Model: Model{ID: "subscription-model", Effort: "high"}}
	profiles := `[
	{"provider":"approved-gateway","models":[{"id":"gateway-model","efforts":["low","high","xhigh"]},{"id":"new-model","efforts":["xhigh"]}]},
	{"provider":"openai","models":[{"id":"subscription-model","efforts":["high"]},{"id":"new-model","efforts":["high","xhigh"]}]}]`
	rows, err := ParseTeamModels([]byte(profiles))
	if err != nil {
		t.Fatal(err)
	}
	const irc = "\n[irc]\nroom_name = #team\nmodel_nick = peer\noperator_nick = operator_peer\n"
	for _, direct := range []bool{false, true} {
		if direct {
			original.Fallback = nil
			config.Primary = Selection{Profile: Subscription, Model: Model{ID: "subscription-model", Effort: "high"}}
			original.Initial = config.Primary
		}
		render := func(menu LaunchMenu) []byte {
			t.Helper()
			ini, err := prepareSelectable(config, menu, direct)
			if err != nil {
				t.Fatal(err)
			}
			return append(ini.INI, irc...)
		}
		ini := render(original)
		expanded, err := rows.Expand(ini)
		if err != nil || !bytes.Equal(expanded, render(*rows.Menu(&original))) || !bytes.Equal(ini, render(original)) {
			t.Fatalf("changed non-model settings: %v", err)
		}
		for _, provider := range []ProfileID{Gateway, Subscription} {
			if LaunchPermits(ini, provider, "new-model", "xhigh") || !LaunchPermits(expanded, provider, "new-model", "xhigh") {
				t.Fatal("wrong choices after update")
			}
		}
		if again, err := rows.Expand(expanded); err != nil || !bytes.Equal(again, expanded) {
			t.Fatalf("second resume changed settings: %v", err)
		}
		for _, changed := range []string{
			strings.Replace(profiles, "approved-gateway", "other", 1),
			strings.Replace(profiles, "low", "medium", 1),
			strings.Replace(profiles, "new-model", "bad]/model", 1),
			strings.Replace(profiles, "new-model", "gateway-model", 1),
			strings.Replace(profiles, "provider", "endpoint", 1),
		} {
			if other, err := ParseTeamModels([]byte(changed)); err == nil {
				if _, err := other.Expand(ini); err == nil {
					t.Fatal("accepted incompatible offer")
				}
			}
		}
	}
}
