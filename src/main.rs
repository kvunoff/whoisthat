mod antidpi;
mod autostart;
mod cli;
mod config;
mod core_client;
mod core_events;
mod core_spawn;
mod deeplink;
mod doctor;
mod event_loop;
mod input;
mod keymap;
mod launcher;
mod lifecycle;
mod logfile;
mod logfmt;
mod logger;
mod net_info;
mod platform;
mod popups;
#[allow(dead_code)]
#[path = "runner/proto.rs"]
mod proto;
mod redact;
mod settings;
mod shell_integration;
mod systemd;
mod terminal;
mod testing;
mod text_edit;
mod ui;
mod update_check;

use std::io::{self, IsTerminal};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use crossterm::{
    event::{self, DisableMouseCapture, EnableMouseCapture},
    execute,
    terminal::{EnterAlternateScreen, LeaveAlternateScreen, disable_raw_mode, enable_raw_mode},
};
use io::Write;
use ratatui::backend::CrosstermBackend;
use tokio::sync::mpsc;

use crate::core_events::refresh_public_ip;
use core_client::connection::{CoreReadHalf, CoreWriteHalf};
use core_client::protocol::{
    ApplicationState, DieData, EXPECTED_CORE_PROTOCOL_VERSION, GetApplicationStateData, TcpMessage,
    TestConfig, Warning,
};
use core_client::{CoreClient, CoreConnection, CoreEvent};
use event_loop::{AppEvent, run_loop};
use logger::{configure_logger, env_log_level, filter_name, init_logger, install_panic_hook};
use net_info::check_sudo_env;
use systemd::systemd_is_enabled;
use ui::App;

/// A running core can be reused only when its wire contract matches ours.
fn core_protocol_matches(protocol_version: u32) -> bool {
    protocol_version == EXPECTED_CORE_PROTOCOL_VERSION && protocol_version != 0
}

