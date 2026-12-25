use std::time::Duration;

use serde_json::{Value, json};

use crate::config;
use crate::core_client::protocol::*;
use crate::settings::registry::{self, Source};

use super::super::args::{GlobalArgs, SettingsArgs, SettingsCmd};
use super::super::client::{HANDSHAKE_TIMEOUT, Reply, Session};
use super::super::error::CliError;
use super::super::output::Out;
use super::super::resolve;

/// Keys with no row in the settings registry (CLI-only or read-only).
const EXTRA_CORE_KEYS: &[&str] = &["autoconnect-profile"];
const EXTRA_LOCAL_KEYS: &[&str] = &["core.host", "core.port", "core.use-tcp", "core.socket"];

/// Reported by the core but not settable (the daemon owns the kernel state).
const READONLY_KEYS: &[&str] = &["kill-switch-armed"];

fn save_mirror(change: impl FnOnce(&mut config::AppConfig)) -> Option<config::AppConfig> {
    match config::update_config(change) {
        Ok(updated) => Some(updated),
        Err(e) => {
            log::warn!("failed to save config: {e}");
            None
        }
    }
}

fn core_keys() -> Vec<&'static str> {
    registry::all()
        .filter(|d| {
            !d.cli_key.is_empty() && matches!(d.source, Source::Core | Source::CoreOptional)
        })
        .map(|d| d.cli_key)
        .chain(EXTRA_CORE_KEYS.iter().copied())
        .collect()
}

fn local_keys() -> Vec<&'static str> {
    registry::all()
        .filter(|d| !d.cli_key.is_empty() && d.source == Source::Local)
        .map(|d| d.cli_key)
        .chain(EXTRA_LOCAL_KEYS.iter().copied())
        .collect()
}

pub async fn dispatch(g: &GlobalArgs, args: SettingsArgs) -> Result<(), CliError> {
    let SettingsArgs { cmd, set, force } = args;
    match cmd {
        Some(SettingsCmd::List) => list(g).await,
        None if set.is_empty() => list(g).await,
        None => set_values(g, &set, force).await,
        Some(SettingsCmd::Get { key }) => get(g, &key).await,
        Some(SettingsCmd::Set { assignments, force }) => set_values(g, &assignments, force).await,
        Some(SettingsCmd::Toggle { key }) => toggle(g, &key).await,
        Some(SettingsCmd::Reset { keys }) => reset_values(g, &keys).await,
    }
}

fn entry_json(key: &str, value: &Value, source: &str) -> Value {
    let mut entry = json!({"key": key, "value": value, "source": source});
    if let Some(def) = registry::by_cli_key(key) {
        entry["description"] = json!(def.description);
        entry["default"] = json!(def.default_value);
        entry["kind"] = json!(def.kind.as_str());
        entry["options"] = json!(def.options);
    }
    entry
}

fn reset_assignments(keys: &[String]) -> Result<Vec<String>, CliError> {
    if keys.is_empty() {
        return Err(CliError::Usage(
            "expected at least one setting key to reset".into(),
        ));
    }
    let mut assignments = Vec::with_capacity(keys.len());
    for raw in keys {
        let key = canonical_key(raw)?;
        if READONLY_KEYS.contains(&key.as_str()) {
            return Err(CliError::Usage(format!("'{key}' is read-only")));
        }
        let default = registry::by_cli_key(&key)
            .and_then(|def| def.default_value)
            .ok_or_else(|| {
                CliError::Usage(format!("'{key}' has no static default; set it explicitly"))
            })?;
        assignments.push(format!("{key}={default}"));
    }
    Ok(assignments)
}

async fn reset_values(g: &GlobalArgs, keys: &[String]) -> Result<(), CliError> {
    let assignments = reset_assignments(keys)?;
    set_values(g, &assignments, false).await
}

async fn list(g: &GlobalArgs) -> Result<(), CliError> {
    list_with_handshake_timeout(g, HANDSHAKE_TIMEOUT).await
}

async fn list_with_handshake_timeout(
    g: &GlobalArgs,
    handshake_timeout: Duration,
) -> Result<(), CliError> {
    let out = Out::new(g);
    let cfg = config::load_config();
    let state = match Session::open_with_handshake_timeout(g, handshake_timeout).await {
        Ok(mut session) => Some(session.state().await?),
        Err(CliError::Offline(_)) => None,
        Err(err) => return Err(err),
    };
    let entries = list_entries(g, &cfg, state.as_ref());

    if g.json {
        let list: Vec<Value> = entries
            .iter()
            .map(|(k, v, s)| entry_json(k, v, s))
            .collect();
        out.json(&list);
        return Ok(());
    }

    for (key, value, source) in entries {
        println!("{key}={}  # {source}", value_label(&value));
    }
    Ok(())
}

