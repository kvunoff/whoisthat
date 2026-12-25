#!/usr/bin/env bash
#
# Offline tests for install.sh: pure functions, argument parsing, the package
# manager dispatch and as_target. Nothing here installs packages, downloads
# files or touches /usr/local.

set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 1

fail=0
pass() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*" >&2; fail=1; }
assert_eq() {
    if [ "$1" = "$2" ]; then pass "$3"; else bad "$3: '$1' != '$2'"; fi
}
assert_contains() {
    case "$1" in
        *"$2"*) pass "$3" ;;
        *) bad "$3 (missing '$2')" ;;
    esac
}
assert_empty() {
    if [ -z "$1" ]; then pass "$2"; else bad "$2 (unexpected '$1')"; fi
}

# install.sh enables errexit; keep the test runner going after a failed check.
# shellcheck source=/dev/null
source "$ROOT/install.sh"
set +eu
set +o pipefail

echo "== install paths"
assert_eq "$BIN_DIR" "/usr/bin" "canonical install dir is /usr/bin"
assert_eq "$LEGACY_BIN_DIR" "/usr/local/bin" "legacy install dir is /usr/local/bin"

echo "== versions"
assert_eq "$(version_ge 1.26.8 1.26.0 && echo yes)" "yes" "1.26.8 >= 1.26.0"
assert_eq "$(version_ge 1.25.0 1.26.0 || echo no)" "no" "1.25.0 < 1.26.0"
assert_eq "$(version_ge 1.79 1.80 || echo no)" "no" "1.79 < 1.80"
assert_eq "$(version_ge 1.80 1.79 && echo yes)" "yes" "1.80 >= 1.79"

echo "== tui version binding"
if tui_version_matches_tag "whoisthat (tui) v0.20.1" "v0.20.1"; then pass "matching tag accepted"; else bad "matching tag rejected"; fi
if tui_version_matches_tag "whoisthat (tui) v0.20.10" "v0.20.1"; then bad "prefix version accepted"; else pass "non-matching tag rejected"; fi

echo "== xray version parsing"
assert_eq "$(xray_version 'Xray 26.9.9 (Xray, Penetration Test) [linux/amd64]')" "26.9.9" "plain"
assert_eq "$(xray_version 'Xray v26.9.9 (Xray)')" "26.9.9" "leading v"
assert_eq "$(xray_version 'Xray 26.9.90 (Xray)')" "26.9.90" "no substring match"
assert_eq "$(xray_version 'Xray 126.9.9 (Xray)')" "126.9.9" "no prefix match"
assert_empty "$(xray_version '')" "empty output"

echo "== xray candidate validation"
xc_dir=$(mktemp -d)
printf '#!/bin/sh\nexit 0\n' > "$xc_dir/xray"
chmod 0755 "$xc_dir/xray"
assert_eq "$(validate_xray_candidate "$xc_dir/xray" "$(id -u)")" "$xc_dir/xray" "valid root-owned-style candidate"
chmod 0775 "$xc_dir/xray"
if validate_xray_candidate "$xc_dir/xray" "$(id -u)" >/dev/null 2>&1; then
    bad "group-writable xray candidate accepted"
else
    pass "group-writable xray candidate rejected"
fi
chmod 0755 "$xc_dir/xray"
ln -s "$xc_dir/xray" "$xc_dir/link"
assert_eq "$(validate_xray_candidate "$xc_dir/link" "$(id -u)")" "$xc_dir/xray" "symlink resolved to validated target"
if validate_xray_candidate "$xc_dir/xray" "$(( $(id -u) + 1 ))" >/dev/null 2>&1; then
    bad "wrong-owner xray candidate accepted"
else
    pass "wrong-owner xray candidate rejected"
fi
rm -rf "$xc_dir"

