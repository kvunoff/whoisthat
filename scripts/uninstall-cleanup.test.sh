#!/bin/sh
# Offline tests for scripts/uninstall-cleanup with mocked networking tools.
set -eu

here=$(cd -- "$(dirname -- "$0")" && pwd)
tool=$here/uninstall-cleanup

root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT

bin="$root/bin"
mkdir -p "$bin"
log="$root/calls.log"
: > "$log"
ipt_state="$root/ipt-state"
mkdir -p "$ipt_state"

stub() {
    name=$1
    cat > "$bin/$name" <<EOF
#!/bin/sh
printf '%s %s\n' "$name" "\$*" >> "$log"
if [ "$name" = pgrep ]; then exit 1; fi
exit 0
EOF
    chmod +x "$bin/$name"
}
for name in pkill pgrep nft ip resolvectl sysctl sleep; do
    stub "$name"
done

make_ipt_stub() {
    name=$1
    cat > "$bin/$name" <<EOF
#!/bin/sh
printf '%s %s\n' "$name" "\$*" >> "$log"
if [ "\$1" = "-t" ] && [ "\$2" = "mangle" ] && [ "\$3" = "-S" ]; then
    cat "$ipt_state/$name-\$4" 2>/dev/null || true
fi
exit 0
EOF
    chmod +x "$bin/$name"
}
make_ipt_stub iptables
make_ipt_stub ip6tables

real_stat=$(command -v stat)
cat > "$bin/stat" <<EOF
#!/bin/sh
if [ -n "\${FAKE_STAT_PATH:-}" ] && [ "\$#" -eq 4 ] && [ "\$1" = "-c" ] && [ "\$2" = "%u %a" ] && [ "\$3" = "--" ] && [ "\$4" = "\$FAKE_STAT_PATH" ]; then
    printf '%s %s\n' "\${FAKE_STAT_OWNER:-0}" "\${FAKE_STAT_MODE:-600}"
    exit 0
fi
exec "$real_stat" "\$@"
EOF
chmod +x "$bin/stat"

make_proc_rp() {
    _mp_proc=$1
    _mp_iface=$2
    _mp_value=$3
    mkdir -p "$_mp_proc/net/ipv4/conf/$_mp_iface"
    printf '%s\n' "$_mp_value" > "$_mp_proc/net/ipv4/conf/$_mp_iface/rp_filter"
}

cat > "$ipt_state/iptables-PREROUTING" <<'EOF'
-P PREROUTING ACCEPT
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -m comment --comment wt-connmark-new -j CONNMARK --set-mark 0x1
-A PREROUTING -i eth0 -m conntrack --ctdir ORIGINAL -m connmark --mark 0x1 -m comment --comment wt-bypass-down -j WT_BYPASS_DOWN
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-mark 0x1
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -j CONNMARK --set-mark 0x1
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x1 -j MARK --set-mark 0x1
-A PREROUTING -i eth0 -j WT_BYPASS_DOWN
-A PREROUTING -i eth0 -j ACCEPT
-A PREROUTING -i eth0 -m conntrack --ctstate NEW -m comment --comment other -j CONNMARK --set-mark 0x2
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x2 -j MARK --set-mark 0x2
EOF
marker="$root/pwned"
printf '%s\n' "-A PREROUTING -i eth0 -m conntrack --ctdir REPLY -m connmark --mark 0x1 -m comment --comment \"wt-bypass-up \$(touch $marker) \`touch $marker\`\" -j MARK --set-mark 0x1" >> "$ipt_state/iptables-PREROUTING"
cat > "$ipt_state/iptables-OUTPUT" <<'EOF'
-P OUTPUT ACCEPT
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-mark 0x1
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 0x1 -j MARK --set-mark 0x1
-A OUTPUT -j ACCEPT
EOF
cat > "$ipt_state/ip6tables-PREROUTING" <<'EOF'
-P PREROUTING ACCEPT
-A PREROUTING -i wlan0 -m conntrack --ctstate NEW -m comment --comment wt-connmark-new -j CONNMARK --set-mark 1
-A PREROUTING -i wlan0 -m conntrack --ctdir ORIGINAL -m connmark --mark 1 -m comment --comment wt-bypass-down -j WT_BYPASS_DOWN
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-mark 1
-A PREROUTING -i wlan0 -m conntrack --ctstate NEW -j CONNMARK --set-mark 1
-A PREROUTING -m conntrack --ctdir REPLY -m connmark --mark 1 -j MARK --set-mark 1
-A PREROUTING -i wlan0 -j ACCEPT
EOF
cat > "$ipt_state/ip6tables-OUTPUT" <<'EOF'
-P OUTPUT ACCEPT
-A OUTPUT -m conntrack --ctdir REPLY -m connmark --mark 0x1/0x1 -m comment --comment wt-bypass-up -j MARK --set-mark 1
-A OUTPUT -j ACCEPT
EOF

