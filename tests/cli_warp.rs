use std::ffi::OsStr;
use std::fs;
use std::io::{Read, Write};
use std::os::unix::fs::PermissionsExt;
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::{Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::thread;
use std::time::{Duration, Instant};

use serde_json::{Value, json};

static NEXT_ID: AtomicU64 = AtomicU64::new(0);

const PRIVATE_KEY: &str = "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA=";
const PUBLIC_KEY: &str = "ISIjJCUmJygpKissLS4vMDEyMzQ1Njc4OTo7PD0+P0A=";

fn sample_wg_config() -> String {
    format!(
        "[Interface]\nPrivateKey = {PRIVATE_KEY}\nAddress = 172.16.0.2/32\nDNS = 1.1.1.1\n\n\
         [Peer]\nPublicKey = {PUBLIC_KEY}\nEndpoint = engage.cloudflareclient.com:2408\n\
         AllowedIPs = 0.0.0.0/0\n"
    )
}

fn default_warp_state() -> Value {
    json!({
        "enabled": false,
        "active": false,
        "pending": false,
        "configured": true,
        "endpoint": "engage.cloudflareclient.com:2408",
        "addresses": ["172.16.0.2/32"],
        "mtu": 1280
    })
}

fn fixture_app_state() -> &'static Value {
    static FIXTURE: OnceLock<Value> = OnceLock::new();
    FIXTURE.get_or_init(|| {
        let raw: Value =
            serde_json::from_str(include_str!("../core/core/testdata/ipc-contract.json")).unwrap();
        raw["application_state"].clone()
    })
}

fn app_state_with(warp: Option<Value>) -> Value {
    let mut state = fixture_app_state().clone();
    state["protocol_version"] = json!(6);
    match warp {
        Some(w) => {
            state["warp"] = w;
        }
        None => {
            if let Some(obj) = state.as_object_mut() {
                obj.remove("warp");
            }
            if let Some(features) = state["ipc_features"].as_array_mut() {
                features.retain(|f| f != "warp");
            }
        }
    }
    state
}

struct Sandbox {
    root: PathBuf,
}

impl Sandbox {
    fn new(name: &str) -> Self {
        let root = std::env::temp_dir().join(format!(
            "wh-warp-{}-{}-{}",
            std::process::id(),
            name,
            NEXT_ID.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("config/whoisthat")).unwrap();
        fs::create_dir_all(root.join("data")).unwrap();
        fs::create_dir_all(root.join("run")).unwrap();
        fs::write(root.join("config/whoisthat/autostart-backend"), "desktop").unwrap();
        Self { root }
    }

    fn socket(&self, name: &str) -> PathBuf {
        self.root.join(name)
    }

    fn run(&self, args: &[&str]) -> (Output, Duration) {
        self.run_io(args, None, &[])
    }

    fn run_stdin(&self, args: &[&str], stdin: &[u8]) -> (Output, Duration) {
        self.run_io(args, Some(stdin), &[])
    }

    fn run_io(
        &self,
        args: &[&str],
        stdin_data: Option<&[u8]>,
        extra_env: &[(&str, &OsStr)],
    ) -> (Output, Duration) {
        let mut cmd = Command::new(env!("CARGO_BIN_EXE_whoisthat"));
        cmd.env_clear()
            .env("HOME", &self.root)
            .env("XDG_CONFIG_HOME", self.root.join("config"))
            .env("XDG_DATA_HOME", self.root.join("data"))
            .env("XDG_RUNTIME_DIR", self.root.join("run"))
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .args(args)
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        for (key, value) in extra_env {
            cmd.env(key, value);
        }
        if stdin_data.is_some() {
            cmd.stdin(Stdio::piped());
        } else {
            cmd.stdin(Stdio::null());
        }

        let started = Instant::now();
        let mut child = cmd.spawn().expect("spawn whoisthat");
        if let Some(data) = stdin_data {
            let mut pipe = child.stdin.take().expect("stdin pipe");
            pipe.write_all(data).expect("write stdin");
            drop(pipe);
        }
        loop {
            if child.try_wait().expect("try_wait").is_some() {
                return (child.wait_with_output().expect("output"), started.elapsed());
            }
            if started.elapsed() > Duration::from_secs(10) {
                let _ = child.kill();
                let out = child.wait_with_output().unwrap();
                panic!(
                    "whoisthat {args:?} timed out; stdout={} stderr={}",
                    String::from_utf8_lossy(&out.stdout),
                    String::from_utf8_lossy(&out.stderr)
                );
            }
            thread::sleep(Duration::from_millis(20));
        }
    }
}

impl Drop for Sandbox {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

fn assert_ok(out: &Output) {
    assert_eq!(
        out.status.code(),
        Some(0),
        "stdout: {}\nstderr: {}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
}

fn assert_no_private_key(out: &Output) {
    let stdout = String::from_utf8_lossy(&out.stdout);
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        !stdout.contains(PRIVATE_KEY),
        "private key leaked on stdout"
    );
    assert!(
        !stderr.contains(PRIVATE_KEY),
        "private key leaked on stderr"
    );
}

struct Shared {
    state: Value,
    set_warp_requests: Vec<Value>,
    all_msgs: Vec<String>,
    fail_set_warp: Option<String>,
}

struct FakeCore {
    shared: Arc<Mutex<Shared>>,
    stop: Arc<AtomicBool>,
    handle: Option<thread::JoinHandle<()>>,
}

impl FakeCore {
    fn start(socket: &Path, warp: Option<Value>) -> Self {
        Self::start_with_state(socket, app_state_with(warp))
    }

