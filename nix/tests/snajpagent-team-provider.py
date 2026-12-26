"""Use the writer's native fixture, passing the installed writer and reader."""

from contextlib import closing
import hashlib
import json
from pathlib import Path
import sys
import time
import unittest
from unittest.mock import patch

import test_managed_team_fallback as native


class TeamProvider(native.ManagedTeamFallback):
    def owner(self, name, peer=False, **kwargs):
        # Include the additional launch pair for the peer too.
        if peer:
            kwargs["fixed_primary"] = True
        return super().owner(name, peer=peer, **kwargs)

    def launch(self, name, **kwargs):
        if kwargs.get("peer"):
            # Never grant a peer the lead's selection switch.
            kwargs["fixed_primary"] = False
        return super().launch(name, **kwargs)

    def check_peer(self, direct, assign):
        self.display_reader = Path(sys.argv[1]).resolve()
        self.server.runtime_response = lambda count: native.response(text="worker response")
        endpoint = b"team/0123456789abcdef0123456789abcdef".ljust(256, b"\0")
        self.enterContext(patch("test_managed_team_irc.ENDPOINT", endpoint))
        lead, peer, _, lead_state = self.start_fixed_primary(direct)
        view, journal, *_ = peer
        config = journal.parents[3] / "frozen.ini"
        original = config.read_bytes()
        with closing(native.View(journal.parent)) as fresh:
            state = fresh.until("state")["state"]
        setup = self.public_display_setup(journal, startup=state["startup"],
                                          witness=self.watermark(view.states[0]))
        provider = state["provider"]
        revision = state["settings_revision"]

        def select(target, effort):
            return view.result(self.send_primary_selection(
                view, target, native.OTHER_MODEL, effort, revision))

        other = "codex-lb" if direct else "codex"
        self.assertEqual(select(other, "high")["status"], "rejected")
        self.assertEqual(select(provider, "low")["status"], "rejected")
        changed = select(provider, "high")
        self.assertEqual(changed["status"], "committed", changed)
        state = view.until("state", lambda row: row["state"]["seq"] >= changed["seq"])["state"]
        self.assertEqual(select(provider, "high")["status"], "rejected")
        self.assertEqual(lead[0].states[-1]["model"], lead_state["model"])
        if assign:
            self.send_room(lead, "@peer synthetic scoped task", self.joined_room(lead))
            state = self.idle_after_terminal(view, journal, changed)
            path, wire = self.server.calls[-1]
            self.assertEqual(path, native.CODEX_PATH + "/responses" if direct else native.GATEWAY_PATH)
            self.assertEqual((wire["model"], wire["reasoning"]["effort"]), (native.OTHER_MODEL, "high"))
            if not direct:
                page = self.public_display(journal, setup, [], self.watermark(state))
                self.assertEqual(page["type"], "protected_public_page")
        else:
            anchor = {"startup": state["startup"]}
            boundary = native.read_boundary(journal)
            for live in (False, True):
                page = self.protected(peer, boundary, anchor, live=live, reader=self.display_reader)
                self.assertEqual((page["type"], page.get("rows")), ("protected_turns_page", []))
            with patch.object(native, "BINARY", self.display_reader):
                snapshot = self.role_snapshot(peer, boundary, anchor)
                self.assertEqual((snapshot["type"], snapshot.get("rows")), ("protected_role_snapshot", []))
        self.assertEqual(config.read_bytes(), original)
        self.release_team(lead, peer)
        stopped, bound, proof, idle = self.seal(peer)
        startup = idle["startup"]
        if not assign:
            page = self.protected(stopped, bound, {"startup": startup}, sealed=bound, reader=self.display_reader)
            self.assertEqual((page["type"], page.get("rows")), ("protected_turns_page", []))
        self.assertTrue(proof["direct_covered"])
        paths = (journal.parent, journal.with_name("lock"), journal)
        prefix = ":".join(str(value) for path in paths
                          for value in (path.stat().st_dev, path.stat().st_ino))
        cut = (prefix + ":{seq}:{end}:{sha256}".format(**bound) +
               ":peer:{end}:{sha256}:{context_sha256}".format(**startup) +
               ":" + proof["auth_revision"])
        restored, *_ = self.launch("peer", root=journal.parents[3], resume=(journal.parent.name, cut),
                                   environment=self.environment, auth_dir=self.auth)
        self.assertEqual(restored.states[-1]["startup"], startup)
        self.assertEqual(tuple(restored.states[-1][key] for key in ("provider", "model", "effort")),
                         (provider, native.OTHER_MODEL, "high"))

    def test_idle_peer(self):
        self.check_peer(None, False)

    def test_idle_subscription_peer(self):
        self.check_peer(True, False)

    def test_gateway_peer(self):
        self.check_peer(None, True)

    def test_subscription_peer(self):
        self.check_peer(True, True)

    def private_reply(self, peer):
        self.server.gateway_handler = lambda handler, packet, count: handler.reply(
            native.tool_response(count, name="irc_send",
                                 arguments={"text": f"private reply {native.CODEX_KEY}"}))
        query = peer[0].result(peer[0].command("/query lead"))["selection"]
        self.send_room(peer, f"private question {native.CODEX_KEY}", query)
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            with closing(native.View(peer[1].parent)) as reader:
                state = reader.until("state")["state"]
                reader.send(type="irc_read", **self.chat_scope(reader, state, query))
                page = reader.until("irc_read")
            if page["status"] == "ok" and any(
                    row["text"] == "private reply <redacted:secret>" for row in page["rows"]):
                self.assert_masked(json.dumps(page))
                break
            time.sleep(.02)
        else:
            self.fail("lead did not answer the private message")
        self.server.gateway_handler = None
        path, wire = self.server.calls[-1]
        self.assertEqual(path, native.GATEWAY_PATH)
        self.assertEqual((wire["model"], wire["reasoning"]["effort"]), (native.OTHER_MODEL, "high"))
        self.assertNotIn("access_programs", wire)
        self.assertNotIn("previous_response_id", wire)
        self.assert_masked(json.dumps(wire))

    def switch(self, direct, return_to_launch):
        self.display_reader = Path(sys.argv[1]).resolve()
        self.server.runtime_response = lambda count: native.response(text="selected answer")
        lead, peer, initial, state = self.start_fixed_primary(direct)
        view, journal, *_ = lead
        config = journal.parents[3] / "frozen.ini"
        original_config = config.read_bytes()
        original_peer = tuple(peer[0].states[-1][key] for key in ("provider", "model", "effort"))
        setup = self.public_display_setup(journal, initial)
        inputs = [f"{initial}:{hashlib.sha256(lead[6].encode()).hexdigest()}\n"]
        for subscription in ([not direct, bool(direct)] if return_to_launch else [not direct]):
            provider = "codex" if subscription else "codex-lb"
            revision = state["settings_revision"]

            def select(effort):
                return view.result(self.send_primary_selection(
                    view, provider, native.OTHER_MODEL, effort, revision))

            self.assertEqual(select("low")["status"], "rejected")
            change = select("high")
            self.assertEqual(change["status"], "committed", change)
            self.assertEqual(change["applied"]["provider"], provider)
            state = view.until("state", lambda row: row["state"]["seq"] >= change["seq"])["state"]
            cut = self.watermark(state)
            self.assertEqual(select("high")["status"], "rejected")
            self.server.direct = subscription
            text = "next input on " + provider
            sent = view.result(view.submit(text))
            self.assertEqual(sent["status"], "committed")
            state = view.until("state", lambda row: not row["state"]["active"] and
                               row["state"]["last_completed_response"]["seq"] > sent["seq"])["state"]
            path, wire = self.server.calls[-1]
            self.assertEqual(path, native.CODEX_PATH + "/responses" if subscription else native.GATEWAY_PATH)
            self.assertEqual((wire["model"], wire["reasoning"]["effort"]), (native.OTHER_MODEL, "high"))
            self.assertNotIn("previous_response_id", wire)
            self.assertEqual(config.read_bytes(), original_config)
            self.assertEqual(tuple(peer[0].states[-1][key] for key in ("provider", "model", "effort")),
                             original_peer)
            anchor = {"initial": {"seq": initial, "id": lead[5]}}
            latest = self.protected(lead, self.watermark(state), anchor, reader=self.display_reader)
            self.assertEqual(latest["type"], "protected_turns_page")
            older = self.protected(lead, self.watermark(state), anchor, reader=self.display_reader,
                                   before=latest["proofs"][-1]["start"])
            self.assertEqual(older["type"], "protected_turns_page")
            if not direct:
                inputs.append(f"{sent['seq']}:{cut['end']}:{cut['sha256']}:{hashlib.sha256(text.encode()).hexdigest()}\n")
                page = self.public_display(journal, setup, inputs, self.watermark(state))
                self.assertEqual(page["type"], "protected_public_page")
                self.assertIn(text, [row.get("text") for row in page["rows"]])
                self.assertEqual(self.public_display(journal, setup, inputs[:-1], self.watermark(state))["type"],
                                 "coverage_hold")
        if not return_to_launch:
            self.private_reply(peer)
        self.release_team(lead, peer)
        _, cut, proof, _ = self.seal(lead)
        self.assertTrue(proof["direct_covered"])
        paths = (journal.parent, journal.with_name("lock"), journal)
        identities = ":".join(str(value) for path in paths
                              for value in (path.stat().st_dev, path.stat().st_ino))
        resume_cut = (identities + ":{seq}:{end}:{sha256}".format(**cut) +
                      f":{initial}:{lead[5]}:{proof['auth_revision']}")
        restored, *_ = self.launch("lead", root=journal.parents[3],
                                   resume=(journal.parent.name, resume_cut), auth_dir=self.auth,
                                   environment=self.environment, goal_policy=True,
                                   fixed_primary=True)
        self.assertEqual(tuple(restored.states[-1][key] for key in ("provider", "model", "effort")),
                         (provider, native.OTHER_MODEL, "high"))

    def test_gateway_to_subscription(self):
        self.switch(None, False)

    def test_subscription_to_gateway(self):
        self.switch(True, False)

    def test_gateway_return(self):
        self.switch(None, True)

    def test_subscription_return(self):
        self.switch(True, True)


