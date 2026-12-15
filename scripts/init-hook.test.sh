#!/bin/sh
# Tests for scripts/init-hook with a fake libdir and passwd file.
set -eu

here=$(cd -- "$(dirname -- "$0")" && pwd)
hook=$here/init-hook

root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT

uid=$(id -u)
[ "$uid" -ge 1000 ] || { echo "skip: needs a normal user"; exit 0; }

lib="$root/lib"
mkdir -p "$lib"
log="$root/cgroup.log"
cat > "$lib/cgroup-setup" <<EOF
#!/bin/sh
echo "\$*" >> "$log"
exit 0
EOF
chmod +x "$lib/cgroup-setup"

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok    $*"; }

home="$root/home with space"
mkdir -p "$home/.config/whoisthat"
for marker in core-stop core-start core-restart core-run core.pid; do
    : > "$home/.config/whoisthat/$marker"
done
: > "$home/.config/whoisthat/autostart"
printf 'init\n' > "$home/.config/whoisthat/autostart-backend"

# A symlinked config dir must not be followed by root rm.
real_target="$root/target"
mkdir -p "$real_target"
: > "$real_target/core-stop"
sym_home="$root/symhome"
mkdir -p "$sym_home/.config"
ln -s "$real_target" "$sym_home/.config/whoisthat"

passwd="$root/passwd"
printf 'testuser:x:%s:%s::%s:/bin/sh\n' "$uid" "$uid" "$home" > "$passwd"
printf 'symuser:x:%s:%s::%s:/bin/sh\n' "$uid" "$uid" "$sym_home" >> "$passwd"

WHOISTHAT_TEST_MODE=1 WHOISTHAT_LIBDIR="$lib" WHOISTHAT_PASSWD_FILE="$passwd" \
    "$hook" || fail "init-hook failed"

grep -q -- "^--all-users$" "$log" || fail "cgroup-setup --all-users not called"
for marker in core-stop core-start core-restart core-run core.pid; do
    [ ! -e "$home/.config/whoisthat/$marker" ] || fail "$marker survived"
done
[ -e "$home/.config/whoisthat/autostart" ] || fail "autostart was removed"
[ -e "$home/.config/whoisthat/autostart-backend" ] || fail "autostart-backend was removed"
pass "clears session markers, preserves autostart, handles spaces"

[ -e "$real_target/core-stop" ] || fail "symlinked config dir was followed"
pass "refuses symlinked config directory"

echo "init-hook tests passed"