echo "== release tag selection"
refs='aaaa refs/tags/v0.15.0
bbbb refs/tags/v0.15.1
cccc refs/tags/v0.16.0-rc1
dddd refs/tags/core-v0.3.8
eeee refs/tags/v0.9.9
ffff refs/tags/v0.15.1^{}'
assert_eq "$(printf '%s\n' "$refs" | latest_release_tag)" "v0.15.1" "stable tag wins over rc and core-v"
assert_eq "$(release_tag_from_url 'https://github.com/kvunoff/whoisthat/releases/tag/v0.17.4')" "v0.17.4" "release tag parsed from redirect"
assert_eq "$(release_asset_url v1.2.3)" "https://github.com/kvunoff/whoisthat/releases/download/v1.2.3" "asset base URL"

echo "== release checksums"
tmp_ck=$(mktemp -d)
printf 'verified\n' > "$tmp_ck/asset.tar.gz"
( cd "$tmp_ck" && sha256sum asset.tar.gz > SHA256SUMS )
( verify_release_asset "$tmp_ck/asset.tar.gz" asset.tar.gz "$tmp_ck/SHA256SUMS" >/dev/null 2>&1 )
assert_eq "$?" "0" "matching checksum accepted"
printf 'tampered\n' > "$tmp_ck/asset.tar.gz"
( verify_release_asset "$tmp_ck/asset.tar.gz" asset.tar.gz "$tmp_ck/SHA256SUMS" >/dev/null 2>&1 )
assert_eq "$?" "1" "mismatched checksum rejected"
rm -rf "$tmp_ck"

echo "== argument parsing"
assert_eq "$( (parse_args --branch v1.2.3; printf '%s' "$TARGET_BRANCH") )" "v1.2.3" "--branch sets tag"
assert_eq "$( (parse_args --branch v1.2.3; printf '%s' "$INSTALL_FROM_SOURCE") )" "true" "--branch implies source"
assert_eq "$( (parse_args --local; printf '%s' "$BUILD_LOCAL") )" "true" "--local"
assert_eq "$( (parse_args --local; printf '%s' "$INSTALL_FROM_SOURCE") )" "true" "--local implies source"
assert_eq "$( (parse_args --local --dev; printf '%s' "$DEV_BUILD") )" "true" "--dev enables dev build"
assert_eq "$( (parse_args --dev >/dev/null 2>&1); printf '%s' "$?" )" "1" "--dev requires a source build flag"
assert_eq "$( (parse_args --dev --from-source >/dev/null 2>&1); printf '%s' "$?" )" "0" "--dev works with --from-source"
assert_eq "$( (parse_args --from-source; printf '%s' "$INSTALL_FROM_SOURCE") )" "true" "--from-source"
assert_eq "$( (parse_args --release v0.17.4; printf '%s' "$RELEASE_TAG") )" "v0.17.4" "--release pins the tag"
assert_eq "$( (parse_args --release v0.17.4 --from-source >/dev/null 2>&1); printf '%s' "$?" )" "1" "--release conflicts with source"
assert_eq "$( (parse_args --uninstall; printf '%s' "$UNINSTALL_MODE") )" "true" "--uninstall"
assert_eq "$( (parse_args --skip-attestation >/dev/null 2>&1; printf '%s' "$SKIP_ATTESTATION") )" "true" "--skip-attestation"
assert_eq "$( (parse_args --yes; printf '%s' "$ASSUME_YES") )" "true" "--yes accepted"
assert_eq "$( (parse_args --bogus >/dev/null 2>&1); printf '%s' "$?" )" "2" "unknown option exits 2"
assert_eq "$( (parse_args --branch >/dev/null 2>&1); printf '%s' "$?" )" "1" "--branch without value exits 1"
assert_eq "$( (parse_args --release >/dev/null 2>&1); printf '%s' "$?" )" "1" "--release without value exits 1"
assert_eq "$( (parse_args --help >/dev/null 2>&1); printf '%s' "$?" )" "0" "--help exits 0"

