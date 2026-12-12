package sessionview

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

func managedNewStateMessage(suffix string) message {
	return managedNewStateMessageWithPrimary("fixture", "none", "low", suffix)
}

func managedNewStateMessageWithPrimary(provider, model, effort, suffix string) message {
	base := `{"seq":0,"end":0,"schema":4,"sha256":"` + strings.Repeat("0", 64) +
		fmt.Sprintf(`","active":false,"provider":%q,"model":%q,"effort":%q,"service_tier":""`, provider, model, effort)
	return message{"type": json.RawMessage(`"state"`), "state": json.RawMessage(base + suffix + "}")}
}

func protectedDirectStateMessage(seq uint64, active bool, provider, revision, suffix string) message {
	end, digest := uint64(1500), strings.Repeat("a", 64)
	if seq == 0 {
		end, digest = 0, strings.Repeat("0", 64)
	}
	base := fmt.Sprintf(`{"seq":%d,"end":%d,"schema":4,"sha256":%q,"active":%t,`+
		`"provider":%q,"model":"model","effort":"high","service_tier":"",`+
		`"settings_revision":%q`, seq, end, digest, active, provider, revision)
	return message{"type": json.RawMessage(`"state"`), "state": json.RawMessage(base + suffix + "}")}
}

func TestProtectedDirectRevisionIsStrictAndObservationScoped(t *testing.T) {
	revisionA, revisionB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	selectable := `,"managed_new_select_v1":1`
	offer := `,"protected_direct_revision":` + fmt.Sprintf("%q", revisionA)
	first, err := decodeState(protectedDirectStateMessage(11, false, "fixture", revisionA,
		selectable+offer), stateObservation{}, Identity{}, true)
	if err != nil || first.ProtectedDirectRevision != revisionA || !first.ManagedNewSelectV1 {
		t.Fatalf("protected direct offer = %+v, %v", first.State, err)
	}
	withdrawn, err := decodeState(protectedDirectStateMessage(11, false, "fixture", revisionA,
		selectable), first, Identity{}, true)
	if err != nil || withdrawn.ProtectedDirectRevision != "" || withdrawn.SettingsRevision != revisionA {
		t.Fatalf("same-boundary withdrawal = %+v, %v", withdrawn.State, err)
	}
	replaced, err := decodeState(protectedDirectStateMessage(11, false, "replacement", revisionB,
		selectable+`,"protected_direct_revision":"`+revisionB+`"`), first, Identity{}, true)
	if err != nil || replaced.ProtectedDirectRevision != revisionB || replaced.Provider != "replacement" {
		t.Fatalf("same-boundary replacement = %+v, %v", replaced.State, err)
	}

	for _, test := range []struct {
		name     string
		seq      uint64
		active   bool
		revision string
		suffix   string
	}{
		{name: "null", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":null`},
		{name: "empty", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":""`},
		{name: "integer", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":1`},
		{name: "boolean", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":true`},
		{name: "uppercase", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":"` + strings.Repeat("A", 64) + `"`},
		{name: "short", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":"abc"`},
		{name: "mismatch", seq: 11, revision: revisionA, suffix: selectable + `,"protected_direct_revision":"` + revisionB + `"`},
		{name: "active", seq: 11, active: true, revision: revisionA, suffix: selectable + offer},
		{name: "zero boundary", revision: revisionA, suffix: selectable + offer},
		{name: "ordinary owner", seq: 11, revision: revisionA, suffix: offer},
		{name: "duplicate", seq: 11, revision: revisionA, suffix: selectable + offer + offer},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeState(protectedDirectStateMessage(test.seq, test.active, "fixture",
				test.revision, test.suffix), stateObservation{}, Identity{}, true); !errors.Is(err, ErrProtocol) {
				t.Fatalf("invalid protected direct offer returned %v", err)
			}
		})
	}
}

func TestManagedNewPolicyIsExactExclusiveAndImmutable(t *testing.T) {
	const revision = `,"settings_revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	state := func(suffix string, previous stateObservation, selectPrimary bool) (stateObservation, error) {
		return decodeState(managedNewStateMessage(suffix), previous, Identity{}, selectPrimary)
	}
	for _, test := range []struct {
		name          string
		suffix        string
		selectPrimary bool
		off           bool
		selectMode    bool
		valid         bool
	}{
		{name: "ordinary absent", valid: true},
		{name: "ordinary select capable", suffix: revision, selectPrimary: true, valid: true},
		{name: "off integer", suffix: `,"managed_new_off_v1":1`, off: true, valid: true},
		{name: "select integer", suffix: revision + `,"managed_new_select_v1":1`, selectPrimary: true, selectMode: true, valid: true},
		{name: "select without capability", suffix: `,"managed_new_select_v1":1`},
		{name: "select without revision", suffix: `,"managed_new_select_v1":1`, selectPrimary: true},
		{name: "both", suffix: revision + `,"managed_new_off_v1":1,"managed_new_select_v1":1`, selectPrimary: true},
		{name: "off zero", suffix: `,"managed_new_off_v1":0`},
		{name: "off string", suffix: `,"managed_new_off_v1":"1"`},
		{name: "off bool", suffix: `,"managed_new_off_v1":true`},
		{name: "off null", suffix: `,"managed_new_off_v1":null`},
		{name: "off decimal", suffix: `,"managed_new_off_v1":1.0`},
		{name: "off duplicate", suffix: `,"managed_new_off_v1":1,"managed_new_off_v1":1`},
		{name: "select zero", suffix: revision + `,"managed_new_select_v1":0`, selectPrimary: true},
		{name: "select string", suffix: revision + `,"managed_new_select_v1":"1"`, selectPrimary: true},
		{name: "select bool", suffix: revision + `,"managed_new_select_v1":true`, selectPrimary: true},
		{name: "select null", suffix: revision + `,"managed_new_select_v1":null`, selectPrimary: true},
		{name: "select decimal", suffix: revision + `,"managed_new_select_v1":1.0`, selectPrimary: true},
		{name: "select duplicate", suffix: revision + `,"managed_new_select_v1":1,"managed_new_select_v1":1`, selectPrimary: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := state(test.suffix, stateObservation{}, test.selectPrimary)
			if test.valid {
				if err != nil || got.ManagedNewOffV1 != test.off || got.ManagedNewSelectV1 != test.selectMode {
					t.Fatalf("managed policy = off:%t select:%t, %v",
						got.ManagedNewOffV1, got.ManagedNewSelectV1, err)
				}
				if _, err := state(test.suffix, got, test.selectPrimary); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrProtocol) {
				t.Fatalf("invalid managed policy returned %v", err)
			}
		})
	}
	for _, test := range []struct {
		name          string
		first         string
		next          string
		selectPrimary bool
	}{
		{name: "off disappears", first: `,"managed_new_off_v1":1`},
		{name: "off becomes select", first: revision + `,"managed_new_off_v1":1`, next: revision + `,"managed_new_select_v1":1`, selectPrimary: true},
		{name: "select disappears", first: revision + `,"managed_new_select_v1":1`, next: revision, selectPrimary: true},
		{name: "ordinary becomes select", first: revision, next: revision + `,"managed_new_select_v1":1`, selectPrimary: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, err := state(test.first, stateObservation{}, test.selectPrimary)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := state(test.next, first, test.selectPrimary); !errors.Is(err, ErrProtocol) {
				t.Fatalf("changed managed policy returned %v", err)
			}
		})
	}
	for _, field := range []string{"provider", "model", "effort"} {
		t.Run("select requires "+field, func(t *testing.T) {
			provider, model, effort := "fixture", "none", "low"
			switch field {
			case "provider":
				provider = ""
			case "model":
				model = ""
			case "effort":
				effort = ""
			}
			reply := managedNewStateMessageWithPrimary(provider, model, effort, revision+`,"managed_new_select_v1":1`)
			if _, err := decodeState(reply, stateObservation{}, Identity{}, true); !errors.Is(err, ErrProtocol) {
				t.Fatalf("incomplete select tuple returned %v", err)
			}
		})
	}
}

func TestManagedAuthDirectoryRejectsInvalidShape(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"null", `null`},
		{"array", `[]`},
		{"string", `"0:1"`},
		{"empty", `{}`},
		{"missing device", `{"ino":"1"}`},
		{"missing inode", `{"dev":"0"}`},
		{"extra", `{"dev":"0","ino":"1","path":"fixture-private"}`},
		{"duplicate member", `{"dev":"0","ino":"1","ino":"1"}`},
		{"numeric device", `{"dev":0,"ino":"1"}`},
		{"null inode", `{"dev":"0","ino":null}`},
		{"empty device", `{"dev":"","ino":"1"}`},
		{"zero inode", `{"dev":"0","ino":"0"}`},
		{"leading zero", `{"dev":"00","ino":"1"}`},
		{"negative", `{"dev":"-1","ino":"1"}`},
		{"positive sign", `{"dev":"0","ino":"+1"}`},
		{"fraction", `{"dev":"0","ino":"1.0"}`},
		{"whitespace", `{"dev":"0","ino":" 1"}`},
		{"escaped digit", `{"dev":"0","ino":"\u0031"}`},
		{"non-ASCII digit", `{"dev":"0","ino":"１"}`},
		{"device overflow", `{"dev":"18446744073709551616","ino":"1"}`},
		{"inode overflow", `{"dev":"0","ino":"18446744073709551616"}`},
		{"duplicate field", `{"dev":"0","ino":"1"},"managed_auth_directory_v1":{"dev":"0","ino":"1"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply := managedNewStateMessage(`,"managed_auth_directory_v1":` + test.raw)
			if _, err := decodeState(reply, stateObservation{}, Identity{}, false); !errors.Is(err, ErrProtocol) {
				t.Fatalf("invalid managed auth directory returned %v", err)
			} else if strings.Contains(err.Error(), "fixture-private") {
				t.Fatal("protocol error exposed the rejected field value")
			}
		})
	}
}

func managedDirectoryState(seq int, off bool, directory string) wireObject {
	state := nativeState(seq, seq*200, strings.Repeat("a", 64), false)
	inner := state["state"].(wireObject)
	if off {
		inner["managed_new_off_v1"] = 1
	}
	if directory != "" {
		inner["managed_auth_directory_v1"] = json.RawMessage(directory)
	}
	return state
}

func TestManagedAuthDirectoryConnectionIsPassiveAndImmutable(t *testing.T) {
	const directory = `{"dev":"0","ino":"18446744073709551615"}`
	const changedDevice = `{"dev":"18446744073709551615","ino":"18446744073709551615"}`
	const changedInode = `{"dev":"0","ino":"1"}`
	for _, test := range []struct {
		name    string
		first   string
		next    string
		off     bool
		want    managedAuthDirectory
		changed bool
	}{
		{name: "legacy absent"},
		{name: "stable present", first: directory, next: directory, off: true,
			want: managedAuthDirectory{inode: math.MaxUint64}},
		{name: "maximum device", first: changedDevice, next: changedDevice, off: true,
			want: managedAuthDirectory{device: math.MaxUint64, inode: math.MaxUint64}},
		{name: "appears", next: directory, off: true, changed: true},
		{name: "disappears", first: directory, off: true, changed: true,
			want: managedAuthDirectory{inode: math.MaxUint64}},
		{name: "device changes", first: directory, next: changedDevice, off: true, changed: true,
			want: managedAuthDirectory{inode: math.MaxUint64}},
		{name: "inode changes", first: directory, next: changedInode, off: true, changed: true,
			want: managedAuthDirectory{inode: math.MaxUint64}},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello()
				o.reply(managedDirectoryState(1, test.off, test.first))
				o.reply(managedDirectoryState(2, test.off, test.next))
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			first, err := client.NextState(t.Context())
			if err != nil || first.Sequence != 1 || first.ManagedNewOffV1 != test.off ||
				client.state.authDirectory != test.want {
				t.Fatalf("unexpected first managed observation: %v", err)
			}
			next, err := client.NextState(t.Context())
			if test.changed {
				if !errors.Is(err, ErrProtocol) || next != (State{}) || client.state.authDirectory != test.want {
					t.Fatalf("changing managed directory returned %v", err)
				}
			} else if err != nil || next.Sequence != 2 || next.ManagedNewOffV1 != test.off ||
				client.state.authDirectory != test.want {
				t.Fatalf("unexpected next managed observation: %v", err)
			}
		})
	}
}

func TestManagedAuthDirectoryTracksUnreadStateDuringRequest(t *testing.T) {
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control")
		o.want(wireObject{"type": "reserve"})
		o.reply(managedDirectoryState(1, true, `{"dev":"4","ino":"5"}`))
		o.reply(managedDirectoryState(2, true, ""))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if _, err := client.AcquireController(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatalf("changing unread managed directory returned %v", err)
	}
}
