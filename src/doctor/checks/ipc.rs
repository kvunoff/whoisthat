use std::fs;
use std::net::IpAddr;
use std::os::unix::fs::{FileTypeExt, MetadataExt, PermissionsExt};
use std::path::Path;
use std::process::Command;
use std::time::Duration;

use crate::config::AppConfig;
use crate::core_client::connection::{CoreConnection, Endpoint};
use crate::core_client::protocol::*;
use crate::doctor::types::{CheckCategory, CheckItem};
use crate::platform::{self, InitServiceState};

pub(super) async fn check_ipc_and_daemon(cfg: &AppConfig) -> CheckCategory {
    let mut items = Vec::new();

    // 1. XDG_RUNTIME_DIR
    match std::env::var("XDG_RUNTIME_DIR") {
        Ok(dir) => {
            let p = Path::new(&dir);
            if p.exists() {
                items.push(CheckItem::pass("XDG_RUNTIME_DIR", dir));
            } else {
                items.push(CheckItem::warn(
                    "XDG_RUNTIME_DIR",
                    format!("directory does not exist: {}", dir),
                    None,
                ));
            }
        }
        Err(_) => {
            items.push(CheckItem::warn(
                "XDG_RUNTIME_DIR",
                "env variable not set, using fallback /tmp/whoisthat-<uid>",
                None,
            ));
        }
    }

    // 2. IPC Socket
    let endpoint = cfg.endpoint();
    match &endpoint {
        Endpoint::Unix(sock_path) => {
            let p = Path::new(sock_path);
            if p.exists() {
                if let Ok(meta) = fs::symlink_metadata(p) {
                    let is_sock = meta.file_type().is_socket();
                    let mode = meta.permissions().mode() & 0o777;
                    let expected_uid = crate::config::uid();
                    if meta.file_type().is_symlink() || !is_sock {
                        items.push(CheckItem::fail(
                            "IPC socket",
                            format!("{} exists but is not a unix domain socket", sock_path),
                            Some(format!("rm -f {}", sock_path)),
                        ));
                    } else if meta.uid() != expected_uid {
                        items.push(CheckItem::fail(
                            "IPC socket",
                            format!(
                                "{} is owned by uid {}, expected {}",
                                sock_path,
                                meta.uid(),
                                expected_uid
                            ),
                            Some(format!("rm -f {}", sock_path)),
                        ));
                    } else if mode == 0o600 {
                        items.push(CheckItem::pass(
                            "IPC socket",
                            format!("{} (mode 0600, uid {}, secure)", sock_path, meta.uid()),
                        ));
                    } else {
                        items.push(CheckItem::warn(
                            "IPC socket",
                            format!("{} (mode {:04o}, expected 0600)", sock_path, mode),
                            Some(format!("chmod 0600 {}", sock_path)),
                        ));
                    }
                } else {
                    items.push(CheckItem::pass("IPC socket", sock_path.clone()));
                }
            } else {
                items.push(CheckItem::info(
                    "IPC socket",
                    format!("{} (not created — daemon is offline)", sock_path),
                ));
            }
        }
        Endpoint::Tcp { host, port } => {
            let loopback = host.eq_ignore_ascii_case("localhost")
                || host
                    .parse::<IpAddr>()
                    .map(|ip| ip.is_loopback())
                    .unwrap_or(false);
            if loopback {
                items.push(CheckItem::info(
                    "IPC transport",
                    format!("TCP mode configured on {}:{}", host, port),
                ));
            } else {
                items.push(CheckItem::fail(
                    "IPC transport",
                    format!("TCP host {host} is not loopback"),
                    Some("Set core_host to 127.0.0.1 or disable TCP mode".into()),
                ));
            }
            let token = crate::config::ipc_token_path();
            let token_path = Path::new(&token);
            match fs::symlink_metadata(token_path) {
                Ok(meta) if meta.file_type().is_symlink() => items.push(CheckItem::fail(
                    "IPC token",
                    format!("{token} is a symlink"),
                    Some(format!("rm -f {token}")),
                )),
                Ok(meta) if !meta.is_file() || meta.uid() != crate::config::uid() => {
                    items.push(CheckItem::fail(
                        "IPC token",
                        format!(
                            "{token} must be a regular file owned by uid {}",
                            crate::config::uid()
                        ),
                        Some("Restart whoisthat-core to recreate the token".into()),
                    ));
                }
                Ok(meta) if meta.permissions().mode() & 0o777 != 0o600 => {
                    items.push(CheckItem::warn(
                        "IPC token",
                        format!(
                            "{token} mode is {:04o}, expected 0600",
                            meta.permissions().mode() & 0o777
                        ),
                        Some(format!("chmod 0600 {token}")),
                    ));
                }
                Ok(_) => items.push(CheckItem::pass(
                    "IPC token",
                    format!("{token} (mode 0600, owned by uid {})", crate::config::uid()),
                )),
                Err(_) => items.push(CheckItem::warn(
                    "IPC token",
                    format!("{token} is missing while TCP mode is enabled"),
                    Some("Restart whoisthat-core to create the IPC token".into()),
                )),
            }
        }
    }

    // 3. Live daemon connection
    let conn_attempt = tokio::time::timeout(
        Duration::from_millis(1500),
        CoreConnection::connect_endpoint(&endpoint),
    )
    .await;

    match conn_attempt {
        Ok(Ok(conn)) => {
            let (mut read_half, mut write_half) = conn.into_split();
            let query_res = async {
                write_half
                    .send("get-application-state", &GetApplicationStateData::default())
                    .await?;
                let state = tokio::time::timeout(Duration::from_millis(2000), async {
                    while let Ok(msg) = read_half.recv().await {
                        if msg.msg == "application-state"
                            && let Ok(state) = serde_json::from_value::<ApplicationState>(msg.data)
                        {
                            return Ok(state);
                        }
                    }
                    Err(std::io::Error::new(
                        std::io::ErrorKind::TimedOut,
                        "state message not received",
                    ))
                })
                .await??;
                Ok::<ApplicationState, std::io::Error>(state)
            }
            .await;

            match query_res {
                Ok(state) => {
                    let conn_status = &state.connection_status.connection;
                    let tun_str = if state.tun_status {
                        "TUN active"
                    } else {
                        "Proxy mode"
                    };
                    let prof_str = state
                        .connection_status
                        .profile
                        .as_ref()
                        .map(|p| format!("profile #{} ({})", p.id, p.name))
                        .unwrap_or_else(|| "none".to_string());

                    items.push(CheckItem::pass(
                        "daemon connection",
                        format!(
                            "active & responsive (VPN: {}, {}, profile: {})",
                            conn_status, tun_str, prof_str
                        ),
                    ));

                    let urls: Vec<&str> = state
                        .groups
                        .iter()
                        .map(|g| g.group.subscription_url.as_str())
                        .collect();
                    items.extend(subscription_url_items(&urls));
                }
                Err(e) => {
                    items.push(CheckItem::warn(
                        "daemon connection",
                        format!("connected but state query failed: {}", e),
                        None,
                    ));
                }
            }
        }
        _ => {
            items.push(CheckItem::info(
                "daemon connection",
                "core is not running (start with 'whoisthat')",
            ));
        }
    }

    // 4. Autostart backend. Never call systemctl/loginctl on a host without a
    // running systemd: Artix and friends may still ship the binary.
    if platform::has_systemd() {
        let s_active = Command::new("systemctl")
            .arg("--user")
            .arg("is-active")
            .arg("whoisthat-core.service")
            .output()
            .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
            .unwrap_or_else(|_| "unknown".to_string());

        let s_enabled = Command::new("systemctl")
            .arg("--user")
            .arg("is-enabled")
            .arg("whoisthat-core.service")
            .output()
            .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
            .unwrap_or_else(|_| "unknown".to_string());

        items.push(CheckItem::info(
            "systemd user service",
            format!(
                "whoisthat-core.service (status: {}, autostart: {})",
                s_active, s_enabled
            ),
        ));
    } else {
        let uid = crate::config::uid();
        let state = match platform::init_service_state(uid) {
            InitServiceState::Configured => "configured".to_string(),
            InitServiceState::NotConfigured => "not configured".to_string(),
            InitServiceState::Unknown(reason) => format!("unknown ({reason})"),
        };
        let running = platform::init_service_running(uid);
        items.push(CheckItem::info(
            "autostart",
            format!(
                "systemd not detected; desktop autostart only until the init backend is set up \
                 (init: {}, whoisthat init service: {}, {})",
                platform::detect_init().name(),
                state,
                if running { "running" } else { "not running" }
            ),
        ));
    }

    CheckCategory::new("IPC & Daemon", items)
}

