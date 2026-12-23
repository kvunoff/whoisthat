#!/usr/bin/env bash
#
# IPC smoke test: start a real whoisthat-core in a throwaway XDG sandbox and
# read its state through the TUI's CLI. Catches transport/handshake drift that
# the struct-level contract snapshot cannot see.
#
# The core runs with WHOISTHAT_TEST_MODE=1, which skips the geo/Xray downloads,
# startup firewall reconcile and subscription updates — those touch the network
# and global nftables state.
#
# Inputs (all optional):
#   WHOISTHAT_E2E_CORE  core binary (default: core/core/whoisthat-core)
#   WHOISTHAT_BIN       TUI/CLI binary (default: target/debug/whoisthat)

set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 1
CORE_BIN=${WHOISTHAT_E2E_CORE:-$ROOT/core/core/whoisthat-core}
TUI_BIN=${WHOISTHAT_BIN:-$ROOT/target/debug/whoisthat}

if [ "$(id -u)" = "0" ]; then
  echo "ipc-e2e: refusing to run as root (the core touches firewall state)" >&2
  exit 1
fi

for bin in "$CORE_BIN" "$TUI_BIN"; do
  if [ ! -x "$bin" ]; then
    echo "ipc-e2e: missing $bin (build it first: make core && cargo build)" >&2
    exit 1
  fi
done

# Host safety: RuntimeBase() prefers a valid canonical /run/whoisthat/<uid>
# over XDG_RUNTIME_DIR on both sides, so this sandbox would not be isolated
# on a host where systemd/init created that directory. Refuse up front
# instead of timing out (live core holds the flock) or writing into the
# host runtime directory (stopped core, valid canonical dir).
CANONICAL="/run/whoisthat/$(id -u)"
if [ -d "$CANONICAL" ] && [ ! -L "$CANONICAL" ] &&
   [ "$(stat -c '%u' "$CANONICAL" 2>/dev/null)" = "$(id -u)" ] &&
   [ "$(stat -c '%a' "$CANONICAL" 2>/dev/null)" = "700" ]; then
    echo "ipc-e2e: canonical runtime $CANONICAL is valid and wins over the XDG sandbox;" >&2
    echo "ipc-e2e: stop the host core or run this in CI/a clean container instead." >&2
    exit 1
fi