#[tokio::main]
async fn main() -> io::Result<()> {
    let argv: Vec<String> = std::env::args().collect();

    if let Some(cmd) = argv.get(1).map(String::as_str)
        && (cmd.starts_with("wit://") || cmd.starts_with("wit:"))
    {
        match deeplink::run_deeplink(cmd).await {
            Ok(_) => std::process::exit(0),
            Err(e) => {
                eprintln!("Error: {e}");
                std::process::exit(1);
            }
        }
    }

    match cli::run(&argv[1..]).await {
        cli::Outcome::Tui => {}
        cli::Outcome::Exit(code) => std::process::exit(code),
    }

    if platform::started_via_privilege_wrapper() {
        eprintln!(
            "whoisthat: run as your normal user, not via sudo/pkexec (root-owned config and cgroup state break split tunnelling)"
        );
        std::process::exit(1);
    }

    let logger = init_logger();
    install_panic_hook(logger);

    let (mut cfg, config_problem) = config::load_config_with_status();
    if let Some(err) = config::runtime_base_error() {
        eprintln!("whoisthat: {err}");
        std::process::exit(1);
    }
    // Desktop entries start the TUI without a tty: re-exec it inside a terminal.
    if !io::stdin().is_terminal() && !io::stdout().is_terminal() {
        terminal::relaunch(&cfg.terminal);
    }
    // A deliberate env override turns file logging on for this session and is
    // not written back, so it also drives the core spawn/IPC level below.
    let env_override = env_log_level();
    let mut log_enabled = cfg.log_enabled;
    let mut log_level = cfg.log_level.clone();
    if let Some((level, _)) = env_override {
        log_enabled = true;
        log_level = filter_name(level).to_string();
    }
    let core_log_level = if env_override.is_some() || cfg.core_log_level.is_empty() {
        log_level.clone()
    } else {
        cfg.core_log_level.clone()
    };
    if !ui::theme::set_theme(&cfg.theme) {
        let fallback = ui::theme::current_theme().id.to_string();
        log::warn!(
            "Configured theme '{}' not recognized, falling back to '{}'",
            cfg.theme,
            fallback
        );
        match config::update_config(|c| c.theme = fallback.clone()) {
            Ok(updated) => cfg = updated,
            Err(e) => {
                log::warn!("failed to save theme fallback: {e}");
                cfg.theme = fallback;
            }
        }
    }
    configure_logger(logger, log_enabled, &log_level);
    if systemd_is_enabled() {
        crate::systemd::migrate_systemd_unit();
    }
    let tui_version = env!("CARGO_PKG_VERSION").to_string();
    log::info!(
        "tui v{} started (verbose log: {}, level: {})",
        tui_version,
        log_enabled,
        log_level
    );
    if let Some((_, var)) = env_override {
        log::info!("log level overridden by {var} (session only)");
    }

    // Auto-register wit:// desktop scheme handler in background
    deeplink::ensure_desktop_registered();
    // Keep shell completions for bash/fish in sync (zsh: ~/.zfunc).
    shell_integration::ensure_completions_installed();

    let endpoint = cfg.endpoint();
    log::info!("Core IPC endpoint: {}", endpoint.describe());

    let mut attach = match attach_core(&endpoint).await {
        Ok(current) => Some(current),
        Err(AttachError::Unreachable) => {
            log::info!("No reachable core, will spawn fresh");
            None
        }
        Err(AttachError::Unresponsive) => {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                "whoisthat-core is running but did not answer get-application-state; restart it: whoisthat core restart",
            ));
        }
    };
    let mut core_alive = false;
    if let Some(current) = attach.as_ref() {
        if core_protocol_matches(current.state.protocol_version) {
            log::info!(
                "Reattaching to core v{} (protocol {}), tui v{}",
                current.state.core_version,
                current.state.protocol_version,
                tui_version
            );
            if !current.state.core_version.is_empty()
                && cfg.core_version != current.state.core_version
            {
                let version = current.state.core_version.clone();
                match config::update_config(|c| c.core_version = version) {
                    Ok(updated) => cfg = updated,
                    Err(e) => log::warn!("failed to save core version: {e}"),
                }
            }
            core_alive = true;
        } else {
            log::info!(
                "Core protocol mismatch (got {}, expected {}), restarting core",
                current.state.protocol_version,
                EXPECTED_CORE_PROTOCOL_VERSION
            );
            if let Ok(mut conn) = CoreConnection::connect_endpoint(&endpoint).await {
                let _ = conn.send("die", &DieData {}).await;
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
            // systemd units restart only on failure; a clean `die` needs an
            // explicit restart. The init wrapper restarts on core-restart.
            match crate::lifecycle::effective_backend() {
                crate::lifecycle::Backend::Init => {
                    if let Err(e) = crate::lifecycle::write_marker("core-restart") {
                        log::warn!("cannot write core-restart: {e}");
                    }
                }
                crate::lifecycle::Backend::Systemd if systemd_is_enabled() => {
                    let _ = std::process::Command::new("systemctl")
                        .args(["--user", "restart", "whoisthat-core.service"])
                        .status();
                }
                _ => {}
            }
            attach = None;
        }
    }

    if !core_alive {
        log::info!("Spawning fresh core for tui v{tui_version}");
        core_spawn::spawn_core(&core_log_level)?;
        let mut retries = 0u32;
        loop {
            if CoreConnection::connect_endpoint(&endpoint).await.is_ok() {
                break;
            }
            retries += 1;
            if retries > 30 {
                return Err(io::Error::new(
                    io::ErrorKind::TimedOut,
                    "Core failed to start within 30s",
                ));
            }
            tokio::time::sleep(Duration::from_millis(1000)).await;
        }
        attach = match attach_core(&endpoint).await {
            Ok(current) => Some(current),
            Err(AttachError::Unreachable) => None,
            Err(AttachError::Unresponsive) => {
                return Err(io::Error::new(
                    io::ErrorKind::TimedOut,
                    "the fresh whoisthat-core did not answer get-application-state",
                ));
            }
        };
        if let Some(current) = attach.as_ref() {
            if !current.state.core_version.is_empty() {
                let version = current.state.core_version.clone();
                match config::update_config(|c| c.core_version = version) {
                    Ok(updated) => cfg = updated,
                    Err(e) => log::warn!("failed to save core version: {e}"),
                }
            }
            if !core_protocol_matches(current.state.protocol_version) {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    format!(
                        "fresh core protocol mismatch (got {}, expected {})",
                        current.state.protocol_version, EXPECTED_CORE_PROTOCOL_VERSION
                    ),
                ));
            }
        }
    }

    let Some(mut attach) = attach else {
        return Err(io::Error::new(
            io::ErrorKind::ConnectionRefused,
            "Failed to connect to core",
        ));
    };
    attach
        .events
        .push(CoreEvent::ApplicationState(Box::new(attach.state)));

    let client = CoreClient::new(attach.write);
    // Best effort: an older core ignores the unknown message, and the level
    // still comes from WHOISTHAT_LOG_LEVEL at spawn time.
    let _ = client.set_log_level(&core_log_level).await;

    let mut core_rx = core_client::spawn_read_loop(
        attach.read,
        client.clone_ref(),
        endpoint.clone(),
        core_log_level,
        attach.events,
    );
    let _ = client.get_routing(0).await;

    ui::symbols::set_ascii(cfg.symbols == "ascii");
    ui::app::set_traffic_bits(cfg.traffic_units == "bits");
    ui::traffic::set_window_secs(cfg.traffic_window as usize);
    let mouse_capture = cfg.mouse;

    enable_raw_mode()?;
    let mut stdout = io::stdout();
    if mouse_capture {
        execute!(stdout, EnterAlternateScreen, EnableMouseCapture)?;
    } else {
        execute!(stdout, EnterAlternateScreen)?;
    }
    let backend = CrosstermBackend::new(stdout);
    let mut term = ratatui::Terminal::new(backend)?;

    let mut app = App::new(
        cfg.show_ip,
        log_enabled,
        log_level.clone(),
        cfg.test_method.clone(),
        cfg.tun_name.clone(),
        cfg.kill_switch_enabled,
        TestConfig {
            concurrency: cfg.test_concurrency,
            timeout_seconds: cfg.test_timeout_seconds,
            samples_per_test: cfg.test_samples,
            test_endpoint: cfg.test_endpoint.clone(),
            auto_test_on_subscribe: cfg.auto_test_on_subscribe,
        },
    );
    let autostart = autostart::status();
    app.autostart_backend = autostart.backend.map(|b| b.name().to_string());
    app.autostart_enabled = autostart.enabled;
    app.autostart_available = !autostart.available.is_empty();
    app.log_env_override = env_override.is_some();
    app.ip_lookup = cfg.ip_lookup.clone();
    app.ip_provider = cfg.ip_provider.clone();
    app.check_updates = cfg.check_updates;
    app.core_log_level = cfg.core_log_level.clone();
    app.terminal = cfg.terminal.clone();
    app.skipped_version = cfg.skipped_version.clone();
    app.startup_tab = cfg.startup_tab.clone();
    app.traffic_units = cfg.traffic_units.clone();
    app.traffic_window_secs = cfg.traffic_window;
    app.logs_default_level = cfg.logs_default_level.clone();
    app.logs_default_source = cfg.logs_default_source.clone();
    app.logs_autoscroll = cfg.logs_autoscroll;
    app.symbols = cfg.symbols.clone();
    app.mouse_enabled = cfg.mouse;
    app.logs_state.apply_defaults(
        &cfg.logs_default_level,
        &cfg.logs_default_source,
        cfg.logs_autoscroll,
    );
    let startup_name = if cfg.startup_tab == "last" {
        cfg.last_tab.as_str()
    } else {
        cfg.startup_tab.as_str()
    };
    app.switch_tab(ui::app::ActiveTab::parse(startup_name).unwrap_or(ui::app::ActiveTab::Profiles));
    app.focus = ui::app::Focus::LeftPanel;
    app.settings_state.restore(
        &cfg.last_settings_section,
        &cfg.last_settings_group,
        &cfg.last_settings_expanded,
    );

    if let Some(problem) = config_problem {
        if problem.is_fatal() {
            let can_restore = config::load_config_backup().is_some();
            app.popup = Some(ui::app::Popup::ConfigRecovery {
                can_restore,
                problem: problem.to_string(),
            });
            app.focus = ui::app::Focus::Popup;
        } else {
            app.msg(format!("Warning: {problem}"));
        }
    }

    if let Some(warning) = check_sudo_env() {
        app.msg(warning);
        eprintln!("whoisthat: {}", warning);
    }

    let (input_tx, mut input_rx) = mpsc::unbounded_channel();
    let input_tx2 = input_tx.clone();
    tokio::spawn(async move {
        loop {
            if let Ok(true) = event::poll(Duration::from_millis(100))
                && let Ok(ev) = event::read()
                && input_tx2.send(AppEvent::Input(ev)).is_err()
            {
                break;
            }
        }
    });

    let _tick = {
        let tx = input_tx.clone();
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_secs(1)).await;
                if tx.send(AppEvent::Tick).is_err() {
                    break;
                }
            }
        })
    };

    // Check for a newer release in the background. A cached version is shown
    // on every launch; the network is queried at most once every four hours.
    let now = update_check::now_unix();
    let exe = std::env::current_exe().unwrap_or_default();
    let dev_build = update_check::is_dev_build(&exe);
    let no_check_env = std::env::var("WHOISTHAT_NO_UPDATE_CHECK").as_deref() == Ok("1");
    let test_mode_env = std::env::var("WHOISTHAT_TEST_MODE").as_deref() == Ok("1");
    let allowed = cfg.check_updates && !dev_build && !no_check_env && !test_mode_env;
    let due =
        allowed && update_check::should_check_cheap(true, now, cfg.last_update_check, false, false);
    if due {
        // Persist before the request so a crash cannot trigger a check storm.
        match config::update_config(|c| c.last_update_check = now) {
            Ok(updated) => cfg = updated,
            Err(e) => {
                log::warn!("failed to save update check time: {e}");
                cfg.last_update_check = now;
            }
        }
        update_check::spawn(
            true,
            cfg.latest_version.clone(),
            cfg.skipped_version.clone(),
            input_tx.clone(),
        );
    } else if allowed
        && !cfg.latest_version.is_empty()
        && update_check::should_prompt(&cfg.latest_version, &tui_version, &cfg.skipped_version)
    {
        update_check::spawn(
            false,
            cfg.latest_version.clone(),
            cfg.skipped_version.clone(),
            input_tx.clone(),
        );
    }

    // refresh_public_ip checks `show_ip` in config.toml; keeping the timer
    // alive lets enabling Show IP later start periodic updates too.
    let ip_tx = input_tx.clone();
    tokio::spawn(async move {
        loop {
            refresh_public_ip(ip_tx.clone(), Duration::ZERO);
            tokio::time::sleep(Duration::from_secs(30)).await;
        }
    });

    let do_autoconnect = cfg.autoconnect && cfg.last_profile_id != 0 && !cfg.autoconnect_migrated;

    let res = run_loop(
        &mut term,
        &mut app,
        &client,
        &mut core_rx,
        &mut input_rx,
        do_autoconnect,
        &mut cfg,
        input_tx.clone(),
        logger,
    )
    .await;

    if let Err(e) = disable_raw_mode() {
        log::error!("disable_raw_mode: {e}");
    }
    let leave = if mouse_capture {
        execute!(
            term.backend_mut(),
            LeaveAlternateScreen,
            DisableMouseCapture
        )
    } else {
        execute!(term.backend_mut(), LeaveAlternateScreen)
    };
    if let Err(e) = leave {
        log::error!("LeaveAlternateScreen: {e}");
    }
    if let Err(e) = term.show_cursor() {
        log::error!("show_cursor: {e}");
    }
    drop(term);

    let mut stdout = io::stdout();
    let _ = stdout.flush();

    match res {
        Ok(_) => std::process::exit(0),
        Err(e) => {
            eprintln!("Error: {e}");
            std::process::exit(1);
        }
    }
}

