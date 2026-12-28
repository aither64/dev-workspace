"""Fit a rejected native compact without reissuing the user's turn."""

import http.server
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading

from test_native_compact_api import Handler, journal_paths, read_events


class SizeLimit(Handler):
    def reply(self, status, body):
        if status == 400:
            self.server.compact_error = None
        super().reply(status, body)


def check(binary, param):
    with tempfile.TemporaryDirectory() as directory, http.server.ThreadingHTTPServer(
            ("127.0.0.1", 0), SizeLimit) as server:
        root = Path(directory)
        state, config = root / "state", root / "config.ini"
        server.requests, server.count_requests = [], []
        server.catalog_status, server.catalog_delay = 200, False
        server.failure, server.v2 = 0, False
        server.invalid_output = [{"type": "compaction", "encrypted_content": "old-summary"}]
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        text = ("[agent]\nmodel=gpt-fixture\nread_agents_md=false\nmax_turn_retries=0\n"
                f"[provider fixture]\nbase_url=http://127.0.0.1:{server.server_port}/v1\n"
                'api_key="fixture-secret"\nexact_token_count=false\nnative_compaction=true\n'
                "auto_compact_input_tokens={}\n[ui]\ncolor=never\n")
        config.write_text(text.format(0))
        config.chmod(0o600)
        prefix = [binary, "--dotdir", state, "--config", config]
        env = dict(os.environ, HOME=directory, NO_PROXY="127.0.0.1", no_proxy="127.0.0.1")

        def send(prompt, model="gpt-fixture", ok=True):
            result = subprocess.run([*prefix, "-m", "fixture/" + model, "-e"], input=prompt,
                                    text=True, capture_output=True, env=env, cwd=root, timeout=20)
            assert (result.returncode == 0) == ok, result.stderr

        try:
            # Put more than half the source behind an opaque checkpoint.
            send("first " + "x" * 32000)
            journal, = journal_paths(state)
            prefix.extend(["--resume", journal.parent.name])
            config.write_text(text.format(100))
            send("middle-compact-marker " + "y" * 8000)
            config.write_text(text.format(0))
            send("last-compact-marker " + "z" * 8000)
            before = read_events(journal)
            assert any(row["type"] == "compaction_completed" for row in before)
            config.write_text(text.format(100))
            server.requests.clear()
            server.invalid_output = [{"type": "compaction", "encrypted_content": "new-summary"}]
            server.compact_error = {"error": {"code": "responses_compact_input_too_large",
                                    "type": "invalid_request_error", "param": param,
                                    "message": "Compact input exceeds the limit."}}
            send("continue-once", "other-model", ok=param == "input")
            events = read_events(journal)
            assert events[:len(before)] == before
            tail = events[len(before):]
            interrupted, = [e for e in tail if e["type"] == "compaction_interrupted"]
            if param != "input":
                assert interrupted["data"]["reason"] == "error"
                assert len(server.requests) == 1
                return
            assert interrupted["data"]["reason"] == "context_rejected"
            assert [r[0] for r in server.requests[:3]] == [
                "/v1/responses/compact", "/v1/responses/compact", "/v1/responses"]
            full, smaller, answer = [r[3] for r in server.requests[:3]]
            assert b"old-summary" not in full + smaller + answer
            assert len(smaller) < len(full) and b"middle-compact-marker " in smaller
            assert b"last-compact-marker " in full and b"last-compact-marker " not in smaller and b"last-compact-marker " in answer
            assert b"continue-once" not in full + smaller
            assert b"new-summary" in answer and answer.count(b"continue-once") == 1
            assert sum(e["type"] == "turn_completed" for e in tail) == 1
            assert not any(e["type"] in ("turn_failed", "context_rebased") for e in tail)
            config.write_text(text.format(0))
            send("resume", "other-model")
            assert b"new-summary" in server.requests[-1][3]
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    for field in ("tools", "input"):
        check(sys.argv[1], field)
        print("Native compact size rejection for", field, "ok", flush=True)