TMP=$(mktemp -d "${TMPDIR:-/tmp}/whoisthat-ipc-e2e.XXXXXX") || exit 1
PID=""
cleanup() {
  if [ -n "$PID" ]; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

export XDG_CONFIG_HOME="$TMP/config"
export XDG_DATA_HOME="$TMP/data"
export XDG_RUNTIME_DIR="$TMP/run"
export HOME="$TMP/home"
mkdir -p "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_RUNTIME_DIR" "$HOME"
chmod 700 "$XDG_RUNTIME_DIR"

SOCKET="$XDG_RUNTIME_DIR/whoisthat/core.sock"
WANT_PROTOCOL=$(tr -d '[:space:]' < "$ROOT/core/core/lib/version/protocol.txt")
WANT_VERSION=$(sed -n 's/^const CoreVersion = "\(.*\)"$/\1/p' "$ROOT/core/core/lib/version/version.go")
if [ -z "$WANT_PROTOCOL" ] || [ -z "$WANT_VERSION" ]; then
  echo "ipc-e2e: cannot read the expected version from the core sources" >&2
  exit 1
fi

WHOISTHAT_TEST_MODE=1 WHOISTHAT_LOG_LEVEL=error "$CORE_BIN" &
PID=$!

deadline=$((SECONDS + 30))
while [ "$SECONDS" -lt "$deadline" ]; do
  if ! kill -0 "$PID" 2>/dev/null; then
    echo "ipc-e2e: core exited during startup" >&2
    exit 1
  fi
  if state=$("$TUI_BIN" core status --socket "$SOCKET" --json 2>/dev/null); then
    case "$state" in
      *'"running":true'*) ;;
      *) sleep 0.2; continue ;;
    esac

    case "$state" in
      *"\"protocol\":$WANT_PROTOCOL"*) ;;
      *) echo "ipc-e2e: protocol mismatch, the CLI saw: $state" >&2; exit 1 ;;
    esac
    case "$state" in
      *"\"version\":\"$WANT_VERSION\""*) ;;
      *) echo "ipc-e2e: core version mismatch, the CLI saw: $state" >&2; exit 1 ;;
    esac

    # --- database snapshots ------------------------------------------------
    backups=$("$TUI_BIN" core backups --socket "$SOCKET" --json) || {
      echo "ipc-e2e: core backups --json failed" >&2
      exit 1
    }
    case "$backups" in
      \[*\]) ;;
      *) echo "ipc-e2e: core backups returned invalid JSON: $backups" >&2; exit 1 ;;
    esac
    backup_day=$(printf '%s\n' "$backups" | tr '{' '\n' | sed -n 's/.*"day":"\([0-9][0-9]*\)".*/\1/p' | head -n 1)
    if [ "${#backup_day}" -ne 8 ]; then
      echo "ipc-e2e: core backups --json did not report a snapshot day: $backups" >&2
      exit 1
    fi

    # --- traffic contract -------------------------------------------------
    # In TEST_MODE the core runs a deterministic synthetic meter, so the
    # snapshot and the frame stream can be checked without Xray.
    state=$("$TUI_BIN" status --socket "$SOCKET" --json 2>/dev/null) || {
      echo "ipc-e2e: status --json failed" >&2
      exit 1
    }
    case "$state" in
      *'"rx_speed_bytes":'*) ;;
      *) echo "ipc-e2e: status --json missing speed fields: $state" >&2; exit 1 ;;
    esac

    # The first snapshot of a fresh session has no elapsed interval, so its
    # rates are legitimately zero. The stream must produce non-zero rates by
    # the second frame.
    watch=$(timeout 4 "$TUI_BIN" status --watch --socket "$SOCKET" --json 2>/dev/null || true)
    frames=$(printf '%s\n' "$watch" | grep -c 'rx_speed_bytes' || true)
    nonzero=$(printf '%s\n' "$watch" | grep -c '"rx_speed_bytes":[1-9]' || true)
    if [ "$frames" -lt 2 ] || [ "$nonzero" -lt 1 ]; then
      echo "ipc-e2e: expected a traffic-sample stream with rates, got $frames frames ($nonzero non-zero)" >&2
      exit 1
    fi

    # --- anti-DPI settings ------------------------------------------------
    "$TUI_BIN" settings set \
      anti-dpi.fragment.enabled=true \
      anti-dpi.fragment.packets=1-2 \
      anti-dpi.noise.type=hex \
      anti-dpi.noise.packet=00ff \
      --socket "$SOCKET" >/dev/null
    packets=$("$TUI_BIN" settings get anti-dpi.fragment.packets --socket "$SOCKET" --json)
    case "$packets" in
      *'"value":"1-2"'*) ;;
      *) echo "ipc-e2e: anti-dpi.fragment.packets not applied: $packets" >&2; exit 1 ;;
    esac
    noise_type=$("$TUI_BIN" settings get anti-dpi.noise.type --socket "$SOCKET" --json)
    case "$noise_type" in
      *'"value":"hex"'*) ;;
      *) echo "ipc-e2e: anti-dpi.noise.type not applied: $noise_type" >&2; exit 1 ;;
    esac
    noise_packet=$("$TUI_BIN" settings get anti-dpi.noise.packet --socket "$SOCKET" --json)
    case "$noise_packet" in
      *'"value":"00ff"'*) ;;
      *) echo "ipc-e2e: anti-dpi.noise.packet not applied: $noise_packet" >&2; exit 1 ;;
    esac
    grep -q '"anti-dpi"' "$XDG_CONFIG_HOME/whoisthat/config.json" ||
      { echo "ipc-e2e: anti-dpi missing from config.json" >&2; exit 1; }
    grep -q '"packets": "1-2"' "$XDG_CONFIG_HOME/whoisthat/config.json" ||
      { echo "ipc-e2e: anti-dpi fragment not persisted" >&2; exit 1; }

    # --- network settings -------------------------------------------------
    "$TUI_BIN" settings set tun-mtu=1280 dns-servers=9.9.9.9,2620:fe::fe \
      --socket "$SOCKET" >/dev/null
    mtu=$("$TUI_BIN" settings get tun-mtu --socket "$SOCKET" --json)
    case "$mtu" in
      *'"value":1280'*) ;;
      *) echo "ipc-e2e: tun-mtu not applied: $mtu" >&2; exit 1 ;;
    esac
    dns=$("$TUI_BIN" settings get dns-servers --socket "$SOCKET" --json)
    case "$dns" in
      *'"value":"9.9.9.9,2620:fe::fe"'*) ;;
      *) echo "ipc-e2e: dns-servers not applied: $dns" >&2; exit 1 ;;
    esac
    grep -q '"tun-mtu": 1280' "$XDG_CONFIG_HOME/whoisthat/config.json" ||
      { echo "ipc-e2e: tun-mtu missing from config.json" >&2; exit 1; }
    if "$TUI_BIN" settings set dns-servers=not-an-ip --socket "$SOCKET" >/dev/null 2>&1; then
      echo "ipc-e2e: invalid dns-servers was accepted" >&2
      exit 1
    fi
    dns_after=$("$TUI_BIN" settings get dns-servers --socket "$SOCKET" --json)
    case "$dns_after" in
      *'"value":"9.9.9.9,2620:fe::fe"'*) ;;
      *) echo "ipc-e2e: invalid dns-servers changed the stored value: $dns_after" >&2; exit 1 ;;
    esac

    # --- core repair ------------------------------------------------------
    config_file="$XDG_CONFIG_HOME/whoisthat/config.json"
    cp "$config_file" "$config_file.bak"
    printf '{"broken":' > "$config_file"
    repair=$("$TUI_BIN" core repair --socket "$SOCKET" --json) || {
      echo "ipc-e2e: core repair --json failed" >&2
      exit 1
    }
    case "$repair" in
      *'"ok":true'*'"config_status":"ok"'*) ;;
      *) echo "ipc-e2e: core repair returned unexpected JSON: $repair" >&2; exit 1 ;;
    esac
    grep -q '"tun-mtu": 1280' "$config_file" ||
      { echo "ipc-e2e: core repair did not restore config.json" >&2; exit 1; }
    rm -f "$config_file.bak" "$config_file.bak.prev"
    if timeout 5 "$TUI_BIN" core repair --socket "$SOCKET" --json \
        >"$TMP/repair-fail.out" 2>"$TMP/repair-fail.err"; then
      echo "ipc-e2e: core repair succeeded without a backup" >&2
      exit 1
    fi
    grep -q 'no settings backup available' "$TMP/repair-fail.err" ||
      { echo "ipc-e2e: core repair did not report the missing backup" >&2; cat "$TMP/repair-fail.err" >&2; exit 1; }

    # --- summary state and profile pagination ------------------------------
    "$TUI_BIN" profile add --group E2E --socket "$SOCKET" \
      'vless://11111111-2222-3333-4444-555555555555@127.0.0.1:443?type=tcp&security=none#E2E' >/dev/null
    subs=$("$TUI_BIN" sub list --socket "$SOCKET" --json)
    case "$subs" in
      *'"profiles_count":1'*) ;;
      *) echo "ipc-e2e: summary sub list did not report one profile: $subs" >&2; exit 1 ;;
    esac
    profiles=$("$TUI_BIN" profile list --group E2E --socket "$SOCKET" --json)
    case "$profiles" in
      *'"name":"E2E"'*) ;;
      *) echo "ipc-e2e: paginated profile list did not return the seeded profile: $profiles" >&2; exit 1 ;;
    esac

    # --- database restore --------------------------------------------------
    # Run this after the group/profile checks: restoring the startup snapshot
    # rolls the live database back and keeps the previous one as db.broken-*.
    restored=$("$TUI_BIN" core restore --day "$backup_day" --yes --socket "$SOCKET" --json) || {
      echo "ipc-e2e: core restore --json failed" >&2
      exit 1
    }
    case "$restored" in
      *'"ok":true'*'"day":"'"$backup_day"'"'*) ;;
      *) echo "ipc-e2e: core restore returned unexpected JSON: $restored" >&2; exit 1 ;;
    esac
    db_dir="$XDG_DATA_HOME/whoisthat/db"
    if [ ! -d "$db_dir" ]; then
      echo "ipc-e2e: restore did not leave a live database at $db_dir" >&2
      exit 1
    fi
    if [ -e "$db_dir/.restore-ready" ]; then
      echo "ipc-e2e: restore left .restore-ready in the live database" >&2
      exit 1
    fi
    broken_count=$(find "$XDG_DATA_HOME/whoisthat" -maxdepth 1 -type d -name 'db.broken-*' | wc -l | tr -d ' ')
    if [ "$broken_count" -lt 1 ]; then
      echo "ipc-e2e: restore did not keep the previous database as db.broken-*" >&2
      exit 1
    fi
    staging_count=$(find "$XDG_DATA_HOME/whoisthat" -maxdepth 1 -type d -name 'db.restore-*' | wc -l | tr -d ' ')
    if [ "$staging_count" -ne 0 ]; then
      echo "ipc-e2e: restore left staging directories behind" >&2
      exit 1
    fi
    subs_after=$("$TUI_BIN" sub list --socket "$SOCKET" --json) || {
      echo "ipc-e2e: sub list after restore failed" >&2
      exit 1
    }
    case "$subs_after" in
      \[\]) ;;
      *) echo "ipc-e2e: restore did not roll back the seeded group: $subs_after" >&2; exit 1 ;;
    esac

    if command -v python3 >/dev/null 2>&1; then
      python3 - "$SOCKET" <<'PY' || exit 1
