use std::path::Path;
use std::time::Duration;

use crate::config;
use crate::core_client::connection::CoreConnection;
use crate::core_client::protocol::EXPECTED_CORE_PROTOCOL_VERSION;
use crate::lifecycle::{self, Backend};
use crate::{platform, systemd};

use super::super::args::{CoreCmd, GlobalArgs, RestoreArgs};
use super::super::client::{Session, endpoint};
use super::super::error::CliError;
use super::super::output::{Out, format_bytes, format_epoch, print_table};

pub async fn dispatch(g: &GlobalArgs, cmd: CoreCmd) -> Result<(), CliError> {
    match cmd {
        CoreCmd::Status => status(g).await,
        CoreCmd::Start => start(g).await,
        CoreCmd::Stop => stop(g).await,
        CoreCmd::Restart => restart(g).await,
        CoreCmd::Version => super::connection::version(g).await,
        CoreCmd::Backups => backups(g).await,
        CoreCmd::Restore(args) => restore(g, args).await,
        CoreCmd::Repair => repair(g).await,
    }
}

async fn backups(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let mut session = Session::open(g).await?;
    let backups = session.db_backups().await?;

    if g.json {
        out.json(&backups);
        return Ok(());
    }
    if backups.is_empty() {
        out.line("No database snapshots available.");
        return Ok(());
    }

    let rows: Vec<Vec<String>> = backups
        .iter()
        .map(|b| {
            vec![
                b.day.clone(),
                format_bytes(b.size_bytes),
                format_epoch(b.modified_at),
            ]
        })
        .collect();
    print_table(&["DAY", "SIZE", "MODIFIED"], &rows);
    Ok(())
}

async fn restore(g: &GlobalArgs, args: RestoreArgs) -> Result<(), CliError> {
    if !args.yes {
        return Err(CliError::Usage(
            "core restore is destructive; pass --yes to confirm".into(),
        ));
    }
    if let Some(day) = &args.day
        && (day.len() != 8 || !day.chars().all(|c| c.is_ascii_digit()))
    {
        return Err(CliError::Usage(
            "--day must be a YYYYMMDD date (for example 20261209)".into(),
        ));
    }

    let out = Out::new(g);
    let mut session = Session::open(g).await?;
    let day = match args.day.as_deref() {
        Some(day) => day.to_string(),
        None => {
            let state = session.state_summary().await?;
            let day = state.db_status.snapshot_at;
            if day.is_empty() {
                return Err(CliError::Core(
                    "no database snapshot is available to restore".into(),
                ));
            }
            day
        }
    };

    session.restore_db(args.day.as_deref()).await?;
    out.ok(
        format!("Restored database snapshot {day}."),
        serde_json::json!({"day": day}),
    );
    Ok(())
}

async fn repair(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let mut session = Session::open(g).await?;
    let state = session.repair_config().await?;
    let status = state.config_status.state;
    let human = if status.is_empty() {
        "Configuration restored.".to_string()
    } else {
        format!("Configuration restored (config_status: {status}).")
    };
    out.ok(human, serde_json::json!({"config_status": status}));
    Ok(())
}

async fn status(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let cfg = config::load_config();
    let ep = endpoint(g, &cfg)?;
    let binary = crate::core_spawn::find_core_binary();
    let caps = crate::core_spawn::has_cap_net(Path::new(&binary));
    let authorized = crate::config::authorized();

    match Session::open_raw(g).await {
        Ok(mut session) => {
            let state = session.state_summary().await?;
            let mismatch = state.protocol_version != EXPECTED_CORE_PROTOCOL_VERSION;
            let xray = state.xray_status.as_ref().map(|x| {
                serde_json::json!({
                    "version": x.version,
                    "target": x.target_version,
                    "status": x.status,
                })
            });
            if g.json {
                out.json(&serde_json::json!({
                    "running": true,
                    "version": state.core_version,
                    "protocol": state.protocol_version,
                    "socket": ep.describe(),
                    "binary": binary,
                    "capabilities": caps,
                    "authorized": authorized,
                    "connected": state.connection_status.connection == "connected",
                    "tun_enabled": state.tun_status,
                    "xray": xray,
                }));
            } else {
                if mismatch {
                    println!(
                        "Core:        running (protocol mismatch: got {}, expected {})",
                        state.protocol_version, EXPECTED_CORE_PROTOCOL_VERSION
                    );
                } else {
                    println!("Core:        running");
                }
                println!("Version:     {}", state.core_version);
                println!("Protocol:    {}", state.protocol_version);
                println!("Socket:      {}", ep.describe());
                println!("Binary:      {binary}");
                println!(
                    "Capabilities:{}",
                    if caps { " cap_net_admin" } else { " missing" }
                );
                println!("Authorization: {}", if authorized { "yes" } else { "no" });
                println!(
                    "Connection:  {}{}",
                    state.connection_status.connection,
                    if state.tun_status {
                        " (TUN)"
                    } else {
                        " (proxy)"
                    }
                );
                if let Some(x) = state.xray_status {
                    println!("Xray:        {} ({})", x.version, x.status);
                }
                if mismatch {
                    out.note("run: whoisthat core restart after upgrading whoisthat-core");
                }
            }
            Ok(())
        }
        Err(CliError::Offline(_)) => {
            if g.json {
                out.json(&serde_json::json!({
                    "running": false,
                    "version": null,
                    "protocol": null,
                    "socket": ep.describe(),
                    "binary": binary,
                    "capabilities": caps,
                    "authorized": authorized,
                }));
            } else {
                println!("Core:        offline");
                println!("Socket:      {}", ep.describe());
                println!("Binary:      {binary}");
                println!(
                    "Capabilities:{}",
                    if caps { " cap_net_admin" } else { " missing" }
                );
                println!("Authorization: {}", if authorized { "yes" } else { "no" });
            }
            Ok(())
        }
        Err(err) => Err(err),
    }
}