fn list_entries(
    g: &GlobalArgs,
    cfg: &config::AppConfig,
    state: Option<&ApplicationState>,
) -> Vec<(String, Value, &'static str)> {
    let mut entries: Vec<(String, Value, &'static str)> = Vec::new();

    for key in local_keys() {
        if let Some(v) = local_value(cfg, key) {
            entries.push((key.to_string(), v, "local"));
        }
    }

    let local = legacy_local(g, cfg);
    match state {
        Some(state) => {
            for key in core_keys() {
                if let Some(v) = core_value(state, cfg, key, local) {
                    let source = if key == "autoconnect-profile"
                        && local
                        && !state
                            .ipc_features
                            .iter()
                            .any(|feature| feature == "config-state")
                    {
                        "core-config"
                    } else {
                        "core"
                    };
                    entries.push((key.to_string(), v, source));
                }
            }
            for key in READONLY_KEYS {
                if let Some(v) = core_value(state, cfg, key, local) {
                    entries.push(((*key).to_string(), v, "core"));
                }
            }
        }
        None => {
            for key in core_keys() {
                entries.push((key.to_string(), Value::String("unknown".into()), "core"));
            }
            for key in READONLY_KEYS {
                entries.push(((*key).to_string(), Value::String("unknown".into()), "core"));
            }
        }
    }

    entries
}

async fn get(g: &GlobalArgs, key: &str) -> Result<(), CliError> {
    let out = Out::new(g);
    let key = canonical_key(key)?;
    let cfg = config::load_config();

    if local_keys().contains(&key.as_str()) {
        let value = local_value(&cfg, &key)
            .ok_or_else(|| CliError::Usage(format!("no value for '{key}'")))?;
        if g.json {
            out.json(&json!({"key": key, "value": value, "source": "local"}));
        } else {
            println!("{}", value_label(&value));
        }
        return Ok(());
    }

    let mut session = Session::open(g).await?;
    let state = session.state().await?;
    if key == "warp"
        && let Some(w) = state.warp.as_ref()
        && !w.error.is_empty()
    {
        return Err(super::warp::warp_cli_error(w));
    }
    let value = core_value(&state, &cfg, &key, legacy_local(g, &cfg))
        .ok_or_else(|| CliError::Usage(format!("no value for '{key}'")))?;
    let source = if key == "autoconnect-profile"
        && legacy_local(g, &cfg)
        && !state
            .ipc_features
            .iter()
            .any(|feature| feature == "config-state")
    {
        "core-config"
    } else {
        "core"
    };
    if g.json {
        out.json(&json!({"key": key, "value": value, "source": source}));
    } else {
        println!("{}", value_label(&value));
    }
    Ok(())
}

async fn toggle(g: &GlobalArgs, key: &str) -> Result<(), CliError> {
    let key = canonical_key(key)?;
    if !is_bool_key(&key) {
        return Err(CliError::Usage(format!("'{key}' is not a boolean setting")));
    }
    let current = if local_keys().contains(&key.as_str()) {
        let cfg = config::load_config();
        local_value(&cfg, &key)
            .and_then(|v| v.as_bool())
            .unwrap_or(false)
    } else {
        let mut session = Session::open(g).await?;
        let state = session.state().await?;
        if key == "warp" {
            let Some(w) = state.warp.as_ref() else {
                return Err(super::warp::warp_unsupported());
            };
            if !w.error.is_empty() {
                return Err(super::warp::warp_cli_error(w));
            }
            w.enabled
        } else {
            core_value(&state, &session.cfg, &key, legacy_local(g, &session.cfg))
                .and_then(|v| v.as_bool())
                .unwrap_or(false)
        }
    };
    let assignment = format!("{key}={}", !current);
    set_values(g, &[assignment], false).await
}

async fn set_values(g: &GlobalArgs, assignments: &[String], force: bool) -> Result<(), CliError> {
    if assignments.is_empty() {
        return Err(CliError::Usage(
            "expected KEY=VALUE (see `whoisthat settings list`)".into(),
        ));
    }
    // Accept both `key=value` and `key value` (e.g. `settings set warp on`).
    let mut expanded = Vec::with_capacity(assignments.len());
    let mut iter = assignments.iter();
    while let Some(first) = iter.next() {
        if !first.contains('=')
            && canonical_key(first).is_ok()
            && let Some(second) = iter.next()
        {
            expanded.push(format!("{first}={second}"));
        } else {
            expanded.push(first.clone());
        }
    }
    if force && expanded.len() != 1 {
        return Err(CliError::Usage(
            "--force only applies to a single `kill-switch=false` assignment".into(),
        ));
    }

    let mut parsed: Vec<(String, String)> = Vec::new();
    for pair in &expanded {
        let Some((key, value)) = pair.split_once('=') else {
            canonical_key(pair)?;
            return Err(CliError::Usage(format!(
                "'{pair}' requires a value (KEY=VALUE or KEY VALUE)"
            )));
        };
        let key = canonical_key(key)?;
        if READONLY_KEYS.contains(&key.as_str()) {
            return Err(CliError::Usage(format!("'{key}' is read-only")));
        }
        validate(&key, value)?;
        parsed.push((key, value.to_string()));
    }

    if force && (parsed.len() != 1 || parsed[0].0 != "kill-switch" || parsed[0].1 != "false") {
        return Err(CliError::Usage(
            "--force only applies to `kill-switch=false`".into(),
        ));
    }
    validate_ip_lookup_combo(&parsed)?;

    let out = Out::new(g);
    let mut core_jobs: Vec<&(String, String)> =
        parsed.iter().filter(|(k, _)| is_core_key(k)).collect();
    let local_jobs: Vec<&(String, String)> =
        parsed.iter().filter(|(k, _)| !is_core_key(k)).collect();
    // noise.packet depends on the current noise.type; apply type first if both
    // are given in one command. Other settings keep their input order.
    core_jobs.sort_by_key(|(key, _)| match key.as_str() {
        "anti-dpi.noise.type" => 0,
        "anti-dpi.noise.packet" => 2,
        _ => 1,
    });

    if !core_jobs.is_empty() {
        let mut session = Session::open_or_spawn(g).await?;
        for (key, value) in core_jobs {
            let local = legacy_local(g, &session.cfg);
            apply_core(&mut session, &out, key, value, force, local).await?;
        }
        session.flush_warnings(&out);
    }

    if !local_jobs.is_empty() {
        // Read-modify-write under the config lock so a running TUI's changes to
        // other fields are preserved; an invalid config.toml is not overwritten.
        let mut local_error = None;
        let updated = config::update_config(|cfg| {
            for (key, value) in &local_jobs {
                if let Err(e) = apply_local(cfg, key, value) {
                    local_error = Some(e);
                    break;
                }
            }
        })?;
        if let Some(e) = local_error {
            return Err(e);
        }
        let _ = updated;
        if !g.json {
            for (key, value) in local_jobs {
                out.line(format!("{key}={value}"));
            }
        }
    }

    if g.json {
        let applied: Vec<Value> = parsed
            .iter()
            .map(|(k, v)| json!({"key": k, "value": v}))
            .collect();
        out.json(&json!({"ok": true, "applied": applied}));
    }
    Ok(())
}

async fn apply_core(
    session: &mut Session,
    out: &Out,
    key: &str,
    value: &str,
    force: bool,
    local: bool,
) -> Result<(), CliError> {
    match key {
        "kill-switch" => {
            let want = parse_bool(value)?;
            if force && want {
                return Err(CliError::Usage(
                    "--force only applies to `kill-switch=false`".into(),
                ));
            }
            let reply: SetKillSwitchData = session
                .request(
                    "set-kill-switch",
                    &SetKillSwitchData {
                        enabled: want,
                        force,
                        armed: false,
                    },
                    Reply::Id {
                        expect: &["kill-switch-updated"],
                        fatal_warns: &[],
                    },
                )
                .await?;
            if reply.enabled != want {
                session.flush_warnings(out);
                return Err(CliError::Core(if want {
                    "kill-switch was not armed; see core.log".into()
                } else {
                    "kill-switch was not disarmed; see core.log".into()
                }));
            }
            let mut cfg = session.cfg.clone();
            if let Some(updated) = save_mirror(|c| c.kill_switch_enabled = reply.enabled) {
                session.cfg = updated;
            } else {
                cfg.kill_switch_enabled = reply.enabled;
                session.cfg = cfg;
            }
            out.line(format!(
                "kill-switch={} armed={}",
                reply.enabled, reply.armed
            ));
        }
        "split-tunnel" => {
            let reply: SetSplitTunnelData = session
                .request(
                    "set-split-tunnel",
                    &SetSplitTunnelData {
                        mode: value.to_string(),
                    },
                    Reply::Id {
                        expect: &["split-tunnel-updated"],
                        fatal_warns: &[],
                    },
                )
                .await?;
            if reply.mode != value {
                session.flush_warnings(out);
                return Err(CliError::Core(format!(
                    "split-tunnel was not applied; current mode is '{}'",
                    reply.mode
                )));
            }
            out.line(format!("split-tunnel={}", reply.mode));
        }
        "autoconnect" | "autoconnect-profile" | "autoconnect-mode" => {
            let state = session.state().await?;
            let (mut enabled, mut group_id, mut profile_id, mut mode) =
                autoconnect_current(session, &state, local);

            match key {
                "autoconnect" => enabled = parse_bool(value)?,
                "autoconnect-mode" => mode = value.to_string(),
                "autoconnect-profile" => {
                    let (group, profile) = resolve::find_profile(&state.groups, value, None)?;
                    group_id = group.id;
                    profile_id = profile.id;
                }
                _ => unreachable!(),
            }

            if enabled && profile_id == 0 {
                return Err(CliError::Usage(
                    "autoconnect needs a profile; set autoconnect-profile=<selector>".into(),
                ));
            }

            let reply: AutoconnectInfo = session
                .request(
                    "set-autoconnect",
                    &SetAutoconnectData {
                        enabled,
                        group_id,
                        profile_id,
                        mode: mode.clone(),
                    },
                    Reply::Id {
                        expect: &["autoconnect-updated"],
                        fatal_warns: &["set-autoconnect-failed"],
                    },
                )
                .await?;
            if reply.enabled != enabled {
                return Err(CliError::Core("autoconnect was not applied".into()));
            }
            if let Some(updated) = save_mirror(|c| c.autoconnect = reply.enabled) {
                session.cfg = updated;
            } else {
                session.cfg.autoconnect = reply.enabled;
            }
            out.line(format!(
                "autoconnect={} profile={}:{} mode={}",
                reply.enabled, group_id, profile_id, reply.mode
            ));
        }
        "tun-name" => {
            let reply: SetTunNameData = session
                .request(
                    "set-tun-name",
                    &SetTunNameData {
                        tun_name: value.to_string(),
                    },
                    Reply::Id {
                        expect: &["tun-name-updated"],
                        fatal_warns: &["set-tun-name-failed"],
                    },
                )
                .await?;
            let name = reply.tun_name.clone();
            if let Some(updated) = save_mirror(|c| c.tun_name = name) {
                session.cfg = updated;
            } else {
                session.cfg.tun_name = reply.tun_name.clone();
            }
            out.line(format!("tun-name={}", reply.tun_name));
        }
        "hwid-enabled" => {
            let want = parse_bool(value)?;
            let reply: HwidData = session
                .request(
                    "set-hwid",
                    &SetHwidData {
                        enabled: Some(want),
                        user_agent: None,
                        reset: false,
                    },
                    Reply::Id {
                        expect: &["hwid-updated"],
                        fatal_warns: &[],
                    },
                )
                .await?;
            out.line(format!("hwid-enabled={}", reply.enabled));
        }
        "user-agent" => {
            let reply: HwidData = session
                .request(
                    "set-hwid",
                    &SetHwidData {
                        enabled: None,
                        user_agent: Some(value.to_string()),
                        reset: false,
                    },
                    Reply::Id {
                        expect: &["hwid-updated"],
                        fatal_warns: &[],
                    },
                )
                .await?;
            out.line(format!("user-agent={}", reply.user_agent));
        }
        "test.concurrency"
        | "test.timeout"
        | "test.samples"
        | "test.endpoint"
        | "test.auto-on-subscribe" => {
            let state = session.state().await?;
            let mut config = state.test_config.clone();
            match key {
                "test.concurrency" => {
                    config.concurrency = value.parse().map_err(|_| {
                        CliError::Usage("test.concurrency must be an integer".into())
                    })?
                }
                "test.timeout" => {
                    config.timeout_seconds = value
                        .parse()
                        .map_err(|_| CliError::Usage("test.timeout must be an integer".into()))?
                }
                "test.samples" => {
                    config.samples_per_test = value
                        .parse()
                        .map_err(|_| CliError::Usage("test.samples must be an integer".into()))?
                }
                "test.endpoint" => config.test_endpoint = value.to_string(),
                "test.auto-on-subscribe" => config.auto_test_on_subscribe = parse_bool(value)?,
                _ => unreachable!(),
            }
            let _: TestConfigUpdated = session
                .request(
                    "set-test-config",
                    &SetTestConfigData {
                        config: config.clone(),
                    },
                    Reply::Id {
                        expect: &["test-config-updated"],
                        fatal_warns: &[],
                    },
                )
                .await?;
            // The ack carries the requested (unsanitized) values; mirror the daemon's state.
            let state = session.state().await?;
            let tc = state.test_config.clone();
            let update = tc.clone();
            if let Some(updated) = save_mirror(move |cfg| {
                cfg.test_concurrency = update.concurrency;
                cfg.test_timeout_seconds = update.timeout_seconds;
                cfg.test_samples = update.samples_per_test;
                cfg.test_endpoint = update.test_endpoint.clone();
                cfg.auto_test_on_subscribe = update.auto_test_on_subscribe;
            }) {
                session.cfg = updated;
            } else {
                session.cfg.test_concurrency = tc.concurrency;
                session.cfg.test_timeout_seconds = tc.timeout_seconds;
                session.cfg.test_samples = tc.samples_per_test;
                session.cfg.test_endpoint = tc.test_endpoint.clone();
                session.cfg.auto_test_on_subscribe = tc.auto_test_on_subscribe;
            }
            out.line(format!("{key}={value}"));
        }
        "tun-mtu" | "dns-servers" => {
            let state = session.state().await?;
            let Some(mut cfg) = state.network_settings.clone() else {
                return Err(CliError::Core(
                    "running core does not support network settings; restart it with the new binary"
                        .into(),
                ));
            };
            if key == "tun-mtu" {
                cfg.tun_mtu = value
                    .parse()
                    .map_err(|_| CliError::Usage("tun-mtu must be an integer".into()))?;
            } else {
                cfg.dns_servers = value
                    .split(',')
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .map(String::from)
                    .collect();
            }
            let _: NetworkSettingsUpdated = session
                .request(
                    "set-network-settings",
                    &SetNetworkSettingsData { config: cfg },
                    Reply::Id {
                        expect: &["network-settings-updated"],
                        fatal_warns: &["set-network-settings-failed"],
                    },
                )
                .await?;
            out.line(format!("{key}={value}"));
        }
        "socks-port" | "http-port" => {
            let state = session.state().await?;
            if !state
                .ipc_features
                .iter()
                .any(|feature| feature == "proxy-ports")
            {
                return Err(CliError::Core(
                    "running core does not support proxy ports; restart it with the new binary"
                        .into(),
                ));
            }
            let Some(ports) = state.proxy_ports.clone() else {
                return Err(CliError::Core(
                    "running core reports no proxy ports; restart it with the new binary".into(),
                ));
            };
            let port: i32 = value
                .parse()
                .map_err(|_| CliError::Usage(format!("{key} must be an integer")))?;
            let data = if key == "socks-port" {
                SetProxyPortsData {
                    socks_port: port,
                    http_port: ports.http_port,
                }
            } else {
                SetProxyPortsData {
                    socks_port: ports.socks_port,
                    http_port: port,
                }
            };
            let _: ProxyPortsUpdated = session
                .request(
                    "set-proxy-ports",
                    &data,
                    Reply::Id {
                        expect: &["proxy-ports-updated"],
                        fatal_warns: &["set-proxy-ports-failed"],
                    },
                )
                .await?;
            out.line(format!("{key}={port}"));
        }
        "disable-transparent-huge-pages" => {
            let state = session.state().await?;
            let Some(mut cfg) = state.memory_settings.clone() else {
                return Err(CliError::Core(
                    "running core does not support memory settings; restart it with the new binary"
                        .into(),
                ));
            };
            cfg.disable_transparent_huge_pages = parse_bool(value)?;
            let _: MemorySettingsUpdated = session
                .request(
                    "set-memory-settings",
                    &SetMemorySettingsData { config: cfg },
                    Reply::Id {
                        expect: &["memory-settings-updated"],
                        fatal_warns: &["set-memory-settings-failed"],
                    },
                )
                .await?;
            out.line(format!("{key}={value}"));
        }
        "warp" => {
            let want = parse_bool(value)?;
            if session.state().await?.warp.is_none() {
                return Err(super::warp::warp_unsupported());
            }
            session
                .set_warp(SetWarpData {
                    enabled: Some(want),
                    ..Default::default()
                })
                .await?;
            out.line(format!("{key}={want}"));
        }
        key if key.starts_with("anti-dpi.") => {
            let state = session.state().await?;
            let Some(mut cfg) = state.anti_dpi.clone() else {
                return Err(CliError::Core(
                    "running core does not support anti-DPI; restart it with the new binary".into(),
                ));
            };
            match key {
                "anti-dpi.fragment.enabled" => cfg.fragment.enabled = parse_bool(value)?,
                "anti-dpi.fragment.packets" => cfg.fragment.packets = value.to_string(),
                "anti-dpi.fragment.length" => cfg.fragment.length = value.to_string(),
                "anti-dpi.fragment.interval" => cfg.fragment.interval = value.to_string(),
                "anti-dpi.noise.enabled" => cfg.noise.enabled = parse_bool(value)?,
                "anti-dpi.noise.type" => {
                    cfg.noise.noise_type = value.to_string();
                    cfg.noise.packet = crate::antidpi::default_packet_for_type(value).to_string();
                }
                "anti-dpi.noise.packet" => {
                    crate::antidpi::validate_field_against_config(key, value, &cfg)
                        .map_err(CliError::Usage)?;
                    cfg.noise.packet = value.to_string();
                }
                "anti-dpi.noise.delay" => cfg.noise.delay = value.to_string(),
                _ => unreachable!(),
            }
            crate::antidpi::validate(&cfg).map_err(CliError::Usage)?;
            let _: AntiDPIUpdated = session
                .request(
                    "set-anti-dpi",
                    &SetAntiDPIData { config: cfg },
                    Reply::Id {
                        expect: &["anti-dpi-updated"],
                        fatal_warns: &["set-anti-dpi-failed"],
                    },
                )
                .await?;
            out.line(format!("{key}={value}"));
        }
        _ => return Err(CliError::Usage(format!("unknown core setting '{key}'"))),
    }
    Ok(())
}

fn apply_local(cfg: &mut config::AppConfig, key: &str, value: &str) -> Result<(), CliError> {
    match key {
        "theme" => {
            if !crate::ui::theme::THEMES
                .iter()
                .any(|t| t.id == value || t.name.eq_ignore_ascii_case(value))
            {
                return Err(CliError::Usage(format!("unknown theme '{value}'")));
            }
            cfg.theme = value.to_string();
        }
        "show-ip" => cfg.show_ip = parse_bool(value)?,
        "ip-lookup" => {
            cfg.ip_lookup = value.to_string();
            if !crate::net_info::is_supported_provider(&cfg.ip_lookup, &cfg.ip_provider) {
                cfg.ip_provider = crate::net_info::DEFAULT_IP_PROVIDER.to_string();
            }
        }
        "ip-provider" => cfg.ip_provider = value.to_string(),
        "log-enabled" => cfg.log_enabled = parse_bool(value)?,
        "log-level" => {
            if !matches!(value, "error" | "warn" | "info" | "debug" | "trace") {
                return Err(CliError::Usage(format!("invalid log level '{value}'")));
            }
            cfg.log_level = value.to_string();
        }
        "core-log-level" => {
            if !value.is_empty() && !matches!(value, "error" | "warn" | "info" | "debug" | "trace")
            {
                return Err(CliError::Usage(format!("invalid log level '{value}'")));
            }
            cfg.core_log_level = value.to_string();
        }
        "terminal" => cfg.terminal = value.trim().to_string(),
        "startup-tab" => cfg.startup_tab = value.to_string(),
        "symbols" => cfg.symbols = value.to_string(),
        "mouse" => cfg.mouse = parse_bool(value)?,
        "traffic-units" => cfg.traffic_units = value.to_string(),
        "traffic-window" => {
            cfg.traffic_window = value
                .parse::<u32>()
                .map_err(|_| CliError::Usage("traffic-window must be an integer".into()))?
        }
        "logs-default-level" => cfg.logs_default_level = value.to_string(),
        "logs-default-source" => cfg.logs_default_source = value.to_string(),
        "logs-autoscroll" => cfg.logs_autoscroll = parse_bool(value)?,
        "check-updates" => cfg.check_updates = parse_bool(value)?,
        "test-method" => {
            if !matches!(value, "tcp" | "http-get" | "http-head") {
                return Err(CliError::Usage(format!("invalid test method '{value}'")));
            }
            cfg.test_method = value.to_string();
        }
        "core.host" => cfg.core_host = value.to_string(),
        "core.port" => {
            cfg.core_tcp_port = value
                .parse()
                .map_err(|_| CliError::Usage("core.port must be 1..65535".into()))?
        }
        "core.use-tcp" => cfg.use_tcp = parse_bool(value)?,
        "core.socket" => cfg.ipc_socket_path = value.to_string(),
        _ => return Err(CliError::Usage(format!("unknown local setting '{key}'"))),
    }
    Ok(())
}

fn validate(key: &str, value: &str) -> Result<(), CliError> {
    match key {
        "kill-switch"
        | "autoconnect"
        | "hwid-enabled"
        | "test.auto-on-subscribe"
        | "show-ip"
        | "log-enabled"
        | "check-updates"
        | "core.use-tcp"
        | "mouse"
        | "logs-autoscroll"
        | "anti-dpi.fragment.enabled"
        | "anti-dpi.noise.enabled"
        | "disable-transparent-huge-pages"
        | "warp" => {
            parse_bool(value)?;
        }
        "split-tunnel" => {
            if !matches!(value, "off" | "exclude" | "include") {
                return Err(CliError::Usage(format!(
                    "split-tunnel must be off|exclude|include, got '{value}'"
                )));
            }
        }
        "autoconnect-mode" => {
            if !matches!(value, "proxy" | "tun") {
                return Err(CliError::Usage(format!(
                    "autoconnect-mode must be proxy|tun, got '{value}'"
                )));
            }
        }
        "tun-name" => {
            let ok = !value.is_empty()
                && value.len() <= 15
                && value
                    .chars()
                    .next()
                    .is_some_and(|c| c.is_ascii_alphabetic())
                && value
                    .chars()
                    .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-');
            if !ok {
                return Err(CliError::Usage(
                    "tun-name must start with a letter and match [a-zA-Z0-9_-]{0,14}".into(),
                ));
            }
        }
        "test.concurrency" => validate_int(value, 1, 64, key)?,
        "test.timeout" => validate_int(value, 1, 120, key)?,
        "test.samples" => validate_int(value, 1, 10, key)?,
        "test.endpoint" => {
            if !value.starts_with("http://") && !value.starts_with("https://") {
                return Err(CliError::Usage(
                    "test.endpoint must be an http(s) URL".into(),
                ));
            }
        }
        "theme" => {
            if !crate::ui::theme::THEMES
                .iter()
                .any(|t| t.id == value || t.name.eq_ignore_ascii_case(value))
            {
                return Err(CliError::Usage(format!("unknown theme '{value}'")));
            }
        }
        "log-level" => {
            if !matches!(value, "error" | "warn" | "info" | "debug" | "trace") {
                return Err(CliError::Usage(format!("invalid log level '{value}'")));
            }
        }
        "core-log-level" => {
            if !value.is_empty() && !matches!(value, "error" | "warn" | "info" | "debug" | "trace")
            {
                return Err(CliError::Usage(format!("invalid log level '{value}'")));
            }
        }
        "ip-lookup" => {
            if !crate::net_info::is_supported_lookup(value) {
                return Err(CliError::Usage(format!(
                    "ip-lookup must be dns|stun, got '{value}'"
                )));
            }
        }
        "ip-provider" => {
            if !crate::net_info::is_known_provider(value) {
                return Err(CliError::Usage(format!(
                    "ip-provider must be cloudflare|google|opendns|twilio, got '{value}'"
                )));
            }
        }
        "startup-tab" => {
            if !matches!(
                value,
                "profiles" | "routing" | "traffic" | "logs" | "settings" | "last"
            ) {
                return Err(CliError::Usage(format!(
                    "startup-tab must be profiles|routing|traffic|logs|settings|last, got '{value}'"
                )));
            }
        }
        "symbols" => {
            if !matches!(value, "unicode" | "ascii") {
                return Err(CliError::Usage(format!(
                    "symbols must be unicode|ascii, got '{value}'"
                )));
            }
        }
        "traffic-units" => {
            if !matches!(value, "bytes" | "bits") {
                return Err(CliError::Usage(format!(
                    "traffic-units must be bytes|bits, got '{value}'"
                )));
            }
        }
        "traffic-window" => validate_int(value, 30, 600, key)?,
        "logs-default-level" => {
            if !matches!(value, "all" | "error" | "warn" | "info" | "debug" | "trace") {
                return Err(CliError::Usage(format!(
                    "invalid default log level '{value}'"
                )));
            }
        }
        "logs-default-source" => {
            if !matches!(value, "core" | "tui") {
                return Err(CliError::Usage(format!(
                    "logs-default-source must be core|tui, got '{value}'"
                )));
            }
        }
        "test-method" => {
            if !matches!(value, "tcp" | "http-get" | "http-head") {
                return Err(CliError::Usage(format!("invalid test method '{value}'")));
            }
        }
        "core.port" => validate_int(value, 1, 65535, key)?,
        "socks-port" | "http-port" => validate_int(value, 1, 65535, key)?,
        "tun-mtu" => validate_int(value, 1280, 1500, key)?,
        "dns-servers" => {
            let servers: Vec<&str> = value
                .split(',')
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .collect();
            if servers.is_empty()
                || servers
                    .iter()
                    .any(|s| s.parse::<std::net::IpAddr>().is_err())
            {
                return Err(CliError::Usage(
                    "dns-servers must be a comma-separated list of IP addresses".into(),
                ));
            }
        }
        "autoconnect-profile" | "user-agent" | "core.host" | "core.socket" | "terminal" => {}
        key if key.starts_with("anti-dpi.") => {
            crate::antidpi::validate_field_syntax(key, value).map_err(CliError::Usage)?;
        }
        _ => return Err(CliError::Usage(format!("unknown setting '{key}'"))),
    }
    Ok(())
}

fn validate_ip_lookup_pair(lookup: &str, provider: &str) -> Result<(), CliError> {
    let lookup = if crate::net_info::is_supported_lookup(lookup) {
        lookup
    } else {
        crate::net_info::DEFAULT_IP_LOOKUP
    };
    let provider = if crate::net_info::is_known_provider(provider) {
        provider
    } else {
        crate::net_info::DEFAULT_IP_PROVIDER
    };
    if !crate::net_info::is_supported_provider(lookup, provider) {
        let choices = crate::net_info::providers_for_lookup(lookup).join("|");
        return Err(CliError::Usage(format!(
            "ip-provider '{provider}' is not available for ip-lookup '{lookup}' (use {choices})"
        )));
    }
    Ok(())
}

fn validate_ip_lookup_combo(assignments: &[(String, String)]) -> Result<(), CliError> {
    let touches_lookup = assignments.iter().any(|(key, _)| key == "ip-lookup");
    let touches_provider = assignments.iter().any(|(key, _)| key == "ip-provider");
    if !touches_lookup && !touches_provider {
        return Ok(());
    }
    if touches_lookup && touches_provider {
        return validate_ip_lookup_combo_against(assignments, &config::AppConfig::default());
    }
    let cfg = config::load_config();
    validate_ip_lookup_combo_against(assignments, &cfg)
}

fn validate_ip_lookup_combo_against(
    assignments: &[(String, String)],
    cfg: &config::AppConfig,
) -> Result<(), CliError> {
    let lookup = assignments
        .iter()
        .rev()
        .find(|(key, _)| key == "ip-lookup")
        .map(|(_, value)| value.as_str());
    let provider = assignments
        .iter()
        .rev()
        .find(|(key, _)| key == "ip-provider")
        .map(|(_, value)| value.as_str());
    match (lookup, provider) {
        (Some(lookup), Some(provider)) => validate_ip_lookup_pair(lookup, provider),
        (Some(lookup), None) => {
            // Switching/resetting only the lookup method resets an incompatible
            // stored provider to the default, matching the TUI.
            let provider = if crate::net_info::is_supported_provider(lookup, &cfg.ip_provider) {
                cfg.ip_provider.as_str()
            } else {
                crate::net_info::DEFAULT_IP_PROVIDER
            };
            validate_ip_lookup_pair(lookup, provider)
        }
        (None, Some(provider)) => validate_ip_lookup_pair(&cfg.ip_lookup, provider),
        (None, None) => Ok(()),
    }
}

fn validate_int(value: &str, min: i64, max: i64, key: &str) -> Result<(), CliError> {
    let n: i64 = value
        .parse()
        .map_err(|_| CliError::Usage(format!("{key} must be an integer")))?;
    if n < min || n > max {
        return Err(CliError::Usage(format!("{key} must be in {min}..{max}")));
    }
    Ok(())
}

fn parse_bool(value: &str) -> Result<bool, CliError> {
    match value.to_lowercase().as_str() {
        "true" | "on" | "1" | "yes" => Ok(true),
        "false" | "off" | "0" | "no" => Ok(false),
        _ => Err(CliError::Usage(format!(
            "expected a boolean, got '{value}'"
        ))),
    }
}

fn canonical_key(key: &str) -> Result<String, CliError> {
    let key = key.trim();
    let key = match key {
        "killswitch" | "kill_switch" => "kill-switch",
        other => other,
    };
    let core = core_keys();
    let local = local_keys();
    if core.contains(&key) || READONLY_KEYS.contains(&key) || local.contains(&key) {
        return Ok(key.to_string());
    }
    let hint = core
        .iter()
        .chain(local.iter())
        .find(|k| k.contains(key) || key.contains(**k))
        .map(|k| format!("; did you mean '{k}'?"))
        .unwrap_or_default();
    Err(CliError::Usage(format!("unknown setting '{key}'{hint}")))
}

fn is_core_key(key: &str) -> bool {
    EXTRA_CORE_KEYS.contains(&key)
        || registry::by_cli_key(key)
            .is_some_and(|d| matches!(d.source, Source::Core | Source::CoreOptional))
}

fn is_bool_key(key: &str) -> bool {
    matches!(
        key,
        "kill-switch"
            | "autoconnect"
            | "hwid-enabled"
            | "test.auto-on-subscribe"
            | "show-ip"
            | "log-enabled"
            | "check-updates"
            | "core.use-tcp"
            | "mouse"
            | "logs-autoscroll"
            | "anti-dpi.fragment.enabled"
            | "anti-dpi.noise.enabled"
            | "disable-transparent-huge-pages"
            | "warp"
    )
}

fn local_value(cfg: &config::AppConfig, key: &str) -> Option<Value> {
    Some(match key {
        "theme" => json!(cfg.theme),
        "show-ip" => json!(cfg.show_ip),
        "ip-lookup" => json!(cfg.ip_lookup),
        "ip-provider" => json!(cfg.ip_provider),
        "log-enabled" => json!(cfg.log_enabled),
        "log-level" => json!(cfg.log_level),
        "core-log-level" => json!(cfg.core_log_level),
        "terminal" => json!(cfg.terminal),
        "startup-tab" => json!(cfg.startup_tab),
        "symbols" => json!(cfg.symbols),
        "mouse" => json!(cfg.mouse),
        "traffic-units" => json!(cfg.traffic_units),
        "traffic-window" => json!(cfg.traffic_window),
        "logs-default-level" => json!(cfg.logs_default_level),
        "logs-default-source" => json!(cfg.logs_default_source),
        "logs-autoscroll" => json!(cfg.logs_autoscroll),
        "test-method" => json!(cfg.test_method),
        "check-updates" => json!(cfg.check_updates),
        "core.host" => json!(cfg.core_host),
        "core.port" => json!(cfg.core_tcp_port),
        "core.use-tcp" => json!(cfg.use_tcp),
        "core.socket" => json!(cfg.ipc_socket_path),
        _ => return None,
    })
}

fn core_value(
    state: &ApplicationState,
    cfg: &config::AppConfig,
    key: &str,
    local: bool,
) -> Option<Value> {
    Some(match key {
        "kill-switch" => json!(state.kill_switch),
        "kill-switch-armed" => json!(state.kill_switch_armed),
        "split-tunnel" => json!(state.split_tunnel),
        "autoconnect" => json!(state.autoconnect.enabled),
        "autoconnect-profile" => autoconnect_target(state, local)
            .map(|target| json!(format!("{}:{}", target.group_id, target.id)))
            .unwrap_or(Value::Null),
        "autoconnect-mode" => json!(state.autoconnect.mode),
        "tun-name" => json!(state.tun_name),
        "hwid-enabled" => json!(state.hwid_info.as_ref().map(|h| h.enabled).unwrap_or(false)),
        "user-agent" => json!(
            state
                .hwid_info
                .as_ref()
                .map(|h| h.user_agent.clone())
                .unwrap_or_default()
        ),
        "test.concurrency" => json!(state.test_config.concurrency),
        "test.timeout" => json!(state.test_config.timeout_seconds),
        "test.samples" => json!(state.test_config.samples_per_test),
        "test.endpoint" => json!(state.test_config.test_endpoint),
        "test.auto-on-subscribe" => json!(state.test_config.auto_test_on_subscribe),
        "anti-dpi.fragment.enabled" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.fragment.enabled))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.fragment.packets" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.fragment.packets))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.fragment.length" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.fragment.length))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.fragment.interval" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.fragment.interval))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.noise.enabled" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.noise.enabled))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.noise.type" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.noise.noise_type))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.noise.packet" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.noise.packet))
            .unwrap_or_else(|| json!("unsupported")),
        "anti-dpi.noise.delay" => state
            .anti_dpi
            .as_ref()
            .map(|a| json!(a.noise.delay))
            .unwrap_or_else(|| json!("unsupported")),
        "tun-mtu" => state
            .network_settings
            .as_ref()
            .map(|n| json!(n.tun_mtu))
            .unwrap_or_else(|| json!("unsupported")),
        "socks-port" => {
            if state
                .ipc_features
                .iter()
                .any(|feature| feature == "proxy-ports")
            {
                state
                    .proxy_ports
                    .as_ref()
                    .map(|p| json!(p.socks_port))
                    .unwrap_or_else(|| json!("unsupported"))
            } else {
                json!("unsupported")
            }
        }
        "http-port" => {
            if state
                .ipc_features
                .iter()
                .any(|feature| feature == "proxy-ports")
            {
                state
                    .proxy_ports
                    .as_ref()
                    .map(|p| json!(p.http_port))
                    .unwrap_or_else(|| json!("unsupported"))
            } else {
                json!("unsupported")
            }
        }
        "disable-transparent-huge-pages" => state
            .memory_settings
            .as_ref()
            .map(|m| json!(m.disable_transparent_huge_pages))
            .unwrap_or_else(|| json!("unsupported")),
        "dns-servers" => state
            .network_settings
            .as_ref()
            .map(|n| json!(n.dns_servers.join(",")))
            .unwrap_or_else(|| json!("unsupported")),
        "warp" => match state.warp.as_ref() {
            None => json!("unsupported"),
            Some(w) if !w.error.is_empty() => {
                json!(format!("error: {}", super::warp::clean_text(&w.error)))
            }
            Some(w) => json!(w.enabled),
        },
        _ => {
            let _ = cfg;
            return None;
        }
    })
}

