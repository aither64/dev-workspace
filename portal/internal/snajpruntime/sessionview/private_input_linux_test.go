package sessionview

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestPrivateInputExactCommitment(t *testing.T) {
	input := PrivateInput{VisibleBytes: 2, Literals: []string{`/tmp/a\b`, `/tmp/a\\b`}}
	text := "é\nReferences"
	got, err := input.Digest(text)
	want := sha256.Sum256([]byte("2\x00/tmp/a\\b\x00/tmp/a\\\\b\x00"))
	if err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("private input commitment = %q, %v", got, err)
	}
	for name, invalid := range map[string]PrivateInput{
		"split scalar":   {VisibleBytes: 1, Literals: []string{"/tmp/a"}},
		"whole prompt":   {VisibleBytes: len(text), Literals: []string{"/tmp/a"}},
		"empty literals": {VisibleBytes: 0},
		"NUL literal":    {VisibleBytes: 0, Literals: []string{"/tmp/a\x00b"}},
		"duplicate":      {VisibleBytes: 0, Literals: []string{"/tmp/a", "/tmp/a"}},
		"long literal":   {VisibleBytes: 0, Literals: []string{strings.Repeat("x", 16<<10+1)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := invalid.Digest(text); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("invalid annotation = %v", err)
			}
		})
	}
}

func TestPrivateDirectUsesItsOwnReceiptExpectation(t *testing.T) {
	for _, dropDigest := range []bool{false, true} {
		t.Run(map[bool]string{false: "annotated", true: "plain refusal"}[dropDigest], func(t *testing.T) {
			req := directFixtureRequest(t)
			annotation := PrivateInput{VisibleBytes: 0, Literals: []string{"/tmp/original"}}
			want := sha256.Sum256([]byte("0\x00/tmp/original\x00"))
			req.PrivateInputSHA256 = hex.EncodeToString(want[:])
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(DirectSubmitCapability, "control", "receipts")
				o.bind()
				frame := directWireRequest(req)
				frame["private_input"] = annotation
				o.want(frame)
				reply := directWireReceipt(req, Committed, 12, "input_received")
				if !dropDigest {
					reply["expected"].(wireObject)["private_input_sha256"] = req.PrivateInputSHA256
				}
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			controller := bindDirectFixture(t, client)
			if _, err := client.SubmitDirect(t.Context(), controller, req, directText); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("annotated claim fell through to plain dispatch: %v", err)
			}
			result, err := client.SubmitPrivateDirect(t.Context(), controller, req, directText, annotation)
			if dropDigest {
				if !errors.Is(err, ErrProtocol) || result.Scoped {
					t.Fatalf("plain receipt settled an annotated claim: %+v, %v", result, err)
				}
			} else if err != nil || !result.ScopedFor(req) || result.Status != Committed {
				t.Fatalf("exact annotation receipt = %+v, %v", result, err)
			}
			client.Close()
		})
	}
}