async fn start(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    if g.tcp.is_some() || g.socket.is_some() {
        return Err(CliError::Usage(
            "core start cannot bind a custom --tcp/--socket endpoint; start the daemon yourself"
                .into(),
        ));
    }
    match Session::open_raw(g).await {
        Ok(_) => {
            out.ok(
                "Core is already running.",
                serde_json::json!({"running": true, "started": false}),
            );
            return Ok(());
        }
        Err(CliError::Offline(_)) => {}
        Err(err) => return Err(err),
    }
    let backend = lifecycle::effective_backend();
    if backend == Backend::Init && !platform::init_service_running(config::uid()) {
        return Err(CliError::Offline(
            "init backend is selected but the whoisthat-core service is not running; run: \
             sudo /usr/lib/whoisthat/install-init core enable $USER $HOME"
                .into(),
        ));
    }
    let cfg = config::load_config();
    crate::core_spawn::spawn_core(&cfg.log_level)
        .map_err(|e| CliError::Offline(format!("failed to start whoisthat-core: {e}")))?;
    let mut session = wait_for_core(g).await?;
    let state = session.state_summary().await?;
    note_protocol_mismatch(&out, state.protocol_version);
    out.ok(
        format!("Core started (v{}).", state.core_version),
        serde_json::json!({"running": true, "version": state.core_version}),
    );
    Ok(())
}

async fn stop(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let init = lifecycle::effective_backend() == Backend::Init;
    if init {
        // The wrapper must not restart the core after this exit; the boot hook
        // clears core-stop on the next boot.
        lifecycle::remove_marker("core-run");
        lifecycle::write_marker("core-stop")
            .map_err(|e| CliError::Core(format!("cannot write core-stop: {e}")))?;
    } else {
        lifecycle::remove_marker("core-stop");
    }

    let mut session = match Session::open_raw(g).await {
        Ok(s) => s,
        Err(CliError::Offline(_)) => {
            if init {
                terminate_core_pidfile().await;
                out.ok(
                    "Core is not running; init wrapper will not start it.",
                    serde_json::json!({"running": false}),
                );
                return Ok(());
            }
            out.ok(
                "Core is not running.",
                serde_json::json!({"running": false}),
            );
            return Ok(());
        }
        Err(err) => return Err(err),
    };
    // A busy core must not delay die for the full default timeout.
    session.set_timeout(1);
    let kill_switch_enabled = probe_kill_switch(&mut session).await;
    session.send("die", &serde_json::json!({})).await?;
    if kill_switch_enabled {
        out.note(
            "Kill-switch rules stay armed while the core is stopped. \
             Remove them with `sudo nft delete table inet whoisthat_ks`, \
             or start the core and disable the kill-switch.",
        );
    }
    drop(session);
    out.note("Waiting for whoisthat-core to exit...");
    let cfg = config::load_config();
    let ep = endpoint(g, &cfg)?;
    for _ in 0..100 {
        tokio::time::sleep(Duration::from_millis(100)).await;
        if CoreConnection::connect_endpoint(&ep).await.is_err() {
            out.ok("Core stopped.", serde_json::json!({"running": false}));
            if !init {
                out.note("note: an open TUI may respawn the core automatically");
            }
            return Ok(());
        }
    }
    if init {
        // Hunched core: the wrapper waits on the child, so TERM/KILL by pidfile
        // is the only way out.
        terminate_core_pidfile().await;
        return Ok(());
    }
    Err(CliError::Timeout("core did not stop within 10s".into()))
}