fn legacy_local(g: &GlobalArgs, cfg: &config::AppConfig) -> bool {
    g.socket.is_none() && g.tcp.is_none() && !cfg.use_tcp && cfg.ipc_socket_path.is_empty()
}

fn autoconnect_target(state: &ApplicationState, local: bool) -> Option<ProfileID> {
    if state
        .ipc_features
        .iter()
        .any(|feature| feature == "config-state")
        || !local
    {
        return state.autoconnect.target.clone();
    }
    let (_, group_id, id, _) = autoconnect_config_json();
    (id != 0).then_some(ProfileID { id, group_id })
}

fn autoconnect_current(
    session: &Session,
    state: &ApplicationState,
    local: bool,
) -> (bool, i32, i32, String) {
    let (group_id, id) = autoconnect_target(state, local)
        .map(|target| (target.group_id, target.id))
        .unwrap_or(
            if local
                && !state
                    .ipc_features
                    .iter()
                    .any(|feature| feature == "config-state")
            {
                (session.cfg.last_group_id, session.cfg.last_profile_id)
            } else {
                (0, 0)
            },
        );
    (
        state.autoconnect.enabled,
        group_id,
        id,
        state.autoconnect.mode.clone(),
    )
}

fn autoconnect_config_json() -> (bool, i32, i32, String) {
    let path = config::config_dir().join("config.json");
    let Ok(text) = std::fs::read_to_string(path) else {
        return (false, 0, 0, "proxy".into());
    };
    let Ok(v) = serde_json::from_str::<Value>(&text) else {
        return (false, 0, 0, "proxy".into());
    };
    (
        v.get("autoconnect-enabled")
            .and_then(Value::as_bool)
            .unwrap_or(false),
        v.get("autoconnect-group-id")
            .and_then(Value::as_i64)
            .unwrap_or(0) as i32,
        v.get("autoconnect-profile-id")
            .and_then(Value::as_i64)
            .unwrap_or(0) as i32,
        v.get("autoconnect-mode")
            .and_then(Value::as_str)
            .unwrap_or("proxy")
            .to_string(),
    )
}

