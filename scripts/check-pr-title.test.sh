#!/usr/bin/env bash
set -uo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 1

pass=0
fail=0
check() { # expected_status title
    local want="$1" title="$2" got
    if ./scripts/check-pr-title.sh "$title" >/dev/null 2>&1; then got=0; else got=1; fi
    if [ "$got" -eq "$want" ]; then
        pass=$((pass + 1))
    else
        printf 'FAIL want=%s got=%s title=%s\n' "$want" "$got" "$title" >&2
        fail=$((fail + 1))
    fi
}

check 0 'feat(core): require HTTPS for subscription transport'
check 0 'fix: bound subscription refresh downloads'
check 0 'docs: document HTTPS-only deeplinks'
check 0 'build(deps): update serde_json to 1.0.157'
check 0 'style: rustfmt'
check 0 'feat(core)!: remove legacy IPC field'
check 0 'revert: fix(core): bad change'
check 1 'Make whoisthat-core a standalone VPN daemon'
check 1 'v0.20.0: HTTPS-only subscriptions'
check 1 'feat(core) require HTTPS'
check 1 'unknown(core): something'
check 1 ''

if [ "$fail" -gt 0 ]; then
    printf 'check-pr-title.test: %s passed, %s failed\n' "$pass" "$fail" >&2
    exit 1
fi
printf 'check-pr-title.test: %s passed\n' "$pass"