echo "== package manager dispatch"
out=$( DISTRO_ID=debian DISTRO_LIKE="" SUDO="echo" install_system_deps )
assert_contains "$out" "iproute2 nftables" "debian packages"
out=$( DISTRO_ID=fedora DISTRO_LIKE="" SUDO="echo" install_system_deps )
assert_contains "$out" "iproute nftables" "fedora uses iproute"
out=$( DISTRO_ID=alpine DISTRO_LIKE="" SUDO="echo" install_system_deps )
assert_contains "$out" "iproute2 nftables" "alpine packages"
out=$( DISTRO_ID=neon DISTRO_LIKE="ubuntu debian" SUDO="echo" install_system_deps )
assert_contains "$out" "DEBIAN_FRONTEND=noninteractive" "ID_LIKE fallback is non-interactive"
out=$( DISTRO_ID=mystery DISTRO_LIKE="" SUDO="echo" install_system_deps )
assert_contains "$out" "iproute2" "unknown distro hint mentions iproute2"

echo "== runtime dependency dispatch"
out=$( DISTRO_ID=debian DISTRO_LIKE="" SUDO="echo" install_runtime_deps )
assert_contains "$out" "libcap2-bin" "debian runtime uses libcap2-bin"
assert_contains "$out" "iproute2 nftables" "debian runtime installs network tools"
out=$( DISTRO_ID=alpine DISTRO_LIKE="" SUDO="echo" install_runtime_deps )
assert_contains "$out" "libcap" "alpine runtime uses libcap"

echo "== as_target"
assert_eq "$(as_target id -u)" "$(id -u)" "non-root runs directly"
out=$(
    id() {
        case "$*" in
            "-u") echo 0 ;;
            "-un") echo root ;;
            "-u alice") echo 4242 ;;
            *) command id "$@" ;;
        esac
    }
    runuser() { echo "runuser $*"; }
    # shellcheck disable=SC2034  # read by as_target
    TARGET_USER=alice
    # shellcheck disable=SC2034
    TARGET_HOME=/home/alice
    # shellcheck disable=SC2034
    SUDO=""
    as_target echo hi
)
assert_contains "$out" "HOME=/home/alice" "root path sets HOME"
assert_contains "$out" "PATH=/home/alice/.cargo/bin" "root path sets PATH"
assert_contains "$out" "runuser -u alice" "root path uses runuser"
case "$out" in
    *XDG_RUNTIME_DIR=*) bad "XDG_RUNTIME_DIR must be absent without /run/user/4242" ;;
    *) pass "XDG_RUNTIME_DIR omitted when /run/user/<uid> is missing" ;;
esac

echo "== package ownership and cleanup"
assert_eq "$(package_owns "$(command -v env)" && echo yes || echo no)" "yes" "detects distro-owned file"
assert_eq "$(package_owns /tmp/definitely-not-a-package-file 2>/dev/null && echo yes || echo no)" "no" "rejects unowned path"

echo "== package conflict guard"
out=$( (package_owns() { return 0; }; assert_not_package_installed) 2>&1; printf 'rc=%s' "$?" )
assert_contains "$out" "package manager" "package-managed install is refused"
assert_contains "$out" "rc=1" "package-managed install exits 1"
out=$( (package_owns() { return 1; }; assert_not_package_installed) 2>&1; printf 'rc=%s' "$?" )
assert_contains "$out" "rc=0" "unmanaged binaries are allowed"
out=$( (package_owns() { [ "$1" = /usr/lib/whoisthat/cgroup-setup ]; }; assert_not_package_installed) 2>&1; printf 'rc=%s' "$?" )
assert_contains "$out" "package manager" "package-owned helper is refused"
assert_contains "$out" "rc=1" "package-owned helper exits 1"
tmp_marker=$(mktemp -d)
# shellcheck disable=SC2034  # read by cleanup
WORK_DIR="$tmp_marker"
( cleanup >/dev/null 2>&1 )
assert_eq "$([ -d "$tmp_marker" ] && echo present || echo removed)" "removed" "cleanup removes WORK_DIR"