async fn restart(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    if lifecycle::effective_backend() == Backend::Init {
        if !platform::init_service_running(config::uid()) {
            return Err(CliError::Offline(
                "init backend is selected but the whoisthat-core service is not running; run: \
                 sudo /usr/lib/whoisthat/install-init core enable $USER $HOME"
                    .into(),
            ));
        }
        lifecycle::remove_marker("core-stop");
        lifecycle::write_marker("core-restart")
            .map_err(|e| CliError::Core(format!("cannot write core-restart: {e}")))?;
        if let Ok(mut session) = Session::open_raw(g).await {
            let _ = session.send("die", &serde_json::json!({})).await;
        }
        let mut session = wait_for_core(g).await?;
        let state = session.state_summary().await?;
        note_protocol_mismatch(&out, state.protocol_version);
        out.ok(
            format!("Core restarted (v{}).", state.core_version),
            serde_json::json!({"running": true, "version": state.core_version}),
        );
        return Ok(());
    }

    if systemd::systemd_is_enabled() {
        out.note("Restarting whoisthat-core.service via systemd...");
        let status = std::process::Command::new("systemctl")
            .args(["--user", "restart", "whoisthat-core.service"])
            .status()
            .map_err(|e| CliError::Core(format!("systemctl failed: {e}")))?;
        if !status.success() {
            return Err(CliError::Core("systemctl --user restart failed".into()));
        }
        let mut session = wait_for_core(g).await?;
        let state = session.state_summary().await?;
        note_protocol_mismatch(&out, state.protocol_version);
        out.ok(
            format!("Core restarted (v{}).", state.core_version),
            serde_json::json!({"running": true, "version": state.core_version}),
        );
        return Ok(());
    }

    let _ = stop(g).await;
    start(g).await
}

/// TERM (then KILL) the pid recorded by the init wrapper. The comm check keeps
/// a recycled PID from killing an unrelated process.
async fn terminate_core_pidfile() {
    let path = lifecycle::marker_path("core.pid");
    let Ok(text) = std::fs::read_to_string(&path) else {
        return;
    };
    let Ok(pid) = text.trim().parse::<u32>() else {
        return;
    };
    let comm = std::fs::read_to_string(format!("/proc/{pid}/comm")).unwrap_or_default();
    if comm.trim() != "whoisthat-core" {
        return;
    }
    let _ = std::process::Command::new("kill")
        .arg("-TERM")
        .arg(pid.to_string())
        .status();
    for _ in 0..50 {
        if !Path::new(&format!("/proc/{pid}")).exists() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    let _ = std::process::Command::new("kill")
        .arg("-KILL")
        .arg(pid.to_string())
        .status();
}

async fn wait_for_core(g: &GlobalArgs) -> Result<Session, CliError> {
    for _ in 0..300 {
        match Session::open_raw(g).await {
            Ok(session) => return Ok(session),
            Err(CliError::Offline(_)) => {}
            Err(err) => return Err(err),
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Err(CliError::Timeout(
        "core did not become reachable within 30s".into(),
    ))
}

async fn probe_kill_switch(session: &mut Session) -> bool {
    session
        .state_summary()
        .await
        .map(|state| state.kill_switch)
        .unwrap_or(false)
}

fn note_protocol_mismatch(out: &Out, version: u32) {
    if version != EXPECTED_CORE_PROTOCOL_VERSION {
        out.note(format!(
            "core protocol {version}, this client expects {EXPECTED_CORE_PROTOCOL_VERSION}; upgrade whoisthat-core"
        ));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::connection::{CoreConnection, CoreReadHalf, CoreWriteHalf};
    use serde_json::json;
    use tokio::net::UnixStream;

    fn session_pair() -> (Session, CoreReadHalf, CoreWriteHalf) {
        let (client, server) = UnixStream::pair().unwrap();
        let (read, write) = CoreConnection::from_unix(client).into_split();
        let (peer_read, peer_write) = CoreConnection::from_unix(server).into_split();
        (Session::from_connection(read, write), peer_read, peer_write)
    }

    #[tokio::test]
    async fn stop_probe_requests_summary_state() {
        let (mut session, mut server_read, mut server_write) = session_pair();
        let probe = probe_kill_switch(&mut session);
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            assert_eq!(request.data["profile_mode"], "summary");
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "kill_switch": true
                    }),
                )
                .await
                .unwrap();
        };

        let (enabled, ()) = tokio::join!(probe, responder);
        assert!(enabled);
    }

    #[tokio::test]
    async fn stop_probe_accepts_full_state_fallback() {
        let (mut session, mut server_read, mut server_write) = session_pair();
        let probe = probe_kill_switch(&mut session);
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "profiles_omitted": false,
                        "kill_switch": true
                    }),
                )
                .await
                .unwrap();
        };

        let (enabled, ()) = tokio::join!(probe, responder);
        assert!(enabled);
    }

    #[tokio::test]
    async fn stop_probe_defaults_false_when_state_times_out() {
        let (mut session, mut server_read, _server_write) = session_pair();
        session.timeout = Duration::from_millis(50);
        let probe = probe_kill_switch(&mut session);
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            tokio::time::sleep(Duration::from_millis(100)).await;
        };

        let (enabled, ()) = tokio::join!(probe, responder);
        assert!(!enabled);
    }
}
