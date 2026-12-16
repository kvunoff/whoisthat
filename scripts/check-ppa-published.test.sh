#!/usr/bin/env bash
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/root/dists/noble/main/binary-amd64" "$TMP/root/dists/resolute/main/binary-amd64"
printf 'Package: whoisthat\nVersion: 0.20.0-1~ubuntu24.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/noble/main/binary-amd64/Packages.gz"
printf 'Package: whoisthat\nVersion: 0.19.0-1~ubuntu26.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/resolute/main/binary-amd64/Packages.gz"

BIN="$TMP/bin"
mkdir -p "$BIN"
cat > "$BIN/gh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
state="${FAKE_GH_STATE:?}"
mkdir -p "$state"
printf '%s\n' "$*" >> "$state/calls"
case "${1:-} ${2:-}" in
    "label create")
        label=${3:-}
        if [ -n "${FAKE_GH_LABEL_CREATE_FAIL:-}" ]; then
            echo "simulated label create failure" >&2
            exit 1
        fi
        if [ -e "$state/label-$label" ]; then
            echo "label '$label' already exists" >&2
            exit 1
        fi
        : > "$state/label-$label"
        ;;
    "issue list")
        if [ -n "${FAKE_GH_LIST_FAIL:-}" ]; then
            echo "simulated issue list failure" >&2
            exit 1
        fi
        number=$(cat "$state/issue-number" 2>/dev/null || true)
        if [ -n "$number" ]; then
            printf '%s\n' "$number"
        fi
        ;;
    "issue create")
        if [ -n "${FAKE_GH_CREATE_FAIL:-}" ]; then
            echo "simulated issue create failure" >&2
            exit 1
        fi
        label=""
        prev=""
        for arg in "$@"; do
            if [ "$prev" = "--label" ]; then
                label=$arg
            fi
            prev=$arg
        done
        if [ -z "$label" ] || [ ! -e "$state/label-$label" ]; then
            echo "label '$label' does not exist" >&2
            exit 1
        fi
        number=$(cat "$state/issue-number" 2>/dev/null || true)
        if [ -z "$number" ]; then
            number=1
            printf '%s\n' "$number" > "$state/issue-number"
        fi
        printf 'created issue %s\n' "$number"
        ;;
    "issue comment")
        if [ -n "${FAKE_GH_COMMENT_FAIL:-}" ]; then
            echo "simulated issue comment failure" >&2
            exit 1
        fi
        ;;
    *)
        echo "fake gh: unsupported: $*" >&2
        exit 2
        ;;
esac
EOF
chmod +x "$BIN/gh"
export PATH="$BIN:$PATH"
export FAKE_GH_STATE="$TMP/gh"

pass=0
fail=0
pass() { pass=$((pass + 1)); }
bad() { printf 'FAIL %s\n' "$*" >&2; fail=$((fail + 1)); }

run_case() { # want_status label
    local want="$1" label="$2" got
    if CREATE_ISSUE=0 "$ROOT/scripts/check-ppa-published.sh" v0.20.0 "file://$TMP/root" >/dev/null 2>&1; then got=0; else got=1; fi
    if [ "$got" -eq "$want" ]; then pass; else
        printf 'FAIL %s want=%s got=%s\n' "$label" "$want" "$got" >&2; fail=$((fail + 1))
    fi
}

reset_gh() {
    rm -rf "$FAKE_GH_STATE"
    mkdir -p "$FAKE_GH_STATE"
}

run_issue_check() {
    CREATE_ISSUE=1 "$ROOT/scripts/check-ppa-published.sh" v0.20.0 "file://$TMP/root" \
        >"$TMP/out" 2>"$TMP/err"
    return $?
}

run_case 1 'resolute missing current version fails'
printf 'Package: whoisthat\nVersion: 0.20.0-1~ubuntu26.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/resolute/main/binary-amd64/Packages.gz"
run_case 0 'both series present passes'
printf 'Package: whoisthat\nVersion: 0.19.0-1~ubuntu26.04.1\nArchitecture: amd64\n\n' | gzip -c > "$TMP/root/dists/resolute/main/binary-amd64/Packages.gz"

reset_gh
if run_issue_check; then
    bad 'missing PPA should still exit nonzero after creating issue'
else
    if [ -e "$FAKE_GH_STATE/label-ppa-verify" ]; then pass; else bad 'ppa-verify label not created'; fi
    if grep -q '^label create ppa-verify ' "$FAKE_GH_STATE/calls"; then pass; else bad 'gh label create not invoked'; fi
    if grep -q '^issue create .*--label ppa-verify ' "$FAKE_GH_STATE/calls"; then pass; else bad 'issue not created with ppa-verify label'; fi
fi

if run_issue_check; then
    bad 'missing PPA should exit nonzero on second run'
else
    creates=$(grep -c '^issue create ' "$FAKE_GH_STATE/calls" || true)
    if [ "$creates" -eq 1 ]; then pass; else bad "duplicate issues created: $creates"; fi
    if grep -q '^issue comment 1 ' "$FAKE_GH_STATE/calls"; then pass; else bad 'existing issue not commented'; fi
fi

reset_gh
if FAKE_GH_LABEL_CREATE_FAIL=1 run_issue_check; then
    bad 'missing label failure should exit nonzero'
else
    if grep -q 'gh issue create failed' "$TMP/err"; then pass; else bad 'issue create error was swallowed with missing label'; fi
fi

reset_gh
if FAKE_GH_CREATE_FAIL=1 run_issue_check; then
    bad 'issue create failure should exit nonzero'
else
    if grep -q 'gh issue create failed' "$TMP/err"; then pass; else bad 'issue create error was swallowed'; fi
fi

reset_gh
if FAKE_GH_LIST_FAIL=1 run_issue_check; then
    bad 'issue list failure should exit nonzero'
else
    if grep -q 'gh issue list failed' "$TMP/err"; then pass; else bad 'issue list error was swallowed'; fi
    if grep -q '^issue create ' "$FAKE_GH_STATE/calls"; then bad 'issue created after list failure'; else pass; fi
fi

reset_gh
: > "$FAKE_GH_STATE/label-ppa-verify"
printf '1\n' > "$FAKE_GH_STATE/issue-number"
if FAKE_GH_COMMENT_FAIL=1 run_issue_check; then
    bad 'missing PPA should exit nonzero on comment failure'
else
    if grep -q 'gh issue comment failed' "$TMP/err"; then pass; else bad 'issue comment error was swallowed'; fi
    if grep -q '^issue create ' "$FAKE_GH_STATE/calls"; then bad 'duplicate issue created after comment failure'; else pass; fi
fi

if [ "$fail" -gt 0 ]; then
    printf 'check-ppa-published.test: %s passed, %s failed\n' "$pass" "$fail" >&2
    exit 1
fi
printf 'check-ppa-published.test: %s passed\n' "$pass"
