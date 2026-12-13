package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSnajpagentGatewayTurnsPackageRequiresExactPair(t *testing.T) {
	root := t.TempDir()
	options := serveOptions{packageRoot: root}
	authority := snajpagentNewAuthority{Schema: 1}
	marker := filepath.Join(root, snajpagentGatewayTurnsMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	writeMarker := func(data string) {
		t.Helper()
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte(data), 0444); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(marker, 0444); err != nil {
			t.Fatal(err)
		}
	}
	valid := snajpagentGatewayTurnsMarkerWire
	native := "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-snajpagent/bin/snajpagent"
	newChecks, nativeChecks := 0, 0
	verifyNew := func(got serveOptions, gotAuthority snajpagentNewAuthority) error {
		newChecks++
		if got.packageRoot != root || gotAuthority != authority {
			t.Fatal("gateway verifier changed the selected New package")
		}
		return nil
	}
	readNative := func(got string) (string, error) {
		nativeChecks++
		if got != root {
			t.Fatal("gateway verifier read a different app")
		}
		return native, nil
	}

	if got, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()), verifyNew, readNative); got != "" || !errors.Is(err, errSnajpagentNewAuthority) {
		t.Fatalf("New-only package = %q, %v", got, err)
	}
	writeMarker(valid)
	if got, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()), verifyNew, readNative); got != native || err != nil {
		t.Fatalf("qualified pair = %q, %v", got, err)
	}
	if newChecks != 2 || nativeChecks != 2 {
		t.Fatalf("pair checks = New %d, native %d", newChecks, nativeChecks)
	}

	t.Run("mixed outputs", func(t *testing.T) {
		nativeCalled := false
		got, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()),
			func(serveOptions, snajpagentNewAuthority) error { return errors.New("mixed package outputs") },
			func(string) (string, error) { nativeCalled = true; return native, nil })
		if got != "" || !errors.Is(err, errSnajpagentNewAuthority) || nativeCalled {
			t.Fatalf("mixed package = %q, %v; native read %t", got, err, nativeCalled)
		}
	})
	t.Run("wrong link", func(t *testing.T) {
		got, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()),
			verifyNew, func(string) (string, error) { return "", errors.New("wrong native link") })
		if got != "" || !errors.Is(err, errSnajpagentNewAuthority) {
			t.Fatalf("wrong native link = %q, %v", got, err)
		}
	})
	t.Run("changed selection", func(t *testing.T) {
		current := native
		read := func(string) (string, error) { return current, nil }
		first, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()), verifyNew, read)
		if err != nil {
			t.Fatal(err)
		}
		current = "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-snajpagent/bin/snajpagent"
		second, err := verifySnajpagentGatewayTurnsPackageWith(options, authority, uint32(os.Geteuid()), verifyNew, read)
		if err != nil || first == second {
			t.Fatalf("changed selection = %q then %q, %v", first, second, err)
		}
	})
}

func TestSnajpagentGatewayTurnsMarkerIsClosed(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, snajpagentGatewayTurnsMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, data string, mode os.FileMode) {
		t.Helper()
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(marker, mode); err != nil {
			t.Fatal(err)
		}
	}
	wire := snajpagentGatewayTurnsMarkerWire
	write(t, wire, 0444)
	if err := readSnajpagentGatewayTurnsMarker(root, uint32(os.Geteuid())); err != nil {
		t.Fatalf("valid marker: %v", err)
	}

	for _, tt := range []struct {
		name, data string
		mode       os.FileMode
	}{
		{"missing newline", wire[:len(wire)-1], 0444},
		{"extra newline", wire + "\n", 0444},
		{"wrong contract", "{\"schema\":1,\"gateway_turns_contract\":2}\n", 0444},
		{"unknown field", "{\"schema\":1,\"gateway_turns_contract\":1,\"extra\":1}\n", 0444},
		{"writable", wire, 0644},
		{"owner only", wire, 0400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			write(t, tt.data, tt.mode)
			if err := readSnajpagentGatewayTurnsMarker(root, uint32(os.Geteuid())); !errors.Is(err, errSnajpagentNewAuthority) {
				t.Fatalf("closed marker = %v", err)
			}
		})
	}
	t.Run("setuid", func(t *testing.T) {
		// The Nix build sandbox can refuse chmod with S_ISUID.
		const regular = unix.S_IFREG | 0444
		if !validSnajpagentGatewayTurnsMarkerMode(regular) || validSnajpagentGatewayTurnsMarkerMode(regular|unix.S_ISUID) {
			t.Fatal("marker mode must accept 0444 and reject 0444 with setuid")
		}
	})

	t.Run("wrong owner", func(t *testing.T) {
		write(t, wire, 0444)
		if err := readSnajpagentGatewayTurnsMarker(root, uint32(os.Geteuid()+1)); !errors.Is(err, errSnajpagentNewAuthority) {
			t.Fatalf("wrong owner = %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		write(t, wire, 0444)
		target := marker + ".target"
		if err := os.Rename(marker, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, marker); err != nil {
			t.Fatal(err)
		}
		if err := readSnajpagentGatewayTurnsMarker(root, uint32(os.Geteuid())); !errors.Is(err, errSnajpagentNewAuthority) {
			t.Fatalf("symlink marker = %v", err)
		}
	})
}
