package sessionview

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func managedNewStateMessage(suffix string) message {
	base := `{"seq":0,"end":0,"schema":4,"sha256":"` + strings.Repeat("0", 64) +
		`","active":false,"provider":"fixture","model":"none","effort":"low","service_tier":""`
	return message{"type": json.RawMessage(`"state"`), "state": json.RawMessage(base + suffix + "}")}
}

func TestManagedNewOffV1IsExactAndImmutable(t *testing.T) {
	state := func(suffix string, previous stateObservation) (stateObservation, error) {
		return decodeState(managedNewStateMessage(suffix), previous, Identity{}, false)
	}
	for name, suffix := range map[string]string{
		"absent": "", "integer": `,"managed_new_off_v1":1`,
		"zero": `,"managed_new_off_v1":0`, "string": `,"managed_new_off_v1":"1"`,
		"bool": `,"managed_new_off_v1":true`, "null": `,"managed_new_off_v1":null`,
		"decimal": `,"managed_new_off_v1":1.0`, "duplicate": `,"managed_new_off_v1":1,"managed_new_off_v1":1`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := state(suffix, stateObservation{})
			switch name {
			case "absent", "integer":
				if err != nil || got.ManagedNewOffV1 != (name == "integer") {
					t.Fatalf("managed policy = %t, %v", got.ManagedNewOffV1, err)
				}
				if _, err := state(suffix, got); err != nil {
					t.Fatal(err)
				}
				if name == "absent" {
					suffix = `,"managed_new_off_v1":1`
				} else {
					suffix = ""
				}
				if _, err := state(suffix, got); !errors.Is(err, ErrProtocol) {
					t.Fatalf("changed managed policy returned %v", err)
				}
			default:
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("invalid managed policy returned %v", err)
				}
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