import json, socket, struct, sys, time

sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.settimeout(3)
sock.connect(sys.argv[1])
request = b'{"msg":"get-application-state","data":{}}'
sock.sendall(struct.pack(">I", len(request)) + request)
names = set()
traffic = None
samples = []
deadline = time.time() + 3
buf = b""
while time.time() < deadline:
    try:
        chunk = sock.recv(65536)
    except socket.timeout:
        break
    if not chunk:
        break
    buf += chunk
    while len(buf) >= 4:
        length = struct.unpack(">I", buf[:4])[0]
        if len(buf) < 4 + length:
            break
        payload, buf = buf[4:4 + length], buf[4 + length:]
        frame = json.loads(payload)
        name = frame.get("msg")
        names.add(name)
        if name == "application-state":
            traffic = frame.get("data", {}).get("traffic")
        elif name == "traffic-sample":
            samples.append(frame.get("data", {}))
if "traffic-sample" not in names:
    sys.exit("ipc-e2e: no traffic-sample frame on the raw socket")
if "traffic-stats" in names:
    sys.exit("ipc-e2e: removed traffic-stats frame is still broadcast")
if not isinstance(traffic, dict) or not traffic.get("session_id"):
    sys.exit("ipc-e2e: application-state has no traffic snapshot")
if not all(s.get("session_id") for s in samples):
    sys.exit("ipc-e2e: traffic-sample frames have no session_id")
