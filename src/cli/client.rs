use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use serde::Serialize;
use serde::de::DeserializeOwned;

use crate::config::{self, AppConfig};
use crate::core_client::connection::{
    CoreConnection, CoreReadHalf, CoreWriteHalf, Endpoint, is_loopback_host,
};
use crate::core_client::protocol::*;

use super::args::GlobalArgs;
use super::error::CliError;
use super::output::Out;

/// The protocol handshake has a fixed overall budget independent of `--timeout`.
pub(crate) const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(2);

pub enum Reply<'a> {
    /// Wait for a frame carrying our request-id and one of these message types.
    Id {
        expect: &'a [&'a str],
        fatal_warns: &'a [&'a str],
    },
    /// Wait for a broadcast frame matching the predicate; id-warns are still
    /// checked so `connect`/`enable-tun` can fail fast.
    Broadcast {
        pred: Box<dyn Fn(&TcpMessage) -> bool + Send + 'a>,
        fatal_warns: &'a [&'a str],
    },
}

pub struct Session {
    read: CoreReadHalf,
    write: CoreWriteHalf,
    pub cfg: AppConfig,
    pub timeout: Duration,
    warnings: Vec<Warning>,
}

impl Session {
    /// Open a connection and validate the core protocol. Use `open_raw` for
    /// lifecycle commands that must work against an older core.
    pub async fn open(g: &GlobalArgs) -> Result<Self, CliError> {
        let mut session = Self::open_raw(g).await?;
        session.handshake().await?;
        Ok(session)
    }

    pub(crate) async fn open_with_handshake_timeout(
        g: &GlobalArgs,
        handshake_timeout: Duration,
    ) -> Result<Self, CliError> {
        let mut session = Self::open_raw(g).await?;
        session.handshake_with_timeout(handshake_timeout).await?;
        Ok(session)
    }

    /// Open the transport without a protocol handshake.
    pub async fn open_raw(g: &GlobalArgs) -> Result<Self, CliError> {
        let cfg = config::load_config();
        let endpoint = endpoint(g, &cfg)?;
        let conn = CoreConnection::connect_endpoint(&endpoint)
            .await
            .map_err(|e| {
                CliError::Offline(format!(
                    "cannot reach whoisthat-core at {}: {e}",
                    endpoint.describe()
                ))
            })?;
        Ok(Self::from_conn(conn, cfg, g))
    }

    /// Ask for a summary state and require the same wire protocol. The
    /// deadline is fixed and absolute: unrelated frames cannot extend it.
    pub async fn handshake(&mut self) -> Result<(), CliError> {
        self.handshake_with_timeout(HANDSHAKE_TIMEOUT).await
    }

    async fn handshake_with_timeout(&mut self, budget: Duration) -> Result<(), CliError> {
        let previous = self.timeout;
        self.timeout = budget;
        let deadline = Instant::now() + budget;
        let result = self
            .request_until(
                "get-application-state",
                &GetApplicationStateData {
                    profile_mode: "summary".to_string(),
                },
                Reply::Id {
                    expect: &["application-state"],
                    fatal_warns: &[],
                },
                Some(deadline),
            )
            .await;
        self.timeout = previous;
        let state: ApplicationState = result.map_err(|err| match err {
            CliError::Timeout(_) => CliError::Timeout(
                "core did not answer the protocol handshake; it may be busy or older than this client"
                    .into(),
            ),
            other => other,
        })?;
        if state.protocol_version != EXPECTED_CORE_PROTOCOL_VERSION {
            return Err(CliError::Core(format!(
                "running core protocol {}, this client expects {}; restart or upgrade whoisthat-core: whoisthat core restart",
                state.protocol_version, EXPECTED_CORE_PROTOCOL_VERSION
            )));
        }
        Ok(())
    }

