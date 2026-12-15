#!/usr/bin/env bash
# Build fixture .deb/.rpm packages with nfpm and verify file modes, helper
# contents and maintainer scripts. Requires nfpm, dpkg-deb and (for rpm) rpm.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

command -v nfpm >/dev/null 2>&1 || { echo "nfpm not found" >&2; exit 1; }
command -v dpkg-deb >/dev/null 2>&1 || { echo "dpkg-deb not found" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

artifact="$tmp/dist"
mkdir -p "$artifact/lib/whoisthat/init/openrc" \
    "$artifact/lib/whoisthat/init/dinit" \
    "$artifact/lib/whoisthat/init/runit/core-services" \
    "$artifact/lib/whoisthat/init/runit/whoisthat-core" \
    "$artifact/lib/whoisthat/init/runit/whoisthat-runner" \
    "$artifact/lib/whoisthat/init/systemd"
for file in whoisthat whoisthat-core whoisthat-runner whoisthat.desktop \
    whoisthat-url.desktop whoisthat.svg LICENSE \
    whoisthat.bash _whoisthat whoisthat.fish whoisthat.1; do
    printf 'fixture\n' > "$artifact/$file"
done
for helper in cgroup-setup run-runner run-core install-init authorize-core init-hook uninstall-cleanup; do
    printf 'fixture\n' > "$artifact/lib/whoisthat/$helper"
done
for file in init/openrc/whoisthat-cgroup init/openrc/whoisthat-core init/openrc/whoisthat-runner \
    init/dinit/whoisthat-cgroup init/dinit/whoisthat-core init/dinit/whoisthat-runner \
    init/runit/core-services/10-whoisthat-cgroup.sh \
    init/runit/whoisthat-core/run init/runit/whoisthat-runner/run \
    init/systemd/whoisthat-core.service; do
    printf 'fixture\n' > "$artifact/lib/whoisthat/$file"
done

version=$(sed -n 's/^version = "\([^"]*\)"$/\1/p' Cargo.toml | head -n1)
pkgrel=$(sed -n 's/^pkgrel=//p' pkg/aur/PKGBUILD | head -n1)
export ARTIFACT_DIR="$artifact" VERSION="$version" PKGREL="$pkgrel" ARCH=amd64

nfpm package --config pkg/nfpm.yaml --packager deb --target "$tmp/"
deb=$(find "$tmp" -maxdepth 1 -name '*.deb' -print -quit)
[ -n "$deb" ] || { echo "nfpm did not create a .deb" >&2; exit 1; }

dpkg-deb -c "$deb" > "$tmp/deb.list"
for path in \
    './usr/bin/whoisthat' './usr/bin/whoisthat-core' './usr/bin/whoisthat-runner' \
    './usr/lib/whoisthat/authorize-core' './usr/lib/whoisthat/uninstall-cleanup' \
    './usr/lib/whoisthat/init/systemd/whoisthat-core.service'; do
    grep -q " $path$" "$tmp/deb.list" || { echo "missing $path in deb" >&2; exit 1; }
done
for path in \
    './usr/bin/whoisthat' './usr/bin/whoisthat-core' \
    './usr/lib/whoisthat/authorize-core' './usr/lib/whoisthat/uninstall-cleanup' \
    './usr/lib/whoisthat/init/openrc/whoisthat-core'; do
    grep -q "^-rwxr-xr-x .* $path$" "$tmp/deb.list" ||
        { echo "expected 0755 for $path" >&2; grep " $path$" "$tmp/deb.list" >&2; exit 1; }
done
grep -q "^-rw-r--r-- .* ./usr/lib/whoisthat/init/systemd/whoisthat-core.service$" "$tmp/deb.list" ||
    { echo "systemd template must be 0644" >&2; exit 1; }

mkdir -p "$tmp/ctrl"
dpkg-deb -e "$deb" "$tmp/ctrl"
for script in preinst postinst prerm postrm; do
    [ -f "$tmp/ctrl/$script" ] || { echo "missing $script in deb" >&2; exit 1; }
done
grep -q 'uninstall-cleanup' "$tmp/ctrl/prerm" ||
    { echo "deb prerm does not call uninstall-cleanup" >&2; exit 1; }
grep -q '0|remove|purge' "$tmp/ctrl/prerm" ||
    { echo "deb prerm does not handle the rpm erase arg 0" >&2; exit 1; }
grep -q 'pkill -TERM -x whoisthat-core' "$tmp/ctrl/postrm" ||
    { echo "deb postrm does not stop whoisthat-core" >&2; exit 1; }
grep -q -- '-t mangle -S' "$tmp/ctrl/postrm" ||
    { echo "deb postrm does not clean legacy mangle rules" >&2; exit 1; }
grep -q 'rp_filter.state' "$tmp/ctrl/postrm" ||
    { echo "deb postrm does not restore rp_filter" >&2; exit 1; }

if command -v rpm >/dev/null 2>&1; then
    nfpm package --config pkg/nfpm.yaml --packager rpm --target "$tmp/" >/dev/null
    rpmfile=$(find "$tmp" -maxdepth 1 -name '*.rpm' -print -quit)
    [ -n "$rpmfile" ] || { echo "nfpm did not create an .rpm" >&2; exit 1; }
    rpm -qp --queryformat '[%{FILENAMES} %{FILEMODES:perms}\n]' "$rpmfile" > "$tmp/rpm.files"
    rpm -qp --scripts "$rpmfile" > "$tmp/rpm.scripts"
    for path in \
        /usr/bin/whoisthat /usr/bin/whoisthat-core /usr/bin/whoisthat-runner \
        /usr/lib/whoisthat/authorize-core /usr/lib/whoisthat/uninstall-cleanup \
        /usr/lib/whoisthat/init/systemd/whoisthat-core.service; do
        grep -q "^$path " "$tmp/rpm.files" || { echo "missing $path in rpm" >&2; exit 1; }
    done
    for path in \
        /usr/bin/whoisthat /usr/bin/whoisthat-core \
        /usr/lib/whoisthat/authorize-core /usr/lib/whoisthat/uninstall-cleanup \
        /usr/lib/whoisthat/init/openrc/whoisthat-core; do
        grep -q "^$path -rwxr-xr-x$" "$tmp/rpm.files" ||
            { echo "expected 0755 for $path in rpm" >&2; grep " $path" "$tmp/rpm.files" >&2; exit 1; }
    done
    grep -q "^/usr/lib/whoisthat/init/systemd/whoisthat-core.service -rw-r--r--$" "$tmp/rpm.files" ||
        { echo "rpm systemd template must be 0644" >&2; exit 1; }
    grep -q 'uninstall-cleanup' "$tmp/rpm.scripts" ||
        { echo "rpm scripts miss uninstall-cleanup" >&2; exit 1; }
    grep -q '0|remove|purge' "$tmp/rpm.scripts" ||
        { echo "rpm scripts miss the prerm erase arg" >&2; exit 1; }
    grep -q 'pkill -TERM -x whoisthat-core' "$tmp/rpm.scripts" ||
        { echo "rpm scripts miss postrm core stop" >&2; exit 1; }
    grep -q -- '-t mangle -S' "$tmp/rpm.scripts" ||
        { echo "rpm scripts miss postrm legacy mangle cleanup" >&2; exit 1; }
    grep -q 'rp_filter.state' "$tmp/rpm.scripts" ||
        { echo "rpm scripts miss postrm rp_filter restore" >&2; exit 1; }
fi

echo "nfpm smoke tests passed"
