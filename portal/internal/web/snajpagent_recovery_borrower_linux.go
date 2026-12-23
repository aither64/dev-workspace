package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

// SnajpagentRecoveryBorrower binds the exact independent holder and the
// generation-qualified successor observation supplied by the synchronous driver.
type SnajpagentRecoveryBorrower struct {
	Directory, ReservationSHA256, HolderSHA256 string
	StoppedSHA256, ObservationSHA256           string
	Generation                                 uint64
}

func (b SnajpagentRecoveryBorrower) verify(ctx context.Context, host supervisor.Observation,
	source sessionlaunch.ManagedRecoveryResumeSource,
) error {
	driver, err := supervisor.RecoveryRequestDriver(ctx)
	if err != nil || driver.Boot != host.BootID || int(driver.PID) == host.PID || b.Generation == 0 ||
		!filepath.IsAbs(b.Directory) || b.Directory == "/" || filepath.Clean(b.Directory) != b.Directory ||
		!messageDigestPattern.MatchString(b.ReservationSHA256) || !messageDigestPattern.MatchString(b.HolderSHA256) ||
		b.StoppedSHA256 != source.StoppedSHA256 {
		return sessionlaunch.ErrHeld
	}
	directory, err := openRetainedSnajpagentDirectory(b.Directory)
	if err != nil {
		return err
	}
	defer directory.Close()
	attempt, err := openRetainedSnajpagentDirectory(b.Directory, "attempt")
	if err != nil {
		return err
	}
	defer attempt.Close()
	raw, err := readRecoveryProof(attempt, fmt.Sprintf("successor.%d.json", b.Generation), b.ObservationSHA256)
	if err != nil {
		return err
	}
	var saved struct {
		Schema        int                    `json:"schema"`
		Operation     string                 `json:"operation"`
		TargetSHA256  string                 `json:"target_sha256"`
		StoppedSHA256 string                 `json:"stopped_sha256"`
		Generation    uint64                 `json:"borrow_generation"`
		Observation   supervisor.Observation `json:"observation"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&saved) != nil || saved.Schema != 1 || saved.Operation != source.Operation ||
		saved.TargetSHA256 != source.TargetSHA256 || saved.StoppedSHA256 != b.StoppedSHA256 ||
		saved.Generation != b.Generation || saved.Observation != host {
		return sessionlaunch.ErrHeld
	}
	request := struct {
		Reservation string `json:"reservation"`
		Holder      string `json:"holder"`
		Action      string `json:"action"`
		Proof       struct {
			Stopped     string                    `json:"stopped_sha256"`
			Observation string                    `json:"observation_sha256"`
			Driver      supervisor.RecoveryDriver `json:"driver"`
		} `json:"proof"`
	}{Reservation: b.ReservationSHA256, Holder: b.HolderSHA256, Action: "verify-successor"}
	request.Proof.Stopped, request.Proof.Observation, request.Proof.Driver = b.StoppedSHA256, b.ObservationSHA256, driver
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var dial net.Dialer
	connection, err := dial.DialContext(ctx, "unixpacket", fmt.Sprintf("/proc/self/fd/%d/custody.sock", directory.Fd()))
	if err != nil {
		return err
	}
	conn := connection.(*net.UnixConn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if n, err := conn.Write(payload); err != nil || n != len(payload) {
		return sessionlaunch.ErrHeld
	}
	var reply [4]byte
	n, _, flags, _, err := conn.ReadMsgUnix(reply[:], nil)
	if err != nil || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || string(reply[:n]) != "ok" {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}
