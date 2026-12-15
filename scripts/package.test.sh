#!/usr/bin/env bash
# Offline tests for scripts/package.sh. The real AUR, Launchpad and dpkg
# commands are replaced with shims, so this runs on any Linux CI runner.

set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 1

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

VERSION=$(sed -n 's/^version = "\([^"]*\)"$/\1/p' Cargo.toml | head -n1)
PKGREL=$(sed -n 's/^pkgrel=//p' pkg/aur/PKGBUILD | head -n1)
export FAKE_VERSION="$VERSION"

# Keep the tests away from the caller's real ~/.ssh and provide one fake key.
mkdir -p "$TMP/home"
export HOME="$TMP/home"
export PACKAGING_SSH_KEY="fake-ssh-key"

BIN="$TMP/bin"
mkdir -p "$BIN"

fail=0
ok() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*" >&2; fail=1; }

# --- shims ------------------------------------------------------------------

cat > "$BIN/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" = clone ]; then
    shift
    dir=""
    for arg in "$@"; do
        case "$arg" in
            -*) ;;
            *) dir=$arg ;;
        esac
    done
    mkdir -p "$dir"
    case "$*" in
        *whoisthat-bin*) name=whoisthat-bin ;;
        *) name=whoisthat ;;
    esac
    aurver=${FAKE_AUR_VERSION:-${FAKE_VERSION:?}}
    aurrel=${FAKE_AUR_PKGREL:-1}
    if [ "$name" = whoisthat-bin ]; then
        cat > "$dir/PKGBUILD" <<PKG
pkgname=whoisthat-bin
pkgver=${aurver}
pkgrel=${aurrel}
pkgdesc="prebuilt"
arch=('x86_64' 'aarch64')
url="https://example.com"
license=('MIT')
depends=('iproute2')
optdepends=('xray: optional')
provides=('whoisthat')
conflicts=('whoisthat')
options=(!strip)
install=whoisthat-bin.install
source_x86_64=("a")
source_aarch64=("b")
sha256sums_x86_64=('SKIP')
sha256sums_aarch64=('SKIP')
PKG
    else
        cat > "$dir/PKGBUILD" <<PKG
pkgname=whoisthat
pkgver=${aurver}
pkgrel=${aurrel}
pkgdesc="source"
arch=('x86_64' 'aarch64')
url="https://example.com"
license=('MIT')
depends=('iproute2')
makedepends=('rust' 'go')
install=whoisthat.install
source=("whoisthat-\${pkgver}.tar.gz::https://example.com")
sha256sums=('SKIP')
PKG
    fi
    exit 0
fi

if [ "${1:-}" = -C ]; then
    shift 2
    case "${1:-}" in
        config|add|commit) exit 0 ;;
        diff) exit 1 ;;
        push)
            printf 'pushed\n' >> "${FAKE_GIT_PUSH_LOG:?}"
            exit 0
            ;;
    esac
fi

exit 0
EOF

cat > "$BIN/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
out=""
while [ $# -gt 0 ]; do
    case "$1" in
        -o) out=$2; shift 2 ;;
        *) shift ;;
    esac
done
[ -n "$out" ] || exit 1
printf 'fake archive\n' > "$out"
EOF

cat > "$BIN/ssh" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF

cat > "$BIN/ssh-keyscan" <<'EOF'
#!/usr/bin/env bash
# FAKE_KEYSCAN_FAIL_ONCE makes the first call fail like a timed-out runner.
if [ -n "${FAKE_KEYSCAN_FAIL_ONCE:-}" ] && [ ! -e "$FAKE_KEYSCAN_FAIL_ONCE" ]; then
    : > "$FAKE_KEYSCAN_FAIL_ONCE"
    echo "connect to ppa.launchpad.net port 22: Connection timed out" >&2
    exit 1
fi
printf 'ppa.launchpad.net ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ==\n'
EOF

cat > "$BIN/ssh-keygen" <<'EOF'
#!/usr/bin/env bash
printf '2048 SHA256:MGq+4hxD7RduVTcfwlwwboZnsgJC6SL/NltM8ye+gNg no comment (RSA)\n'
EOF

cat > "$BIN/dpkg-buildpackage" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

pkg=$(sed -n '1s/^\([^ ]*\) (.*/\1/p' debian/changelog)
ver=$(sed -n '1s/^[^(]*(\([^)]*\)).*/\1/p' debian/changelog)
series=$(sed -n '1s/^[^)]*) \([^;]*\);.*/\1/p' debian/changelog)
parent=$(cd .. && pwd)

printf 'Format: 3.0 (quilt)\n' > "$parent/${pkg}_${ver}.dsc"
{
    printf 'Format: 1.8\n'
    printf 'Date: now\n'
    printf 'Source: %s\n' "$pkg"
    printf 'Binary: %s\n' "$pkg"
    printf 'Architecture: any\n'
    printf 'Version: %s\n' "$ver"
    printf 'Distribution: %s\n' "$series"
    printf 'Maintainer: test <test@example.com>\n'
    printf 'Files:\n'
    printf ' abc 1 net optional %s_%s.tar.gz\n' "$pkg" "${ver%%-*}"
} > "$parent/${pkg}_${ver}_source.changes"
EOF

