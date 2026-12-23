package supervisor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

type recoveryRequestPeerKey struct{}

type RecoveryDriver struct {
	UID   uint32 `json:"uid"`
	PID   int32  `json:"pid"`
	Birth uint64 `json:"birth"`
	Boot  string `json:"boot"`
}

// RecoveryRequestDriver projects the kernel peer from the current supervisor
// request. The independent holder verifies this birth against its live pidfd.
func RecoveryRequestDriver(ctx context.Context) (RecoveryDriver, error) {
	peer, ok := ctx.Value(recoveryRequestPeerKey{}).(syscall.Ucred)
	if !ok || ctx.Err() != nil {
		return RecoveryDriver{}, ErrIdentity
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", peer.Pid))
	if err != nil {
		return RecoveryDriver{}, err
	}
	end := strings.LastIndex(string(stat), ") ")
	if end < 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	fields := strings.Fields(string(stat[end+2:]))
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return RecoveryDriver{}, ErrIdentity
	}
	birth, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || birth == 0 {
		return RecoveryDriver{}, ErrIdentity
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	bootID := strings.TrimSpace(string(boot))
	if err != nil || !idPattern.MatchString(bootID) {
		return RecoveryDriver{}, ErrIdentity
	}
	return RecoveryDriver{UID: peer.Uid, PID: peer.Pid, Birth: birth, Boot: bootID}, ctx.Err()
}
