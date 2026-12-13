#!/usr/bin/env bash
set -uo pipefail

SCRIPT=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-docs-changed.sh
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
cd "$TMP" || exit 1
git init -q -b main
git config user.email test@example.com
git config user.name test
printf 'base\n' > base.txt
git add . && git commit -qm base
BASE=$(git rev-parse HEAD)
git checkout -qb pr

pass=0
fail=0
expect() { # want_status label
    local want="$1" label="$2" got
    if "$SCRIPT" "$BASE" >/dev/null 2>&1; then got=0; else got=1; fi
    if [ "$got" -eq "$want" ]; then pass=$((pass + 1)); else
        printf 'FAIL %s: want=%s got=%s\n' "$label" "$want" "$got" >&2; fail=$((fail + 1))
    fi
}
reset_pr() { git checkout -q main; git branch -qD pr; git checkout -qb pr; }

mkdir -p src
printf 'x\n' > src/main.rs
git add . && git commit -qm 'code only'
expect 1 'code without docs fails'

mkdir -p docs
printf 'x\n' > docs/page.md
git add . && git commit -qm 'docs'
expect 0 'code with docs passes'
PR_LABELS='no-docs' expect 0 'no-docs label passes (still has docs)'

reset_pr
mkdir -p core/core/lib/x
printf 'x\n' > core/core/lib/x/x.go
git add . && git commit -qm 'core only'
expect 1 'core without docs fails'
if PR_LABELS='bug,no-docs' "$SCRIPT" "$BASE" >/dev/null 2>&1; then pass=$((pass + 1)); else
    printf 'FAIL no-docs override\n' >&2; fail=$((fail + 1))
fi

reset_pr
mkdir -p core/core/lib
printf 'x\n' > core/core/lib/x_test.go
git add . && git commit -qm 'test only'
expect 0 'test-only change passes'

reset_pr
printf 'x\n' > docs2.md
mkdir -p docs
printf 'x\n' > docs/page.md
git add . && git commit -qm 'docs only'
expect 0 'docs only passes'

if [ "$fail" -gt 0 ]; then
    printf 'check-docs-changed.test: %s passed, %s failed\n' "$pass" "$fail" >&2
    exit 1
fi
printf 'check-docs-changed.test: %s passed\n' "$pass"