    /// Connect, optionally spawning a local core. Spawning is only attempted
    /// for the default local endpoint: `--tcp`/`--socket` point elsewhere.
    pub async fn open_or_spawn(g: &GlobalArgs) -> Result<Self, CliError> {
        match Self::open(g).await {
            Ok(session) => Ok(session),
            Err(err) if !spawn_allowed(g) || !should_spawn(&err) => Err(err),
            Err(_) => {
                let cfg = config::load_config();
                crate::core_spawn::spawn_core(&cfg.log_level).map_err(|e| {
                    CliError::Offline(format!("failed to start whoisthat-core: {e}"))
                })?;
                for _ in 0..300 {
                    tokio::time::sleep(Duration::from_millis(100)).await;
                    match Self::open(g).await {
                        Ok(session) => return Ok(session),
                        Err(err) if should_spawn(&err) => {}
                        Err(err) => return Err(err),
                    }
                }
                Err(CliError::Offline(
                    "whoisthat-core did not become reachable within 30s".into(),
                ))
            }
        }
    }

    pub fn from_conn(conn: CoreConnection, cfg: AppConfig, g: &GlobalArgs) -> Self {
        let (read, write) = conn.into_split();
        Self {
            read,
            write,
            cfg,
            timeout: Duration::from_secs(g.timeout.unwrap_or(10)),
            warnings: Vec::new(),
        }
    }

    #[cfg(test)]
    pub fn from_connection(read: CoreReadHalf, write: CoreWriteHalf) -> Self {
        Self {
            read,
            write,
            cfg: AppConfig::default(),
            timeout: Duration::from_secs(1),
            warnings: Vec::new(),
        }
    }

    pub fn set_timeout(&mut self, secs: u64) {
        self.timeout = Duration::from_secs(secs);
    }

    pub async fn send(&mut self, msg: &str, data: &impl Serialize) -> Result<String, CliError> {
        let id = next_id();
        self.write.send_with_id(&id, msg, data).await?;
        Ok(id)
    }

    pub async fn operation(
        &mut self,
        msg: &str,
        data: &impl Serialize,
        legacy_reply: Reply<'_>,
        correlated: bool,
    ) -> Result<(), CliError> {
        if !correlated {
            let _: serde_json::Value = self.request(msg, data, legacy_reply).await?;
            return Ok(());
        }
        let id = next_id();
        self.write.send_operation(&id, msg, data).await?;
        let result: OperationResult = self
            .wait(
                &id,
                Reply::Id {
                    expect: &["operation-result"],
                    fatal_warns: &[],
                },
            )
            .await?;
        if !result.ok || result.operation != msg {
            return Err(CliError::Core(
                result
                    .error
                    .map(|error| error.content)
                    .unwrap_or_else(|| format!("{msg} failed")),
            ));
        }
        Ok(())
    }

    pub async fn request<T: DeserializeOwned>(
        &mut self,
        msg: &str,
        data: &impl Serialize,
        reply: Reply<'_>,
    ) -> Result<T, CliError> {
        self.request_until(msg, data, reply, None).await
    }

    async fn request_until<T: DeserializeOwned>(
        &mut self,
        msg: &str,
        data: &impl Serialize,
        reply: Reply<'_>,
        deadline: Option<Instant>,
    ) -> Result<T, CliError> {
        let id = self.send(msg, data).await?;
        self.wait_impl(&id, reply, None, deadline).await
    }

    pub async fn state(&mut self) -> Result<ApplicationState, CliError> {
        self.request(
            "get-application-state",
            &GetApplicationStateData::default(),
            Reply::Id {
                expect: &["application-state"],
                fatal_warns: &[],
            },
        )
        .await
    }

    /// Ask for a group/routing-only snapshot. Old cores ignore `profile_mode`
    /// and return the full state, which is a safe fallback.
    pub async fn state_summary(&mut self) -> Result<ApplicationState, CliError> {
        self.state_summary_with_deadline(None).await
    }

    pub(crate) async fn state_summary_with_deadline(
        &mut self,
        deadline: Option<Instant>,
    ) -> Result<ApplicationState, CliError> {
        self.request_until(
            "get-application-state",
            &GetApplicationStateData {
                profile_mode: "summary".to_string(),
            },
            Reply::Id {
                expect: &["application-state"],
                fatal_warns: &[],
            },
            deadline,
        )
        .await
    }

