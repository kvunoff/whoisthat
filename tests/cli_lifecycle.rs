use std::fs;
use std::io::{Read, Write};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::PathBuf;
use std::process::{Command, Output};
use std::sync::atomic::{AtomicU64, Ordering};
use std::thread;
use std::time::{Duration, Instant};

use serde_json::{Value, json};

static NEXT_ID: AtomicU64 = AtomicU64::new(0);

struct Sandbox {
    root: PathBuf,
}

impl Sandbox {
    fn new(name: &str) -> Self {
        let root = std::env::temp_dir().join(format!(
            "wh-lc-{}-{}-{}",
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

    fn run(&self, args: &[&str]) -> Output {
        Command::new(env!("CARGO_BIN_EXE_whoisthat"))
            .env_clear()
            .env("HOME", &self.root)
            .env("XDG_CONFIG_HOME", self.root.join("config"))
            .env("XDG_DATA_HOME", self.root.join("data"))
            .env("XDG_RUNTIME_DIR", self.root.join("run"))
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .args(args)
            .output()
            .expect("run whoisthat")
    }
}

impl Drop for Sandbox {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.root);
    }
}

fn accept_with_timeout(listener: &UnixListener) -> UnixStream {
    listener.set_nonblocking(true).unwrap();
    let deadline = Instant::now() + Duration::from_secs(5);
    loop {
        match listener.accept() {
            Ok((stream, _)) => {
                stream.set_nonblocking(false).unwrap();
                stream
                    .set_read_timeout(Some(Duration::from_secs(5)))
                    .unwrap();
                return stream;
            }
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                assert!(
                    Instant::now() < deadline,
                    "timed out waiting for client connection"
                );
                thread::sleep(Duration::from_millis(10));
            }
            Err(e) => panic!("accept failed: {e}"),
        }
    }
}

fn read_frame(stream: &mut UnixStream) -> Value {
    let mut len = [0u8; 4];
    stream.read_exact(&mut len).expect("read frame length");
    let mut body = vec![0; u32::from_be_bytes(len) as usize];
    stream.read_exact(&mut body).expect("read frame body");
    serde_json::from_slice(&body).expect("parse frame json")
}

fn write_frame(stream: &mut UnixStream, frame: Value) {
    let body = serde_json::to_vec(&frame).unwrap();
    stream
        .write_all(&(body.len() as u32).to_be_bytes())
        .unwrap();
    stream.write_all(&body).unwrap();
    stream.flush().unwrap();
}

fn spawn_status_server(listener: UnixListener, protocol_version: u32) -> thread::JoinHandle<()> {
    thread::spawn(move || {
        let mut stream = accept_with_timeout(&listener);
        let request = read_frame(&mut stream);
        assert_eq!(request["msg"], "get-application-state");
        let id = request["id"].as_str().expect("request id").to_string();
        write_frame(
            &mut stream,
            json!({
                "msg": "application-state",
                "id": id,
                "data": {
                    "groups": [],
                    "connection-status": {"connection": "disconnected", "connected_at": 0},
                    "protocol_version": protocol_version,
                    "core_version": "0.0.0-test",
                    "tun-status": false,
                    "xray_status": {
                        "version": "1.0",
                        "target_version": "1.0",
                        "status": "ready"
                    }
                }
            }),
        );
    })
}

#[test]
fn core_status_json_reports_protocol_without_mismatch_field() {
    let sandbox = Sandbox::new("status-json");
    let socket = sandbox.socket("core.sock");
    let listener = UnixListener::bind(&socket).unwrap();
    let server = spawn_status_server(listener, 5);
    let output = sandbox.run(&[
        "core",
        "status",
        "--socket",
        socket.to_str().unwrap(),
        "--json",
    ]);
    server.join().unwrap();

    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let value: Value = serde_json::from_slice(&output.stdout).expect("valid JSON output");
    assert_eq!(value["running"], json!(true));
    assert_eq!(value["version"], json!("0.0.0-test"));
    assert_eq!(value["protocol"], json!(5));
    assert!(
        value.get("mismatch").is_none(),
        "unexpected mismatch field: {value}"
    );
    assert!(value["socket"].is_string());
    assert!(value["binary"].is_string());
    assert!(value["capabilities"].is_boolean());
    assert!(value["authorized"].is_boolean());
    assert!(value["connected"].is_boolean());
    assert!(value["tun_enabled"].is_boolean());
    assert_eq!(value["xray"]["status"], json!("ready"));
}

