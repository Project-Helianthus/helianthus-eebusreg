import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import check_ci_parts

SCRIPT = (ROOT / check_ci_parts.SCRIPT).read_text(encoding="utf-8")
WORKFLOW = (ROOT / check_ci_parts.WORKFLOW).read_text(encoding="utf-8")

# Stands for the go command: it lists the packages of an invented module and
# records each test run.
GO = """#!/usr/bin/env bash
case "$*" in
  "list -race . ./internal/eebusservicebridge")
    printf '%s\\n' example.test/m example.test/m/internal/eebusservicebridge ;;
  "list -race ./...")
    printf '%s\\n' example.test/m example.test/m/added \\
      example.test/m/internal/eebusservicebridge example.test/m/internal/eebusservicebridge/added ;;
  test*) echo "$*" >>"$GO_LOG" ;;
  *) exit 1 ;;
esac
"""


class StepsTest(unittest.TestCase):
    def findings(self, old, new, script=SCRIPT, workflow=WORKFLOW):
        self.assertIn(old, script + workflow)
        return "\n".join(check_ci_parts.check(script.replace(old, new), workflow.replace(old, new)))

    def test_repository_has_no_finding(self):
        self.assertEqual(check_ci_parts.check(SCRIPT, WORKFLOW), [])

    def test_step_without_a_part(self):
        self.assertIn("step_vet: belongs to no part", self.findings("step static step_vet\n", ""))
        self.assertIn("'other' is not one", self.findings("step static step_vet\n", "step other step_vet\n"))

    def test_step_in_two_parts(self):
        found = self.findings("step static step_vet\n", "step static step_vet\nstep race-tag step_vet\n")
        self.assertIn("step_vet: belongs to 2 parts", found)

    def test_command_outside_a_step(self):
        for added in ("go vet ./...", "if true; then", "step static step_vet || true"):
            with self.subTest(added=added):
                found = self.findings("step static step_vet\n", "step static step_vet\n" + added + "\n")
                self.assertIn("command outside a step", found)

    def test_workflow_runs_exactly_the_parts(self):
        for changed in ("[static, race-root, race-rest]", "[static, race-root, race-rest, race-tag, more]"):
            with self.subTest(matrix=changed):
                found = self.findings("[static, race-root, race-rest, race-tag]", changed)
                self.assertIn("the matrix runs", found)


class RacePackagesTest(unittest.TestCase):
    def runs(self, part):
        with tempfile.TemporaryDirectory() as scratch:
            go = Path(scratch) / "go"
            go.write_text(GO, encoding="utf-8")
            go.chmod(0o755)
            log = Path(scratch) / "log"
            env = dict(os.environ, PATH=scratch + os.pathsep + os.environ["PATH"], GO_LOG=str(log))
            subprocess.run(
                ["bash", str(ROOT / check_ci_parts.SCRIPT), part],
                env=env, check=True, capture_output=True, text=True, timeout=60)
            return log.read_text(encoding="utf-8").splitlines()

    def test_each_package_is_in_exactly_one_race_part(self):
        flags = "test -race -count=1 -timeout 30m "
        self.assertEqual(
            self.runs("race-root"),
            [flags + "example.test/m example.test/m/internal/eebusservicebridge"])
        self.assertEqual(
            self.runs("race-rest"),
            [flags + "example.test/m/added example.test/m/internal/eebusservicebridge/added"])

    def test_unknown_part_is_refused(self):
        completed = subprocess.run(
            ["bash", str(ROOT / check_ci_parts.SCRIPT), "static race-tag"],
            capture_output=True, text=True, timeout=60)
        self.assertEqual(completed.returncode, 2, completed.stderr)


if __name__ == "__main__":
    unittest.main()