myuid=$(id -u)
uid2=$((myuid + 1))
uid3=$((myuid + 2))

proc_root="$root/proc"
for iface in eth0 whoisthattun wlan0 docker0; do
    make_proc_rp "$proc_root" "$iface" 2
done
make_proc_rp "$proc_root" "bad/name" 2
printf '2\n' > "$proc_root/net/ipv4/rp_filter"

run_root="$root/run"
state_dir="$run_root/$myuid/whoisthat"
mkdir -p "$state_dir"
chmod 700 "$run_root/$myuid" "$state_dir"
printf 'eth0=1\nwhoisthattun=2\ninvalid=9\n..=1\nbad/name=1\n' > "$state_dir/rp_filter.state"
chmod 600 "$state_dir/rp_filter.state"

user_root="$root/run-user"
user_state="$user_root/$myuid/whoisthat"
mkdir -p "$user_state"
chmod 700 "$user_root/$myuid" "$user_state"
printf 'wlan0=0\n' > "$user_state/rp_filter.state"
chmod 600 "$user_state/rp_filter.state"

tmp_root="$root/tmp"
tmp_state="$tmp_root/whoisthat-$myuid/whoisthat"
mkdir -p "$tmp_state"
chmod 700 "$tmp_root/whoisthat-$myuid" "$tmp_state"
printf 'docker0=2\n' > "$tmp_state/rp_filter.state"
chmod 600 "$tmp_state/rp_filter.state"

outside="$root/outside"
mkdir -p "$outside/user/whoisthat" "$outside/wt" "$outside/states" \
    "$outside/tmp/whoisthat" "$user_root" "$run_root/$uid2" \
    "$run_root/$uid3/whoisthat" "$tmp_root"
printf 'sneaky0=1\n' > "$outside/user/whoisthat/rp_filter.state"
ln -s "$outside/user" "$user_root/$uid2"
printf 'sneaky1=0\n' > "$outside/wt/rp_filter.state"
ln -s "$outside/wt" "$run_root/$uid2/whoisthat"
printf 'sneaky2=2\n' > "$outside/states/rp_filter.state"
ln -s "$outside/states/rp_filter.state" "$run_root/$uid3/whoisthat/rp_filter.state"
printf 'sneaky3=1\n' > "$outside/tmp/whoisthat/rp_filter.state"
ln -s "$outside/tmp" "$tmp_root/whoisthat-$uid2"

export PATH="$bin:$PATH"
export WHOISTHAT_TEST_MODE=1
export WHOISTHAT_RUN_ROOT="$run_root"
export WHOISTHAT_USER_RUN_ROOT="$user_root"
export WHOISTHAT_TMP_RUN_ROOT="$tmp_root"
export WHOISTHAT_PROC_SYS_ROOT="$proc_root"

"$tool"

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok    $*"; }

run_isolated() {
    _iso_run=$1
    _iso_user=$2
    _iso_tmp=$3
    _iso_proc=$4
    : > "$log"
    WHOISTHAT_RUN_ROOT="$_iso_run" \
    WHOISTHAT_USER_RUN_ROOT="$_iso_user" \
    WHOISTHAT_TMP_RUN_ROOT="$_iso_tmp" \
    WHOISTHAT_PROC_SYS_ROOT="$_iso_proc" \
    "$tool"
}

grep -q '^pkill -TERM -x whoisthat-core$' "$log" || fail "core was not stopped"
pass "stops running whoisthat-core"