echo "== build provenance policy"
gh_bin=$(mktemp -d)
cat > "$gh_bin/gh" <<'GH'
#!/bin/sh
if [ "${GH_FAIL:-0}" = 1 ]; then exit 1; fi
exit 0
GH
chmod +x "$gh_bin/gh"
old_path=$PATH
PATH="$gh_bin:$PATH"
SKIP_ATTESTATION=false
if verify_build_provenance /dev/null bundle.tar.gz >/dev/null 2>&1; then pass "provenance success accepted"; else bad "provenance success rejected"; fi
if GH_FAIL=1 verify_build_provenance /dev/null bundle.tar.gz >/dev/null 2>&1; then bad "failed provenance accepted"; else pass "failed provenance rejected"; fi
if GH_FAIL=1 SKIP_ATTESTATION=true verify_build_provenance /dev/null bundle.tar.gz >/dev/null 2>&1; then pass "--skip-attestation overrides failure"; else bad "--skip-attestation did not override"; fi
if (PATH=/nonexistent verify_build_provenance /dev/null bundle.tar.gz >/dev/null 2>&1); then pass "missing gh warns and accepts SHA-256 path"; else bad "missing gh failed"; fi
PATH="$old_path"
rm -rf "$gh_bin"

echo "== xray digest"
xd=$(mktemp -d)
printf 'xray-binary\n' > "$xd/xray"
write_xray_digest "$xd" "$xd/xray"
[ -f "$xd/xray.sha256" ] && pass "xray.sha256 written" || bad "xray.sha256 missing"
[ "$(stat -c %a "$xd/xray.sha256")" = 600 ] && pass "xray.sha256 mode 0600" || bad "xray.sha256 mode wrong"
[ "$(cat "$xd/xray.sha256")" = "$(sha256sum "$xd/xray" | awk '{print $1}')" ] && pass "xray.sha256 digest matches" || bad "xray.sha256 digest mismatch"
printf 'victim\n' > "$xd/victim"
rm -f "$xd/xray.sha256"
ln -s "$xd/victim" "$xd/xray.sha256"
write_xray_digest "$xd" "$xd/xray"
[ "$(cat "$xd/victim")" = "victim" ] && pass "digest write does not follow symlink" || bad "digest write followed symlink"
[ -f "$xd/xray.sha256" ] && [ ! -L "$xd/xray.sha256" ] && pass "digest replaces symlink atomically" || bad "digest entry remained symlink"

echo "== xray runtime file install"
printf 'new-xray\n' > "$xd/source"
printf 'victim\n' > "$xd/dest-victim"
ln -s "$xd/dest-victim" "$xd/dest"
install_runtime_file "$xd/source" "$xd/dest"
[ "$(cat "$xd/dest")" = "new-xray" ] && pass "runtime file replaced symlink with regular binary" || bad "runtime file install wrong content"
[ "$(cat "$xd/dest-victim")" = "victim" ] && pass "runtime file install did not follow destination symlink" || bad "runtime file install followed symlink"
ln -s "$xd" "$xd/linkdir"
if install_runtime_file "$xd/source" "$xd/linkdir/xray" >/dev/null 2>&1; then bad "symlinked runtime dir accepted"; else pass "symlinked runtime dir rejected"; fi
rm -rf "$xd"

echo "== uninstall package guard"
out=$(
    (
        package_owns() { return 0; }
        ensure_sudo() { echo SUDO_CALLED; }
        uninstall_whoisthat
    ) 2>&1
    printf 'rc=%s' "$?"
)
assert_contains "$out" "package manager" "uninstall refuses package-managed install"
assert_contains "$out" "rc=1" "uninstall guard exits 1"
case "$out" in
    *SUDO_CALLED*) bad "uninstall called sudo before package guard" ;;
    *) pass "uninstall guard runs before sudo/teardown" ;;
esac

echo "== dead code"
dead=$(grep -nE 'prompt_yes_no|NONINTERACTIVE|INSTALL_TUN|T2S_ARCH' "$ROOT/install.sh" || true)
assert_empty "$dead" "no removed identifiers left in install.sh"

if [ "$fail" -ne 0 ]; then
    echo "FAILED" >&2
    exit 1
fi
echo "all install.sh tests passed"
