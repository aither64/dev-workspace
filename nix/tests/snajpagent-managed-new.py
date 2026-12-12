"""Offline launch-only check for the packaged managed New executable."""

import ctypes
import fcntl
import hashlib
import json
import os
import pty
import re
import select
import signal
import socket
import struct
import subprocess
import sys
import termios
import time
from contextlib import contextmanager
from pathlib import Path


NAME = "Package managed New"
ID = re.compile(rb"[0-9a-f]{32}")
READY = b"SA\x05\x02\x20\x00\x00\x00"
STATUS = b"SA\x05\x13"
VIEW = b"SV\x01\x01"
TIMEOUT = 5

# Give the actual executable the controlling terminal and exactly one FD3 copy.
EXEC = """
import fcntl, os, sys, termios
os.setsid()
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
fd = int(sys.argv[1])
if fd != 3:
    os.dup2(fd, 3)
    os.close(fd)
os.execv(sys.argv[2], sys.argv[2:])
"""


def exact(peer, count, deadline):
    data = bytearray()
    while len(data) < count:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("native startup wire deadline")
        peer.settimeout(remaining)
        part = peer.recv(count - len(data))
        if not part:
            raise EOFError("native startup wire closed early")
        data.extend(part)
    return data


def reap_owner(pid, pidfd, sig):
    try:
        signal.pidfd_send_signal(pidfd, sig)
    except ProcessLookupError:
        pass
    assert select.select([pidfd], [], [], TIMEOUT)[0], "fixture owner did not exit"
    os.waitpid(pid, 0)


def cleanup_children():
    # After the frontend has been reaped, a failed bootstrap may still have
    # left its owner in a separate process group. Only reap our own children.
    path = Path(f"/proc/self/task/{os.getpid()}/children")
    for pid in map(int, path.read_text().split()):
        pidfd = os.pidfd_open(pid)
        try:
            reap_owner(pid, pidfd, signal.SIGKILL)
        finally:
            os.close(pidfd)


@contextmanager
def frontend(binary, work, args):
    receiver, sender = socket.socketpair()
    master, slave = pty.openpty()
    with receiver, sender, os.fdopen(master, "rb", buffering=0) as terminal:
        try:
            fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 100, 0, 0))
            proc = subprocess.Popen(
                [sys.executable, "-c", EXEC, str(sender.fileno()), binary, *args],
                stdin=slave, stdout=slave, stderr=slave, pass_fds=(sender.fileno(),),
                cwd=work, env=dict(os.environ, HOME=str(work), TERM="xterm-256color"),
            )
        finally:
            os.close(slave)
        sender.close()
        try:
            receiver.settimeout(TIMEOUT)
            yield proc, terminal, receiver
        finally:
            terminal.close()
            if proc.poll() is None:
                proc.kill()
            proc.wait(timeout=TIMEOUT)
            cleanup_children()


def fixture(root, port, *, wrong_digest=False, first_page=None):
    root.mkdir()
    work, dotdir, auth = (root / name for name in ("work", "state", "auth"))
    for directory in (work, dotdir, auth):
        directory.mkdir()
    key = root / "synthetic-key"
    key.write_text((os.environ["SNAJP_PROBE_SYNTHETIC_KEY"] if first_page else "package-fixture-unused") + "\n")
    config = root / "config.ini"
    text = f"""[agent]
provider = codex-lb
model = host-model
reasoning_effort = medium
auto_update = false
read_agents_md = false
[provider codex-lb]
auth = api_key
base_url = http://127.0.0.1:{port}/v1
api_key = {key}
exact_token_count = false
native_compaction = false
auto_compact_input_tokens = 0
"""
    if first_page:
        spare = root / "synthetic-spare-key"
        spare.write_text(os.environ["SNAJP_PROBE_SYNTHETIC_SPARE"] + "\n")
        text += f"""[provider fixture-spare]
auth = api_key
base_url = http://127.0.0.1:{port}/v1
api_key = {spare}
"""
    raw = text.encode()
    config.write_bytes(raw)
    digest = "0" * 64 if wrong_digest else hashlib.sha256(raw).hexdigest()
    wire = hashlib.sha256(b"package launch-only fixture").hexdigest()
    commitment = first_page or hashlib.sha256(("1" * 32 + wire).encode()).hexdigest()
    args = [
        "--internal-managed-new-v1", "--dotdir", str(dotdir), "--config", str(config),
        "--auth-dir", str(auth), "--name", NAME, "--config-sha256",
        digest, "--initial-sha256", commitment,
    ]
    return work, dotdir / "sessions", args


def refused(binary, work, sessions, args):
    with frontend(binary, work, args) as (proc, _, report):
        assert proc.wait(timeout=TIMEOUT) > 0, "invalid bootstrap did not refuse normally"
        assert report.recv(1) == b"", "invalid bootstrap wrote a startup report"
        assert not sessions.exists(), "invalid bootstrap created native session state"


