#!/usr/bin/env bash
# Offline tests for scripts/check-published-channels.sh with fake gh/git.

set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 1
cd "$ROOT" || exit 1

TMP=$(mktemp -d) || exit 1
trap 'rm -rf "$TMP"' EXIT

fail=0
pass() { printf '  ok    %s\n' "$*"; }
bad()  { printf '  FAIL  %s\n' "$*" >&2; fail=1; }

BIN="$TMP/bin"
mkdir -p "$BIN"

cat > "$BIN/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
R="$FAKE_STORE"
case "${1:-} ${2:-}" in
    "release view")
        tag=$3
        case "$*" in
            *isDraft*) cat "$R/$tag/draft" ;;
            *assets*) ls -1 "$R/$tag/assets" | sort ;;
            *) exit 2 ;;
        esac
        ;;
    "release download")
        tag=$3
        dir=""
        shift 3
        while [ $# -gt 0 ]; do
            case "$1" in
                --repo) shift 2 ;;
                --dir) dir=$2; shift 2 ;;
                *) shift ;;
            esac
        done
        mkdir -p "$dir"
        cp "$R/$tag/assets"/* "$dir"/
        ;;
    "release list")
        case "$*" in
            *isPrerelease*) awk '$2 != "true" { print $1 }' "$R/release-list" ;;
            *) awk '{ print $1 }' "$R/release-list" ;;
        esac
        ;;
    "api "*)
        printf '%s\n' "$(cat "$R/latest")"
        ;;
    *)
        echo "fake gh: unsupported: $*" >&2
        exit 2
        ;;
esac
EOF
chmod +x "$BIN/gh"

cat > "$BIN/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = clone ]; then
    # last positional arg is destination
    for last; do :; done
    dir=$last
    case "$*" in
        *"/whoisthat-bin.git"*) repo=whoisthat-bin ;;
        *"/whoisthat.git"*) repo=whoisthat ;;
        *) echo "fake git: unexpected clone URL: $*" >&2; exit 1 ;;
    esac
    mkdir -p "$dir"
    ver_var="FAKE_AUR_VER_${repo//-/_}"
    rel_var="FAKE_AUR_REL_${repo//-/_}"
    stale_var="FAKE_AUR_STALE_FIRST_${repo//-/_}"
    marker="$FAKE_STORE/stale-$repo"
    if [ -n "${!stale_var:-}" ] && [ ! -e "$marker" ]; then
        touch "$marker"
        ver="${!stale_var}"
    else
        ver="${!ver_var:-}"
    fi
    rel="${!rel_var:-1}"
    [ -n "$ver" ] || { echo "fake git: missing $ver_var" >&2; exit 1; }
    printf 'pkgver=%s\npkgrel=%s\n' "$ver" "$rel" > "$dir/PKGBUILD"
    exit 0
fi
echo "fake git: unsupported: $*" >&2
exit 2
EOF
chmod +x "$BIN/git"

export PATH="$BIN:$PATH"
export FAKE_STORE="$TMP/store"
AUR_RETRIES=1 AUR_RETRY_DELAY=0
export AUR_RETRIES AUR_RETRY_DELAY
export GITHUB_REPOSITORY="test/whoisthat"

write_release() {
    local tag=$1 version=$2 kind=$3
    local dir="$FAKE_STORE/$tag/assets" f
    rm -rf "${FAKE_STORE:?}/$tag"
    mkdir -p "$dir"
    if [ "$kind" = bundle ]; then
        for f in "whoisthat-linux-amd64.tar.gz" "whoisthat-linux-arm64.tar.gz" \
            "whoisthat_${version}-1_amd64.deb" "whoisthat_${version}-1_arm64.deb" \
            "whoisthat-${version}-1.x86_64.rpm" "whoisthat-${version}-1.aarch64.rpm"; do
            printf 'asset %s\n' "$f" > "$dir/$f"
        done
    else
        for f in "whoisthat-core-linux-amd64.tar.gz" "whoisthat-core-linux-arm64.tar.gz"; do
            printf 'asset %s\n' "$f" > "$dir/$f"
        done
    fi
    ( cd "$dir" && sha256sum -- * > SHA256SUMS )
    printf 'false\n' > "$FAKE_STORE/$tag/draft"
}

reset_fixture() {
    rm -rf "$FAKE_STORE"
    mkdir -p "$FAKE_STORE"
    write_release v1.2.3 1.2.3 bundle
    write_release core-v0.4.5 0.4.5 core
    printf 'v1.2.3\n' > "$FAKE_STORE/latest"
    printf 'v1.0.0 false\nv1.2.3 false\ncore-v0.4.5 false\n' > "$FAKE_STORE/release-list"
    export FAKE_AUR_VER_whoisthat=1.2.3 FAKE_AUR_VER_whoisthat_bin=1.2.3
    export FAKE_AUR_REL_whoisthat=1 FAKE_AUR_REL_whoisthat_bin=1
    export TAG=v1.2.3 CORE_TAG=core-v0.4.5 PKGREL=1
    export AUR_CHANNELS="aur,aur-bin"
}

run_check() {
    local out
    out="$TMP/out.log"
    ./scripts/check-published-channels.sh > "$out" 2>&1
    rc=$?
    cat "$out" > "$TMP/last.log"
    return "$rc"
}

echo "happy path"
reset_fixture
if run_check; then pass "all channels verified"; else bad "happy path failed: $(cat "$TMP/last.log")"; fi

echo "old tag backfill with no AUR update"
reset_fixture
write_release v1.0.0 1.0.0 bundle
write_release core-v0.4.0 0.4.0 core
printf 'v1.0.0 false\nv1.2.3 false\ncore-v0.4.0 false\ncore-v0.4.5 false\n' > "$FAKE_STORE/release-list"
export TAG=v1.0.0 CORE_TAG=core-v0.4.0 AUR_CHANNELS=""
if run_check; then pass "old tag accepted when Latest is newer"; else bad "old tag failed: $(cat "$TMP/last.log")"; fi

echo "prerelease does not define Latest"
reset_fixture
printf 'v1.2.3 false\nv1.3.0 true\n' >> "$FAKE_STORE/release-list"
if run_check; then pass "prerelease ignored for Latest"; else bad "prerelease broke Latest: $(cat "$TMP/last.log")"; fi

echo "pre-core-split bundle without core marker"
reset_fixture
export CORE_TAG="" AUR_CHANNELS=""
if run_check; then pass "missing core marker skipped"; else bad "missing core marker failed: $(cat "$TMP/last.log")"; fi

echo "draft release"
reset_fixture
write_release v1.2.3 1.2.3 bundle
printf 'true\n' > "$FAKE_STORE/v1.2.3/draft"
if run_check; then bad "draft accepted"; else
    grep -q "still a draft" "$TMP/last.log" && pass "draft rejected" || bad "wrong draft error"
fi

echo "missing asset"
reset_fixture
rm "$FAKE_STORE/v1.2.3/assets/whoisthat-linux-amd64.tar.gz"
if run_check; then bad "missing asset accepted"; else
    grep -q "asset set mismatch" "$TMP/last.log" && pass "missing asset rejected" || bad "wrong asset error"
fi

echo "bad checksum"
reset_fixture
printf 'tampered\n' >> "$FAKE_STORE/v1.2.3/assets/whoisthat-linux-amd64.tar.gz"
if run_check; then bad "bad checksum accepted"; else
    grep -q "SHA256SUMS verification failed" "$TMP/last.log" && pass "bad checksum rejected" || bad "wrong checksum error"
fi

echo "Latest mismatch"
reset_fixture
printf 'v1.2.2\n' > "$FAKE_STORE/latest"
if run_check; then bad "Latest mismatch accepted"; else
    grep -q "GitHub Latest" "$TMP/last.log" && pass "Latest mismatch rejected" || bad "wrong Latest error"
fi

echo "AUR pkgver mismatch"
reset_fixture
export FAKE_AUR_VER_whoisthat=9.9.9
if run_check; then bad "AUR mismatch accepted"; else
    grep -q "live pkgver=9.9.9" "$TMP/last.log" && pass "AUR mismatch rejected" || bad "wrong AUR error"
fi

echo "AUR propagation lag retries"
reset_fixture
export AUR_RETRIES=3 AUR_RETRY_DELAY=0
export FAKE_AUR_STALE_FIRST_whoisthat=0.1.2
if run_check; then pass "stale AUR pkgver retried"; else bad "stale AUR pkgver retry failed: $(cat "$TMP/last.log")"; fi
unset FAKE_AUR_STALE_FIRST_whoisthat
export AUR_RETRIES=1 AUR_RETRY_DELAY=0

echo "aur-bin AUR pkgver mismatch"
reset_fixture
export AUR_CHANNELS="aur-bin"
export FAKE_AUR_VER_whoisthat_bin=9.9.9
if run_check; then bad "aur-bin mismatch accepted"; else
    grep -q "whoisthat-bin: live pkgver=9.9.9" "$TMP/last.log" && pass "aur-bin mismatch rejected" || bad "wrong aur-bin AUR error"
fi

echo "only selected AUR repository checked"
reset_fixture
export AUR_CHANNELS="aur"
export FAKE_AUR_VER_whoisthat_bin=9.9.9
if run_check; then pass "unselected aur-bin ignored"; else bad "selected channel filter failed: $(cat "$TMP/last.log")"; fi

echo "invalid AUR pkgver"
reset_fixture
export FAKE_AUR_VER_whoisthat=not-a-version
if run_check; then bad "invalid pkgver accepted"; else
    grep -q "live pkgver=not-a-version" "$TMP/last.log" && pass "invalid pkgver rejected" || bad "wrong invalid pkgver error"
fi

echo
if [ "$fail" -ne 0 ]; then
    echo "check-published-channels tests FAILED" >&2
    exit 1
fi
echo "check-published-channels tests passed"