cat > "$BIN/dpkg-source" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF

cat > "$BIN/debsign" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
for last; do :; done
printf '%s\n' '-----BEGIN PGP SIGNED MESSAGE-----' >> "$last"
EOF

cat > "$BIN/dput" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${FAKE_DPUT_LOG:?}"
EOF

chmod +x "$BIN"/*
export PATH="$BIN:$PATH"
export FAKE_GIT_PUSH_LOG="$TMP/git-push.log"
export FAKE_DPUT_LOG="$TMP/dput.log"

# --- artifacts --------------------------------------------------------------

DIST="$TMP/dist"
mkdir -p "$DIST" "$TMP/artifact"
for file in whoisthat whoisthat-core whoisthat-runner whoisthat.desktop whoisthat-url.desktop \
    whoisthat.svg LICENSE whoisthat.bash _whoisthat whoisthat.fish whoisthat.1; do
    printf 'fixture\n' > "$TMP/artifact/$file"
done
mkdir -p "$TMP/artifact/lib/whoisthat/init/openrc"
printf 'fixture\n' > "$TMP/artifact/lib/whoisthat/cgroup-setup"
printf 'fixture\n' > "$TMP/artifact/lib/whoisthat/authorize-core"
printf 'fixture\n' > "$TMP/artifact/lib/whoisthat/init/openrc/whoisthat-core"
tar -czf "$DIST/whoisthat-linux-amd64.tar.gz" -C "$TMP/artifact" .
tar -czf "$DIST/whoisthat-linux-arm64.tar.gz" -C "$TMP/artifact" .

# --- tests ------------------------------------------------------------------

echo "package.sh: unknown target"
./scripts/package.sh nope >/dev/null 2>&1
rc=$?
[ "$rc" = 2 ] && ok "exit 2" || bad "expected exit 2, got $rc"

echo "package.sh: aur"
AUR_WORK="$TMP/work-aur"
if ./scripts/package.sh aur --dry-run --workdir "$AUR_WORK" >/dev/null 2>&1; then
    ok "dry run"
else
    bad "dry run failed"
fi
grep -q "pkgver = $VERSION" "$AUR_WORK/aur/.SRCINFO" &&
    ok "pkgver" || bad "pkgver missing"
grep -q 'pkgrel = 2' "$AUR_WORK/aur/.SRCINFO" &&
    ok "pkgrel increments" || bad "pkgrel did not increment"
grep -Eq 'sha256sums = [0-9a-f]{64}' "$AUR_WORK/aur/.SRCINFO" &&
    ok "source checksum pinned" || bad "source checksum missing"

echo "package.sh: AUR downgrade guard"
DOWN_WORK="$TMP/work-aur-downgrade"
if FAKE_AUR_VERSION=9.9.9 ./scripts/package.sh aur --dry-run --workdir "$DOWN_WORK" >"$TMP/down.log" 2>&1; then
    bad "aur downgrade accepted"
else
    grep -q "refusing to downgrade AUR 9.9.9 -> $VERSION" "$TMP/down.log" &&
        ok "aur downgrade rejected" || bad "wrong downgrade message"
fi
if FAKE_AUR_VERSION=9.9.9 ./scripts/package.sh aur --dry-run --allow-downgrade \
    --workdir "$TMP/work-aur-downgrade-ok" >/dev/null 2>&1; then
    ok "aur --allow-downgrade works"
else
    bad "aur --allow-downgrade failed"
fi
if FAKE_AUR_VERSION=bad ./scripts/package.sh aur --dry-run --workdir "$TMP/work-aur-badver" >"$TMP/badver.log" 2>&1; then
    bad "invalid live pkgver accepted"
else
    grep -q "invalid live AUR pkgver" "$TMP/badver.log" &&
        ok "invalid live pkgver rejected" || bad "wrong invalid pkgver message"
fi
if FAKE_AUR_VERSION=9.9.9 ./scripts/package.sh aur-bin --dry-run --workdir "$TMP/work-aur-bin-down" \
    --artifacts "$DIST" >"$TMP/down-bin.log" 2>&1; then
    bad "aur-bin downgrade accepted"
else
    grep -q "refusing to downgrade AUR 9.9.9 -> $VERSION" "$TMP/down-bin.log" &&
        ok "aur-bin downgrade rejected" || bad "wrong aur-bin downgrade message"
fi

echo "package.sh: aur-bin"
BIN_WORK="$TMP/work-aur-bin"
if ./scripts/package.sh aur-bin --dry-run --workdir "$BIN_WORK" \
    --artifacts "$DIST" >/dev/null 2>&1; then
    ok "dry run"
else
    bad "dry run failed"
fi
grep -Eq 'sha256sums_x86_64 = [0-9a-f]{64}' "$BIN_WORK/aur-bin/.SRCINFO" &&
    ok "amd64 checksum pinned" || bad "amd64 checksum missing"
grep -Eq 'sha256sums_aarch64 = [0-9a-f]{64}' "$BIN_WORK/aur-bin/.SRCINFO" &&
    ok "arm64 checksum pinned" || bad "arm64 checksum missing"

echo "package.sh: ppa"
PPA_WORK="$TMP/work-ppa"
if ./scripts/package.sh ppa --dry-run --workdir "$PPA_WORK" \
    --artifacts "$DIST" --series noble,resolute >/dev/null 2>&1; then
    ok "dry run"
else
    bad "dry run failed"
fi
for series in noble resolute; do
    case "$series" in
        noble) debver="${VERSION}-${PKGREL}~ubuntu24.04.1" ;;
        resolute) debver="${VERSION}-${PKGREL}~ubuntu26.04.1" ;;
    esac
    changelog="$PPA_WORK/ppa/$series/whoisthat-$VERSION/debian/changelog"
    grep -q "$debver" "$changelog" &&
        ok "$series changelog" || bad "$series changelog"
    [ -f "$PPA_WORK/ppa/$series/whoisthat_${debver}_source.changes" ] &&
        ok "$series changes" || bad "$series changes missing"
done

orig="$PPA_WORK/ppa/noble/whoisthat_${VERSION}.orig.tar.gz"
[ -f "$orig" ] && ok "orig tarball" || bad "orig tarball missing"
# Launchpad rejects a second series if its .orig tarball differs.
cmp -s "$orig" "$PPA_WORK/ppa/resolute/whoisthat_${VERSION}.orig.tar.gz" &&
    ok "orig identical across series" || bad "orig differs between series"

# A separate build with different source mtimes must still produce the same orig.
DIST2="$TMP/dist2"
mkdir -p "$DIST2" "$TMP/artifact2"
cp -a "$TMP/artifact/." "$TMP/artifact2/"
touch -d '2030-01-01 00:00:00 UTC' "$TMP/artifact2/whoisthat" "$TMP/artifact2/LICENSE"
tar -czf "$DIST2/whoisthat-linux-amd64.tar.gz" -C "$TMP/artifact2" .
tar -czf "$DIST2/whoisthat-linux-arm64.tar.gz" -C "$TMP/artifact2" .
PPA_WORK2="$TMP/work-ppa-2"
if ./scripts/package.sh ppa --dry-run --workdir "$PPA_WORK2" \
    --artifacts "$DIST2" --series noble >/dev/null 2>&1; then
    orig2="$PPA_WORK2/ppa/noble/whoisthat_${VERSION}.orig.tar.gz"
    [ "$(sha256sum "$orig" | awk '{print $1}')" = "$(sha256sum "$orig2" | awk '{print $1}')" ] &&
        ok "orig deterministic across builds" || bad "orig differs across builds"
else
    bad "second ppa dry run failed"
fi
tar -tzf "$orig" > "$TMP/orig.list"
sed -n '1p' "$TMP/orig.list" | grep -q "^whoisthat-${VERSION}/" &&
    ok "orig top-level directory" || bad "orig top-level directory"
grep -q '/debian/' "$TMP/orig.list" &&
    bad "orig contains debian/" || ok "orig excludes debian/"

echo "package.sh: publish"
PUB_WORK="$TMP/work-pub"
# The first keyscan fails: the publish must retry instead of aborting.
if FAKE_KEYSCAN_FAIL_ONCE="$TMP/keyscan-timeout" \
    ./scripts/package.sh ppa --publish --workdir "$PUB_WORK" \
    --artifacts "$DIST" --series noble >/dev/null 2>&1; then
    ok "ppa publish (keyscan retried)"
else
    bad "ppa publish failed"
fi
[ -s "$FAKE_DPUT_LOG" ] && ok "dput called" || bad "dput not called"
grep -q 'BEGIN PGP SIGNED MESSAGE' "$PUB_WORK/ppa/noble/"*.changes &&
    ok "changes signed" || bad "changes not signed"

AUR_PUB="$TMP/work-aur-pub"
if ./scripts/package.sh aur --publish --workdir "$AUR_PUB" >/dev/null 2>&1; then
    ok "aur publish"
else
    bad "aur publish failed"
fi
[ -s "$FAKE_GIT_PUSH_LOG" ] && ok "git push called" || bad "git push not called"

echo "debian packaging files"
grep -q '^Architecture: amd64 arm64' debian/control &&
    ok "architectures" || bad "architectures"
grep -q 'dist/$(DEB_HOST_ARCH)/whoisthat' debian/rules &&
    ok "rules select arch" || bad "rules do not select arch"
[ -x debian/postinst ] && ok "postinst executable" || bad "postinst missing"
[ -x debian/prerm ] && ok "prerm executable" || bad "prerm missing"
grep -q 'postinstall: debian/postinst' pkg/nfpm.yaml &&
    ok "nfpm postinst path" || bad "nfpm postinst path"
grep -q 'preremove: debian/prerm' pkg/nfpm.yaml &&
    ok "nfpm preremove path" || bad "nfpm preremove path"
grep -q 'uninstall-cleanup' debian/prerm &&
    ok "prerm calls teardown helper" || bad "prerm misses teardown helper"
grep -q 'uninstall-cleanup' pkg/nfpm.yaml &&
    ok "nfpm ships teardown helper" || bad "nfpm misses teardown helper"
grep -q 'lib/whoisthat/init/systemd/whoisthat-core.service' pkg/nfpm.yaml &&
    ok "nfpm ships systemd template" || bad "nfpm misses systemd template"
grep -q 'mode: 0o755' pkg/nfpm.yaml &&
    ok "nfpm pins helper modes" || bad "nfpm misses helper modes"

echo "debian prerm args"
PRERM_LIB="$TMP/prerm-lib"
PRERM_LOG="$TMP/prerm.log"
mkdir -p "$PRERM_LIB"
for helper in uninstall-cleanup install-init authorize-core; do
    cat > "$PRERM_LIB/$helper" <<EOF
#!/bin/sh
printf '%s %s\n' "$helper" "\$*" >> "$PRERM_LOG"
EOF
    chmod +x "$PRERM_LIB/$helper"
done
run_prerm() {
    : > "$PRERM_LOG"
    WHOISTHAT_TEST_MODE=1 WHOISTHAT_LIBDIR="$PRERM_LIB" sh debian/prerm "$@"
}
for arg in 0 remove purge; do
    if run_prerm "$arg" >/dev/null 2>&1 &&
        grep -q '^uninstall-cleanup ' "$PRERM_LOG" &&
        grep -q '^install-init remove$' "$PRERM_LOG" &&
        grep -q '^authorize-core --remove-all$' "$PRERM_LOG"; then
        ok "prerm $arg tears down"
    else
        bad "prerm $arg did not tear down"
    fi
done
for arg in 1 upgrade deconfigure failed-upgrade; do
    if run_prerm "$arg" >/dev/null 2>&1 && [ ! -s "$PRERM_LOG" ]; then
        ok "prerm $arg no-ops"
    else
        bad "prerm $arg ran teardown"
    fi
done

echo "debian postrm cleanup and symlink guards"
POSTRM_ROOT="$TMP/postrm-root"
POSTRM_BIN="$TMP/postrm-bin"
POSTRM_IPTS="$TMP/postrm-ipts"
POSTRM_LOG="$TMP/postrm.log"
POSTRM_SCRIPT="$TMP/postrm-sandbox"
mkdir -p "$POSTRM_ROOT" "$POSTRM_BIN" "$POSTRM_IPTS"
sed \
    -e "s|^PATH=.*|PATH=$POSTRM_BIN:/usr/sbin:/usr/bin:/sbin:/bin|" \
    -e "s|/etc/whoisthat|$POSTRM_ROOT/etc/whoisthat|g" \
    -e "s|/var/lib/whoisthat|$POSTRM_ROOT/var/lib/whoisthat|g" \
    -e "s|/usr/lib/whoisthat|$POSTRM_ROOT/usr/lib/whoisthat|g" \
    -e "s|/run/whoisthat|$POSTRM_ROOT/run/whoisthat|g" \
    -e "s|/run/user|$POSTRM_ROOT/run/user|g" \
    -e "s|/tmp/whoisthat-|$POSTRM_ROOT/tmp/whoisthat-|g" \
    -e "s|/proc/sys/net/ipv4/conf|$POSTRM_ROOT/proc/sys/net/ipv4/conf|g" \
    debian/postrm > "$POSTRM_SCRIPT"
cat > "$POSTRM_IPTS/PREROUTING" <<'EOF'
-P PREROUTING ACCEPT
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -m comment --comment wt-connmark-new -j CONNMARK --set-xmark 0x1/0xffffffff
-A PREROUTING -i eth0 -m conntrack --ctdir ORIGINAL -m connmark --mark 0x1 -m comment --comment wt-bypass-down -j WT_BYPASS_DOWN
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-xmark 0x1/0xffffffff
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -j CONNMARK --set-xmark 0x1/0xffffffff
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -j CONNMARK --set-mark 1
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x1 -j MARK --set-xmark 0x1/0xffffffff
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 1 -j MARK --set-mark 1
-A PREROUTING -i eth0 -j WT_BYPASS_DOWN
-A PREROUTING -i eth0 -j ACCEPT
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -m comment --comment other -j CONNMARK --set-xmark 0x2/0xffffffff
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x2 -j MARK --set-xmark 0x2/0xffffffff
EOF
cat > "$POSTRM_IPTS/OUTPUT" <<'EOF'
-P OUTPUT ACCEPT
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-xmark 0x1/0xffffffff
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 0x1 -j MARK --set-xmark 0x1/0xffffffff
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 1 -j MARK --set-mark 1
-A OUTPUT -j ACCEPT
EOF
for tool in nft iptables ip6tables ip resolvectl setcap pkill pgrep sleep sysctl; do
    cat > "$POSTRM_BIN/$tool" <<EOF
#!/bin/sh
printf '%s %s\n' "$tool" "\$*" >> "$POSTRM_LOG"
if [ "$tool" = iptables ] || [ "$tool" = ip6tables ]; then
    if [ "\${1:-}" = -t ] && [ "\${2:-}" = mangle ] && [ "\${3:-}" = -S ]; then
        cat "$POSTRM_IPTS/\${4:-}" 2>/dev/null || true
        exit 0
    fi
fi
if [ "$tool" = pgrep ]; then
    if [ "\${POSTRM_PGREP_RC:-1}" = 0 ]; then exit 0; fi
    exit 1
fi
exit 1
EOF
    chmod +x "$POSTRM_BIN/$tool"
done
reset_postrm_files() {
    rm -rf "${POSTRM_ROOT:?}/etc" "${POSTRM_ROOT:?}/var/lib"
    mkdir -p "$POSTRM_ROOT/etc/whoisthat/authorized.d" "$POSTRM_ROOT/var/lib/whoisthat"
    : > "$POSTRM_ROOT/etc/whoisthat/authorized.d/1000"
    : > "$POSTRM_ROOT/etc/whoisthat/authorized.d/keep"
    : > "$POSTRM_ROOT/etc/whoisthat/init-user-1000"
    : > "$POSTRM_ROOT/var/lib/whoisthat/run.lock"
    : > "$POSTRM_LOG"
}
reset_postrm_files
if POSTRM_PGREP_RC=0 sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1; then
    ok "postrm remove exits 0"
else
    bad "postrm remove failed"
fi
if [ ! -e "$POSTRM_ROOT/etc/whoisthat/authorized.d/1000" ] &&
    [ -e "$POSTRM_ROOT/etc/whoisthat/authorized.d/keep" ] &&
    [ ! -e "$POSTRM_ROOT/etc/whoisthat/init-user-1000" ] &&
    [ ! -e "$POSTRM_ROOT/var/lib/whoisthat/run.lock" ]; then
    ok "postrm removes allowlist numeric entry, marker and lock"
else
    bad "postrm file cleanup wrong"
fi
if awk '/^pkill -TERM -x whoisthat-core$/{p=NR}
    /^nft delete table /{if(!n)n=NR}
    END{exit !(p && n && p<n)}' "$POSTRM_LOG"; then
    ok "postrm stops core before clearing rules"
else
    bad "postrm did not stop core before clearing rules"
fi
postrm_pgrep=$(grep -c '^pgrep -x whoisthat-core$' "$POSTRM_LOG")
postrm_sleep=$(grep -c '^sleep 0.2$' "$POSTRM_LOG")
if grep -Fxq 'pkill -KILL -x whoisthat-core' "$POSTRM_LOG" &&
    [ "$postrm_pgrep" -le 27 ] && [ "$postrm_sleep" -le 25 ] &&
    [ "$postrm_sleep" -ge 1 ]; then
    ok "postrm escalates to KILL after bounded wait"
else
    bad "postrm KILL/wait bounds wrong (pgrep=$postrm_pgrep sleep=$postrm_sleep)"
fi
postrm_missing=""
for line in \
    "nft delete table ip whoisthat" "nft delete table ip6 whoisthat" \
    "nft delete table inet whoisthat_ks" \
    "nft delete table ip whoisthat_mangle" "nft delete table ip6 whoisthat_mangle" \
    "nft delete table inet whoisthat_mangle" "nft delete table inet whoisthat_split" \
    "iptables -F WHOISTHAT_KS" "ip6tables -X WHOISTHAT_KS" \
    "iptables -t nat -D OUTPUT -j WHOISTHAT_DNS_OUT" \
    "ip6tables -t nat -X WHOISTHAT_DNS_POST" \
    "iptables -t mangle -S PREROUTING" "iptables -t mangle -S OUTPUT" \
    "ip6tables -t mangle -S PREROUTING" "ip6tables -t mangle -S OUTPUT" \
    "iptables -t mangle -F WT_BYPASS_DOWN" \
    "ip6tables -t mangle -X WT_BYPASS_DOWN" \
    "ip rule del table 100" "ip -6 rule del table 200" \
    "ip route flush table 100" "ip -6 route flush table 200" \
    "ip -4 route flush proto 198" "ip -6 route flush proto 198" \
    "resolvectl revert whoisthattun" \
    "ip link set whoisthattun down" \
    "ip tuntap del mode tun dev whoisthattun" \
    "ip link del dev whoisthattun"; do
    grep -Fxq "$line" "$POSTRM_LOG" || postrm_missing="$postrm_missing; $line"
done
if [ -z "$postrm_missing" ]; then
    ok "postrm fallback tears down all network resources"
else
    bad "postrm fallback missing:$postrm_missing"
fi
postrm_missing=""
for ipt in iptables ip6tables; do
    for num in 8 7 6 5 4 3 2 1; do
        line="$ipt -t mangle -D PREROUTING $num"
        grep -Fxq "$line" "$POSTRM_LOG" || postrm_missing="$postrm_missing; $line"
    done
    for num in 3 2 1; do
        line="$ipt -t mangle -D OUTPUT $num"
        grep -Fxq "$line" "$POSTRM_LOG" || postrm_missing="$postrm_missing; $line"
    done
done
postrm_mangle_count=$(grep -cE '^(iptables|ip6tables) -t mangle -D ' "$POSTRM_LOG")
if [ -z "$postrm_missing" ] && [ "$postrm_mangle_count" -eq 22 ] &&
    ! grep -E '^(iptables|ip6tables) -t mangle -D ' "$POSTRM_LOG" |
        grep -Eqv '^(iptables|ip6tables) -t mangle -D (PREROUTING|OUTPUT) [0-9]+$'; then
    ok "postrm deletes legacy/commented mangle rules by numeric index"
else
    bad "postrm mangle cleanup wrong (missing:$postrm_missing count=$postrm_mangle_count)"
fi
for arg in 0 remove purge; do
    reset_postrm_files
    rc=0
    sh "$POSTRM_SCRIPT" "$arg" >/dev/null 2>&1 || rc=$?
    if [ "$rc" -eq 0 ] &&
        [ ! -e "$POSTRM_ROOT/etc/whoisthat/authorized.d/1000" ] &&
        [ ! -e "$POSTRM_ROOT/etc/whoisthat/init-user-1000" ] &&
        [ ! -e "$POSTRM_ROOT/var/lib/whoisthat/run.lock" ] &&
        grep -Fxq 'pkill -TERM -x whoisthat-core' "$POSTRM_LOG"; then
        ok "postrm $arg tears down"
    else
        bad "postrm $arg did not tear down"
    fi
done
for arg in 1 upgrade failed-upgrade abort-upgrade abort-install disappear '' unknown; do
    reset_postrm_files
    rc=0
    sh "$POSTRM_SCRIPT" "$arg" >/dev/null 2>&1 || rc=$?
    label=${arg:-empty}
    if [ "$rc" -eq 0 ] &&
        [ -e "$POSTRM_ROOT/etc/whoisthat/authorized.d/1000" ] &&
        [ -e "$POSTRM_ROOT/etc/whoisthat/authorized.d/keep" ] &&
        [ -e "$POSTRM_ROOT/etc/whoisthat/init-user-1000" ] &&
        [ -e "$POSTRM_ROOT/var/lib/whoisthat/run.lock" ] &&
        [ ! -s "$POSTRM_LOG" ]; then
        ok "postrm $label no-ops"
    else
        bad "postrm $label ran teardown"
    fi
done

rm -rf "$POSTRM_ROOT"
POSTRM_OUTSIDE="$TMP/postrm-outside"
rm -rf "$POSTRM_OUTSIDE"
mkdir -p "$POSTRM_ROOT/etc/whoisthat" "$POSTRM_ROOT/var/lib" "$POSTRM_OUTSIDE/auth" "$POSTRM_OUTSIDE/var"
: > "$POSTRM_OUTSIDE/auth/1000"
: > "$POSTRM_OUTSIDE/var/run.lock"
ln -s "$POSTRM_OUTSIDE/auth" "$POSTRM_ROOT/etc/whoisthat/authorized.d"
: > "$POSTRM_ROOT/etc/whoisthat/init-user-1000"
ln -s "$POSTRM_OUTSIDE/var" "$POSTRM_ROOT/var/lib/whoisthat"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ -e "$POSTRM_OUTSIDE/auth/1000" ] &&
    [ -e "$POSTRM_OUTSIDE/var/run.lock" ] &&
    [ ! -e "$POSTRM_ROOT/etc/whoisthat/init-user-1000" ] &&
    [ -L "$POSTRM_ROOT/etc/whoisthat/authorized.d" ] &&
    [ -L "$POSTRM_ROOT/var/lib/whoisthat" ]; then
    ok "postrm refuses symlinked authorized.d and /var/lib/whoisthat"
else
    bad "postrm followed a symlinked state directory"
fi

rm -rf "$POSTRM_ROOT" "$POSTRM_OUTSIDE"
mkdir -p "$POSTRM_ROOT/etc" "$POSTRM_OUTSIDE/etc-state/authorized.d"
: > "$POSTRM_OUTSIDE/etc-state/authorized.d/1000"
: > "$POSTRM_OUTSIDE/etc-state/init-user-1000"
ln -s "$POSTRM_OUTSIDE/etc-state" "$POSTRM_ROOT/etc/whoisthat"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ -e "$POSTRM_OUTSIDE/etc-state/authorized.d/1000" ] &&
    [ -e "$POSTRM_OUTSIDE/etc-state/init-user-1000" ]; then
    ok "postrm refuses symlinked /etc/whoisthat"
else
    bad "postrm followed symlinked /etc/whoisthat"
fi

echo "debian postrm rp_filter restore"
rm -rf "$POSTRM_ROOT" "$POSTRM_OUTSIDE"
POSTRM_UID=$(id -u)
: > "$POSTRM_LOG"
for iface in eth0 whoisthattun wlan0 docker0 mode0 owned0 not2; do
    mkdir -p "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface"
done
for iface in eth0 whoisthattun wlan0 docker0 mode0 owned0; do
    printf '2\n' > "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface/rp_filter"
done
printf '1\n' > "$POSTRM_ROOT/proc/sys/net/ipv4/conf/not2/rp_filter"
state_run="$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat"
state_user="$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat"
state_tmp="$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat"
state_other="$POSTRM_ROOT/run/whoisthat/999999/whoisthat"
mkdir -p "$state_run" "$state_user" "$state_tmp" "$state_other"
chmod 0700 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID" "$state_run" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID" "$state_user" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID" "$state_tmp" \
    "$POSTRM_ROOT/run/whoisthat/999999" "$state_other"
printf 'eth0=1\nwhoisthattun=2\ninvalid-iface=9\nnot2=0\n.=1\n..=1\n../eth0=2\n' > "$state_run/rp_filter.state"
printf 'wlan0=0\n' > "$state_user/rp_filter.state"
printf 'docker0=2\n' > "$state_tmp/rp_filter.state"
printf 'owned0=1\n' > "$state_other/rp_filter.state"
chmod 0600 "$state_run/rp_filter.state" "$state_user/rp_filter.state" \
    "$state_tmp/rp_filter.state" "$state_other/rp_filter.state"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ ! -e "$state_run/rp_filter.state" ] &&
    [ ! -e "$state_user/rp_filter.state" ] &&
    [ ! -e "$state_tmp/rp_filter.state" ] &&
    [ -f "$state_other/rp_filter.state" ]; then
    ok "postrm consumes only owned rp_filter state files"
else
    bad "postrm rp_filter state handling wrong"
fi
postrm_missing=""
for line in \
    "sysctl -w net.ipv4.conf.eth0.rp_filter=1" \
    "sysctl -w net.ipv4.conf.whoisthattun.rp_filter=2" \
    "sysctl -w net.ipv4.conf.wlan0.rp_filter=0" \
    "sysctl -w net.ipv4.conf.docker0.rp_filter=2"; do
    grep -Fxq "$line" "$POSTRM_LOG" || postrm_missing="$postrm_missing; $line"
done
if [ -z "$postrm_missing" ] &&
    [ "$(grep -c '^sysctl ' "$POSTRM_LOG")" -eq 4 ] &&
    ! grep -Eq '^sysctl .*\.(mode0|owned0|not2|invalid-iface)\.rp_filter=' "$POSTRM_LOG"; then
    ok "postrm restores rp_filter only from verified loosened state"
else
    bad "postrm rp_filter restore wrong:$postrm_missing"
fi

rm -rf "$POSTRM_ROOT" "$POSTRM_OUTSIDE" "$POSTRM_LOG"
POSTRM_UID=$(id -u)
: > "$POSTRM_LOG"
for iface in mode0 sneaky0 sneaky1; do
    mkdir -p "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface"
    printf '2\n' > "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface/rp_filter"
done
mkdir -p "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID" \
    "$POSTRM_OUTSIDE/states"
chmod 0700 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID" \
    "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID"
printf 'mode0=1\n' > "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state"
chmod 0664 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state"
printf 'sneaky0=1\n' > "$POSTRM_OUTSIDE/rp.state"
ln -s "$POSTRM_OUTSIDE/rp.state" "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat/rp_filter.state"
printf 'sneaky1=1\n' > "$POSTRM_OUTSIDE/states/rp_filter.state"
ln -s "$POSTRM_OUTSIDE/states" "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ -f "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state" ] &&
    [ -L "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat/rp_filter.state" ] &&
    [ -f "$POSTRM_OUTSIDE/rp.state" ] &&
    [ -f "$POSTRM_OUTSIDE/states/rp_filter.state" ] &&
    ! grep -Eq '^sysctl .*\.(mode0|sneaky0|sneaky1)\.rp_filter=' "$POSTRM_LOG"; then
    ok "postrm skips writable/symlinked rp_filter state"
else
    bad "postrm restored unsafe rp_filter state"
fi

rm -rf "$POSTRM_ROOT" "$POSTRM_OUTSIDE" "$POSTRM_LOG"
POSTRM_UID=$(id -u)
: > "$POSTRM_LOG"
for iface in dirbad wtdirbad tmpbad; do
    mkdir -p "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface"
    printf '2\n' > "$POSTRM_ROOT/proc/sys/net/ipv4/conf/$iface/rp_filter"
done
mkdir -p "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat"
printf 'dirbad=1\n' > "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state"
printf 'wtdirbad=1\n' > "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat/rp_filter.state"
printf 'tmpbad=1\n' > "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat/rp_filter.state"
chmod 0600 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat/rp_filter.state" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat/rp_filter.state"
chmod 0700 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat"
chmod 0777 "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID" \
    "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat" \
    "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ -f "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID/whoisthat/rp_filter.state" ] &&
    [ -f "$POSTRM_ROOT/run/user/$POSTRM_UID/whoisthat/rp_filter.state" ] &&
    [ -f "$POSTRM_ROOT/tmp/whoisthat-$POSTRM_UID/whoisthat/rp_filter.state" ] &&
    ! grep -Eq '^sysctl .*\.(dirbad|wtdirbad|tmpbad)\.rp_filter=' "$POSTRM_LOG"; then
    ok "postrm rejects group/other-writable runtime dirs"
else
    bad "postrm restored rp_filter from writable runtime dirs"
fi

rm -rf "$POSTRM_ROOT" "$POSTRM_OUTSIDE" "$POSTRM_LOG"
POSTRM_UID=$(id -u)
: > "$POSTRM_LOG"
mkdir -p "$POSTRM_ROOT/proc/sys/net/ipv4/conf/symroot" \
    "$POSTRM_ROOT/run/whoisthat" \
    "$POSTRM_OUTSIDE/symroot/whoisthat"
printf '2\n' > "$POSTRM_ROOT/proc/sys/net/ipv4/conf/symroot/rp_filter"
printf 'symroot=1\n' > "$POSTRM_OUTSIDE/symroot/whoisthat/rp_filter.state"
chmod 0600 "$POSTRM_OUTSIDE/symroot/whoisthat/rp_filter.state"
chmod 0700 "$POSTRM_OUTSIDE/symroot" "$POSTRM_OUTSIDE/symroot/whoisthat"
ln -s "$POSTRM_OUTSIDE/symroot" "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID"
if sh "$POSTRM_SCRIPT" remove >/dev/null 2>&1 &&
    [ -f "$POSTRM_OUTSIDE/symroot/whoisthat/rp_filter.state" ] &&
    [ -L "$POSTRM_ROOT/run/whoisthat/$POSTRM_UID" ] &&
    ! grep -Eq '^sysctl .*\.symroot\.rp_filter=' "$POSTRM_LOG"; then
    ok "postrm rejects symlinked per-uid runtime dir"
else
    bad "postrm followed symlinked per-uid runtime dir"
fi

echo "runner integration packaging"
grep -q 'whoisthat-runner' pkg/nfpm.yaml && ok "nfpm ships runner" || bad "nfpm misses runner"
grep -q 'lib/whoisthat' pkg/nfpm.yaml && ok "nfpm ships helpers" || bad "nfpm misses helpers"
grep -q 'whoisthat-runner' debian/rules && ok "deb ships runner" || bad "deb misses runner"
grep -q 'lib/whoisthat' debian/rules && ok "deb ships helpers" || bad "deb misses helpers"
for file in pkg/aur/PKGBUILD pkg/aur-bin/PKGBUILD; do
    grep -q 'whoisthat-runner' "$file" && ok "$file ships runner" || bad "$file misses runner"
    grep -q 'lib/whoisthat' "$file" && ok "$file ships helpers" || bad "$file misses helpers"
done
for file in pkg/aur/whoisthat.install pkg/aur-bin/whoisthat-bin.install; do
    grep -q 'install-init remove' "$file" && ok "$file removes services" || bad "$file misses pre_remove"
    grep -q 'uninstall-cleanup' "$file" && ok "$file calls teardown helper" || bad "$file misses teardown helper"
done
grep -q 'uninstall-cleanup' pkg/aur/PKGBUILD &&
    ok "aur source ships teardown helper" || bad "aur source misses teardown helper"

echo "shell integration packaging"
for file in pkg/nfpm.yaml debian/rules pkg/aur/PKGBUILD pkg/aur-bin/PKGBUILD; do
    grep -q 'site-functions/_whoisthat' "$file" &&
        ok "$file installs zsh completions" || bad "$file misses zsh completions"
done
grep -q 'site-functions/_whoisthat' install.sh &&
    ok "install.sh installs zsh completions" || bad "install.sh misses zsh completions"

echo
if [ "$fail" -ne 0 ]; then
    echo "package tests FAILED" >&2
    exit 1
fi
echo "package tests passed"