    fn start_with_state(socket: &Path, state: Value) -> Self {
        let listener = UnixListener::bind(socket).expect("bind fake socket");
        listener.set_nonblocking(true).unwrap();
        let shared = Arc::new(Mutex::new(Shared {
            state,
            set_warp_requests: Vec::new(),
            all_msgs: Vec::new(),
            fail_set_warp: None,
        }));
        let stop = Arc::new(AtomicBool::new(false));
        let thread_shared = Arc::clone(&shared);
        let thread_stop = Arc::clone(&stop);
        let handle = thread::spawn(move || {
            let mut conns = Vec::new();
            while !thread_stop.load(Ordering::Relaxed) {
                match listener.accept() {
                    Ok((stream, _)) => {
                        stream
                            .set_read_timeout(Some(Duration::from_millis(100)))
                            .unwrap();
                        let conn_shared = Arc::clone(&thread_shared);
                        let conn_stop = Arc::clone(&thread_stop);
                        conns.push(thread::spawn(move || {
                            serve_conn(stream, conn_shared, conn_stop);
                        }));
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        thread::sleep(Duration::from_millis(10));
                    }
                    Err(_) => thread::sleep(Duration::from_millis(10)),
                }
            }
            for conn in conns {
                let _ = conn.join();
            }
        });
        Self {
            shared,
            stop,
            handle: Some(handle),
        }
    }

    fn set_fail_set_warp(&self, msg: &str) {
        self.shared.lock().unwrap().fail_set_warp = Some(msg.to_string());
    }

    fn set_warp_state(&self, warp: Value) {
        self.shared.lock().unwrap().state["warp"] = warp;
    }

    fn set_warp_requests(&self) -> Vec<Value> {
        self.shared.lock().unwrap().set_warp_requests.clone()
    }