    pub async fn group_profiles(
        &mut self,
        group_id: i32,
        offset: usize,
        limit: usize,
    ) -> Result<GroupProfiles, CliError> {
        self.request(
            "get-group-profiles",
            &GetGroupProfilesData {
                group_id,
                offset,
                limit,
            },
            Reply::Id {
                expect: &["group-profiles"],
                fatal_warns: &["group-profiles-failed"],
            },
        )
        .await
    }

    /// List valid database snapshots. Old cores reject the request by timing
    /// out, so check the feature first.
    pub async fn db_backups(&mut self) -> Result<Vec<DbBackup>, CliError> {
        let state = self.state_summary().await?;
        if !has_feature(&state, "db-snapshots") {
            return Err(CliError::Core(
                "the running core does not support listing database snapshots; update whoisthat-core"
                    .into(),
            ));
        }
        let reply: DbBackups = self
            .request(
                "list-db-backups",
                &ListDbBackupsData {},
                Reply::Id {
                    expect: &["db-backups"],
                    fatal_warns: &["db-backups-failed"],
                },
            )
            .await?;
        Ok(reply.backups)
    }

    /// Restore a database snapshot. `None` keeps the legacy "newest" behavior
    /// so an older core can still be used; selecting a day requires the
    /// `db-snapshots` feature.
    pub async fn restore_db(&mut self, day: Option<&str>) -> Result<(), CliError> {
        if day.is_some() {
            let state = self.state_summary().await?;
            if !has_feature(&state, "db-snapshots") {
                return Err(CliError::Core(
                    "the running core does not support selecting a database snapshot; update whoisthat-core"
                        .into(),
                ));
            }
        }
        let data = RestoreDbData {
            day: day.unwrap_or_default().to_string(),
        };
        let _: ApplicationState = self
            .request(
                "restore-db",
                &data,
                Reply::Id {
                    expect: &["application-state"],
                    fatal_warns: &["db-restore-failed"],
                },
            )
            .await?;
        Ok(())
    }

    /// Apply a WARP profile change. Waits only for request-scoped `warp-updated`
    /// (or fatal `set-warp-failed`), ignoring the trailing state broadcast.
    pub async fn set_warp(&mut self, data: SetWarpData) -> Result<WarpState, CliError> {
        let reply: WarpUpdated = self
            .request(
                "set-warp",
                &data,
                Reply::Id {
                    expect: &["warp-updated"],
                    fatal_warns: &["set-warp-failed"],
                },
            )
            .await?;
        Ok(reply.state)
    }

    /// Restore `config.json` from the core's last known good backup and return
    /// the resulting application state. The reply is a full-state broadcast
    /// carrying the request id; `config-repair-failed` aborts immediately.
    pub async fn repair_config(&mut self) -> Result<ApplicationState, CliError> {
        self.request(
            "repair-config",
            &serde_json::json!({}),
            Reply::Id {
                expect: &["application-state"],
                fatal_warns: &["config-repair-failed"],
            },
        )
        .await
    }

    pub async fn wait<T: DeserializeOwned>(
        &mut self,
        id: &str,
        reply: Reply<'_>,
    ) -> Result<T, CliError> {
        self.wait_impl(id, reply, None, None).await
    }

    pub async fn wait_with_progress<T: DeserializeOwned>(
        &mut self,
        id: &str,
        reply: Reply<'_>,
        on_progress: &mut dyn FnMut(&SubscriptionProgress),
    ) -> Result<T, CliError> {
        self.wait_impl(id, reply, Some(on_progress), None).await
    }

