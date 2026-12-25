"""Run with the reader's tests on PYTHONPATH and the writer and reader as arguments."""

import hashlib
from pathlib import Path
import sys
import unittest

import test_managed_team_fallback as native


class Selection(native.ManagedTeamFallback):
    def test_selection_display(self):
        self.display_reader = Path(sys.argv[1]).resolve()
        self.server.gateway_handler = lambda handler, *_: handler.reply(native.response(text="answer"))
        lead, _, initial, state = self.start_fixed_primary(None)
        view, journal, *_ = lead
        setup = self.public_display_setup(journal, initial)
        inputs = [f"{initial}:{hashlib.sha256(lead[6].encode()).hexdigest()}\n"]
        first = self.public_display(journal, setup, inputs, self.watermark(state))
        self.assertEqual(first["type"], "protected_public_page")
        change = self.send_primary_selection(view, "codex-lb", native.OTHER_MODEL, "high",
                                             state["settings_revision"])
        receipt = view.result(change)
        self.assertEqual(receipt["status"], "committed")
        state = view.until("state", lambda row: row["state"]["seq"] >= receipt["seq"])["state"]
        cut = self.watermark(state)
        selected = self.public_display(journal, setup, inputs, cut)
        self.assertEqual(selected["type"], "protected_public_page")
        self.assertEqual(selected["rows"], first["rows"])

        text = "next turn with the selected model"
        sent = view.result(view.submit(text))
        self.assertEqual(sent["status"], "committed")
        state = view.until("state", lambda row: not row["state"]["active"] and
                           row["state"]["last_completed_response"]["seq"] > sent["seq"])["state"]
        inputs.append(f"{sent['seq']}:{cut['end']}:{cut['sha256']}:{hashlib.sha256(text.encode()).hexdigest()}\n")
        page = self.public_display(journal, setup, inputs, self.watermark(state))
        self.assertEqual(page["type"], "protected_public_page")
        self.assertIn(text, [row.get("text") for row in page["rows"]])
        self.assertEqual(self.public_display(journal, setup, inputs[:-1], self.watermark(state))["type"],
                         "coverage_hold")


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0], "Selection.test_selection_display"])