    fn all_msgs(&self) -> Vec<String> {
        self.shared.lock().unwrap().all_msgs.clone()
    }
}

impl Drop for FakeCore {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}

fn read_frame(stream: &mut UnixStream) -> std::io::Result<Value> {
    let mut len = [0u8; 4];
    stream.read_exact(&mut len)?;
    let n = u32::from_be_bytes(len) as usize;
    if n > 4 * 1024 * 1024 {
        return Err(std::io::Error::other("frame too large"));
    }
    let mut body = vec![0; n];
    stream.read_exact(&mut body)?;
    serde_json::from_slice(&body).map_err(std::io::Error::other)
}

fn write_frame(stream: &mut UnixStream, value: Value) -> std::io::Result<()> {
    let body = serde_json::to_vec(&value).unwrap();
    stream.write_all(&(body.len() as u32).to_be_bytes())?;
    stream.write_all(&body)?;
    stream.flush()
}

fn send_with_id(stream: &mut UnixStream, id: &str, msg: &str, data: Value) {
    let _ = write_frame(stream, json!({"msg": msg, "id": id, "data": data}));
}

fn serve_conn(mut stream: UnixStream, shared: Arc<Mutex<Shared>>, stop: Arc<AtomicBool>) {
    loop {
        if stop.load(Ordering::Relaxed) {
            break;
        }
        let request = match read_frame(&mut stream) {
            Ok(req) => req,
            Err(e)
                if matches!(
                    e.kind(),
                    std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut
                ) =>
            {
                continue;
            }
            Err(_) => break,
        };
        let msg = request["msg"].as_str().unwrap_or("").to_string();
        let id = request["id"].as_str().unwrap_or("").to_string();
        {
            let mut guard = shared.lock().unwrap();
            guard.all_msgs.push(msg.clone());
        }

        match msg.as_str() {
            "get-application-state" => {
                let state = shared.lock().unwrap().state.clone();
                send_with_id(&mut stream, &id, "application-state", state);
            }
            "set-warp" => {
                let data = request["data"].clone();
                let (fail, state_out) = {
                    let mut guard = shared.lock().unwrap();
                    guard.set_warp_requests.push(data.clone());
                    if let Some(fail) = guard.fail_set_warp.clone() {
                        (Some(fail), guard.state.clone())
                    } else {
                        let mut w = guard.state["warp"].clone();
                        if w.is_null() {
                            w = json!({"enabled": false, "configured": false});
                        }
                        if let Some(enabled) = data.get("enabled").and_then(Value::as_bool) {
                            w["enabled"] = json!(enabled);
                        }
                        if data["clear"].as_bool() == Some(true) {
                            w["enabled"] = json!(false);
                            w["configured"] = json!(false);
                            w["active"] = json!(false);
                            w["pending"] = json!(false);
                        }
                        if data
                            .get("wireguard_config")
                            .and_then(Value::as_str)
                            .is_some_and(|s| !s.is_empty())
                        {
                            w["configured"] = json!(true);
                        }
                        guard.state["warp"] = w.clone();
                        let state_out = guard.state.clone();
                        (None, json!({"__warp": w, "__state": state_out}))
                    }
                };
                if let Some(fail) = fail {
                    // Core broadcasts application-state before the fatal request-scoped warn.
                    send_with_id(&mut stream, &id, "application-state", state_out);
                    send_with_id(
                        &mut stream,
                        &id,
                        "warn",
                        json!({"key": "set-warp-failed", "content": fail}),
                    );
                } else {
                    let w = state_out["__warp"].clone();
                    let app = state_out["__state"].clone();
                    send_with_id(&mut stream, &id, "warp-updated", json!({"state": w}));
                    // Core trailing broadcast (echoing the request id) must not confuse the client.
                    send_with_id(&mut stream, &id, "application-state", app);
                }
            }
            _ => {}
        }
    }
}

fn list_warp_entry(out: &Output) -> Value {
    let list: Value = serde_json::from_slice(&out.stdout).expect("list json");
    list.as_array()
        .unwrap()
        .iter()
        .find(|e| e["key"] == "warp")
        .unwrap_or_else(|| panic!("no warp entry in {list}"))
        .clone()
}

#[test]
fn warp_import_stdin_and_file_succeed_without_leaking_keys() {
    let sandbox = Sandbox::new("import-ok");
    let socket = sandbox.socket("core.sock");
    let fake = FakeCore::start(&socket, Some(default_warp_state()));
    let sock = socket.to_str().unwrap();

    let (out, _) = sandbox.run_stdin(
        &["warp", "import", "-", "--json", "--socket", sock],
        sample_wg_config().as_bytes(),
    );
    assert_ok(&out);
    assert_no_private_key(&out);
    let v: Value = serde_json::from_slice(&out.stdout).expect("warp state json");
    assert_eq!(v["configured"], json!(true));
    assert_eq!(v["enabled"], json!(false));

    let reqs = fake.set_warp_requests();
    assert_eq!(reqs.len(), 1);
    assert_eq!(
        reqs[0]["wireguard_config"].as_str().unwrap(),
        sample_wg_config()
    );
    assert!(
        reqs[0].get("enabled").is_none(),
        "import must not touch enabled: {reqs:?}"
    );

    let cfg_path = sandbox.root.join("w.conf");
    fs::write(&cfg_path, sample_wg_config()).unwrap();
    let (out, _) = sandbox.run(&[
        "warp",
        "import",
        cfg_path.to_str().unwrap(),
        "--socket",
        sock,
    ]);
    assert_ok(&out);
    assert_no_private_key(&out);
    let human = String::from_utf8_lossy(&out.stdout);
    assert!(human.contains("configured: true"), "human output: {human}");
    assert!(
        human.contains("whoisthat settings set warp on"),
        "hint missing: {human}"
    );
    assert_eq!(fake.set_warp_requests().len(), 2);
}

#[test]
fn warp_import_rejects_invalid_input_before_connecting() {
    let sandbox = Sandbox::new("import-bad");
    let socket = sandbox.socket("core.sock");
    let fake = FakeCore::start(&socket, Some(default_warp_state()));
    let sock = socket.to_str().unwrap();

    for bad in ["", "  \n\t  "] {
        let (out, elapsed) =
            sandbox.run_stdin(&["warp", "import", "-", "--socket", sock], bad.as_bytes());
        assert!(!out.status.success());
        assert!(elapsed < Duration::from_secs(2));
        assert!(String::from_utf8_lossy(&out.stderr).contains("empty"));
    }

    let big = vec![b'x'; 20 * 1024];
    let (out, _) = sandbox.run_stdin(&["warp", "import", "-", "--socket", sock], &big);
    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("16 KiB"));

