"""Exercise the packaged owner and passive reader with a held provider request."""

import hashlib
import json
import subprocess
from pathlib import Path
import sys
import threading
import unittest

import test_managed_team_fallback as native


class ActiveSelection(native.ManagedTeamFallback):
    def launch(self, name, **options):
        if name == "lead" and not self.server.direct and not options.get("resume"):
            config = options["root"] / "frozen.ini"
            config.write_text(config.read_text().replace(
                f'[model-limit codex-lb/{native.OTHER_MODEL}]\nreasoning_efforts = ["high"]',
                '[model-limit codex-lb/gpt-6.1-sol]\nreasoning_efforts = ["high", "xhigh"]'))
        return super().launch(name, **options)

    def switch(self, direct):
        model, effort = (native.OTHER_MODEL, "high") if direct else ("gpt-6.1-sol", "xhigh")
        self.display_reader = Path(sys.argv[1]).resolve()
        self.server.runtime_response = lambda _: native.response(text="First answer")
        lead, peer, initial, before = self.start_fixed_primary(direct)
        view, journal, *_ = lead
        cut = self.watermark(before)
        start = len(self.server.calls)
        held, release = threading.Event(), threading.Event()

        def respond(count):
            if not held.is_set():
                held.set()
                if not release.wait(15):
                    return native.response(text="Fixture timed out")
                return native.tool_response(count, name="irc_state", arguments={})
            return native.response(text="After the tool call")

        self.server.runtime_response = respond
        text = "Use a tool and continue"
        sent = view.result(view.submit(text))
        self.assertEqual(sent["status"], "committed")
        setup = self.public_display_setup(journal, initial)
        inputs = [f"{initial}:{hashlib.sha256(lead[6].encode()).hexdigest()}\n",
                  f"{sent['seq']}:{cut['end']}:{cut['sha256']}:{hashlib.sha256(text.encode()).hexdigest()}\n"]
        provider = before["provider"]
        revision = before["settings_revision"]

        def check_page(state):
            bound = self.watermark(state)
            anchor = {"initial": {"seq": initial, "id": lead[5]}}
            protected = self.protected(lead, bound, anchor, live=state["active"],
                                       reader=self.display_reader)
            self.assertEqual(protected["type"], "protected_turns_page", protected.get("reason"))
            # The public display protocol starts from a mixed gateway launch.
            if not direct:
                page = self.public_display(journal, setup, inputs, bound, activity=True,
                                           session_timing=True, timer_wakes=True)
                self.assertEqual(page["type"], "protected_public_page")
                if not state["active"]:
                    self.assertIn("After the tool call", [row.get("text") for row in page["rows"]])
                return page

        def change(target, requested=effort):
            return view.result(self.send_primary_selection(
                view, target, model, requested, revision))

        try:
            self.assertTrue(held.wait(8))
            self.assertEqual(change("codex-lb" if direct else "codex")["status"], "rejected")
            self.assertEqual(change(provider, "low")["status"], "rejected")
            if direct:
                # A stalled catalog must release the response pump and leave
                # the original selection usable without a revision change.
                self.server.catalog_seen.clear()
                self.server.catalog_release.clear()
                guard = threading.Timer(6, self.server.catalog_release.set)
                guard.start()
                try:
                    self.assertEqual(change(provider)["status"], "rejected")
                    self.assertTrue(self.server.catalog_seen.is_set())
                    self.assertFalse(self.server.catalog_release.is_set())
                finally:
                    self.server.catalog_release.set()
                    guard.cancel()
                    guard.join()
            result = change(provider)
            self.assertEqual(result["status"], "committed", result)
            self.assertNotEqual(result["settings_revision"], revision)
            active = view.until("state", lambda row: row["state"]["seq"] >= result["seq"])["state"]
            self.assertTrue(active["active"])
            self.assertEqual(change(provider)["status"], "rejected")
            self.assertEqual(active["model"], model)
            self.assertEqual(active["settings_revision"], result["settings_revision"])
            if not direct:
                # A reasoning-only change, then a return to the same pair,
                # must both invalidate the earlier settings observation.
                old = result["settings_revision"]
                revision = old
                intermediate = change(provider, "high")
                self.assertEqual(intermediate["status"], "committed")
                revision = intermediate["settings_revision"]
                result = change(provider)
                self.assertEqual(result["status"], "committed")
                self.assertNotEqual(result["settings_revision"], old)
                revision = old
                self.assertEqual(change(provider, "high")["status"], "rejected")
            active_page = check_page(active)
        finally:
            release.set()
        final = view.until("state", lambda row: not row["state"]["active"] and
                           row["state"]["seq"] > active["seq"])["state"]
        calls = [(path, body) for path, body in self.server.calls[start:] if path.endswith("/responses")]
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[0][1]["model"], before["model"])
        self.assertEqual(calls[1][0], calls[0][0])
        self.assertEqual(calls[1][1]["model"], model)
        self.assertEqual(calls[1][1]["reasoning"]["effort"], effort)
        self.assertNotIn("previous_response_id", calls[1][1])
        self.assertEqual(final["settings_revision"], result["settings_revision"])
        self.assertEqual(final["last_completed_response"]["model"], model)
        final_page = check_page(final)
        # Detached update targets still qualify their original reader.
        # Pass --incremental when testing the new passive viewer.
        if not direct and "--incremental" in sys.argv:
            # Read two real cuts in one stepped reader. Repeating an active
            # page and extending it must skip the old record walk, while
            # producing the same rows, activity and timing as cold reads.
            costs = []
            with self.public_display_connection(journal, dict(setup, read_steps=1),
                                                read_costs=costs) as (_, read):
                self.assertEqual(read(active_page["request"]), active_page)
                self.assertEqual(read(active_page["request"]), active_page)
                self.assertEqual(read(final_page["request"]), final_page)
                changed = dict(final_page["request"], input_sha256="0" * 64)
                self.assertEqual(read(changed)["type"], "coverage_hold")
                self.assertEqual(read(final_page["request"]), final_page)
            _, cold, repeat, appended, _, fresh = costs
            self.assertLess(repeat, cold)
            self.assertLess(appended, fresh)
        # A later update must also be able to verify this journal passively.
        witness = self.cold_owner_witness(lead)
        config = journal.parents[3] / "frozen.ini"
        launch = dict(initial=initial, request=lead[5], goals=True, prior=[], direct={},
                      config=str(config), auth=str(self.auth),
                      digest=hashlib.sha256(config.read_bytes()).hexdigest())
        request = dict(operation="live_update", instance_id=witness["instance"], launch=launch)
        for key in ("directory", "lock", "journal"):
            request[key] = dict(device=int(witness[key]["dev"]), inode=int(witness[key]["ino"]))
        result = subprocess.run([sys.argv[2], "--internal-stop-evidence-v1",
                                 journal.parents[2], journal.parent.name],
                                input=json.dumps(request).encode(), capture_output=True,
                                env=self.environment, check=True, timeout=16)
        reply = json.loads(result.stdout)
        self.assertEqual(reply["type"], "live_update", reply)
        self.assertEqual(reply["through"], native.read_boundary(journal))
        self.release_team(lead, peer)
        _, end, proof, _ = self.seal(lead)
        self.assertTrue(proof["direct_covered"])
        paths = (journal.parent, journal.with_name("lock"), journal)
        identities = ":".join(str(value) for path in paths
                              for value in (path.stat().st_dev, path.stat().st_ino))
        resume = (identities + ":{seq}:{end}:{sha256}".format(**end) +
                  f":{initial}:{lead[5]}:{proof['auth_revision']}")
        restored, *_ = self.launch("lead", root=journal.parents[3],
                                   resume=(journal.parent.name, resume), auth_dir=self.auth,
                                   environment=self.environment, goal_policy=True,
                                   fixed_primary=True)
        self.assertEqual(tuple(restored.states[-1][key] for key in ("provider", "model", "effort")),
                         (provider, model, effort))

    def test_gateway(self):
        self.switch(None)

    def test_subscription(self):
        self.switch(True)


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0], "ActiveSelection.test_gateway", "ActiveSelection.test_subscription"])
