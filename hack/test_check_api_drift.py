#!/usr/bin/env python3
"""Tests for check-api-drift.py's patch rules, against fixtures. Offline.

The scheduled drift check only proves anything if it fails on the changes it
exists to catch. Each case starts from the pinned fixture, makes one change a
newer patch could make, and asserts the checker's verdict through its CLI, the
same way the workflow runs it.

Run: python3 hack/test_check_api_drift.py
"""

from __future__ import annotations

import pathlib
import subprocess
import sys
import tempfile
import unittest

import yaml

HERE = pathlib.Path(__file__).resolve().parent
CHECKER = HERE / "check-api-drift.py"
PINNED = HERE / "testdata" / "api-drift" / "pinned.yml"


def run_patch_check(server: dict) -> subprocess.CompletedProcess:
    with tempfile.TemporaryDirectory() as tmp:
        candidate = pathlib.Path(tmp) / "server.yml"
        candidate.write_text(yaml.safe_dump(server))
        return subprocess.run(
            [sys.executable, str(CHECKER), "--pinned-client",
             "--baseline", str(PINNED), "--candidate", str(candidate)],
            capture_output=True, text=True, check=False)


class PatchRules(unittest.TestCase):
    def setUp(self) -> None:
        self.server = yaml.safe_load(PINNED.read_text())
        self.schemas = self.server["components"]["schemas"]

    def assertBreaks(self, mention: str) -> None:
        result = run_patch_check(self.server)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(mention, result.stdout)

    def assertCompatible(self) -> None:
        result = run_patch_check(self.server)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_identical_spec_is_compatible(self) -> None:
        self.assertCompatible()

    def test_new_optional_response_field_is_compatible(self) -> None:
        # The generated client keeps unknown properties aside; it does not fail.
        self.schemas["Application"]["properties"]["new_field"] = {"type": "string"}
        self.assertCompatible()

    def test_new_enum_value_breaks(self) -> None:
        self.schemas["PolicyEngineMode"]["enum"].append("most")
        self.assertBreaks("PolicyEngineMode: enum values added")

    def test_removed_enum_value_breaks(self) -> None:
        self.schemas["PolicyEngineMode"]["enum"].remove("any")
        self.assertBreaks("PolicyEngineMode: enum values removed")

    def test_required_response_field_made_optional_breaks(self) -> None:
        self.schemas["Application"]["required"].remove("slug")
        self.assertBreaks("Application.slug: no longer required")

    def test_required_response_field_removed_breaks(self) -> None:
        self.schemas["Application"]["required"].remove("slug")
        del self.schemas["Application"]["properties"]["slug"]
        self.assertBreaks("Application.slug: removed")

    def test_newly_required_request_field_breaks(self) -> None:
        request = self.schemas["ApplicationRequest"]
        request["properties"]["name"] = {"type": "string"}
        request["required"].append("name")
        self.assertBreaks("ApplicationRequest.name: newly required")

    def test_newly_required_response_field_is_compatible(self) -> None:
        # Required in responses only constrains the server; the pinned client
        # does not know the field and keeps it aside.
        self.schemas["Application"]["properties"]["extra"] = {"type": "string"}
        self.schemas["Application"]["required"].append("extra")
        self.assertCompatible()


if __name__ == "__main__":
    unittest.main(verbosity=2)