class ColdProvider(native.ManagedTeamFallback):
    def start_fixed_primary(self, direct):
        lead, peer, initial, state = super().start_fixed_primary(direct)
        view, self.journal, *_ = lead
        change = view.result(self.send_primary_selection(
            view, "codex", native.OTHER_MODEL, "high", state["settings_revision"]))
        self.assertEqual(change["status"], "committed", change)
        state = view.until("state", lambda row: row["state"]["seq"] >= change["seq"])["state"]
        self.server.direct = True
        return lead, peer, initial, state

    def test_cold_subscription(self):
        # The native harness restarts both owners, rejoins the room and sends two inputs.
        self.check_recovery_owner_recut()
        requests = [(path, body) for path, body in self.server.calls if body is not None]
        self.assertEqual([path for path, _ in requests[-2:]], [native.CODEX_PATH + "/responses"] * 2)
        events = native.read_events(self.journal)
        boundary = next(event["seq"] for event in events if event["type"] == "context_recovery_boundary")
        turns = [event["seq"] for event in events if event["type"] == "turn_completed"
                 and event["seq"] > boundary]
        self.assertEqual(len(turns), 2)
        self.assertEqual([row["close"]["seq"] for row in self.turn_receipts(self.journal)
                          if row["close"]["seq"] > boundary], turns)


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0]] + ["TeamProvider." + name for name in vars(TeamProvider)
                                       if name.startswith("test_")] + ["ColdProvider.test_cold_subscription"])