for table in \
    "inet whoisthat_ks" "ip whoisthat_mangle" "ip6 whoisthat_mangle" \
    "inet whoisthat_mangle" "inet whoisthat_split" "ip whoisthat" "ip6 whoisthat"; do
    grep -q "^nft delete table $table$" "$log" || fail "missing nft cleanup: $table"
done
pass "cleans all nftables tables"

grep -q '^iptables -F WHOISTHAT_KS$' "$log" || fail "iptables kill-switch not cleaned"
grep -q '^ip6tables -F WHOISTHAT_KS$' "$log" || fail "ip6tables kill-switch not cleaned"
for chain in WHOISTHAT_DNS_OUT WHOISTHAT_DNS_PRE WHOISTHAT_DNS_POST; do
    grep -q "^iptables -t nat -F $chain$" "$log" || fail "iptables DNS chain not cleaned: $chain"
    grep -q "^ip6tables -t nat -F $chain$" "$log" || fail "ip6tables DNS chain not cleaned: $chain"
done
pass "cleans iptables/ip6tables chains"

for ipt in iptables ip6tables; do
    for chain in PREROUTING OUTPUT; do
        grep -q "^$ipt -t mangle -S $chain$" "$log" || fail "$ipt mangle $chain not listed"
    done
    grep -q "^$ipt -t mangle -F WT_BYPASS_DOWN$" "$log" || fail "$ipt WT_BYPASS_DOWN not flushed"
    grep -q "^$ipt -t mangle -X WT_BYPASS_DOWN$" "$log" || fail "$ipt WT_BYPASS_DOWN not deleted"
done
while IFS= read -r expected; do
    [ -n "$expected" ] || continue
    grep -qxF -- "$expected" "$log" || fail "missing mangle cleanup: $expected"
done <<'EOF'
iptables -t mangle -D PREROUTING 10
iptables -t mangle -D PREROUTING 6
iptables -t mangle -D PREROUTING 5
iptables -t mangle -D PREROUTING 4
iptables -t mangle -D PREROUTING 3
iptables -t mangle -D PREROUTING 2
iptables -t mangle -D PREROUTING 1
iptables -t mangle -D OUTPUT 2
iptables -t mangle -D OUTPUT 1
ip6tables -t mangle -D PREROUTING 5
ip6tables -t mangle -D PREROUTING 4
ip6tables -t mangle -D PREROUTING 3
ip6tables -t mangle -D PREROUTING 2
ip6tables -t mangle -D PREROUTING 1
ip6tables -t mangle -D OUTPUT 1
EOF
[ "$(grep -cF -- ' -t mangle -D ' "$log")" -eq 15 ] || fail "unexpected number of mangle rule deletions"
while IFS= read -r del; do
    case "$del" in
        *" -t mangle -D "*) ;;
        *) continue ;;
    esac
    case "$del" in
        "iptables -t mangle -D PREROUTING "*) rest=${del#iptables -t mangle -D PREROUTING } ;;
        "iptables -t mangle -D OUTPUT "*) rest=${del#iptables -t mangle -D OUTPUT } ;;
        "ip6tables -t mangle -D PREROUTING "*) rest=${del#ip6tables -t mangle -D PREROUTING } ;;
        "ip6tables -t mangle -D OUTPUT "*) rest=${del#ip6tables -t mangle -D OUTPUT } ;;
        *) fail "mangle rule deleted by non-numeric rule spec: $del" ;;
    esac
    case "$rest" in
        ''|*[!0-9]*) fail "mangle rule deleted with non-numeric index: $del" ;;
    esac
done < "$log"
[ ! -e "$marker" ] || fail "iptables rule text was executed"
for kept in '-j ACCEPT' '--comment other' '--set-mark 0x2' '--mark 0x2'; do
    if grep -qF -- "$kept" "$log"; then fail "unrelated mangle rule was deleted: $kept"; fi
done
pass "cleans legacy iptables/ip6tables mangle conntrack rules"

grep -q '^ip rule del table 100$' "$log" || fail "ip rule table 100 not cleaned"
grep -q '^ip rule del table 200$' "$log" || fail "ip rule table 200 not cleaned"
grep -q '^ip -6 rule del table 100$' "$log" || fail "ip6 rule table 100 not cleaned"
grep -q '^ip -4 route flush proto 198$' "$log" || fail "direct v4 routes not flushed"
grep -q '^ip -6 route flush proto 198$' "$log" || fail "direct v6 routes not flushed"
pass "cleans policy routing and direct routes"

