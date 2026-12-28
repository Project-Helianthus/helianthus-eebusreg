import os
import re
import subprocess
import sys
import tempfile
import textwrap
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

    def test_matrix_cannot_leave_a_part_out_or_add_one(self):
        listed = "        part: [static, race-root, race-rest, race-tag]\n"
        for added in (
            "        exclude:\n          - part: race-tag\n",
            "        exclude: [{part: static}]\n",
            "      # a comment\n        exclude: [{part: race-rest}]\n",
            "        include:\n          - part: more\n",
        ):
            with self.subTest(added=added):
                found = self.findings(listed, listed + added)
                self.assertIn("the part list alone", found)

    def test_part_step_and_its_check_cannot_change(self):
        run_if = "      - id: part\n        if: github.event_name != 'pull_request' || needs.validate-route.outputs.suppress != 'true'\n"
        guard = 'test "$SUPPRESSED" = true || test "$OUTCOME" = success\n'
        for old, new in (
            (run_if, run_if.rstrip("\n") + " && matrix.part != 'race-tag'\n"),
            ("        if: ${{ always() }}\n        env:\n          OUTCOME:", "        env:\n          OUTCOME:"),
            (guard, guard + "        continue-on-error: true\n"),
        ):
            with self.subTest(new=new):
                self.assertIn("differs from PART_STEPS", self.findings(old, new))


class WorkflowTest(unittest.TestCase):
    def job(self, name):
        body = WORKFLOW.split(f"\n  {name}:\n", 1)[1]
        return re.split(r"\n  (?=\S)", body, maxsplit=1)[0]

    def test_one_routing_decision_for_all_parts(self):
        route, parts = self.job("validate-route"), self.job("validate-part")
        self.assertEqual(route.count("routing.py read-result"), 1)
        self.assertIn("suppress: ${{ steps.route.outputs.suppress }}", route)
        self.assertIn("needs: validate-route\n", parts)
        self.assertNotIn("read-result", parts)
        self.assertNotIn("steps.route.", parts)
        self.assertEqual(parts.count("needs.validate-route.outputs.suppress != 'true'"), 2)

    def test_part_that_did_not_succeed_is_red_unless_suppressed(self):
        step = self.job("validate-part").split("- name: Check that the part ran\n", 1)[1]
        step = step.split("\n      - ", 1)[0]
        self.assertIn("if: ${{ always() }}\n", step)
        self.assertIn("OUTCOME: ${{ steps.part.outcome }}\n", step)
        self.assertIn(
            "SUPPRESSED: ${{ github.event_name == 'pull_request'"
            " && needs.validate-route.outputs.suppress == 'true' }}\n", step)
        command = textwrap.dedent(step.split("run: |\n", 1)[1])
        for suppressed, outcome, green in (
            ("false", "success", True),
            ("false", "skipped", False),
            ("false", "failure", False),
            ("false", "cancelled", False),
            ("false", "", False),
            ("true", "skipped", True),
        ):
            with self.subTest(suppressed=suppressed, outcome=outcome):
                completed = subprocess.run(
                    ["bash", "-e", "-c", command],
                    env=dict(os.environ, SUPPRESSED=suppressed, OUTCOME=outcome),
                    capture_output=True, text=True, timeout=60)
                self.assertEqual(completed.returncode == 0, green, completed.stderr)

    def test_parts_are_checked_outside_the_matrix(self):
        route = self.job("validate-route")
        self.assertIn("run: python3 -B scripts/check_ci_parts.py", route)
        self.assertNotIn("strategy:", route)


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
