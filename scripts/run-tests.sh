#!/usr/bin/env bash
# Every self-contained scripts/*.test.sh, then the init-detect check.
#
# ipc-e2e needs built binaries and runs via `make test-e2e`, so it is skipped
# here. Failures are collected: one broken script does not hide the others.
# Each test gets a timeout (TEST_TIMEOUT, default 180s) so one hung script
# cannot eat the whole CI job timeout and hide the remaining tests.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 1

TIMEOUT="${TEST_TIMEOUT:-180}"
run_one() {
    if command -v timeout >/dev/null 2>&1; then
        timeout "$TIMEOUT" "$@"
    else
        "$@"
    fi
}

fail=0
for t in scripts/*.test.sh; do
    case $t in scripts/ipc-e2e.test.sh) continue ;; esac
    printf '\n== %s ==\n' "$t"
    run_one "$t" || { rc=$?; printf '%s: exit %s (timeout=%ss)\n' "$t" "$rc" "$TIMEOUT" >&2; fail=1; }
done

printf '\n== scripts/check-dinit.sh ==\n'
run_one ./scripts/check-dinit.sh || fail=1

exit $fail
