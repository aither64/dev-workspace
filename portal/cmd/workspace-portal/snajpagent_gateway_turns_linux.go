package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const (
	snajpagentGatewayTurnsMarker     = "share/dev-workspace/snajpagent-gateway-turns.json"
	snajpagentGatewayTurnsMarkerWire = "{\"schema\":1,\"gateway_turns_contract\":1}\n"
)

// verifySnajpagentGatewayTurnsPackage proves the existing managed New package
// first, then the independent gateway-turns marker in that same immutable app.
// The returned executable lets callers require the same pair on every reopen.
func verifySnajpagentGatewayTurnsPackage(options serveOptions, authority snajpagentNewAuthority) (string, error) {
	return verifySnajpagentGatewayTurnsPackageWith(
		options, authority, 0, verifySnajpagentNewPackage, snajpagentReadNative,
	)
}

func verifySnajpagentGatewayTurnsPackageWith(options serveOptions, authority snajpagentNewAuthority, uid uint32,
	verifyNew func(serveOptions, snajpagentNewAuthority) error, readNative func(string) (string, error)) (string, error) {
	if verifyNew == nil || readNative == nil || verifyNew(options, authority) != nil {
		return "", errSnajpagentNewAuthority
	}
	native, err := readNative(options.packageRoot)
	if err != nil {
		return "", errSnajpagentNewAuthority
	}
	if err := readSnajpagentGatewayTurnsMarker(options.packageRoot, uid); err != nil {
		return "", err
	}
	return native, nil
}

func readSnajpagentGatewayTurnsMarker(app string, uid uint32) error {
	wire := snajpagentGatewayTurnsMarkerWire
	path := filepath.Join(app, snajpagentGatewayTurnsMarker)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return errSnajpagentNewAuthority
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()

	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Uid != uid ||
		!validSnajpagentGatewayTurnsMarkerMode(info.Mode) ||
		info.Size != int64(len(wire)) {
		return errSnajpagentNewAuthority
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(len(wire)+1)))
	if err != nil || !bytes.Equal(data, []byte(wire)) {
		return errSnajpagentNewAuthority
	}
	return nil
}

func validSnajpagentGatewayTurnsMarkerMode(mode uint32) bool {
	return mode&unix.S_IFMT == unix.S_IFREG && mode&07777 == 0444
}
