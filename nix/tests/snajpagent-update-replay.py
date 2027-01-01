"""Run with the packaged writer and the pinned native test suite on PYTHONPATH."""

from contextlib import closing
import hashlib
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import unittest
from unittest.mock import patch

import test_managed_team_fallback as native


class TeamUpdate(native.ManagedTeamFallback):
    def managed_new_frontend(self, root, args, **kwargs):
        binary = native.BINARY
        if "--resume" not in args and "UPGRADE_SOURCE" in os.environ:
            binary = Path(os.environ["UPGRADE_SOURCE"]).resolve()
        return super().managed_new_frontend(root, args, binary=binary, **kwargs)

    def launch(self, name, **options):
        # The update package can widen model limits without changing the
        # original selection. Replay a choice absent from the source config.
        if options.get("update_operation") and name == "peer":
            config = options["root"] / "frozen.ini"
            original = config.read_text()
            self.assertNotIn("fixture-updated", original)
            config.write_text(original.replace("[irc]", (
                '[model-limit codex-lb/fixture-updated]\n'
                'reasoning_efforts = ["xhigh"]\n[irc]')))
        return super().launch(name, **options)

    def start_fixed_primary(self, direct):
        lead, peer, initial, state = super().start_fixed_primary(direct, peer_recovery=True)
        self.original_peer = peer
        self.peer_journal = peer[1]
        calls = len(self.server.calls)

        def gateway(handler, _packet, count):
            if count == calls + 1:
                return handler.reply(native.response(partial=True))
            if count == calls + 2:
                handler.close_connection = True
                return
            return handler.reply(native.response(text="Completed after the earlier gap"))

        self.server.gateway_handler = gateway
        for outcome in ("turn_failed", "turn_completed"):
            before = native.read_boundary(peer[1])
            self.send_room(lead, "@peer synthetic assignment", self.joined_room(lead))
            _, events = self.gateway_closed(peer, before["seq"] + 1)
            self.assertIn(outcome, [row["type"] for row in events])
            if outcome == "turn_failed":
                # A terminal provider error is already eligible, even
                # before a successful turn clears the legacy busy flag.
                self.check_live_replay(peer, failed=True)
        self.assertFalse(list(self.turn_receipts(peer[1])))
        self.server.gateway_handler = None
        with closing(native.View(lead[1].parent)) as observer:
            state = observer.until("state")["state"]
        return lead, peer, initial, state

    def assert_snapshot_ready(self, owner, status="ok", **kwargs):
        if owner is self.original_peer and status == "ok":
            status = "unavailable"
            self.check_live_replay(owner)
        return super().assert_snapshot_ready(owner, status, **kwargs)

    def check_live_replay(self, peer, direct=None, initial=None, failed=False):
        view, journal, *_ = peer
        witness = self.cold_owner_witness(peer)
        config = journal.parents[3] / "frozen.ini"
        launch = dict(prior=[], direct={}, config=str(config), auth=str(self.auth), goals=False,
                      digest=hashlib.sha256(config.read_bytes()).hexdigest(),
                      startup=view.states[-1].get("startup"))
        if initial:
            del launch["startup"]
            launch.update(initial=initial, request=peer[5],
                          goals=True)
        request = dict(operation="live_update", instance_id=witness["instance"], launch=launch)
        for key in ("directory", "lock", "journal"):
            request[key] = dict(device=int(witness[key]["dev"]), inode=int(witness[key]["ino"]))

        def probe():
            result = subprocess.run([native.BINARY, "--internal-stop-evidence-v1",
                                     journal.parents[2], journal.parent.name],
                                    input=json.dumps(request).encode(), capture_output=True,
                                    env=self.environment, timeout=16)
            return json.loads(result.stdout)

        before = journal.read_bytes()
        if not initial and "ROOM_VERIFIER" in os.environ:
            check = dict(request, operation="peer_failed")
            del check["launch"]
            result = subprocess.run([os.environ["ROOM_VERIFIER"], "--internal-stop-evidence-v1",
                                     journal.parents[2], journal.parent.name],
                                    input=json.dumps(check).encode(), capture_output=True,
                                    env=self.environment, timeout=16)
            proof = json.loads(result.stdout)
            self.assertEqual(proof["type"], "peer_failed" if failed else "error")
            if failed:
                self.assertEqual(proof["through"], native.read_boundary(journal))
        if initial:
            launch["initial"] += 1
            self.assertEqual(probe()["type"], "error")
            launch["initial"] = initial
        if direct:
            self.assertEqual(probe()["type"], "error")
            entry = dict(request=direct["id"], instance=witness["instance"])
            launch["direct"][direct["seq"]] = entry
            entry["instance"] = "0" * 32
            self.assertEqual(probe()["type"], "error")
            entry["instance"] = witness["instance"]
            launch["prior"] = [dict(instance="0" * 32, through=native.read_boundary(journal))]
            self.assertEqual(probe()["type"], "error")
            launch["prior"] = []
        reply = probe()
        self.assertEqual(reply["type"], "live_update", reply)
        self.assertEqual(reply["through"], native.read_boundary(journal))
        request["operation"] = "team_update"
        self.assertEqual(probe()["type"], "error")
        request["operation"] = "live_update"
        if not initial:
            launch["startup"] = dict(launch["startup"], sha256="0" * 64)
            self.assertEqual(probe()["type"], "error")
        self.assertEqual(journal.read_bytes(), before)
        return request

    def assert_snapshot_coverage_and_room(self, lead, peers):
        peer = peers[0]
        self.assertEqual(peer[1], self.peer_journal)
        before = native.read_boundary(peer[1])
        self.send_room(lead, "@peer assignment after update", self.joined_room(lead))
        _, events = self.gateway_closed(peer, before["seq"] + 1)
        self.assertIn("turn_completed", [row["type"] for row in events])
        self.assert_snapshot_ready(peer)
        self.assertEqual(len(list(self.turn_receipts(peer[1]))), 1)
        self.assertEqual(self.protected(peer, native.read_boundary(peer[1]),
                                       {"startup": peer[0].states[-1]["startup"]})["type"],
                         "coverage_hold")

        view = peer[0]
        send = view.direct_request("Independent operator request", native.read_boundary(peer[1]))
        view.send(**send)
        receipt = view.result(send["id"])
        self.assertEqual(receipt["status"], "committed")
        self.idle_after_terminal(view, peer[1], receipt)
        self.check_live_replay(peer, dict(id=send["id"], seq=receipt["seq"]))

        with closing(native.View(peer[1].parent)) as observer:
            state = observer.until("state")["state"]
        change = view.result(self.send_primary_selection(
            view, state["provider"], "fixture-updated", "xhigh", state["settings_revision"]))
        self.assertEqual(change["status"], "committed", change)
        view.until("state", lambda row: row["state"]["seq"] >= change["seq"])

        # Later host recovery launches the adopted binary without an Update ID.
        journal = peer[1]
        startup = peer[0].states[-1]["startup"]
        proof = self.cold_owner_witness(peer)
        files = [proof[name][key] for name in ("directory", "lock", "journal")
                 for key in ("dev", "ino")]
        before = journal.read_bytes()
        cut = (":".join(files) + ":{seq}:{end}:{sha256}".format(**native.read_boundary(journal))
               + ":peer:{end}:{sha256}:{context_sha256}".format(**startup)
               + ":" + proof["auth_revision"])
        signal.pidfd_send_signal(peer[0].fixture_pidfd, signal.SIGKILL)
        self.assertTrue(select.select([peer[0].fixture_pidfd], [], [], 5)[0])
        cold = self.launch("peer", root=journal.parents[3], auth_dir=self.auth,
                           environment=self.environment, fixed_primary=True,
                           resume=(journal.parent.name, cut))
        self.assertEqual(cold[1], journal)
        self.assertEqual(cold[0].states[-1]["model"], "fixture-updated")
        self.assertEqual(cold[0].states[-1]["provider"], state["provider"])
        self.assertEqual(cold[0].states[-1]["startup"], startup)
        self.assertTrue(journal.read_bytes().startswith(before))

    def test_unprojected_first_turn(self):
        def disconnect(handler, _packet, count):
            if count == 1:
                return handler.reply(native.response(partial=True))
            handler.close_connection = True

        self.server.fixed_primary = True
        self.server.gateway_handler = disconnect
        lead = self.owner("lead", fixed_primary=True, goal_policy=True)
        peer = self.owner("peer", peer=True)
        view, journal, *_ = lead
        initial = view.result(view.submit(lead[6], request=lead[5]))["seq"]
        self.attach(lead, peer, 1, 1)
        self.joined_room(lead)
        native.command(self, peer, native.RUN, native.CLIENT, 0, native.RUNNING)
        native.command(self, lead, native.RUN, native.HOST, 0, native.RUNNING)
        _, events = self.gateway_closed(lead, initial)
        self.assertIn("turn_failed", [row["type"] for row in events])
        self.assertFalse(list(self.turn_receipts(journal)))
        self.server.gateway_handler = None
        next_input = view.result(view.submit("Next synthetic request"))
        self.completed(view, next_input["seq"])
        request = self.check_live_replay(lead, initial=initial)
        witness = self.cold_owner_witness(lead)
        revision = witness["auth_revision"]

        def replay():
            result = subprocess.run([os.environ["ROOM_VERIFIER"], "--internal-stop-evidence-v1",
                                     journal.parents[2], journal.parent.name],
                                    input=json.dumps(request).encode(), capture_output=True,
                                    env=self.environment, timeout=16)
            return json.loads(result.stdout)

        if "ROOM_VERIFIER" in os.environ:
            self.assertEqual(replay()["auth_revision"], revision)
            os.removexattr(self.auth / "codex.chatgpt.json", "user.snajpagent.auth-revision")
            self.assertEqual(replay()["type"], "error")
            self.write_credential(3600, revision=native.uuid.uuid4().hex)
            renewed = replay()
            self.assertEqual(renewed["type"], "live_update")
            self.assertNotEqual(renewed["auth_revision"], revision)
            self.assertEqual(self.cold_owner_witness(lead), witness)
            revision = renewed["auth_revision"]
        files = [witness[name][key] for name in ("directory", "lock", "journal")
                 for key in ("dev", "ino")]
        cut = (":".join(files) + ":{seq}:{end}:{sha256}".format(**native.read_boundary(journal))
               + f":{initial}:{lead[5]}:" + revision)
        before = journal.read_bytes()
        signal.pidfd_send_signal(view.fixture_pidfd, signal.SIGKILL)
        self.assertTrue(select.select([view.fixture_pidfd], [], [], 5)[0])
        if "ROOM_VERIFIER" in os.environ:
            request["operation"] = "team_update"
            stopped = replay()
            self.assertEqual(stopped["type"], "team_update")
            self.assertEqual(stopped["auth_revision"], revision)
            self.assertEqual(stopped["through"], native.read_boundary(journal))
        resumed = self.launch("lead", root=journal.parents[3], auth_dir=self.auth,
                              environment=self.environment, goal_policy=True, fixed_primary=True,
                              resume=(journal.parent.name, cut), update_operation=native.uuid.uuid4().hex)
        self.assertEqual(resumed[0].states[-1]["update_resume_v1"]["status"], "held")
        self.assertEqual(journal.read_bytes(), before)

    def test_partial_projections(self):
        endpoint = b"team/0123456789abcdef0123456789abcdef".ljust(256, b"\0")
        with patch("test_managed_team_irc.ENDPOINT", endpoint):
            self.check_cold_owner_enrollment(update=True, snapshot=True)


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0], "TeamUpdate.test_unprojected_first_turn", "TeamUpdate.test_partial_projections"])
