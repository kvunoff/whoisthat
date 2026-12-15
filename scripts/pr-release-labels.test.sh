#!/usr/bin/env bash
# Offline tests for scripts/pr-release-labels.sh.

set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 1
cd "$ROOT" || exit 1

TMP=$(mktemp -d) || exit 1
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { printf '  ok    %s\n' "$*"; }
bad()  { printf '  FAIL  %s\n' "$*" >&2; fail=1; }

expect_label() {
    local title=$1 files=$2 want=$3 got
    if [ -n "$files" ]; then
        printf '%s\n' "$files" > "$TMP/files"
        got=$(./scripts/pr-release-labels.sh compute "$title" "$TMP/files")
    else
        got=$(./scripts/pr-release-labels.sh compute "$title")
    fi
    if [ "$got" = "$want" ]; then pass "$title -> ${want:-none}"; else bad "$title: got '$got', want '$want'"; fi
}

expect_label "fix(core): broken lock" "" "bug"
expect_label "feat(client): new screen" "" "enhancement"
expect_label "docs: clarify tun" "" "documentation"
expect_label "style: rustfmt" "" "internal"
expect_label "build: update workflow" "" "internal"
expect_label "ci: pin action" "" "internal"
expect_label "test: add parser test" "" "internal"
expect_label "chore: tidy" "" "internal"
expect_label "refactor: extract helper" "" "internal"
expect_label "perf: faster parse" "" "internal"
expect_label "revert: bad change" "" "internal"

expect_label "build(deps): bump actions" "README.md" "dependencies"
expect_label "build(deps): bump actions" "" "dependencies"
expect_label "Bump actions/checkout from 6 to 7" "" "dependencies"
expect_label "fix: bump lockfile" "Cargo.lock" "dependencies"
expect_label "fix: update go module" "core/core/go.mod" "dependencies"
expect_label "build: update workflow" ".github/workflows/ci.yml" "internal"

expect_label "fix: docs typo" "docs/networking/dns.md" "documentation"
expect_label "fix: update readme" "README.md" "documentation"
expect_label "fix: docs and code" $'docs/networking/dns.md\nsrc/main.rs' "bug"
expect_label "feat: mixed" $'docs/networking/dns.md\nsrc/main.rs' "enhancement"
expect_label "unknown: no type" "" ""

printf '\nrelease label check\n'
if ./scripts/pr-release-labels.sh check "bug"; then pass "bug accepted"; else bad "bug rejected"; fi
if ./scripts/pr-release-labels.sh check "tui, feature, ignore-for-release"; then pass "ignore-for-release accepted"; else bad "ignore-for-release rejected"; fi
if ./scripts/pr-release-labels.sh check "internal"; then pass "internal accepted"; else bad "internal rejected"; fi
if ./scripts/pr-release-labels.sh check "tui, documentation"; then pass "documentation accepted"; else bad "documentation rejected"; fi
if ./scripts/pr-release-labels.sh check "tui, question" 2>"$TMP/err"; then
    bad "unrelated labels accepted"
else
    grep -q "missing release label" "$TMP/err" && pass "missing label rejected" || bad "wrong missing-label error"
fi

printf '\n'
if [ "$fail" -ne 0 ]; then
    echo "pr-release-labels tests FAILED" >&2
    exit 1
fi
echo "pr-release-labels tests passed"