grep -q '^sysctl -w net.ipv4.conf.eth0.rp_filter=1$' "$log" || fail "rp_filter eth0 not restored"
grep -q '^sysctl -w net.ipv4.conf.whoisthattun.rp_filter=2$' "$log" || fail "rp_filter tun not restored"
grep -q '^sysctl -w net.ipv4.conf.wlan0.rp_filter=0$' "$log" || fail "rp_filter wlan0 not restored"
grep -q '^sysctl -w net.ipv4.conf.docker0.rp_filter=2$' "$log" || fail "rp_filter docker0 not restored"
if grep -q 'invalid' "$log"; then fail "invalid rp_filter state was used"; fi
if grep -q 'sneaky' "$log"; then fail "followed symlinked rp_filter path"; fi
if grep -q 'bad/name' "$log"; then fail "invalid interface name was restored"; fi
if grep -qF -- 'net.ipv4.conf....rp_filter' "$log"; then fail "path traversal interface was restored"; fi
[ ! -e "$state_dir/rp_filter.state" ] || fail "rp_filter state file not removed"
[ ! -e "$user_state/rp_filter.state" ] || fail "user runtime rp_filter state not removed"
[ ! -e "$tmp_state/rp_filter.state" ] || fail "tmp runtime rp_filter state not removed"
[ -f "$outside/user/whoisthat/rp_filter.state" ] || fail "followed symlinked runtime dir"
[ -f "$outside/wt/rp_filter.state" ] || fail "followed symlinked whoisthat dir"
[ -f "$outside/states/rp_filter.state" ] || fail "followed symlinked state file"
[ -L "$run_root/$uid3/whoisthat/rp_filter.state" ] || fail "removed symlinked state file"
[ -f "$outside/tmp/whoisthat/rp_filter.state" ] || fail "followed symlinked tmp runtime dir"
pass "restores rp_filter from run/user/tmp roots and skips symlinks"

grep -q '^resolvectl revert whoisthattun$' "$log" || fail "resolvectl not reverted"
grep -q '^ip tuntap del mode tun dev whoisthattun$' "$log" || fail "TUN link not removed"
pass "reverts resolvectl and removes TUN"

h2="$root/h2"
h2_run_state="$h2/run/$myuid/whoisthat"
mkdir -p "$h2_run_state"
chmod 700 "$h2/run/$myuid" "$h2_run_state"
printf 'filemode=1\n' > "$h2_run_state/rp_filter.state"
chmod 666 "$h2_run_state/rp_filter.state"
h2_user_state="$h2/user/$myuid/whoisthat"
mkdir -p "$h2_user_state"
chmod 700 "$h2/user/$myuid" "$h2_user_state"
printf 'fileowner=1\n' > "$h2_user_state/rp_filter.state"
chmod 600 "$h2_user_state/rp_filter.state"
h2_tmp_state="$h2/tmp/whoisthat-$myuid/whoisthat"
mkdir -p "$h2_tmp_state"
chmod 700 "$h2/tmp/whoisthat-$myuid" "$h2_tmp_state"
h2_link_target="$h2/link-target"
printf 'filestate=1\n' > "$h2_link_target"
ln -s "$h2_link_target" "$h2_tmp_state/rp_filter.state"
h2_proc="$h2/proc"
for iface in filemode fileowner filestate; do
    make_proc_rp "$h2_proc" "$iface" 2
done
FAKE_STAT_PATH="$h2_user_state/rp_filter.state"
FAKE_STAT_OWNER=$((myuid + 1))
FAKE_STAT_MODE=600
export FAKE_STAT_PATH FAKE_STAT_OWNER FAKE_STAT_MODE
run_isolated "$h2/run" "$h2/user" "$h2/tmp" "$h2_proc"
unset FAKE_STAT_PATH FAKE_STAT_OWNER FAKE_STAT_MODE
for name in filemode fileowner filestate; do
    if grep -q "$name" "$log"; then fail "restored hostile rp_filter state: $name"; fi