#[test]
fn core_status_human_reports_protocol_mismatch() {
    let sandbox = Sandbox::new("status-human");
    let socket = sandbox.socket("core.sock");
    let listener = UnixListener::bind(&socket).unwrap();
    let server = spawn_status_server(listener, 5);
    let output = sandbox.run(&["core", "status", "--socket", socket.to_str().unwrap()]);
    server.join().unwrap();

    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert!(
        stdout.contains("Core:        running (protocol mismatch: got 5, expected 6)"),
        "{stdout}"
    );
    assert!(stdout.contains("Protocol:    5"), "{stdout}");
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        stderr.contains("run: whoisthat core restart after upgrading whoisthat-core"),
        "{stderr}"
    );
}

#[test]
fn core_stop_sends_die_with_protocol_mismatch() {
    let sandbox = Sandbox::new("stop");
    let socket = sandbox.socket("core.sock");
    let listener = UnixListener::bind(&socket).unwrap();
    let server = thread::spawn(move || {
        let mut stream = accept_with_timeout(&listener);
        drop(listener);
        let probe = read_frame(&mut stream);
        assert_eq!(probe["msg"], "get-application-state");
        assert_eq!(probe["data"]["profile_mode"], "summary");
        let probe_id = probe["id"].as_str().expect("probe request id").to_string();
        write_frame(
            &mut stream,
            json!({
                "msg": "application-state",
                "id": probe_id,
                "data": {
                    "groups": [],
                    "connection-status": {"connection": "disconnected", "connected_at": 0},
                    "protocol_version": 5,
                    "kill_switch": false
                }
            }),
        );
        let die = read_frame(&mut stream);
        die["msg"] == "die"
    });

    let output = sandbox.run(&["core", "stop", "--socket", socket.to_str().unwrap()]);
    let saw_die = server.join().unwrap();

    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    assert!(saw_die, "core stop did not send die");
    assert!(
        String::from_utf8_lossy(&output.stdout).contains("Core stopped."),
        "stdout: {}",
        String::from_utf8_lossy(&output.stdout)
    );
}

#[test]
fn settings_list_offline_reports_unknown_core_keys() {
    let sandbox = Sandbox::new("settings-offline");
    let missing = sandbox.socket("missing.sock");
    let output = sandbox.run(&[
        "settings",
        "list",
        "--socket",
        missing.to_str().unwrap(),
        "--json",
    ]);

    assert_eq!(
        output.status.code(),
        Some(0),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let list: Vec<Value> = serde_json::from_slice(&output.stdout).expect("valid JSON list");
    let kill_switch = list
        .iter()
        .find(|entry| entry["key"] == "kill-switch")
        .expect("kill-switch entry");
    assert_eq!(kill_switch["value"], json!("unknown"));
    assert_eq!(kill_switch["source"], json!("core"));
    let theme = list
        .iter()
        .find(|entry| entry["key"] == "theme")
        .expect("theme entry");
    assert_eq!(theme["value"], json!("graphite-dark"));
    assert_eq!(theme["source"], json!("local"));
}

#[test]
fn settings_list_propagates_protocol_mismatch() {
    let sandbox = Sandbox::new("settings-core");
    let socket = sandbox.socket("core.sock");
    let listener = UnixListener::bind(&socket).unwrap();
    let server = thread::spawn(move || {
        let mut stream = accept_with_timeout(&listener);
        let request = read_frame(&mut stream);
        assert_eq!(request["msg"], "get-application-state");
        let id = request["id"].as_str().expect("handshake id").to_string();
        write_frame(
            &mut stream,
            json!({
                "msg": "application-state",
                "id": id,
                "data": {
                    "groups": [],
                    "connection-status": {"connection": "disconnected", "connected_at": 0},
                    "protocol_version": 5
                }
            }),
        );
    });

    let output = sandbox.run(&[
        "settings",
        "list",
        "--socket",
        socket.to_str().unwrap(),
        "--json",
    ]);
    server.join().unwrap();

    assert_eq!(output.status.code(), Some(1));
    assert!(output.stdout.is_empty());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        stderr.contains("running core protocol 5, this client expects 6"),
        "{stderr}"
    );
}