    let big_file = sandbox.root.join("big.conf");
    fs::write(&big_file, &big).unwrap();
    let (out, _) = sandbox.run(&[
        "warp",
        "import",
        big_file.to_str().unwrap(),
        "--socket",
        sock,
    ]);
    assert!(!out.status.success());
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(
        stderr.contains("16 KiB") && stderr.contains("big.conf"),
        "stderr: {stderr}"
    );

    let missing = sandbox.root.join("missing.conf");
    let (out, _) = sandbox.run(&[
        "warp",
        "import",
        missing.to_str().unwrap(),
        "--socket",
        sock,
    ]);
    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("missing.conf"));

    assert!(
        fake.all_msgs().is_empty(),
        "invalid input must not touch core: {:?}",
        fake.all_msgs()
    );
}

#[test]
fn warp_clear_removes_profile_and_disables_warp() {
    let sandbox = Sandbox::new("clear");
    let socket = sandbox.socket("core.sock");
    let mut w = default_warp_state();
    w["enabled"] = json!(true);
    let fake = FakeCore::start(&socket, Some(w));
    let sock = socket.to_str().unwrap();

    let (out, _) = sandbox.run(&["warp", "clear", "--json", "--socket", sock]);
    assert_ok(&out);
    let v: Value = serde_json::from_slice(&out.stdout).unwrap();
    assert_eq!(v["enabled"], json!(false));
    assert_eq!(v["configured"], json!(false));

    let reqs = fake.set_warp_requests();
    assert_eq!(reqs.len(), 1);
    assert_eq!(reqs[0], json!({"clear": true}));
}

#[test]
fn warp_status_prints_state_pending_and_sanitized_error_first() {
    let sandbox = Sandbox::new("status");
    let socket = sandbox.socket("core.sock");
    let mut w = default_warp_state();
    w["pending"] = json!(true);
    w["endpoint"] = json!("engage\u{1b}[2J.cloudflareclient.com:2408");
    let fake = FakeCore::start(&socket, Some(w.clone()));
    let sock = socket.to_str().unwrap();

    let (out, _) = sandbox.run(&["warp", "status", "--socket", sock]);
    assert_ok(&out);
    assert_no_private_key(&out);
    let stdout = String::from_utf8_lossy(&out.stdout).into_owned();
    assert!(!stdout.contains('\u{1b}'), "escape char leaked: {stdout:?}");
    assert!(
        stdout.contains("engage[2J.cloudflareclient.com:2408"),
        "stdout: {stdout}"
    );
    assert!(stdout.contains("enabled: false"), "stdout: {stdout}");
    assert!(stdout.contains("configured: true"), "stdout: {stdout}");
    assert!(stdout.contains("mtu: 1280"), "stdout: {stdout}");
    assert!(
        stdout.contains("saved, applies on next connect"),
        "stdout: {stdout}"
    );

    let (out, _) = sandbox.run(&["warp", "status", "--json", "--socket", sock]);
    assert_ok(&out);
    let v: Value = serde_json::from_slice(&out.stdout).unwrap();
    assert_eq!(v["pending"], json!(true));
    assert_eq!(v["mtu"], json!(1280));

    w["error"] = json!("decrypt failed\u{1b}[31m");
    fake.set_warp_state(w);
    let (out, _) = sandbox.run(&["warp", "status", "--socket", sock]);
    assert_ok(&out);
    let stdout = String::from_utf8_lossy(&out.stdout).into_owned();
    assert!(
        !stdout.contains('\u{1b}'),
        "escape in error leaked: {stdout:?}"
    );
    let err_pos = stdout
        .find("error: decrypt failed[31m")
        .expect("error line");
    let en_pos = stdout.find("enabled:").expect("enabled line");
    assert!(err_pos < en_pos, "error must be shown first: {stdout}");
}