    async fn wait_impl<T: DeserializeOwned>(
        &mut self,
        id: &str,
        reply: Reply<'_>,
        mut on_progress: Option<&mut dyn FnMut(&SubscriptionProgress)>,
        deadline: Option<Instant>,
    ) -> Result<T, CliError> {
        loop {
            let wait = match deadline {
                Some(deadline) => {
                    let remaining = deadline.saturating_duration_since(Instant::now());
                    if remaining.is_zero() {
                        return Err(CliError::Timeout(format!("waiting for reply to '{id}'")));
                    }
                    remaining.min(self.timeout)
                }
                None => self.timeout,
            };
            let msg = tokio::time::timeout(wait, self.read.recv())
                .await
                .map_err(|_| CliError::Timeout(format!("waiting for reply to '{id}'")))??;

            if msg.msg == "subscription-progress" {
                if msg.id.as_deref() == Some(id)
                    && let Some(callback) = on_progress.as_mut()
                    && let Ok(progress) =
                        serde_json::from_value::<SubscriptionProgress>(msg.data.clone())
                {
                    callback(&progress);
                }
                continue;
            }

            if msg.msg == "warn" {
                if msg.id.as_deref() == Some(id)
                    && let Ok(w) = serde_json::from_value::<Warning>(msg.data.clone())
                {
                    let fatal = match &reply {
                        Reply::Id { fatal_warns, .. } => fatal_warns.contains(&w.key.as_str()),
                        Reply::Broadcast { fatal_warns, .. } => {
                            fatal_warns.contains(&w.key.as_str())
                        }
                    };
                    if fatal {
                        return Err(CliError::Core(w.content));
                    }
                    self.warnings.push(w);
                }
                continue;
            }

            let matched = match &reply {
                Reply::Id { expect, .. } => {
                    msg.id.as_deref() == Some(id) && expect.contains(&msg.msg.as_str())
                }
                Reply::Broadcast { pred, .. } => pred(&msg),
            };
            if matched {
                return serde_json::from_value(msg.data).map_err(CliError::from);
            }
        }
    }

    pub fn take_warnings(&mut self) -> Vec<Warning> {
        std::mem::take(&mut self.warnings)
    }

    /// Print collected non-fatal warnings as notes.
    pub fn flush_warnings(&mut self, out: &Out) {
        for w in self.take_warnings() {
            if w.content.is_empty() {
                continue;
            }
            if w.key.is_empty() {
                out.note(&w.content);
            } else {
                out.note(format!("note: {}", w.content));
            }
        }
    }
}

pub(crate) fn has_feature(state: &ApplicationState, feature: &str) -> bool {
    state.ipc_features.iter().any(|value| value == feature)
}

fn should_spawn(err: &CliError) -> bool {
    matches!(err, CliError::Offline(_))
}

fn spawn_allowed(g: &GlobalArgs) -> bool {
    !g.no_spawn && g.tcp.is_none() && g.socket.is_none()
}

pub fn endpoint(g: &GlobalArgs, cfg: &AppConfig) -> Result<Endpoint, CliError> {
    if let Some(tcp) = &g.tcp {
        return parse_tcp(tcp);
    }
    if let Some(path) = &g.socket {
        return Ok(Endpoint::Unix(path.to_string_lossy().into_owned()));
    }
    Ok(cfg.endpoint())
}

fn parse_tcp(value: &str) -> Result<Endpoint, CliError> {
    let value = value.trim();
    let (host, port) = if let Some(rest) = value.strip_prefix('[') {
        let (host, port) = rest
            .split_once("]:")
            .ok_or_else(|| CliError::Usage(format!("invalid TCP endpoint: {value}")))?;
        (host, port)
    } else {
        value
            .rsplit_once(':')
            .ok_or_else(|| CliError::Usage(format!("invalid TCP endpoint: {value}")))?
    };
    let port: u16 = port
        .parse()
        .map_err(|_| CliError::Usage(format!("invalid TCP port in: {value}")))?;
    if !is_loopback_host(host) {
        return Err(CliError::Usage(format!(
            "--tcp requires a loopback host (127.0.0.1, ::1, or localhost); got {host:?}"
        )));
    }
    Ok(Endpoint::Tcp {
        host: host.to_string(),
        port,
    })
}