fn value_label(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Null => "—".into(),
        other => other.to_string(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::cli::test_support;
    use crate::core_client::connection::CoreConnection;
    use std::time::Instant;
    use tokio::net::UnixListener;

    #[test]
    fn validates_tun_names_like_the_core() {
        assert!(validate("tun-name", "whoisthattun").is_ok());
        assert!(validate("tun-name", "1bad").is_err());
        assert!(validate("tun-name", "bad.name").is_err());
        assert!(validate("tun-name", "abcdefghijklmnop").is_err());
    }

    #[test]
    fn rejects_unknown_keys_with_hint() {
        assert!(canonical_key("kill-switch").is_ok());
        assert!(canonical_key("killswitch").is_ok());
        assert!(canonical_key("kills witch").is_err());
    }

    #[test]
    fn list_json_includes_setting_metadata() {
        let v = entry_json("theme", &json!("dracula"), "local");
        assert_eq!(v["key"], "theme");
        assert_eq!(v["value"], "dracula");
        assert_eq!(v["source"], "local");
        assert_eq!(v["default"], "graphite-dark");
        assert_eq!(v["kind"], "cycle");
        assert!(
            v["options"]
                .as_array()
                .unwrap()
                .contains(&json!("tokyo-night"))
        );
        assert!(
            v["description"]
                .as_str()
                .is_some_and(|d| d.contains("palette"))
        );
        // Extra keys without registry metadata keep the legacy shape.
        let extra = entry_json("core.host", &json!("127.0.0.1"), "local");
        assert!(extra.get("description").is_none());
        assert_eq!(extra["key"], "core.host");
    }

    #[test]
    fn reset_assignments_uses_defaults_and_rejects_non_static_keys() {
        let assignments = reset_assignments(&[
            "theme".into(),
            "tun-mtu".into(),
            "warp".into(),
            "anti-dpi.fragment.packets".into(),
        ])
        .unwrap();
        assert_eq!(
            assignments,
            vec![
                "theme=graphite-dark".to_string(),
                "tun-mtu=1400".to_string(),
                "warp=false".to_string(),
                "anti-dpi.fragment.packets=tlshello".to_string(),
            ]
        );

        assert!(reset_assignments(&[]).is_err());
        assert!(reset_assignments(&["kill-switch-armed".into()]).is_err());
        assert!(reset_assignments(&["user-agent".into()]).is_err());
        assert_eq!(
            reset_assignments(&["terminal".into()]).unwrap(),
            vec!["terminal=".to_string()]
        );
        assert!(reset_assignments(&["no-such-key".into()]).is_err());
    }

    #[test]
    fn registry_keys_cover_the_full_cli_surface() {
        let mut actual: Vec<&str> = core_keys()
            .into_iter()
            .chain(local_keys())
            .chain(READONLY_KEYS.iter().copied())
            .collect();
        actual.sort_unstable();
        let mut expected: Vec<&str> = vec![
            "kill-switch",
            "split-tunnel",
            "autoconnect",
            "autoconnect-profile",
            "autoconnect-mode",
            "tun-name",
            "hwid-enabled",
            "user-agent",
            "test.concurrency",
            "test.timeout",
            "test.samples",
            "test.endpoint",
            "test.auto-on-subscribe",
            "anti-dpi.fragment.enabled",
            "anti-dpi.fragment.packets",
            "anti-dpi.fragment.length",
            "anti-dpi.fragment.interval",
            "anti-dpi.noise.enabled",
            "anti-dpi.noise.type",
            "anti-dpi.noise.packet",
            "anti-dpi.noise.delay",
            "tun-mtu",
            "socks-port",
            "http-port",
            "disable-transparent-huge-pages",
            "dns-servers",
            "theme",
            "show-ip",
            "ip-lookup",
            "ip-provider",
            "log-enabled",
            "log-level",
            "core-log-level",
            "terminal",
            "startup-tab",
            "symbols",
            "mouse",
            "traffic-units",
            "traffic-window",
            "logs-default-level",
            "logs-default-source",
            "logs-autoscroll",
            "test-method",
            "check-updates",
            "core.host",
            "core.port",
            "core.use-tcp",
            "core.socket",
            "kill-switch-armed",
            "warp",
        ];
        expected.sort_unstable();
        assert_eq!(actual, expected);
    }

    #[test]
    fn validates_anti_dpi_keys() {
        assert!(validate("anti-dpi.fragment.packets", "1-5").is_ok());
        assert!(validate("anti-dpi.fragment.packets", "0-1").is_err());
        assert!(validate("anti-dpi.fragment.length", "100-200").is_ok());
        assert!(validate("anti-dpi.fragment.length", "200-100").is_err());
        assert!(validate("anti-dpi.fragment.interval", "10-20").is_ok());
        assert!(validate("anti-dpi.noise.type", "hex").is_ok());
        assert!(validate("anti-dpi.noise.type", "bogus").is_err());
        // The encoding check needs the current type and happens after attach.
        assert!(validate("anti-dpi.noise.packet", "d2hvaXN0aGF0").is_ok());
        assert!(validate("anti-dpi.noise.delay", "10-16").is_ok());
        assert!(is_bool_key("anti-dpi.fragment.enabled"));
        assert!(validate("anti-dpi.fragment.enabled", "true").is_ok());
        assert!(is_bool_key("anti-dpi.noise.enabled"));
        assert!(validate("socks-port", "1080").is_ok());
        assert!(validate("socks-port", "0").is_err());
        assert!(validate("http-port", "65536").is_err());
        assert!(validate("disable-transparent-huge-pages", "on").is_ok());
        assert!(validate("disable-transparent-huge-pages", "nope").is_err());
        assert!(is_bool_key("disable-transparent-huge-pages"));
        assert!(validate("startup-tab", "last").is_ok());
        assert!(validate("startup-tab", "bogus").is_err());
        assert!(validate("symbols", "ascii").is_ok());
        assert!(validate("symbols", "emoji").is_err());
        assert!(validate("ip-lookup", "dns").is_ok());
        assert!(validate("ip-lookup", "stun").is_ok());
        assert!(validate("ip-lookup", "http").is_err());
        assert!(validate("ip-provider", "opendns").is_ok());
        assert!(validate("ip-provider", "twilio").is_ok());
        assert!(validate("ip-provider", "bogus").is_err());
        assert!(
            validate_ip_lookup_combo(&[
                ("ip-lookup".into(), "stun".into()),
                ("ip-provider".into(), "twilio".into()),
            ])
            .is_ok()
        );
        assert!(
            validate_ip_lookup_combo(&[
                ("ip-lookup".into(), "dns".into()),
                ("ip-provider".into(), "twilio".into()),
            ])
            .is_err()
        );
        let cfg = config::AppConfig {
            ip_provider: "opendns".into(),
            ..Default::default()
        };
        assert!(
            validate_ip_lookup_combo_against(&[("ip-lookup".into(), "stun".into())], &cfg).is_ok(),
            "switching or resetting lookup normalizes incompatible provider"
        );
        let cfg = config::AppConfig {
            ip_lookup: "stun".into(),
            ip_provider: "twilio".into(),
            ..Default::default()
        };
        assert!(
            validate_ip_lookup_combo_against(&[("ip-lookup".into(), "dns".into())], &cfg).is_ok()
        );
        assert!(
            validate_ip_lookup_combo_against(&[("ip-provider".into(), "opendns".into())], &cfg)
                .is_err(),
            "provider-only change must fit the current lookup"
        );
        let mut local = config::AppConfig {
            ip_provider: "opendns".into(),
            ..Default::default()
        };
        apply_local(&mut local, "ip-lookup", "stun").unwrap();
        assert_eq!(local.ip_lookup, "stun");
        assert_eq!(local.ip_provider, "cloudflare");
        assert!(validate("traffic-units", "bits").is_ok());
        assert!(validate("traffic-units", "kb").is_err());
        assert!(validate("traffic-window", "120").is_ok());
        assert!(validate("traffic-window", "10").is_err());
        assert!(validate("logs-default-level", "warn").is_ok());
        assert!(validate("logs-default-level", "fatal").is_err());
        assert!(validate("logs-default-source", "tui").is_ok());
        assert!(validate("logs-default-source", "other").is_err());
        assert!(validate("mouse", "off").is_ok());
        assert!(is_bool_key("mouse"));
        assert!(is_bool_key("logs-autoscroll"));
    }

    #[test]
    fn warp_setting_values_and_list_priority() {
        assert!(validate("warp", "on").is_ok());
        assert!(validate("warp", "off").is_ok());
        assert!(validate("warp", "true").is_ok());
        assert!(validate("warp", "false").is_ok());
        assert!(validate("warp", "nope").is_err());
        assert!(is_bool_key("warp"));
        assert!(is_core_key("warp"));

        let cfg = config::AppConfig::default();
        let g = GlobalArgs::default();
        let mut state: ApplicationState = serde_json::from_value(json!({
            "groups": [],
            "connection-status": {"connection": "disconnected", "connected_at": 0}
        }))
        .unwrap();
        assert_eq!(
            core_value(&state, &cfg, "warp", false),
            Some(json!("unsupported"))
        );
        let unsupported_entry = list_entries(&g, &cfg, Some(&state))
            .into_iter()
            .find(|(k, _, _)| k == "warp")
            .map(|(_, v, _)| v);
        assert_eq!(unsupported_entry, Some(json!("unsupported")));

        state.warp = Some(WarpState {
            enabled: false,
            active: false,
            pending: false,
            configured: false,
            endpoint: String::new(),
            addresses: Vec::new(),
            mtu: 0,
            error: String::new(),
        });
        assert_eq!(core_value(&state, &cfg, "warp", false), Some(json!(false)));

        state.warp.as_mut().unwrap().error = "decrypt\nfailed".into();
        assert_eq!(
            core_value(&state, &cfg, "warp", false),
            Some(json!("error: decryptfailed"))
        );
        let entry = list_entries(&g, &cfg, Some(&state))
            .into_iter()
            .find(|(k, _, _)| k == "warp")
            .unwrap();
        assert_eq!(entry.1, json!("error: decryptfailed"));
    }

    #[test]
    fn list_entries_marks_core_keys_unknown_offline() {
        let g = GlobalArgs::default();
        let cfg = config::AppConfig::default();
        let entries = list_entries(&g, &cfg, None);
        let unknown = Value::String("unknown".into());

        assert!(
            entries
                .iter()
                .any(|(k, v, s)| { k == "theme" && v == &json!("graphite-dark") && *s == "local" })
        );
        assert!(
            entries
                .iter()
                .any(|(k, v, s)| { k == "kill-switch" && v == &unknown && *s == "core" })
        );
        assert!(
            entries
                .iter()
                .any(|(k, v, s)| { k == "kill-switch-armed" && v == &unknown && *s == "core" })
        );
        let core: Vec<_> = entries.iter().filter(|(_, _, s)| *s == "core").collect();
        assert!(!core.is_empty());
        assert!(core.iter().all(|(_, v, _)| v == &unknown));
    }

    #[test]
    fn list_entries_reads_core_state() {
        let state: ApplicationState = serde_json::from_value(json!({
            "groups": [],
            "connection-status": {"connection": "disconnected", "connected_at": 0},
            "protocol_version": crate::core_client::protocol::EXPECTED_CORE_PROTOCOL_VERSION,
            "kill_switch": true,
            "tun_name": "wtun",
            "ipc_features": ["config-state"]
        }))
        .unwrap();
        let entries = list_entries(
            &GlobalArgs::default(),
            &config::AppConfig::default(),
            Some(&state),
        );

        assert!(
            entries
                .iter()
                .any(|(k, v, s)| { k == "kill-switch" && v == &json!(true) && *s == "core" })
        );
        assert!(
            entries
                .iter()
                .any(|(k, v, s)| { k == "tun-name" && v == &json!("wtun") && *s == "core" })
        );
        assert!(
            entries.iter().any(|(k, v, s)| {
                k == "kill-switch-armed" && v == &json!(false) && *s == "core"
            })
        );
        assert!(
            !entries
                .iter()
                .any(|(_, v, _)| v == &Value::String("unknown".into()))
        );
    }

    #[tokio::test]
    async fn list_propagates_core_mismatch() {
        let env = test_support::isolated_env("settings-core");
        let socket = env.socket_path("core.sock");
        let listener = UnixListener::bind(&socket).unwrap();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            let (mut read, mut write) = CoreConnection::from_unix(stream).into_split();
            let request = read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            let id = request.id.as_deref().unwrap();
            write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "protocol_version": 5
                    }),
                )
                .await
                .unwrap();
        });

        let g = GlobalArgs {
            socket: Some(socket),
            ..Default::default()
        };
        let err = list_with_handshake_timeout(&g, Duration::from_millis(500))
            .await
            .unwrap_err();
        assert!(matches!(err, CliError::Core(message) if message.contains("expects")));
        server.await.unwrap();
    }

    #[tokio::test]
    async fn list_propagates_handshake_timeout() {
        let env = test_support::isolated_env("settings-timeout");
        let socket = env.socket_path("core.sock");
        let listener = UnixListener::bind(&socket).unwrap();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            let (mut read, mut write) = CoreConnection::from_unix(stream).into_split();
            let request = read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            loop {
                if write
                    .send_with_id(
                        "other-client",
                        "warn",
                        &json!({"key": "noise", "content": "ignore"}),
                    )
                    .await
                    .is_err()
                {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        });

        let g = GlobalArgs {
            socket: Some(socket),
            ..Default::default()
        };
        let started = Instant::now();
        let result = tokio::time::timeout(
            Duration::from_secs(1),
            list_with_handshake_timeout(&g, Duration::from_millis(50)),
        )
        .await;
        let elapsed = started.elapsed();
        server.abort();
        let _ = server.await;
        let err = result
            .expect("handshake timeout must finish within the outer guard")
            .unwrap_err();

        assert!(
            matches!(
                &err,
                CliError::Timeout(message) if message.contains("core did not answer")
            ),
            "unexpected error: {err:?}"
        );
        assert!(
            elapsed >= Duration::from_millis(40),
            "too early: {elapsed:?}"
        );
        assert!(elapsed < Duration::from_secs(1), "too slow: {elapsed:?}");
    }

    #[tokio::test]
    async fn list_returns_ok_when_core_offline() {
        let env = test_support::isolated_env("settings-offline");
        let g = GlobalArgs {
            socket: Some(env.socket_path("missing.sock")),
            ..Default::default()
        };
        let result = list_with_handshake_timeout(&g, Duration::from_millis(50)).await;
        assert!(result.is_ok(), "offline list failed: {result:?}");
    }
}
