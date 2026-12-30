"""An inspected upload must leave the next turn and chat history available."""

import base64
import json
from pathlib import Path
import sys
import unittest

# test_session_view consumes the writer argument during import.
writer, reader = map(lambda value: Path(value).resolve(), sys.argv[1:])
import test_managed_team_fallback as native


class ImageHistory(native.ManagedTeamFallback):
    def test_view_image(self):
        self.assertEqual(native.BINARY, writer)
        self.assertNotEqual(writer, reader)
        image = Path(self.auth).parent / "sample.png"
        image.write_bytes(base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAIAAAACACAIAAABMXPacAAABGUlEQVR4nO3RQQ2DAAAEQSzUJLaR0irgQ0jvsXNZAZfM8bXpjvWB+gCMB2A8AOMBGA/AeADGAzAegPEAjAdgPADjARgPwHgAxgMw3hOAz3npLgAA2gEA0A4AgHYAALQDAKAdAADtAABoBwBAOwAA2gEA0A4AgHYAALQDAKAdAADtAABoBwBAOwAA2gEA0A4AgHYAALQDAKAdAADtAABoBwBAOwAA2gEA0A4AgHYAALQDAKAdAADtAABoBwBAOwAA2gEA0A4AgHYAALQDAKAdAADtAABoBwBAOwAA2gEA0A4AgHYAALQDAKAdAADtAABo9w8Ae3EAxgMwHoDxAIwHYDwA4wEYD8B4AMYDMB6A8QCMB2A8AOMBGO8HR50HZTXPDzUAAAAASUVORK5CYII="))
        self.server.runtime_response = lambda _: native.response(text="Ready")
        lead, peer, initial, _ = self.start_fixed_primary(None)
        view, journal, *_ = lead
        start = len(self.server.calls)
        replies = iter([native.tool_response(1, name="view_image", arguments={"path": str(image)}),
                        native.response(text="Blue square"), native.response(text="Next answer")])
        self.server.runtime_response = lambda _: next(replies)
        for text, answer in (("Inspect the image", "Blue square"), ("Continue", "Next answer")):
            receipt = view.result(view.submit(text))
            self.assertEqual(receipt["status"], "committed")
            state = self.idle_after_terminal(view, journal, receipt)
            calls = [body for path, body in self.server.calls[start:] if path.endswith("/responses")]
            self.assertIn("input_image", json.dumps(calls[1]["input"]))
            page = self.protected(lead, self.watermark(state),
                                  {"initial": {"seq": initial, "id": lead[5]}},
                                  reader=reader)
            self.assertEqual(page["type"], "protected_turns_page", page.get("reason"))
            self.assertIn(answer, [row["text"] for row in page["rows"]])
            self.assertNotIn("data:image", json.dumps(page))


if __name__ == "__main__":
    unittest.main(argv=[sys.argv[0], "ImageHistory.test_view_image"])