fn subscription_url_items(urls: &[&str]) -> Vec<CheckItem> {
    let urls: Vec<&str> = urls
        .iter()
        .map(|u| u.trim())
        .filter(|u| !u.is_empty())
        .collect();
    if urls.is_empty() {
        return vec![CheckItem::info(
            "subscription URLs",
            "no subscription groups",
        )];
    }
    let insecure = urls
        .iter()
        .filter(|u| {
            u.get(..7)
                .is_some_and(|scheme| scheme.eq_ignore_ascii_case("http://"))
        })
        .count();
    if insecure > 0 {
        vec![CheckItem::warn(
            "subscription URLs",
            format!(
                "{insecure} subscription group(s) use plain HTTP; refreshes fail until the URL uses HTTPS"
            ),
            Some("edit the group URL and use a public https:// address".to_string()),
        )]
    } else {
        vec![CheckItem::pass(
            "subscription URLs",
            format!("{} subscription group(s) use HTTPS", urls.len()),
        )]
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::doctor::types::CheckStatus;

    #[test]
    fn subscription_urls_warn_without_leaking_urls() {
        let items = subscription_url_items(&[
            "https://good.example/sub/token",
            "http://bad.example/sub/token",
            "",
            "HTTP://upper.example/sub/token",
        ]);
        assert_eq!(items.len(), 1);
        assert_eq!(items[0].status, CheckStatus::Warn);
        assert!(items[0].message.contains('2'));
        assert!(!items[0].message.contains("http://"));
        assert!(!items[0].message.contains("example"));
        assert!(!items[0].message.contains("token"));
    }

    #[test]
    fn subscription_urls_pass_when_all_secure() {
        let items = subscription_url_items(&["https://good.example/sub", ""]);
        assert_eq!(items.len(), 1);
        assert_eq!(items[0].status, CheckStatus::Pass);
        assert!(items[0].message.contains('1'));
    }

    #[test]
    fn subscription_urls_info_without_groups() {
        let items = subscription_url_items(&["", ""]);
        assert_eq!(items.len(), 1);
        assert_eq!(items[0].status, CheckStatus::Info);
    }
}
