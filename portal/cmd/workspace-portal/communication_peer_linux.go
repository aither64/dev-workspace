//go:build linux

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func communicationLeadConnection(executable string, uid uint32, checkSelection func() error) func(net.Conn) func(context.Context, portalweb.CommunicationLeadOrigin) error {
	return func(conn net.Conn) func(context.Context, portalweb.CommunicationLeadOrigin) error {
		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			return nil
		}
		app, err := os.Stat(executable)
		if err != nil {
			return nil
		}
		accept := func(peer operatorPeer) bool {
			proc := fmt.Sprintf("/proc/%d/exe", peer.Pid)
			helper, err := os.Stat(proc)
			return err == nil && peer.Uid == uid && isManagedOperatorPeerGroup(peer.cgroup) &&
				os.SameFile(helper, app) && checkSelection() == nil
		}
		initial, err := readOperatorPeer(unixConn, accept)
		if err != nil {
			return nil
		}
		return func(ctx context.Context, origin portalweb.CommunicationLeadOrigin) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Run the entire walk while readOperatorPeer holds the pidfd from
			// this connected socket and rechecks the kernel peer around it.
			current, err := readOperatorPeer(unixConn, func(peer operatorPeer) bool {
				return peer == initial && accept(peer) &&
					communicationLeadAncestry(peer, origin) && accept(peer)
			})
			if err != nil || current != initial {
				return errOperatorPeer
			}
			return ctx.Err()
		}
	}
}

type communicationProcess struct {
	parent int
	start  uint64
	uid    uint32
	cgroup string
}

func readCommunicationProcess(pid int) (communicationProcess, error) {
	path := fmt.Sprintf("/proc/%d", pid)
	stat, err := os.ReadFile(filepath.Join(path, "stat"))
	if err != nil {
		return communicationProcess{}, err
	}
	tail := strings.LastIndex(string(stat), ") ")
	if tail < 0 {
		return communicationProcess{}, errOperatorPeer
	}
	fields := strings.Fields(string(stat[tail+2:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return communicationProcess{}, errOperatorPeer
	}
	parent, parentErr := strconv.Atoi(fields[1])
	start, startErr := strconv.ParseUint(fields[19], 10, 64)
	status, statusErr := os.ReadFile(filepath.Join(path, "status"))
	group, groupErr := processCgroup(pid)
	if parentErr != nil || startErr != nil || statusErr != nil || groupErr != nil || start == 0 {
		return communicationProcess{}, errOperatorPeer
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "Uid:"); ok {
			ids := strings.Fields(value)
			if len(ids) != 4 {
				break
			}
			uid, err := strconv.ParseUint(ids[1], 10, 32)
			if err == nil {
				return communicationProcess{parent, start, uint32(uid), group}, nil
			}
			break
		}
	}
	return communicationProcess{}, errOperatorPeer
}

func communicationLeadAncestry(peer operatorPeer, origin portalweb.CommunicationLeadOrigin) bool {
	group := origin.Cgroup
	if origin.PID <= 1 || origin.PID == int(peer.Pid) || origin.StartTicks == 0 ||
		group == "" || peer.cgroup != group {
		return false
	}
	identity, err := processIdentity(origin.PID)
	if err != nil || identity != fmt.Sprintf("%s:%d:%d", origin.BootID, origin.PID, origin.StartTicks) {
		return false
	}
	type sample struct {
		process communicationProcess
		fd      int
	}
	chain := make(map[int]sample)
	defer func() {
		for _, sample := range chain {
			_ = unix.Close(sample.fd)
		}
	}()
	for pid := int(peer.Pid); pid > 1 && len(chain) < 32; {
		if _, seen := chain[pid]; seen {
			return false
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			return false
		}
		process, err := readCommunicationProcess(pid)
		chain[pid] = sample{process, fd}
		if err != nil || process.uid != peer.Uid || process.cgroup != group || !communicationProcessLive(fd) {
			return false
		}
		if pid == origin.PID {
			if process.start != origin.StartTicks {
				return false
			}
			for pid, entry := range chain {
				current, err := readCommunicationProcess(pid)
				if err != nil || current != entry.process || !communicationProcessLive(entry.fd) {
					return false
				}
			}
			return true
		}
		pid = process.parent
	}
	return false
}

func communicationProcessLive(fd int) bool {
	ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
	return err == nil && ready == 0
}
