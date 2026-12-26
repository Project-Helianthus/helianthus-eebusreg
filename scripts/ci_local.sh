#!/usr/bin/env bash
# Without an argument every step runs. With the name of a part only the steps of
# that part run: GitHub runs the parts side by side (.github/workflows/ci.yml).
# A step is a step_* function and one "step <part> <function>" line at the end.
# scripts/check_ci_parts.py fails when a step belongs to no part or to two, or
# when the workflow does not run exactly these parts.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"
export GOWORK=off
export GOTOOLCHAIN=local

parts="static race-root race-rest race-tag"
selected="${1:-}"

require_known_part() {
  [ "$#" -eq 0 ] && return 0
  if [ "$#" -eq 1 ]; then
    for part in $parts; do
      [ "$part" = "$selected" ] && return 0
    done
  fi
  echo "usage: $0 [part], part is one of: $parts" >&2
  exit 2
}

step() {
  if [ -z "$selected" ] || [ "$selected" = "$1" ]; then
    "$2"
  fi
}

git_grep_checked() {
  set +e
  git grep "$@"
  status=$?
  set -e
  case "$status" in
    0) return 0 ;;
    1) return 1 ;;
    *)
      echo "git grep failed with status $status" >&2
      exit "$status"
      ;;
  esac
}

# The race run is split by package: these two have a part of their own and
# every other package, a new one included, belongs to the part race-rest.
root_race_packages() {
  go list -race . ./internal/eebusservicebridge
}

step_terminology() {
  echo "==> terminology gate"
  if git_grep_checked -nIwiE 'm[a]ster|s[l]ave' -- ':!vendor/'; then
    echo "Found legacy terminology."
    exit 1
  fi
}

step_ci_parts() {
  echo "==> CI parts"
  python3 -B scripts/check_ci_parts.py
  python3 -B -m unittest discover -s scripts/tests -p test_ci_parts.py
}

step_toolchain_boundary() {
  echo "==> toolchain boundary proof"
  ./scripts/toolchain_boundary_proof.sh
}

step_api_boundary() {
  ./scripts/api_boundary_gate.sh
}

step_api_boundary_manifest() {
  echo "==> API boundary manifest artifact"
  manifest_dir="$(mktemp -d)"
  cleanup_manifest() {
    rm -rf "$manifest_dir"
  }
  trap cleanup_manifest EXIT
  manifest_path="$manifest_dir/api-boundary.json"
  ./scripts/api_boundary_gate.sh -manifest "$manifest_path"
  if [ ! -s "$manifest_path" ]; then
    echo "API boundary manifest artifact was not generated."
    exit 1
  fi
  cleanup_manifest
  trap - EXIT
}

step_internal_package_allowance() {
  echo "==> internal package allowance smoke"
  mkdir -p internal
  tmp_internal="$(mktemp -d internal/boundary-smoke-XXXXXX)"
  cleanup() {
    rm -rf "$tmp_internal"
  }
  trap cleanup EXIT
  cat > "$tmp_internal/doc.go" <<'GO'
package facade
GO
  ./scripts/api_boundary_gate.sh
  cleanup
  trap - EXIT
}

step_public_api_negative() {
  echo "==> public API boundary negative smoke"
  tmp_bad="boundary_negative_smoke.go"
  cat > "$tmp_bad" <<'GO'
package eebusruntime

type (
	SpineProjection struct{}
)

func AcceptPairing() {}
GO
  if ./scripts/api_boundary_gate.sh >/tmp/eebusreg-boundary-negative.out 2>&1; then
    cat /tmp/eebusreg-boundary-negative.out
    rm -f "$tmp_bad" /tmp/eebusreg-boundary-negative.out
    echo "Boundary gate accepted forbidden public API smoke fixture."
    exit 1
  fi
  rm -f "$tmp_bad" /tmp/eebusreg-boundary-negative.out
}

step_gofmt() {
  echo "==> gofmt"
  unformatted="$(git ls-files '*.go' | xargs -n 50 gofmt -l || true)"
  if [ -n "$unformatted" ]; then
    echo "gofmt required for:"
    echo "$unformatted"
    exit 1
  fi
}

step_vet() {
  echo "==> go vet"
  go vet ./...
}

step_build() {
  echo "==> go build"
  go build ./...
}

# A full run tests these packages within ./... in step_race_rest.
step_race_root() {
  [ -n "$selected" ] || return 0
  echo "==> go test (race, root and SHIP bridge packages)"
  listed="$(root_race_packages)"
  # shellcheck disable=SC2086 # one argument per package
  go test -race -count=1 -timeout 30m $listed
}

step_race_rest() {
  echo "==> go test (race)"
  if [ -z "$selected" ]; then
    go test -race -count=1 -timeout 30m ./...
    return
  fi
  listed="$(root_race_packages)"
  all="$(go list -race ./...)"
  rest="$(grep -vxF "$listed" <<<"$all")"
  # shellcheck disable=SC2086 # one argument per package
  go test -race -count=1 -timeout 30m $rest
}

step_race_tag() {
  echo "==> go test (race, tag vehicle_peer_fixture)"
  go test -race -count=1 -timeout 30m -tags vehicle_peer_fixture . ./driver
}

require_known_part "$@"

step static step_terminology
step static step_ci_parts
step static step_toolchain_boundary
step static step_api_boundary
step static step_api_boundary_manifest
step static step_internal_package_allowance
step static step_public_api_negative
step static step_gofmt
step static step_vet
step static step_build
step race-root step_race_root
step race-rest step_race_rest
step race-tag step_race_tag
