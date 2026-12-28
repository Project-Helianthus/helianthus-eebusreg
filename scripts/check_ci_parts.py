#!/usr/bin/env python3
"""Check the parts of scripts/ci_local.sh and of the job that runs them.

Every step belongs to exactly one part: all work is in functions, every step_*
function has exactly one "step <part> <function>" line, and nothing else runs
at the top level of the script. The workflow's matrix is the list of the
script's parts and nothing else (no exclude or include), so no part is left out
on GitHub. The step that runs a part and the step that fails when it did not
succeed stand as written here.
"""
import re
import sys
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = "scripts/ci_local.sh"
WORKFLOW = ".github/workflows/ci.yml"
# The only commands that run whatever part is selected.
PRELUDE = frozenset({
    "set -euo pipefail",
    'repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"',
    'cd "$repo_root"',
    "export GOWORK=off",
    "export GOTOOLCHAIN=local",
    'selected="${1:-}"',
    'require_known_part "$@"',
})
# The two steps of the job, up to the step that follows them.
PART_STEPS = """\
      - id: part
        if: github.event_name != 'pull_request' || needs.validate-route.outputs.suppress != 'true'
        run: HELIANTHUS_EEBUSREG_MAX_GO_VERSION=1.22 GOTOOLCHAIN=local ./scripts/ci_local.sh ${{ matrix.part }}
      # A skipped step leaves its job green: unless routing suppresses the
      # parts, this one is red when its part did not run and succeed.
      - name: Check that the part ran
        if: ${{ always() }}
        env:
          OUTCOME: ${{ steps.part.outcome }}
          SUPPRESSED: ${{ github.event_name == 'pull_request' && needs.validate-route.outputs.suppress == 'true' }}
        run: |
          echo "part: $OUTCOME, suppressed: $SUPPRESSED"
          test "$SUPPRESSED" = true || test "$OUTCOME" = success
      - name: Generate API boundary manifest
"""
PARTS = re.compile(r'parts="([a-z -]+)"')
FUNCTION = re.compile(r"(\w+)\(\) \{")
STEP = re.compile(r"step (\S+) (step_\w+)")
MATRIX_PARTS = re.compile(r"part: \[([^\]]*)\]")


def matrix_lines(workflow):
    """Return the lines of every matrix block, without comments and blank lines."""
    found, depth = [], None
    for line in workflow.splitlines():
        text = line.strip()
        if not text or text.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if depth is None or indent <= depth:
            depth = indent if text.startswith("matrix:") else None
        if depth is not None:
            found.append(text)
    return found


def check(script, workflow):
    """Return one finding per problem, and none for a correct pair."""
    findings, parts, defined, steps = [], [], [], []
    inside = False
    for number, line in enumerate(script.splitlines(), 1):
        if inside:
            inside = line != "}"
        elif FUNCTION.fullmatch(line):
            inside = True
            defined.append(FUNCTION.fullmatch(line)[1])
        elif PARTS.fullmatch(line):
            parts.extend(PARTS.fullmatch(line)[1].split())
        elif STEP.fullmatch(line):
            steps.append(STEP.fullmatch(line).groups())
        elif line and not line.startswith("#") and line not in PRELUDE:
            findings.append(f"{SCRIPT}:{number}: command outside a step: {line.strip()}")

    used = Counter(name for _part, name in steps)
    functions = [name for name in defined if name.startswith("step_")]
    for name in sorted(set(functions) | set(used)):
        if functions.count(name) != 1:
            findings.append(f"{name}: defined {functions.count(name)} times")
        if used[name] == 0:
            findings.append(f"{name}: belongs to no part")
        if used[name] > 1:
            findings.append(f"{name}: belongs to {used[name]} parts")
    for part, name in steps:
        if part not in parts:
            findings.append(f"{name}: belongs to no part, {part!r} is not one")
    for part in parts:
        if part not in {used_part for used_part, _name in steps}:
            findings.append(f"part {part}: has no step")
    if workflow.count(PART_STEPS) != 1:
        findings.append(f"{WORKFLOW}: the step of a part or the check that it ran differs from PART_STEPS")

    matrix = matrix_lines(workflow)
    listed = None
    if len(matrix) == 2 and matrix[0] == "matrix:":
        listed = MATRIX_PARTS.fullmatch(matrix[1])
    if listed is None:
        findings.append(f"{WORKFLOW}: one matrix with the part list alone is required, found {matrix}")
        return findings
    run = [part.strip() for part in listed[1].split(",")]
    if not parts or sorted(run) != sorted(parts):
        findings.append(f"{WORKFLOW}: the matrix runs {run}, {SCRIPT} has {parts}")
    return findings


def main():
    findings = check(
        (ROOT / SCRIPT).read_text(encoding="utf-8"),
        (ROOT / WORKFLOW).read_text(encoding="utf-8"),
    )
    for finding in findings:
        print(finding)
    print(f"CI parts: {len(findings)} findings")
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main())