/// A core connection that already delivered the initial snapshot on the same
/// socket the TUI will keep reading. Warnings seen before the reply are kept in
/// order, and the snapshot is appended by the caller after the version check.
struct CoreAttach {
    read: CoreReadHalf,
    write: CoreWriteHalf,
    state: ApplicationState,
    events: Vec<CoreEvent>,
}

#[derive(Debug)]
enum AttachError {
    /// The core is absent or closed the socket before replying; spawning is safe.
    Unreachable,
    /// The socket is open but the state did not arrive; do not spawn or kill it.
    Unresponsive,
}

/// Attach once: send `get-application-state` with a correlation id and read
/// until the matching reply, keeping warn/error frames that belong to this
/// request or the connection-wide preflight. Returns None when no core is
/// reachable or the handshake fails; `recv_until` is not cancel-safe, so a
/// timeout drops the whole connection.
async fn attach_core(
    endpoint: &core_client::connection::Endpoint,
) -> Result<CoreAttach, AttachError> {
    attach_core_with(endpoint, Duration::from_secs(2)).await
}

async fn attach_core_with(
    endpoint: &core_client::connection::Endpoint,
    timeout: Duration,
) -> Result<CoreAttach, AttachError> {
    let (mut read, mut write) = CoreConnection::connect_split(endpoint)
        .await
        .map_err(|_| AttachError::Unreachable)?;
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|_| AttachError::Unresponsive)?;
    let id = format!("tui-attach-{}-{}", std::process::id(), now.as_nanos());
    write
        .send_with_id(
            &id,
            "get-application-state",
            &GetApplicationStateData::default(),
        )
        .await
        .map_err(|_| AttachError::Unreachable)?;

    let deadline = Instant::now() + timeout;
    let mut events = Vec::new();
    loop {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() {
            log::warn!("timed out waiting for application-state");
            return Err(AttachError::Unresponsive);
        }
        let msg = match tokio::time::timeout(left, read.recv()).await {
            Ok(Ok(msg)) => msg,
            Ok(Err(e)) => {
                log::warn!("core attach read failed: {e}");
                return Err(AttachError::Unreachable);
            }
            Err(_) => {
                log::warn!("timed out waiting for application-state");
                return Err(AttachError::Unresponsive);
            }
        };

        let TcpMessage {
            msg,
            data,
            id: msg_id,
        } = msg;
        // A broadcast snapshot from another client has a different id; an
        // id-less frame is a legacy reply and may still confirm a mismatch.
        let ours = msg_id.as_deref().is_none() || msg_id.as_deref() == Some(id.as_str());
        match msg.as_str() {
            "application-state" if ours => match serde_json::from_value::<ApplicationState>(data) {
                Ok(state) => {
                    return Ok(CoreAttach {
                        read,
                        write,
                        state,
                        events,
                    });
                }
                Err(e) => {
                    log::warn!("invalid application-state: {e}");
                    return Err(AttachError::Unresponsive);
                }
            },
            "warn" if ours => {
                if let Ok(warning) = serde_json::from_value::<Warning>(data) {
                    events.push(CoreEvent::Warning {
                        key: warning.key,
                        content: warning.content,
                    });
                }
            }
            "error" if ours => {
                if let Ok(warning) = serde_json::from_value::<Warning>(data) {
                    events.push(CoreEvent::Error(warning.content));
                }
            }
            _ => log::debug!("ignoring IPC frame '{}' while attaching", msg),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reattaches_only_on_a_matching_protocol() {
        assert!(core_protocol_matches(EXPECTED_CORE_PROTOCOL_VERSION));
        assert!(!core_protocol_matches(EXPECTED_CORE_PROTOCOL_VERSION + 1));
        assert!(!core_protocol_matches(EXPECTED_CORE_PROTOCOL_VERSION - 1));
        // An old core that predates the field reports 0 and must be replaced.
        assert!(!core_protocol_matches(0));
    }

    #[tokio::test]
    async fn attach_keeps_warnings_and_ignores_other_clients() {
        let path = std::env::temp_dir().join(format!(
            "whoisthat-attach-{}-{}.sock",
            std::process::id(),
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        let listener = tokio::net::UnixListener::bind(&path).unwrap();

        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            let (mut read, mut write) = CoreConnection::from_unix(stream).into_split();
            let request = read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            let id = request.id.expect("attach request must carry an id");

            // Connection-wide preflight warning (no id).
            write
                .send(
                    "warn",
                    &Warning {
                        key: "preflight".into(),
                        content: "missing binary".into(),
                    },
                )
                .await
                .unwrap();
            // Another client's snapshot must not be taken as our reply.
            write
                .send_with_id(
                    "other-client",
                    "application-state",
                    &serde_json::json!({"groups": [], "connection-status": {"connection": "disconnected"}}),
                )
                .await
                .unwrap();
            // Request-scoped warning and error must survive.
            write
                .send_with_id(
                    &id,
                    "warn",
                    &Warning {
                        key: "read-groups-failed".into(),
                        content: "failed to read groups".into(),
                    },
                )
                .await
                .unwrap();
            write
                .send_with_id(
                    &id,
                    "error",
                    &Warning {
                        key: "x".into(),
                        content: "boom".into(),
                    },
                )
                .await
                .unwrap();
            write
                .send_with_id(
                    &id,
                    "application-state",
                    &serde_json::json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected"},
                        "protocol_version": EXPECTED_CORE_PROTOCOL_VERSION
                    }),
                )
                .await
                .unwrap();
            id
        });

        let endpoint = core_client::connection::Endpoint::Unix(path.to_string_lossy().into_owned());
        let attach = attach_core(&endpoint).await.expect("attach");
        assert!(core_protocol_matches(attach.state.protocol_version));
        assert_eq!(attach.events.len(), 3);
        match &attach.events[0] {
            CoreEvent::Warning { key, .. } => assert_eq!(key, "preflight"),
            _ => panic!("expected preflight warning"),
        }
        match &attach.events[1] {
            CoreEvent::Warning { key, .. } => assert_eq!(key, "read-groups-failed"),
            _ => panic!("expected read-groups-failed warning"),
        }
        match &attach.events[2] {
            CoreEvent::Error(content) => assert_eq!(content, "boom"),
            _ => panic!("expected error"),
        }
        assert!(!server.await.unwrap().is_empty());
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn attach_classifies_a_silent_core_as_unresponsive() {
        use std::sync::Arc;
        use std::sync::atomic::{AtomicUsize, Ordering};

        let path = std::env::temp_dir().join(format!(
            "whoisthat-attach-silent-{}-{}.sock",
            std::process::id(),
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        let listener = tokio::net::UnixListener::bind(&path).unwrap();
        let accepted = Arc::new(AtomicUsize::new(0));
        let accepted_server = accepted.clone();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            accepted_server.fetch_add(1, Ordering::SeqCst);
            let _connection = CoreConnection::from_unix(stream);
            tokio::time::sleep(Duration::from_millis(300)).await;
        });

        let endpoint = core_client::connection::Endpoint::Unix(path.to_string_lossy().into_owned());
        let result = attach_core_with(&endpoint, Duration::from_millis(50)).await;
        assert!(matches!(result, Err(AttachError::Unresponsive)));
        tokio::time::sleep(Duration::from_millis(200)).await;
        assert_eq!(accepted.load(Ordering::SeqCst), 1);

        server.await.unwrap();
        let _ = std::fs::remove_file(path);
    }

    fn test_socket_path(name: &str) -> std::path::PathBuf {
        std::env::temp_dir().join(format!(
            "whoisthat-attach-{name}-{}-{}.sock",
            std::process::id(),
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ))
    }

    #[tokio::test]
    async fn attach_classifies_missing_socket_as_unreachable() {
        let path = test_socket_path("missing");
        let _ = std::fs::remove_file(&path);
        let endpoint = core_client::connection::Endpoint::Unix(path.to_string_lossy().into_owned());
        let result = attach_core_with(&endpoint, Duration::from_millis(50)).await;
        assert!(matches!(result, Err(AttachError::Unreachable)));
    }

    #[tokio::test]
    async fn attach_classifies_peer_close_as_unreachable() {
        let path = test_socket_path("closed");
        let listener = tokio::net::UnixListener::bind(&path).unwrap();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            let (mut read, _write) = CoreConnection::from_unix(stream).into_split();
            let request = read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            // Both halves drop when this task returns, closing the socket.
        });

        let endpoint = core_client::connection::Endpoint::Unix(path.to_string_lossy().into_owned());
        let result = attach_core_with(&endpoint, Duration::from_millis(200)).await;
        server.await.unwrap();
        let _ = std::fs::remove_file(path);
        assert!(matches!(result, Err(AttachError::Unreachable)));
    }

    #[tokio::test]
    async fn attach_returns_mismatched_protocol_for_restart_policy() {
        let path = test_socket_path("mismatch");
        let listener = tokio::net::UnixListener::bind(&path).unwrap();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            let (mut read, mut write) = CoreConnection::from_unix(stream).into_split();
            let request = read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            let id = request.id.expect("attach request must carry an id");
            write
                .send_with_id(
                    &id,
                    "application-state",
                    &serde_json::json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected"},
                        "protocol_version": 5
                    }),
                )
                .await
                .unwrap();
        });

        let endpoint = core_client::connection::Endpoint::Unix(path.to_string_lossy().into_owned());
        let attach = attach_core_with(&endpoint, Duration::from_millis(500))
            .await
            .expect("mismatched protocol still attaches");
        server.await.unwrap();
        let _ = std::fs::remove_file(path);
        assert_eq!(attach.state.protocol_version, 5);
        assert!(!core_protocol_matches(attach.state.protocol_version));
    }
}