print("ipc-e2e: traffic snapshots ok")

# Feature-gated set-warp smoke on raw IPC (no live WARP connection).
buf = bytearray(buf)
def read_frame(timeout_s=3.0):
    end = time.time() + timeout_s
    while True:
        if len(buf) >= 4:
            ln = struct.unpack(">I", buf[:4])[0]
            if len(buf) >= 4 + ln:
                frame = json.loads(bytes(buf[4:4 + ln]))
                del buf[:4 + ln]
                return frame
        sock.settimeout(max(0.1, end - time.time()))
        chunk = sock.recv(65536)
        if not chunk:
            raise RuntimeError("ipc-e2e: socket closed")
        buf.extend(chunk)

msg = json.dumps({"msg": "get-application-state", "data": {}, "id": "warp-st"}).encode()
sock.sendall(struct.pack(">I", len(msg)) + msg)
features = []
for _ in range(20):
    f = read_frame()
    if f.get("msg") == "application-state":
        features = f["data"].get("ipc_features", [])
        break
if "warp" in features:
    import base64
    priv_key = base64.b64encode(bytes(range(1, 33))).decode()
    pub_key = base64.b64encode(bytes(range(33, 65))).decode()
    wg = (f"[Interface]\nPrivateKey = {priv_key}\n"
          "Address = 172.16.0.2/32\nAddress = 2606:4700:110:8::2/128\nMTU = 1280\n\n"
          f"[Peer]\nPublicKey = {pub_key}\n"
          "AllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = 198.51.100.1:2408\n")
    for payload, want in [
        ({"wireguard_config": wg}, "warp-updated"),
        ({"enabled": True}, "warp-updated"),
        ({"clear": True, "enabled": False}, "warn"),
        ({"clear": True}, "warp-updated"),
    ]:
        m = json.dumps({"msg": "set-warp", "data": payload, "id": "warp-t"}).encode()
        sock.sendall(struct.pack(">I", len(m)) + m)
        got = None
        for _ in range(30):
            f = read_frame()
            if f.get("id") == "warp-t" and f.get("msg") in ("warp-updated", "warn"):
                got = f
                break
        if got is None or got["msg"] != want:
            sys.exit(f"ipc-e2e: unexpected set-warp reply for {payload}: {got}")
        if got["msg"] == "warn" and got["data"].get("key") != "set-warp-failed":
            sys.exit(f"ipc-e2e: unexpected warn key: {got}")
        if want == "warp-updated" and priv_key in json.dumps(got):
            sys.exit("ipc-e2e: private key leaked in warp-updated")
    print("ipc-e2e: set-warp feature-gated smoke ok")
PY
    fi

    echo "ipc-e2e: ok (core v$WANT_VERSION, protocol $WANT_PROTOCOL, traffic frames)"
    exit 0
  fi
  sleep 0.2
done

echo "ipc-e2e: core did not answer on $SOCKET within 30s" >&2
exit 1