pub(crate) fn next_id() -> String {
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    let n = COUNTER.fetch_add(1, Ordering::Relaxed);
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    format!("{}-{}-{}", std::process::id(), nanos, n)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core_client::connection::CoreConnection;
    use crate::core_client::protocol::TcpMessage;
    use serde_json::json;
    use tokio::net::UnixStream;

    fn pair() -> (Session, CoreWriteHalf) {
        let (client, server) = UnixStream::pair().unwrap();
        let (read, write) = CoreConnection::from_unix(client).into_split();
        let (_, peer) = CoreConnection::from_unix(server).into_split();
        (Session::from_connection(read, write), peer)
    }

    fn pair_with_server() -> (Session, CoreReadHalf, CoreWriteHalf) {
        let (client, server) = UnixStream::pair().unwrap();
        let (read, write) = CoreConnection::from_unix(client).into_split();
        let (peer_read, peer_write) = CoreConnection::from_unix(server).into_split();
        (Session::from_connection(read, write), peer_read, peer_write)
    }

    #[tokio::test]
    async fn ignores_unrelated_frames_and_other_ids() {
        let (mut session, mut peer) = pair();
        let id = session.send("ping", &json!({})).await.unwrap();
        peer.send("status-changed", &json!({})).await.unwrap();
        peer.send_with_id("other", "ok", &json!(0)).await.unwrap();
        peer.send_with_id(&id, "ok", &json!(1)).await.unwrap();

        let value: serde_json::Value = session
            .wait(
                &id,
                Reply::Id {
                    expect: &["ok"],
                    fatal_warns: &[],
                },
            )
            .await
            .unwrap();
        assert_eq!(value, json!(1));
    }

    #[tokio::test]
    async fn fatal_warn_for_our_id_aborts_the_wait() {
        let (mut session, mut peer) = pair();
        let id = session.send("connect", &json!({})).await.unwrap();
        peer.send_with_id(
            &id,
            "warn",
            &json!({"key": "connect-failed", "content": "nope"}),
        )
        .await
        .unwrap();

        let err = session
            .wait::<serde_json::Value>(
                &id,
                Reply::Broadcast {
                    pred: Box::new(|_: &TcpMessage| false),
                    fatal_warns: &["connect-failed"],
                },
            )
            .await
            .unwrap_err();
        assert!(matches!(err, CliError::Core(msg) if msg == "nope"));
    }

    #[tokio::test]
    async fn non_fatal_warn_is_collected() {
        let (mut session, mut peer) = pair();
        let id = session.send("connect", &json!({})).await.unwrap();
        peer.send_with_id(
            &id,
            "warn",
            &json!({"key": "set-kill-switch-failed", "content": "not armed"}),
        )
        .await
        .unwrap();
        peer.send_with_id(&id, "ok", &json!(true)).await.unwrap();

        let _: serde_json::Value = session
            .wait(
                &id,
                Reply::Id {
                    expect: &["ok"],
                    fatal_warns: &["connect-failed"],
                },
            )
            .await
            .unwrap();
        let warnings = session.take_warnings();
        assert_eq!(warnings.len(), 1);
        assert_eq!(warnings[0].key, "set-kill-switch-failed");
    }

    #[tokio::test]
    async fn operations_use_terminal_results_with_legacy_fallback() {
        use tokio::io::AsyncReadExt;

        for correlated in [false, true] {
            let (client, mut server) = UnixStream::pair().unwrap();
            let (read, write) = CoreConnection::from_unix(client).into_split();
            let mut session = Session::from_connection(read, write);
            let responder = async move {
                let len = server.read_u32().await.unwrap();
                let mut message = vec![0; len as usize];
                server.read_exact(&mut message).await.unwrap();
                let request: serde_json::Value = serde_json::from_slice(&message).unwrap();
                assert_eq!(request["want_result"].as_bool(), correlated.then_some(true));
                let (_, mut peer) = CoreConnection::from_unix(server).into_split();
                peer.send("tun-status-changed", &json!({"is_enabled": true}))
                    .await
                    .unwrap();
                if correlated {
                    peer.send_with_id(
                        request["id"].as_str().unwrap(),
                        "operation-result",
                        &json!({
                            "operation": "enable-tun",
                            "ok": false,
                            "connection_status": {"connection": "connected"},
                            "tun_enabled": false,
                            "error": {"key": "enable-tun-failed", "content": "Xray reload failed"},
                        }),
                    )
                    .await
                    .unwrap();
                }
            };
            let data = json!({});
            let operation = session.operation(
                "enable-tun",
                &data,
                Reply::Broadcast {
                    pred: Box::new(|message| message.msg == "tun-status-changed"),
                    fatal_warns: &["enable-tun-failed"],
                },
                correlated,
            );
            let (result, ()) = tokio::join!(operation, responder);
            if correlated {
                assert!(
                    matches!(result, Err(CliError::Core(message)) if message == "Xray reload failed")
                );
            } else {
                result.unwrap();
            }
        }
    }

    fn state_json(features: serde_json::Value) -> serde_json::Value {
        json!({
            "groups": [],
            "connection-status": {"connection": "disconnected", "connected_at": 0},
            "ipc_features": features
        })
    }

    #[tokio::test]
    async fn state_summary_requests_profile_mode() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.state_summary();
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
                        "ipc_features": ["state-profile-summary"]
                    }),
                )
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        result.unwrap();
    }

    #[tokio::test]
    async fn handshake_accepts_expected_protocol() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.handshake();
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "protocol_version": EXPECTED_CORE_PROTOCOL_VERSION
                    }),
                )
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        result.unwrap();
    }

    #[tokio::test]
    async fn handshake_rejects_mismatched_protocol() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.handshake();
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
                        "protocol_version": EXPECTED_CORE_PROTOCOL_VERSION + 1
                    }),
                )
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        assert!(matches!(result, Err(CliError::Core(message)) if message.contains("expects")));
    }

    #[test]
    fn only_offline_errors_spawn_a_core() {
        assert!(should_spawn(&CliError::Offline("gone".into())));
        assert!(!should_spawn(&CliError::Usage("bad args".into())));
        assert!(!should_spawn(&CliError::Core("protocol".into())));
        assert!(!should_spawn(&CliError::Timeout("busy".into())));
        assert!(!should_spawn(&CliError::Io(std::io::Error::other("io"))));
        assert!(!should_spawn(&CliError::Json(
            serde_json::from_str::<serde_json::Value>("{").unwrap_err()
        )));
    }

    #[tokio::test]
    async fn group_profiles_requests_page_and_parses() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.group_profiles(3, 100, 200);
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-group-profiles");
            assert_eq!(request.data["group_id"], 3);
            assert_eq!(request.data["offset"], 100);
            assert_eq!(request.data["limit"], 200);
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "group-profiles",
                    &json!({"group_id": 3, "offset": 100, "limit": 200, "total": 201, "profiles": []}),
                )
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        let page = result.unwrap();
        assert_eq!(page.group_id, 3);
        assert_eq!(page.total, 201);
        assert!(page.profiles.is_empty());
    }

    #[tokio::test]
    async fn db_backups_requires_feature_and_parses() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.db_backups();
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &state_json(json!(["db-snapshots"])),
                )
                .await
                .unwrap();

            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "list-db-backups");
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "db-backups",
                    &json!({"backups": [{"day": "20261209", "size_bytes": 12, "modified_at": 1}]}),
                )
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        let backups = result.unwrap();
        assert_eq!(backups.len(), 1);
        assert_eq!(backups[0].day, "20261209");
    }

    #[tokio::test]
    async fn db_backups_rejects_old_core() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.db_backups();
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        let err = result.unwrap_err();
        assert!(matches!(err, CliError::Core(message) if message.contains("does not support")));
    }

    #[tokio::test]
    async fn restore_db_day_requires_feature() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.restore_db(Some("20261209"));
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        let err = result.unwrap_err();
        assert!(matches!(err, CliError::Core(message) if message.contains("does not support")));
    }

    #[tokio::test]
    async fn restore_db_newest_sends_empty_day() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.restore_db(None);
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "restore-db");
            assert_eq!(request.data, json!({}));
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        result.unwrap();
    }

    #[tokio::test]
    async fn repair_config_waits_for_state_with_id() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.repair_config();
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "repair-config");
            assert_eq!(request.data, json!({}));
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "config_status": {"state": "ok"}
                    }),
                )
                .await
                .unwrap();
        };

        let (result, ()) = tokio::join!(operation, responder);
        assert_eq!(result.unwrap().config_status.state, "ok");
    }

    #[tokio::test]
    async fn repair_config_fails_fast_on_config_repair_failed() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.repair_config();
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "repair-config");
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(
                    id,
                    "warn",
                    &json!({
                        "key": "config-repair-failed",
                        "content": "no settings backup available"
                    }),
                )
                .await
                .unwrap();
        };

        let result = tokio::time::timeout(Duration::from_millis(500), async {
            let (result, ()) = tokio::join!(operation, responder);
            result
        })
        .await
        .expect("fatal warning should abort before the session timeout");
        assert!(
            matches!(result, Err(CliError::Core(message)) if message == "no settings backup available")
        );
    }

    #[tokio::test]
    async fn handshake_times_out_despite_unrelated_frames() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let server = tokio::spawn(async move {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "get-application-state");
            loop {
                if server_write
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
                if server_write
                    .send_with_id(
                        "other-client",
                        "subscription-progress",
                        &json!({"group_id": 1, "phase": "fetching"}),
                    )
                    .await
                    .is_err()
                {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        });

        let started = Instant::now();
        let result = tokio::time::timeout(
            Duration::from_secs(1),
            session.handshake_with_timeout(Duration::from_millis(100)),
        )
        .await;
        let elapsed = started.elapsed();
        server.abort();
        let _ = server.await;
        let result = result.expect("handshake must finish within the outer guard");

        assert!(
            matches!(
                &result,
                Err(CliError::Timeout(message))
                    if message.contains("core did not answer the protocol handshake")
            ),
            "unexpected handshake result: {result:?}"
        );
        assert!(
            elapsed >= Duration::from_millis(80),
            "handshake returned too early: {elapsed:?}"
        );
        assert!(
            elapsed < Duration::from_millis(500),
            "unrelated frames extended the handshake deadline: {elapsed:?}"
        );
    }

    #[tokio::test]
    async fn handshake_silent_core_times_out() {
        let (mut session, mut server_read, _server_write) = pair_with_server();
        let server = tokio::spawn(async move {
            let _request = server_read.recv().await.unwrap();
            tokio::time::sleep(Duration::from_millis(300)).await;
        });

        let started = Instant::now();
        let result = session
            .handshake_with_timeout(Duration::from_millis(50))
            .await;
        let elapsed = started.elapsed();
        server.abort();
        let _ = server.await;

        assert!(
            matches!(
                &result,
                Err(CliError::Timeout(message))
                    if message.contains("core did not answer the protocol handshake")
            ),
            "unexpected handshake result: {result:?}"
        );
        assert!(
            elapsed >= Duration::from_millis(40),
            "handshake returned too early: {elapsed:?}"
        );
        assert!(
            elapsed < Duration::from_secs(1),
            "silent handshake did not finish near its deadline: {elapsed:?}"
        );
    }

    #[tokio::test]
    async fn handshake_protocol_mismatch_5() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.handshake_with_timeout(Duration::from_millis(500));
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
                        "protocol_version": 5
                    }),
                )
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        match result {
            Err(CliError::Core(message)) => {
                assert!(message.contains("protocol 5"), "{message}");
                assert!(message.contains("expects 6"), "{message}");
            }
            other => panic!("expected protocol mismatch error, got {other:?}"),
        }
    }

    #[tokio::test]
    async fn handshake_ignores_smaller_cli_timeout() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        session.timeout = Duration::from_millis(10);
        let operation = session.handshake_with_timeout(Duration::from_millis(200));
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let id = request.id.as_deref().unwrap();
            tokio::time::sleep(Duration::from_millis(30)).await;
            server_write
                .send_with_id(
                    id,
                    "application-state",
                    &json!({
                        "groups": [],
                        "connection-status": {"connection": "disconnected", "connected_at": 0},
                        "protocol_version": EXPECTED_CORE_PROTOCOL_VERSION
                    }),
                )
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        result.unwrap();
        assert_eq!(session.timeout, Duration::from_millis(10));
    }

    #[tokio::test]
    async fn wait_with_progress_keeps_per_frame_timeout() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        session.timeout = Duration::from_millis(100);
        let id = session
            .send("update-subscription", &json!({}))
            .await
            .unwrap();
        let progress = std::rc::Rc::new(std::cell::RefCell::new(Vec::new()));
        let progress_sink = progress.clone();
        let mut on_progress =
            move |p: &SubscriptionProgress| progress_sink.borrow_mut().push(p.phase.clone());
        let operation = session.wait_with_progress::<serde_json::Value>(
            &id,
            Reply::Id {
                expect: &["subscription-updated"],
                fatal_warns: &[],
            },
            &mut on_progress,
        );
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let request_id = request.id.as_deref().unwrap();
            for i in 0..6 {
                tokio::time::sleep(Duration::from_millis(20)).await;
                server_write
                    .send_with_id(
                        request_id,
                        "subscription-progress",
                        &json!({"group_id": 1, "profiles": i, "phase": "fetching"}),
                    )
                    .await
                    .unwrap();
            }
            server_write
                .send_with_id(request_id, "subscription-updated", &json!({}))
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        result.unwrap();
        assert_eq!(
            progress
                .borrow()
                .iter()
                .map(String::as_str)
                .collect::<Vec<_>>(),
            vec!["fetching"; 6]
        );
    }

    fn sample_warp_state(enabled: bool) -> serde_json::Value {
        json!({
            "enabled": enabled,
            "configured": true,
            "endpoint": "engage.cloudflareclient.com:2408"
        })
    }

    #[tokio::test]
    async fn set_warp_ignores_interleaved_state_and_collects_non_fatal_warns() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.set_warp(SetWarpData {
            enabled: Some(true),
            ..Default::default()
        });
        let responder = async {
            let request = server_read.recv().await.unwrap();
            assert_eq!(request.msg, "set-warp");
            assert_eq!(request.data, json!({"enabled": true}));
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
            server_write
                .send_with_id(
                    id,
                    "warn",
                    &json!({"key": "note", "content": "applies on next connect"}),
                )
                .await
                .unwrap();
            server_write
                .send_with_id(
                    id,
                    "warp-updated",
                    &json!({"state": sample_warp_state(true)}),
                )
                .await
                .unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
        };
        let (result, ()) = tokio::join!(operation, responder);
        let state = result.unwrap();
        assert!(state.enabled);
        assert!(state.configured);
        let warnings = session.take_warnings();
        assert_eq!(warnings.len(), 1);
        assert_eq!(warnings[0].key, "note");
    }

    #[tokio::test]
    async fn set_warp_fatal_warn_aborts_before_timeout_after_state_broadcast() {
        let (mut session, mut server_read, mut server_write) = pair_with_server();
        let operation = session.set_warp(SetWarpData {
            wireguard_config: "bad".into(),
            ..Default::default()
        });
        let responder = async {
            let request = server_read.recv().await.unwrap();
            let id = request.id.as_deref().unwrap();
            server_write
                .send_with_id(id, "application-state", &state_json(json!([])))
                .await
                .unwrap();
            server_write
                .send_with_id(
                    id,
                    "warn",
                    &json!({"key": "set-warp-failed", "content": "bad warp"}),
                )
                .await
                .unwrap();
        };
        let result = tokio::time::timeout(Duration::from_millis(500), async {
            let (result, ()) = tokio::join!(operation, responder);
            result
        })
        .await
        .expect("set-warp-failed must abort before the session timeout");
        assert!(matches!(result, Err(CliError::Core(m)) if m == "bad warp"));
    }

    #[test]
    fn parses_tcp_endpoints() {
        match parse_tcp("127.0.0.1:4897").unwrap() {
            Endpoint::Tcp { host, port } => {
                assert_eq!(host, "127.0.0.1");
                assert_eq!(port, 4897);
            }
            _ => panic!("expected TCP"),
        }
        match parse_tcp("[::1]:4897").unwrap() {
            Endpoint::Tcp { host, port } => {
                assert_eq!(host, "::1");
                assert_eq!(port, 4897);
            }
            _ => panic!("expected TCP"),
        }
        for good in ["127.0.0.2:4897", "localhost:4897", "LOCALHOST:4897"] {
            assert!(parse_tcp(good).is_ok(), "{good} should be accepted");
        }
        for bad in [
            "192.168.1.5:4897",
            "[2001:db8::1]:4897",
            "example.com:4897",
            "0.0.0.0:4897",
            "[::]:4897",
            ":4897",
        ] {
            assert!(parse_tcp(bad).is_err(), "{bad} should be rejected");
        }
        assert!(parse_tcp("nope").is_err());
    }
}