@contextmanager
def connect(path):
    with socket.socket(socket.AF_UNIX) as peer:
        peer.settimeout(TIMEOUT)
        peer.connect(str(path))
        pid, uid, _ = struct.unpack("3i", peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
        assert pid > 0 and uid == os.geteuid(), "wrong native peer credentials"
        yield peer, pid


def view_message(peer, deadline):
    payload = bytearray()
    total = None
    while total is None or len(payload) < total:
        header = exact(peer, 8, deadline)
        size, = struct.unpack("<I", header[4:])
        assert header[:4] == VIEW and 16 < size <= 16384, "invalid SV/1 frame"
        frame = exact(peer, size, deadline)
        offset, length = struct.unpack("<QQ", frame[:16])
        assert offset == len(payload) and 0 < length <= 65536, "invalid fixture SV/1 message"
        assert total in (None, length) and offset + size - 16 <= length, "invalid SV/1 fragment"
        total = length
        payload.extend(frame[16:])
    return json.loads(payload)


def observe(peer, session):
    hello = b'{"type":"hello","version":1}'
    peer.sendall(VIEW + struct.pack("<IQQ", len(hello) + 16, 0, len(hello)) + hello)
    deadline = time.monotonic() + TIMEOUT
    caps = view_message(peer, deadline)
    assert caps["type"] == "capabilities" and caps["version"] == 1
    assert caps["session"] == session and ID.fullmatch(caps["instance"].encode())
    message = view_message(peer, deadline)
    assert message["type"] == "state"
    state = message["state"]
    off = state["managed_new_off_v1"]
    assert type(off) is int and off == 1, "managed New off state missing"
    assert state["active"] is False and state["active_goal_count"] == 0
    assert state["name"] == NAME
    assert (state["provider"], state["model"], state["effort"]) == ("codex-lb", "host-model", "medium")
    return caps["instance"], state["seq"], state["end"], state["sha256"]


def terminal_attached(directory, owner, deadline):
    with connect(directory / "terminal.sock") as (peer, pid):
        assert pid == owner, "terminal and view peers differ"
        peer.sendall(STATUS + struct.pack("<I", 0))
        reply = exact(peer, 9, deadline)
        assert reply[:8] == STATUS + struct.pack("<I", 1) and reply[8] in (0, 1)
        return reply[8] == 1


@contextmanager
def detached_owner(binary, work, sessions, args):
    with frontend(binary, work, args) as (proc, terminal, report):
        ready = exact(report, 40, time.monotonic() + TIMEOUT)
        assert ready[:8] == READY and ID.fullmatch(ready[8:]), "invalid native READY"
        assert report.recv(1) == b"", "extra startup report bytes"
        session = ready[8:].decode()
        directory = sessions / session
        assert list(sessions.iterdir()) == [directory], "READY did not identify the sole new session"
        with connect(directory / "view.sock") as (peer, owner):
            owner_stat = Path(f"/proc/{owner}/stat").read_text().rsplit(")", 1)[1].split()
            assert int(owner_stat[1]) == proc.pid and proc.poll() is None, "wrong frontend parent"
            assert os.path.samefile(f"/proc/{owner}/exe", binary), "wrong native executable"
            pidfd = os.pidfd_open(owner)
            try:
                before = observe(peer, session)
                assert terminal_attached(directory, owner, time.monotonic() + TIMEOUT)
                terminal.close()
                proc.wait(timeout=TIMEOUT)
                deadline = time.monotonic() + TIMEOUT
                while terminal_attached(directory, owner, deadline):
                    if time.monotonic() >= deadline:
                        raise TimeoutError("native frontend did not detach")
                    time.sleep(0.01)
                with connect(directory / "view.sock") as (reopened, pid):
                    assert pid == owner and not select.select([pidfd], [], [], 0)[0]
                    assert observe(reopened, session) == before, "passive native witness changed"
                try:
                    yield dict(SessionID=session, InstanceID=before[0], PID=owner, StartTicks=int(owner_stat[19]))
                finally:
                    reap_owner(owner, pidfd, signal.SIGTERM)
                    assert not (directory / "view.sock").exists()
                    assert not (directory / "terminal.sock").exists()
            finally:
                os.close(pidfd)


def timed_out(_number, _frame):
    raise TimeoutError("managed New fixture deadline")


def main(binary, *args):
    os.umask(0o077)
    # The native owner becomes our direct child after the frontend detaches.
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(36, 1, 0, 0, 0) != 0:  # PR_SET_CHILD_SUBREAPER
        raise OSError(ctypes.get_errno(), "prctl(PR_SET_CHILD_SUBREAPER)")
    signal.signal(signal.SIGTERM, timed_out)
    root = Path(os.environ["TMPDIR"]).resolve()
    if args:
        mode, port, commitment = args
        assert mode == "--first-page" and re.fullmatch(r"[a-f0-9]{64}", commitment)
        with detached_owner(binary, *fixture(root / "page", int(port), first_page=commitment)) as owner:
            print(json.dumps(owner), flush=True)
            # Keep the same owner alive until the Go probe closes its control pipe.
            assert sys.stdin.buffer.read(1) == b""
        return
    with socket.socket(socket.AF_INET) as provider:
        provider.bind(("127.0.0.1", 0))
        provider.listen(1)
        port = provider.getsockname()[1]
        refused(binary, *fixture(root / "bad", port, wrong_digest=True))
        with detached_owner(binary, *fixture(root / "ok", port)):
            pass
        assert not select.select([provider], [], [], 0)[0], "startup contacted the loopback provider"
    print("managed New package launch, refusal, detach and shutdown passed")


if __name__ == "__main__":
    main(*sys.argv[1:])