#[test]
fn warp_status_offline_never_spawns_core() {
    let sandbox = Sandbox::new("no-spawn");
    let bin_dir = sandbox.root.join("bin");
    fs::create_dir_all(&bin_dir).unwrap();
    let marker = sandbox.root.join("spawned.marker");
    let script = bin_dir.join("whoisthat-core");
    fs::write(
        &script,
        format!("#!/bin/sh\necho spawned > '{}'\nexit 0\n", marker.display()),
    )
    .unwrap();
    let mut perms = fs::metadata(&script).unwrap().permissions();
    perms.set_mode(0o755);
    fs::set_permissions(&script, perms).unwrap();

    let path = format!(
        "{}:{}",
        bin_dir.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let started = Instant::now();
    let (out, _) = sandbox.run_io(&["warp", "status"], None, &[("PATH", OsStr::new(&path))]);
    assert_eq!(
        out.status.code(),
        Some(3),
        "expected Offline exit 3, stderr: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(started.elapsed() < Duration::from_secs(5));
    assert!(!marker.exists(), "warp status spawned whoisthat-core!");
    assert!(!sandbox.root.join("run/whoisthat/core.sock").exists());
}

#[test]
fn old_core_prechecks_reject_without_sending_set_warp() {
    let sandbox = Sandbox::new("old-core");
    let socket = sandbox.socket("core.sock");
    let fake = FakeCore::start(&socket, None);
    let sock = socket.to_str().unwrap();

    let mut cases: Vec<(Vec<&str>, Option<Vec<u8>>)> = vec![
        (vec!["warp", "status", "--socket", sock], None),
        (vec!["warp", "clear", "--socket", sock], None),
        (
            vec!["warp", "import", "-", "--socket", sock],
            Some(sample_wg_config().into_bytes()),
        ),
        (
            vec!["settings", "set", "warp", "on", "--socket", sock],
            None,
        ),
        (vec!["settings", "set", "warp=on", "--socket", sock], None),
        (vec!["settings", "toggle", "warp", "--socket", sock], None),
    ];

    for (args, stdin) in cases.drain(..) {
        let (out, elapsed) = match &stdin {
            Some(data) => sandbox.run_stdin(&args, data),
            None => sandbox.run(&args),
        };
        assert_eq!(
            out.status.code(),
            Some(1),
            "args {args:?} stderr: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        assert!(
            String::from_utf8_lossy(&out.stderr).contains("unsupported"),
            "args {args:?} stderr must mention unsupported: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        assert!(
            elapsed < Duration::from_secs(3),
            "precheck timed out: {elapsed:?}"
        );
    }

    assert!(fake.set_warp_requests().is_empty());
    assert!(!fake.all_msgs().iter().any(|m| m == "set-warp"));

    // Read-only conventions for CoreOptional on old core: list/get report `unsupported` exit 0.
    let (out, _) = sandbox.run(&["settings", "get", "warp", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "unsupported");

    let (out, _) = sandbox.run(&["settings", "list", "--json", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(list_warp_entry(&out)["value"], json!("unsupported"));
}

#[test]
fn settings_warp_set_toggle_get_list_and_error_priority() {
    let sandbox = Sandbox::new("settings-warp");
    let socket = sandbox.socket("core.sock");
    let fake = FakeCore::start(&socket, Some(default_warp_state()));
    let sock = socket.to_str().unwrap();

    let (out, _) = sandbox.run(&["settings", "set", "warp", "on", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "warp=true");
    assert_eq!(
        fake.set_warp_requests().last().unwrap(),
        &json!({"enabled": true})
    );

    let (out, _) = sandbox.run(&["settings", "set", "warp=off", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "warp=false");
    let last = fake.set_warp_requests().last().unwrap().clone();
    assert_eq!(
        last.get("enabled"),
        Some(&json!(false)),
        "explicit false: {last}"
    );

    // Currently disabled -> toggle enables, next toggle disables.
    let (out, _) = sandbox.run(&["settings", "toggle", "warp", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(
        fake.set_warp_requests().last().unwrap(),
        &json!({"enabled": true})
    );

    let (out, _) = sandbox.run(&["settings", "toggle", "warp", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(
        fake.set_warp_requests().last().unwrap(),
        &json!({"enabled": false})
    );

    let (out, _) = sandbox.run(&["settings", "get", "warp", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(String::from_utf8_lossy(&out.stdout).trim(), "false");

    let (out, _) = sandbox.run(&["settings", "get", "warp", "--json", "--socket", sock]);
    assert_ok(&out);
    let v: Value = serde_json::from_slice(&out.stdout).unwrap();
    assert_eq!(v["value"], json!(false));
    assert_eq!(v["source"], json!("core"));

    let (out, _) = sandbox.run(&["settings", "list", "--json", "--socket", sock]);
    assert_ok(&out);
    assert_eq!(list_warp_entry(&out)["value"], json!(false));

    // Corrupt profile error must surface as CLI error on get/toggle, prioritized in list.
    let mut broken = default_warp_state();
    broken["error"] = json!("decrypt failed\u{1b}");
    fake.set_warp_state(broken);
    let before_toggle_reqs = fake.set_warp_requests().len();

    let (out, _) = sandbox.run(&["settings", "get", "warp", "--socket", sock]);
    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("decrypt failed"));
    assert!(
        out.stdout.is_empty(),
        "get must not print false on error: {out:?}"
    );

    let (out, _) = sandbox.run(&["settings", "toggle", "warp", "--socket", sock]);
    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("decrypt failed"));
    assert_eq!(fake.set_warp_requests().len(), before_toggle_reqs);

    let (out, _) = sandbox.run(&["settings", "list", "--socket", sock]);
    assert_ok(&out);
    let stdout = String::from_utf8_lossy(&out.stdout).into_owned();
    let warp_line = stdout.lines().find(|l| l.starts_with("warp=")).unwrap();
    assert!(
        warp_line.contains("error: decrypt failed"),
        "line: {warp_line}"
    );
    assert!(!stdout.contains('\u{1b}'));

    let (out, _) = sandbox.run(&["settings", "list", "--json", "--socket", sock]);
    assert_ok(&out);
    assert!(
        list_warp_entry(&out)["value"]
            .as_str()
            .unwrap()
            .contains("decrypt failed")
    );
}

#[test]
fn set_warp_failed_warn_returns_fast_with_core_message() {
    let sandbox = Sandbox::new("set-failed");
    let socket = sandbox.socket("core.sock");
    let fake = FakeCore::start(&socket, Some(default_warp_state()));
    fake.set_fail_set_warp("bad warp private key");
    let sock = socket.to_str().unwrap();

    let (out, elapsed) = sandbox.run_stdin(
        &["warp", "import", "-", "--socket", sock],
        sample_wg_config().as_bytes(),
    );
    assert_eq!(out.status.code(), Some(1));
    assert!(String::from_utf8_lossy(&out.stderr).contains("bad warp private key"));
    assert_no_private_key(&out);
    assert!(
        elapsed < Duration::from_secs(4),
        "must fail fast, took {elapsed:?}"
    );
}

#[test]
fn warp_mutations_work_via_open_or_spawn_against_default_socket() {
    // Bind the fake core at the default runtime socket path (no --socket flag):
    // import/clear use open_or_spawn, find the running core, and do not spawn.
    let sandbox = Sandbox::new("default-sock");
    let run_dir = sandbox.root.join("run/whoisthat");
    fs::create_dir_all(&run_dir).unwrap();
    let socket = run_dir.join("core.sock");
    if socket.exists() {
        let _ = fs::remove_file(&socket);
    }
    let fake = FakeCore::start(&socket, Some(default_warp_state()));

    let (out, _) = sandbox.run_stdin(&["warp", "import", "-"], sample_wg_config().as_bytes());
    assert_ok(&out);
    assert_no_private_key(&out);

    let (out, _) = sandbox.run(&["warp", "clear"]);
    assert_ok(&out);
    assert_eq!(fake.set_warp_requests().len(), 2);
    assert!(!sandbox.root.join("run/core-start").exists());
}
