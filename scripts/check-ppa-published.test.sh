#!/usr/bin/env bash
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/root/dists/noble/main/binary-amd64" "$TMP/root/dists/resolute/main/binary-amd64"
printf 'Package: whoisthat\nVersion: 0.20.0-1~ubuntu24.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/noble/main/binary-amd64/Packages.gz"
printf 'Package: whoisthat\nVersion: 0.19.0-1~ubuntu26.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/resolute/main/binary-amd64/Packages.gz"

pass=0
fail=0
run_case() { # want_status label
    local want="$1" label="$2" got
    if CREATE_ISSUE=0 "$ROOT/scripts/check-ppa-published.sh" v0.20.0 "file://$TMP/root" >/dev/null 2>&1; then got=0; else got=1; fi
    if [ "$got" -eq "$want" ]; then pass=$((pass + 1)); else
        printf 'FAIL %s want=%s got=%s\n' "$label" "$want" "$got" >&2; fail=$((fail + 1))
    fi
}

run_case 1 'resolute missing current version fails'
printf 'Package: whoisthat\nVersion: 0.20.0-1~ubuntu26.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/resolute/main/binary-amd64/Packages.gz"
run_case 0 'both series present passes'

if [ "$fail" -gt 0 ]; then
    printf 'check-ppa-published.test: %s passed, %s failed\n' "$pass" "$fail" >&2
    exit 1
fi
printf 'check-ppa-published.test: %s passed\n' "$pass"