done
[ -f "$h2_run_state/rp_filter.state" ] || fail "removed group/other-writable state file"
[ -f "$h2_user_state/rp_filter.state" ] || fail "removed wrong-owner state file"
[ -L "$h2_tmp_state/rp_filter.state" ] || fail "removed symlink state file"
[ -f "$h2_link_target" ] || fail "followed symlink state file"
pass "rejects hostile rp_filter state files"

h3="$root/h3"
h3_out="$h3/out"
mkdir -p "$h3_out/canon" "$h3_out/user/whoisthat" "$h3_out/tmp/whoisthat"
printf 'symcanon=1\n' > "$h3_out/canon/rp_filter.state"
printf 'symuser=1\n' > "$h3_out/user/whoisthat/rp_filter.state"
printf 'symtmp=1\n' > "$h3_out/tmp/whoisthat/rp_filter.state"
h3_run="$h3/run"
mkdir -p "$h3_run/$myuid"
chmod 700 "$h3_run/$myuid"
ln -s "$h3_out/canon" "$h3_run/$myuid/whoisthat"
h3_user="$h3/user"
mkdir -p "$h3_user"
ln -s "$h3_out/user" "$h3_user/$myuid"
h3_tmp="$h3/tmp"
mkdir -p "$h3_tmp"
ln -s "$h3_out/tmp" "$h3_tmp/whoisthat-$myuid"
h3_proc="$h3/proc"
for iface in symcanon symuser symtmp; do
    make_proc_rp "$h3_proc" "$iface" 2
done
run_isolated "$h3_run" "$h3_user" "$h3_tmp" "$h3_proc"
for name in symcanon symuser symtmp; do
    if grep -q "$name" "$log"; then fail "followed symlinked rp_filter directory: $name"; fi
done
[ -f "$h3_out/canon/rp_filter.state" ] || fail "touched state through symlinked whoisthat dir"
[ -f "$h3_out/user/whoisthat/rp_filter.state" ] || fail "touched state through symlinked uid dir"
[ -f "$h3_out/tmp/whoisthat/rp_filter.state" ] || fail "touched state through symlinked tmp dir"
pass "rejects symlinked rp_filter directory paths"

h4="$root/h4"
h4_run_state="$h4/run/$myuid/whoisthat"
mkdir -p "$h4_run_state"
chmod 700 "$h4/run/$myuid" "$h4_run_state"
printf 'not2=1\nnotexact=1\n' > "$h4_run_state/rp_filter.state"
chmod 600 "$h4_run_state/rp_filter.state"
h4_user_wt="$h4/user/$myuid/whoisthat"
mkdir -p "$h4_user_wt"
chmod 700 "$h4/user/$myuid"
chmod 755 "$h4_user_wt"
printf 'dirmode=1\n' > "$h4_user_wt/rp_filter.state"
chmod 600 "$h4_user_wt/rp_filter.state"
h4_tmp_wt="$h4/tmp/whoisthat-$uid2/whoisthat"
mkdir -p "$h4_tmp_wt"
chmod 700 "$h4/tmp/whoisthat-$uid2" "$h4_tmp_wt"
printf 'dirowner=1\n' > "$h4_tmp_wt/rp_filter.state"
chmod 600 "$h4_tmp_wt/rp_filter.state"
h4_proc="$h4/proc"
make_proc_rp "$h4_proc" not2 1
make_proc_rp "$h4_proc" notexact 20
make_proc_rp "$h4_proc" dirmode 2
make_proc_rp "$h4_proc" dirowner 2
run_isolated "$h4/run" "$h4/user" "$h4/tmp" "$h4_proc"
for name in not2 notexact dirmode dirowner; do
    if grep -q "$name" "$log"; then fail "restored rp_filter when guard failed: $name"; fi
done
[ ! -e "$h4_run_state/rp_filter.state" ] || fail "processed state file not removed"
[ -f "$h4_user_wt/rp_filter.state" ] || fail "removed state file under insecure dir mode"
[ -f "$h4_tmp_wt/rp_filter.state" ] || fail "removed state file under wrong-owner dir"
pass "checks proc rp_filter value and directory ownership/mode"

echo "uninstall-cleanup tests passed"
