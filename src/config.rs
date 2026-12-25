use serde::{Deserialize, Serialize};
use std::fs;
use std::io;
use std::os::unix::fs::{MetadataExt, OpenOptionsExt, PermissionsExt};
use std::os::unix::io::AsRawFd;
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AppConfig {
    #[serde(default = "default_core_tcp_port")]
    pub core_tcp_port: u16,
    #[serde(default = "default_core_host")]
    pub core_host: String,
    #[serde(default)]
    pub autoconnect: bool,
    #[serde(default)]
    pub last_group_id: i32,
    #[serde(default)]
    pub last_profile_id: i32,
    /// Last seen whoisthat-core version (from `core_version` in application-state).
    /// This is the real daemon version (core-vX.Y.Z), NOT the TUI version.
    /// Legacy configs may hold a TUI version here (pre-split); it is
    /// overwritten on the next successful handshake.
    #[serde(default)]
    pub core_version: String,
    #[serde(default = "default_true")]
    pub show_ip: bool,
    /// Public IP lookup method: dns|stun.
    #[serde(default = "default_ip_lookup")]
    pub ip_lookup: String,
    /// Provider for the selected lookup method (e.g. cloudflare/google/opendns/twilio).
    #[serde(default = "default_ip_provider")]
    pub ip_provider: String,
    #[serde(default = "default_theme")]
    pub theme: String,
    #[serde(default)]
    pub log_enabled: bool,
    #[serde(default = "default_log_level")]
    pub log_level: String,
    /// Core log level; empty = inherit `log_level`. Env overrides apply to both.
    #[serde(default)]
    pub core_log_level: String,
    /// Terminal emulator used when the desktop launcher starts the TUI without
    /// a tty. Empty = auto-detect ($TERMINAL, then known emulators, then the
    /// system default launcher).
    #[serde(default)]
    pub terminal: String,
    #[serde(default = "default_test_method")]
    pub test_method: String,
    #[serde(default = "default_tun_name")]
    pub tun_name: String,
    #[serde(default)]
    pub kill_switch_enabled: bool,
    /// Explicit Unix domain socket path override. Empty = derive the default
    /// from XDG_RUNTIME_DIR (must match the core's AppConfig.SocketPath()).
    #[serde(default)]
    pub ipc_socket_path: String,
    /// Reach the core over legacy TCP instead of the Unix domain socket.
    /// Off by default; enable only when the core runs with tcp-enabled.
    /// The host must be loopback; remote TCP is not supported.
    #[serde(default)]
    pub use_tcp: bool,
    #[serde(default)]
    pub autoconnect_migrated: bool,
    #[serde(default = "default_test_concurrency")]
    pub test_concurrency: i32,
    #[serde(default = "default_test_timeout_seconds")]
    pub test_timeout_seconds: i32,
    #[serde(default = "default_test_samples")]
    pub test_samples: i32,
    #[serde(default = "default_test_endpoint")]
    pub test_endpoint: String,
    #[serde(default = "default_true")]
    pub auto_test_on_subscribe: bool,
    /// Check GitHub for a newer stable TUI release at startup.
    #[serde(default = "default_true")]
    pub check_updates: bool,
    /// Version the user asked not to be reminded about (without the `v`).
    #[serde(default)]
    pub skipped_version: String,
    /// Unix time of the last network check; cached so it runs at most daily.
    #[serde(default)]
    pub last_update_check: i64,
    /// Last release seen on GitHub (without the `v`), shown from cache offline.
    #[serde(default)]
    pub latest_version: String,
    /// Last visited Settings section/group and expanded sections (service fields).
    #[serde(default)]
    pub last_settings_section: String,
    #[serde(default)]
    pub last_settings_group: String,
    #[serde(default)]
    pub last_settings_expanded: Vec<String>,
    /// Tab shown on startup: profiles|routing|traffic|logs|settings|last.
    #[serde(default = "default_startup_tab")]
    pub startup_tab: String,
    /// Last active tab (service field, used when startup_tab = "last").
    #[serde(default)]
    pub last_tab: String,
    /// Traffic display units: bytes|bits.
    #[serde(default = "default_traffic_units")]
    pub traffic_units: String,
    /// Traffic chart window in seconds (TUI presets 60/120/300; CLI 30..600).
    #[serde(default = "default_traffic_window")]
    pub traffic_window: u32,
    /// Default Logs view filter/source/auto-scroll at startup.
    #[serde(default = "default_logs_level")]
    pub logs_default_level: String,
    #[serde(default = "default_logs_source")]
    pub logs_default_source: String,
    #[serde(default = "default_true")]
    pub logs_autoscroll: bool,
    /// UI symbol set: unicode|ascii.
    #[serde(default = "default_symbols")]
    pub symbols: String,
    /// Capture the mouse in the TUI (takes effect after restart).
    #[serde(default = "default_true")]
    pub mouse: bool,
}

fn default_core_tcp_port() -> u16 {
    4897
}
fn default_core_host() -> String {
    "127.0.0.1".into()
}
fn default_true() -> bool {
    true
}
fn default_ip_lookup() -> String {
    crate::net_info::DEFAULT_IP_LOOKUP.into()
}
fn default_ip_provider() -> String {
    crate::net_info::DEFAULT_IP_PROVIDER.into()
}
fn default_theme() -> String {
    "graphite-dark".into()
}
fn default_log_level() -> String {
    "warn".into()
}
fn default_test_method() -> String {
    "http-get".into()
}
fn default_tun_name() -> String {
    "whoisthattun".into()
}
fn default_test_concurrency() -> i32 {
    16
}
fn default_test_timeout_seconds() -> i32 {
    5
}
fn default_test_samples() -> i32 {
    3
}
fn default_test_endpoint() -> String {
    "https://cp.cloudflare.com/generate_204".into()
}
fn default_startup_tab() -> String {
    "profiles".into()
}
fn default_traffic_units() -> String {
    "bytes".into()
}
fn default_traffic_window() -> u32 {
    60
}
fn default_logs_level() -> String {
    "all".into()
}
fn default_logs_source() -> String {
    "core".into()
}
fn default_symbols() -> String {
    "unicode".into()
}

impl Default for AppConfig {
    fn default() -> Self {
        Self {
            core_tcp_port: default_core_tcp_port(),
            core_host: default_core_host(),
            autoconnect: false,
            last_group_id: 0,
            last_profile_id: 0,
            core_version: String::new(),
            show_ip: true,
            ip_lookup: default_ip_lookup(),
            ip_provider: default_ip_provider(),
            theme: default_theme(),
            log_enabled: false,
            log_level: default_log_level(),
            core_log_level: String::new(),
            terminal: String::new(),
            test_method: default_test_method(),
            tun_name: default_tun_name(),
            kill_switch_enabled: false,
            ipc_socket_path: String::new(),
            use_tcp: false,
            autoconnect_migrated: false,
            test_concurrency: default_test_concurrency(),
            test_timeout_seconds: default_test_timeout_seconds(),
            test_samples: default_test_samples(),
            test_endpoint: default_test_endpoint(),
            auto_test_on_subscribe: true,
            check_updates: true,
            skipped_version: String::new(),
            last_update_check: 0,
            latest_version: String::new(),
            last_settings_section: String::new(),
            last_settings_group: String::new(),
            last_settings_expanded: Vec::new(),
            startup_tab: default_startup_tab(),
            last_tab: String::new(),
            traffic_units: default_traffic_units(),
            traffic_window: default_traffic_window(),
            logs_default_level: default_logs_level(),
            logs_default_source: default_logs_source(),
            logs_autoscroll: true,
            symbols: default_symbols(),
            mouse: true,
        }
    }
}

/// XDG runtime base: the parent of the whoisthat directory. The core is spawned
/// with `XDG_RUNTIME_DIR` set to this path and appends `/whoisthat` itself.
/// Must stay in sync with Go's `utils.RuntimeBase()`.
pub(crate) fn runtime_base() -> PathBuf {
    let uid = uid();
    let canonical = PathBuf::from(format!("/run/whoisthat/{uid}"));
    // The init backend has no fallback: the boot wrapper and the client must
    // agree on one socket path or a second core would tear down the first
    // core's rules.
    if crate::lifecycle::effective_backend() == crate::lifecycle::Backend::Init {
        return canonical;
    }
    if valid_private_dir(&canonical, uid) {
        return canonical;
    }
    if let Ok(dir) = std::env::var("XDG_RUNTIME_DIR") {
        let path = PathBuf::from(&dir);
        if !dir.is_empty() && path.is_absolute() {
            return path;
        }
    }
    PathBuf::from(format!("/tmp/whoisthat-{uid}"))
}

/// WhoisThat's own runtime directory (socket, lock, token).
pub(crate) fn runtime_dir() -> PathBuf {
    runtime_base().join("whoisthat")
}

fn valid_private_dir(path: &Path, uid: u32) -> bool {
    fs::symlink_metadata(path)
        .map(|meta| {
            meta.is_dir()
                && !meta.file_type().is_symlink()
                && meta.uid() == uid
                && meta.permissions().mode() & 0o777 == 0o700
        })
        .unwrap_or(false)
}

/// Why the runtime base cannot be used, if it cannot. Only the init backend is
/// strict; the other paths are created on demand by the core.
pub(crate) fn runtime_base_error() -> Option<String> {
    let base = runtime_base();
    let uid = uid();
    let init = crate::lifecycle::effective_backend() == crate::lifecycle::Backend::Init;
    match fs::symlink_metadata(&base) {
        Ok(meta) => {
            if meta.file_type().is_symlink() {
                Some(format!(
                    "{} is a symlink; refusing to use it as XDG_RUNTIME_DIR",
                    base.display()
                ))
            } else if !meta.is_dir() {
                Some(format!("{} is not a directory", base.display()))
            } else if meta.uid() != uid {
                Some(format!(
                    "{} is owned by another user; expected the current user",
                    base.display()
                ))
            } else if meta.permissions().mode() & 0o777 != 0o700 {
                Some(format!("{} must be mode 0700", base.display()))
            } else {
                None
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            if init {
                Some(format!(
                    "runtime dir {} is missing; run: sudo /usr/lib/whoisthat/cgroup-setup $USER",
                    base.display()
                ))
            } else {
                None
            }
        }
        Err(e) => Some(format!("cannot read {}: {e}", base.display())),
    }
}

/// The default Unix domain socket path. Must stay in sync with the core's
/// AppConfig.DefaultSocketPath() in Go so the two agree without a handshake.
pub fn default_socket_path() -> String {
    runtime_dir()
        .join("core.sock")
        .to_string_lossy()
        .into_owned()
}

/// Shared secret for the opt-in TCP transport. Must stay in sync with
/// `AppConfig.IPCTokenPath()` in the Go core.
pub fn ipc_token_path() -> String {
    runtime_dir()
        .join("ipc.token")
        .to_string_lossy()
        .into_owned()
}

/// Effective user for log paths. Matches Go's `utils.RealUserUid()`: when the
/// process was started through sudo/pkexec, the log file belongs to the real
/// user, not root.
pub(crate) fn uid() -> u32 {
    crate::platform::login_uid()
}

/// Effective uid of this process. `uid()` above is the *real* user, so the two
/// differ exactly when we were started through sudo/pkexec.
pub(crate) fn effective_uid() -> u32 {
    unsafe { libc_getuid() }
}

/// Root-owned allowlist that gates cores running with network capabilities.
pub(crate) const AUTH_DIR: &str = "/etc/whoisthat/authorized.d";

/// True when the allowlist contains a safe entry for this effective uid.
pub(crate) fn authorized() -> bool {
    authorized_root_entry(Path::new(AUTH_DIR), effective_uid(), 0)
}

/// Human-readable reason the allowlist check failed, for doctor output.
pub(crate) fn authorization_problem() -> Option<String> {
    authorized_root_entry_error(Path::new(AUTH_DIR), effective_uid(), 0).err()
}

/// True when the host-wide core lock exists. The core refuses to start with
/// capabilities without it, so the TUI must re-run authorize-core when it is
/// missing (for example after a manual delete or a broken upgrade).
pub(crate) fn run_lock_present() -> bool {
    run_lock_at(Path::new("/var/lib/whoisthat/run.lock"), 0).is_ok()
}

/// Human-readable reason the host-wide lock check failed, for doctor output.
pub(crate) fn run_lock_problem() -> Option<String> {
    run_lock_at(Path::new("/var/lib/whoisthat/run.lock"), 0).err()
}

fn trusted_root_dir(dir: &Path, owner_uid: u32) -> Result<(), String> {
    let meta = fs::symlink_metadata(dir).map_err(|e| format!("{}: {e}", dir.display()))?;
    if meta.file_type().is_symlink() {
        return Err(format!("{} is a symlink", dir.display()));
    }
    if !meta.is_dir() {
        return Err(format!("{} is not a directory", dir.display()));
    }
    if meta.uid() != owner_uid {
        return Err(format!(
            "{} is owned by uid {}, expected {owner_uid}",
            dir.display(),
            meta.uid()
        ));
    }
    if meta.permissions().mode() & 0o022 != 0 {
        return Err(format!("{} is writable by group or others", dir.display()));
    }
    Ok(())
}

fn run_lock_at(path: &Path, owner_uid: u32) -> Result<(), String> {
    let dir = path
        .parent()
        .ok_or_else(|| format!("{} has no parent directory", path.display()))?;
    trusted_root_dir(dir, owner_uid)?;
    let meta = fs::symlink_metadata(path).map_err(|e| format!("{}: {e}", path.display()))?;
    if meta.file_type().is_symlink() {
        return Err(format!("{} is a symlink", path.display()));
    }
    if !meta.is_file() {
        return Err(format!("{} is not a regular file", path.display()));
    }
    if meta.uid() != owner_uid {
        return Err(format!(
            "{} is owned by uid {}, expected {owner_uid}",
            path.display(),
            meta.uid()
        ));
    }
    if meta.permissions().mode() & 0o022 != 0 {
        return Err(format!("{} is writable by group or others", path.display()));
    }
    Ok(())
}

fn authorized_entry_error(dir: &Path, name_uid: u32, owner_uid: u32) -> Result<(), String> {
    trusted_root_dir(dir, owner_uid)?;
    let path = dir.join(name_uid.to_string());
    let meta = fs::symlink_metadata(&path).map_err(|e| format!("{}: {e}", path.display()))?;
    if meta.file_type().is_symlink() {
        return Err(format!("{} is a symlink", path.display()));
    }
    if !meta.is_file() {
        return Err(format!("{} is not a regular file", path.display()));
    }
    if meta.uid() != owner_uid {
        return Err(format!(
            "{} is owned by uid {}, expected {owner_uid}",
            path.display(),
            meta.uid()
        ));
    }
    if meta.permissions().mode() & 0o022 != 0 {
        return Err(format!("{} is writable by group or others", path.display()));
    }
    Ok(())
}

#[cfg(test)]
fn authorized_entry(dir: &Path, name_uid: u32, owner_uid: u32) -> bool {
    authorized_entry_error(dir, name_uid, owner_uid).is_ok()
}

fn authorized_root_entry_error(dir: &Path, name_uid: u32, owner_uid: u32) -> Result<(), String> {
    let parent = dir
        .parent()
        .ok_or_else(|| format!("{} has no parent directory", dir.display()))?;
    trusted_root_dir(parent, owner_uid)?;
    authorized_entry_error(dir, name_uid, owner_uid)
}

fn authorized_root_entry(dir: &Path, name_uid: u32, owner_uid: u32) -> bool {
    authorized_root_entry_error(dir, name_uid, owner_uid).is_ok()
}

/// Fallback location when the XDG directory is not writable. A per-uid
/// directory keeps the file out of a shared predictable /tmp path.
pub fn fallback_log_path(name: &str) -> PathBuf {
    std::env::temp_dir()
        .join(format!("whoisthat-{}", uid()))
        .join(name)
}

/// Candidates for the core log: the normal config dir first, then the
/// read-only fallback (must match core/core/main.go).
pub fn core_log_paths() -> Vec<PathBuf> {
    let mut paths = vec![config_dir().join("core.log")];
    let fallback = fallback_log_path("core.log");
    if fallback.parent().is_some_and(owned_dir) {
        paths.push(fallback);
    }
    paths
}

pub fn tui_log_paths() -> Vec<PathBuf> {
    let mut paths = vec![data_dir().join("tui.log")];
    let fallback = fallback_log_path("tui.log");
    if fallback.parent().is_some_and(owned_dir) {
        paths.push(fallback);
    }
    paths
}

/// True when dir is missing (we will create it) or is a real directory owned
/// by this user. A predictable /tmp path pre-created by another user must not
/// receive logs or be read as ours.
pub(crate) fn owned_dir(dir: &Path) -> bool {
    match fs::symlink_metadata(dir) {
        Ok(meta) => meta.is_dir() && !meta.file_type().is_symlink() && meta.uid() == uid(),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => true,
        Err(_) => false,
    }
}

/// First existing candidate, otherwise the primary path (for a "not found"
/// message).
pub fn first_existing(paths: &[PathBuf]) -> PathBuf {
    paths
        .iter()
        .find(|p| p.exists())
        .cloned()
        .unwrap_or_else(|| paths[0].clone())
}

// Minimal getuid without pulling in the libc crate — matches Go's os.Getuid().
unsafe extern "C" {
    #[link_name = "getuid"]
    fn libc_getuid() -> u32;
}

impl AppConfig {
    /// Resolve which endpoint the TUI should use to reach the core.
    pub fn endpoint(&self) -> crate::core_client::connection::Endpoint {
        use crate::core_client::connection::Endpoint;
        if self.use_tcp {
            Endpoint::Tcp {
                host: self.core_host.clone(),
                port: self.core_tcp_port,
            }
        } else if !self.ipc_socket_path.is_empty() {
            Endpoint::Unix(self.ipc_socket_path.clone())
        } else {
            Endpoint::Unix(default_socket_path())
        }
    }
}

pub fn config_dir() -> PathBuf {
    directories::ProjectDirs::from("", "", "whoisthat")
        .map(|d| d.config_dir().to_path_buf())
        .unwrap_or_else(|| {
            let home = std::env::var("HOME").unwrap_or_else(|_| "/tmp".into());
            PathBuf::from(home).join(".config").join("whoisthat")
        })
}

pub fn data_dir() -> PathBuf {
    directories::ProjectDirs::from("", "", "whoisthat")
        .map(|d| d.data_local_dir().to_path_buf())
        .unwrap_or_else(|| {
            let home = std::env::var("HOME").unwrap_or_else(|_| "/tmp".into());
            PathBuf::from(home)
                .join(".local")
                .join("share")
                .join("whoisthat")
        })
}

/// What went wrong while loading `config.toml` without overwriting it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ConfigProblem {
    ParseError(String),
    ReadError(String),
    UnknownKeys(Vec<String>),
}

impl ConfigProblem {
    /// Parse/read errors mean the in-memory config is defaults, not the file.
    pub fn is_fatal(&self) -> bool {
        matches!(self, Self::ParseError(_) | Self::ReadError(_))
    }
}

impl std::fmt::Display for ConfigProblem {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::ParseError(e) => write!(
                f,
                "config.toml is invalid ({e}); using defaults and leaving the file untouched"
            ),
            Self::ReadError(e) => {
                write!(f, "cannot read config.toml ({e}); using defaults")
            }
            Self::UnknownKeys(keys) => {
                write!(f, "unknown config.toml keys ignored: {}", keys.join(", "))
            }
        }
    }
}

fn backup_path(path: &Path) -> PathBuf {
    path.with_file_name("config.toml.bak")
}

fn known_config_keys() -> std::collections::BTreeSet<String> {
    let text = toml::to_string_pretty(&AppConfig::default()).unwrap_or_default();
    match text.parse::<toml_edit::DocumentMut>() {
        Ok(doc) => doc
            .as_table()
            .iter()
            .map(|(key, _)| key.to_string())
            .collect(),
        Err(_) => std::collections::BTreeSet::new(),
    }
}

fn unknown_config_keys(content: &str) -> Option<Vec<String>> {
    let doc: toml_edit::DocumentMut = content.parse().ok()?;
    let known = known_config_keys();
    let unknown: Vec<String> = doc
        .as_table()
        .iter()
        .map(|(key, _)| key.to_string())
        .filter(|key| !known.contains(key))
        .collect();
    (!unknown.is_empty()).then_some(unknown)
}

fn load_config_from(path: &Path) -> (AppConfig, Option<ConfigProblem>) {
    let existed = path.exists();
    if existed {
        match std::fs::read_to_string(path) {
            Ok(content) => match toml::from_str::<AppConfig>(&content) {
                Ok(config) => {
                    let problem = unknown_config_keys(&content).map(ConfigProblem::UnknownKeys);
                    return (config, problem);
                }
                Err(e) => {
                    log::warn!(
                        "Failed to parse config: {}, using defaults (file left untouched)",
                        e
                    );
                    return (
                        AppConfig::default(),
                        Some(ConfigProblem::ParseError(e.to_string())),
                    );
                }
            },
            Err(e) => {
                log::warn!("Failed to read config: {}, using defaults", e);
                return (
                    AppConfig::default(),
                    Some(ConfigProblem::ReadError(e.to_string())),
                );
            }
        }
    }
    let default = AppConfig::default();
    (default, None)
}

fn quarantine_path(path: &Path) -> PathBuf {
    let stamp = chrono::Utc::now().format("%Y%m%d-%H%M%S");
    let mut candidate = path.with_file_name(format!("config.toml.corrupt-{stamp}"));
    let mut suffix = 1;
    while candidate.exists() {
        candidate = path.with_file_name(format!("config.toml.corrupt-{stamp}-{suffix}"));
        suffix += 1;
    }
    candidate
}

/// Move an unparseable `config.toml` aside so it is never silently overwritten
/// and later writes are no longer blocked. Returns the quarantine path.
fn quarantine_if_corrupt(path: &Path) -> io::Result<Option<PathBuf>> {
    let content = match std::fs::read_to_string(path) {
        Ok(content) => content,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(e),
    };
    if toml::from_str::<AppConfig>(&content).is_ok() {
        return Ok(None);
    }
    let aside = quarantine_path(path);
    std::fs::rename(path, &aside)?;
    Ok(Some(aside))
}

/// Quarantine an invalid `config.toml` after the user chose to continue with
/// defaults in the TUI recovery prompt.
pub fn quarantine_invalid_config() -> io::Result<Option<PathBuf>> {
    let path = config_path();
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let _lock = lock_config_dir(dir)?;
    quarantine_if_corrupt(&path)
}

pub fn config_path() -> PathBuf {
    config_dir().join("config.toml")
}

pub fn load_config() -> AppConfig {
    load_config_from(&config_path()).0
}

/// Like [`load_config`], but also reports parse/read errors and unknown keys so
/// the TUI and CLI can warn instead of silently resetting settings.
pub fn load_config_with_status() -> (AppConfig, Option<ConfigProblem>) {
    load_config_from(&config_path())
}

/// Return the last known good backup if it still parses.
pub fn load_config_backup() -> Option<AppConfig> {
    let content = std::fs::read_to_string(backup_path(&config_path())).ok()?;
    toml::from_str::<AppConfig>(&content).ok()
}

/// Restore `config.toml` from its last known good backup.
pub fn restore_config_backup() -> io::Result<AppConfig> {
    restore_backup_at(&config_path())
}

fn restore_backup_at(path: &Path) -> io::Result<AppConfig> {
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let _lock = lock_config_dir(dir)?;
    let content = std::fs::read_to_string(backup_path(path))?;
    let cfg: AppConfig =
        toml::from_str(&content).map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e))?;
    // Keep the damaged file under a .corrupt-* name before restoring.
    if let Some(aside) = quarantine_if_corrupt(path)? {
        log::warn!("damaged config kept as {}", aside.display());
    }
    write_atomic(path, content.as_bytes())?;
    Ok(cfg)
}

struct ConfigLock {
    file: std::fs::File,
}

impl Drop for ConfigLock {
    fn drop(&mut self) {
        // Closing the file also releases flock; explicit unlock is clearer.
        unsafe {
            libc::flock(self.file.as_raw_fd(), libc::LOCK_UN);
        }
    }
}

fn lock_config_dir(dir: &Path) -> io::Result<ConfigLock> {
    std::fs::create_dir_all(dir)?;
    let path = dir.join("config.toml.lock");
    let file = std::fs::OpenOptions::new()
        .read(true)
        .write(true)
        .create(true)
        .truncate(false)
        .mode(0o600)
        .open(path)?;
    loop {
        let rc = unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX) };
        if rc == 0 {
            break;
        }
        let err = io::Error::last_os_error();
        if err.kind() == io::ErrorKind::Interrupted {
            continue;
        }
        return Err(err);
    }
    Ok(ConfigLock { file })
}

/// Read-modify-write `config.toml` under an advisory lock so concurrent TUI and
/// CLI changes to different fields do not clobber each other. Refuses to write
/// over an invalid file.
pub fn update_config<F: FnOnce(&mut AppConfig)>(f: F) -> io::Result<AppConfig> {
    update_config_at(&config_path(), f)
}

fn update_config_at<F: FnOnce(&mut AppConfig)>(path: &Path, f: F) -> io::Result<AppConfig> {
    let dir = path.parent().unwrap_or_else(|| Path::new("."));
    let _lock = lock_config_dir(dir)?;
    let (mut cfg, problem) = load_config_from(path);
    if let Some(problem) = problem
        && problem.is_fatal()
    {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            problem.to_string(),
        ));
    }
    f(&mut cfg);
    save_config_at(path, &cfg)?;
    Ok(cfg)
}

/// Update known keys in an existing TOML document, keeping comments, order,
/// unknown keys and untouched values.
fn render_config_preserving(existing: &str, cfg: &AppConfig) -> io::Result<String> {
    let serialized = toml::to_string_pretty(cfg).map_err(io::Error::other)?;
    if existing.trim().is_empty() {
        return Ok(serialized);
    }
    let Ok(new_doc) = serialized.parse::<toml_edit::DocumentMut>() else {
        return Ok(serialized);
    };
    let Ok(mut doc) = existing.parse::<toml_edit::DocumentMut>() else {
        return Ok(serialized);
    };
    for (key, item) in new_doc.as_table().iter() {
        let new_item = item.clone();
        if let Some(existing_item) = doc.as_table_mut().get_mut(key) {
            if let (Some(old_value), Some(mut new_value)) =
                (existing_item.as_value(), new_item.as_value().cloned())
            {
                *new_value.decor_mut() = old_value.decor().clone();
                *existing_item = toml_edit::Item::Value(new_value);
            } else {
                *existing_item = new_item;
            }
        } else {
            doc.as_table_mut().insert(key, new_item);
        }
    }
    Ok(doc.to_string())
}

/// Serialize and atomically write the config to `path`. Before replacing a
/// valid existing file, keep it as `config.toml.bak` for recovery.
fn save_config_at(path: &std::path::Path, cfg: &AppConfig) -> std::io::Result<()> {
    let existing = std::fs::read_to_string(path).ok();
    if let Some(old) = existing.as_deref()
        && toml::from_str::<AppConfig>(old).is_ok()
        && let Err(e) = write_atomic(&backup_path(path), old.as_bytes())
    {
        log::warn!("failed to write config backup: {e}");
    }
    let content = render_config_preserving(existing.as_deref().unwrap_or(""), cfg)?;
    write_atomic(path, content.as_bytes())
}

/// Write via a temp file in the same directory and rename it into place, so a
/// crash or a full disk cannot leave a truncated config.toml behind.
fn write_atomic(path: &std::path::Path, content: &[u8]) -> std::io::Result<()> {
    use std::io::Write;
    use std::os::unix::fs::OpenOptionsExt;

    let dir = path.parent().unwrap_or_else(|| std::path::Path::new("."));
    std::fs::create_dir_all(dir)?;

    let tmp = dir.join(format!(
        ".{}.tmp.{}",
        path.file_name().unwrap_or_default().to_string_lossy(),
        std::process::id()
    ));

    let result = (|| {
        let mut file = std::fs::OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(0o600)
            .open(&tmp)?;
        file.write_all(content)?;
        file.sync_all()?;
        std::fs::rename(&tmp, path)?;
        if let Ok(dir) = std::fs::File::open(dir) {
            let _ = dir.sync_all();
        }
        Ok(())
    })();

    if result.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::MetadataExt;

    fn tmp_dir(name: &str) -> std::path::PathBuf {
        let dir =
            std::env::temp_dir().join(format!("whoisthat-config-{}-{}", std::process::id(), name));
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn authorized_entry_accepts_only_safe_allowlist_files() {
        let dir = tmp_dir("authz");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let uid = effective_uid();
        let path = dir.join(uid.to_string());

        assert!(
            !authorized_entry(&dir, uid, uid),
            "missing entry must be refused"
        );
        fs::write(&path, b"").unwrap();
        assert!(authorized_entry(&dir, uid, uid));

        fs::set_permissions(&path, fs::Permissions::from_mode(0o664)).unwrap();
        assert!(
            !authorized_entry(&dir, uid, uid),
            "group-writable entry must be refused"
        );
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
        assert!(
            !authorized_entry(&dir, uid, uid + 1),
            "wrong owner must be refused"
        );

        let _ = fs::remove_file(&path);
        std::os::unix::fs::symlink(dir.join("target"), &path).unwrap();
        assert!(!authorized_entry(&dir, uid, uid), "symlink must be refused");

        let _ = fs::remove_file(&path);
        fs::write(&path, b"").unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o775)).unwrap();
        assert!(
            !authorized_entry(&dir, uid, uid),
            "group-writable allowlist directory must be refused"
        );
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[test]
    fn authorized_root_entry_requires_safe_parent_directory() {
        let base = tmp_dir("authz-root");
        let _ = fs::remove_dir_all(&base);
        let parent = base.join("whoisthat");
        let dir = parent.join("authorized.d");
        fs::create_dir_all(&dir).unwrap();
        let uid = effective_uid();
        for d in [&base, &parent, &dir] {
            fs::set_permissions(d, fs::Permissions::from_mode(0o755)).unwrap();
        }
        let path = dir.join(uid.to_string());
        fs::write(&path, b"").unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();

        assert!(authorized_root_entry(&dir, uid, uid));

        fs::set_permissions(&parent, fs::Permissions::from_mode(0o775)).unwrap();
        assert!(
            !authorized_root_entry(&dir, uid, uid),
            "group-writable parent directory must be refused"
        );
        assert!(
            authorized_root_entry_error(&dir, uid, uid)
                .unwrap_err()
                .contains("writable")
        );
        fs::set_permissions(&parent, fs::Permissions::from_mode(0o755)).unwrap();

        let link = base.join("link");
        std::os::unix::fs::symlink(&parent, &link).unwrap();
        assert!(
            !authorized_root_entry(&link.join("authorized.d"), uid, uid),
            "symlink parent directory must be refused"
        );
        assert!(
            authorized_root_entry_error(&link.join("authorized.d"), uid, uid)
                .unwrap_err()
                .contains("symlink")
        );
    }

    #[test]
    fn run_lock_requires_safe_file_and_directory() {
        let dir = tmp_dir("run-lock");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let uid = effective_uid();

        assert!(run_lock_at(&dir.join("missing"), uid).is_err());
        let path = dir.join("run.lock");
        fs::write(&path, b"").unwrap();
        assert!(run_lock_at(&path, uid).is_ok());

        fs::set_permissions(&path, fs::Permissions::from_mode(0o664)).unwrap();
        assert!(
            run_lock_at(&path, uid).is_err(),
            "writable lock must be refused"
        );
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();

        let link = dir.join("link");
        std::os::unix::fs::symlink(&path, &link).unwrap();
        assert!(run_lock_at(&link, uid).is_err());

        fs::set_permissions(&dir, fs::Permissions::from_mode(0o775)).unwrap();
        assert!(
            run_lock_at(&path, uid).is_err(),
            "group-writable lock directory must be refused"
        );
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[test]
    fn owned_dir_rejects_symlink_and_regular_files() {
        let dir = tmp_dir("owned-dir");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        assert!(owned_dir(&dir));
        assert!(
            owned_dir(&dir.join("missing")),
            "missing dirs are created later"
        );

        let link = dir.join("link");
        std::os::unix::fs::symlink(&dir, &link).unwrap();
        assert!(!owned_dir(&link), "symlinks must be rejected");

        let file = dir.join("file");
        fs::write(&file, b"").unwrap();
        assert!(!owned_dir(&file), "regular files must be rejected");
    }

    #[test]
    fn save_config_at_reports_write_failures() {
        let dir = tmp_dir("save-error");
        let blocker = dir.join("blocker");
        std::fs::write(&blocker, b"not a directory").unwrap();

        assert!(save_config_at(&blocker.join("config.toml"), &AppConfig::default()).is_err());

        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn save_config_at_writes_the_config() {
        let dir = tmp_dir("save-ok");
        let path = dir.join("config.toml");

        save_config_at(&path, &AppConfig::default()).unwrap();
        let text = std::fs::read_to_string(&path).unwrap();
        assert!(text.contains(&format!("theme = \"{}\"", default_theme())));

        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn write_atomic_replaces_content_with_owner_only_permissions() {
        let dir = tmp_dir("atomic");
        let path = dir.join("config.toml");

        write_atomic(&path, b"version = 1\n").unwrap();
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "version = 1\n");
        assert_eq!(
            std::fs::metadata(&path).unwrap().mode() & 0o777,
            0o600,
            "config must not stay world-readable"
        );

        write_atomic(&path, b"version = 2\n").unwrap();
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "version = 2\n");

        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn write_atomic_reports_errors_and_leaves_no_temp_file() {
        let dir = tmp_dir("atomic-error");
        let blocker = dir.join("blocker");
        std::fs::write(&blocker, b"not a directory").unwrap();

        assert!(write_atomic(&blocker.join("config.toml"), b"x").is_err());
        let leftovers: Vec<_> = std::fs::read_dir(&dir)
            .unwrap()
            .filter_map(|e| e.ok())
            .map(|e| e.file_name().to_string_lossy().into_owned())
            .filter(|name| name.contains(".tmp."))
            .collect();
        assert!(
            leftovers.is_empty(),
            "temp files left behind: {leftovers:?}"
        );

        std::fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn parse_error_is_reported_without_overwriting_file_or_backup() {
        let dir = tmp_dir("parse-error");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let broken = "theme = [\n";
        fs::write(&path, broken).unwrap();
        let good = "theme = \"dracula\"\n";
        fs::write(dir.join("config.toml.bak"), good).unwrap();

        let (cfg, problem) = load_config_from(&path);
        assert_eq!(cfg.theme, default_theme());
        assert!(matches!(problem, Some(ConfigProblem::ParseError(_))));
        assert_eq!(fs::read_to_string(&path).unwrap(), broken);
        assert_eq!(
            fs::read_to_string(dir.join("config.toml.bak")).unwrap(),
            good,
            "existing good backup must not be replaced by the broken file"
        );
        assert!(update_config_at(&path, |c| c.show_ip = false).is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), broken);

        fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn unknown_keys_warn_and_survive_updates_with_comments() {
        let dir = tmp_dir("preserve");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let original = "\
# keep this comment
theme = \"dracula\" # inline comment
show_ip = false
future_key = 42
";
        fs::write(&path, original).unwrap();

        let (cfg, problem) = load_config_from(&path);
        assert_eq!(cfg.theme, "dracula");
        assert!(!cfg.show_ip);
        assert_eq!(
            problem,
            Some(ConfigProblem::UnknownKeys(vec!["future_key".into()]))
        );

        let updated = update_config_at(&path, |c| c.show_ip = true).unwrap();
        assert!(updated.show_ip);
        let text = fs::read_to_string(&path).unwrap();
        assert!(text.contains("# keep this comment"), "{text}");
        assert!(
            text.contains("theme = \"dracula\" # inline comment"),
            "{text}"
        );
        assert!(text.contains("future_key = 42"), "{text}");
        assert!(text.contains("show_ip = true"), "{text}");
        assert_eq!(
            fs::read_to_string(backup_path(&path)).unwrap(),
            original,
            "backup keeps the previous valid file"
        );

        fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn restore_backup_returns_previous_valid_config() {
        let dir = tmp_dir("restore");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        let original = "theme = \"tokyo-night\"\nshow_ip = false\n";
        fs::write(&path, original).unwrap();
        update_config_at(&path, |c| c.show_ip = true).unwrap();
        fs::write(&path, "theme = [\n").unwrap();

        let restored = restore_backup_at(&path).unwrap();
        assert_eq!(restored.theme, "tokyo-night");
        assert!(!restored.show_ip);
        assert_eq!(fs::read_to_string(&path).unwrap(), original);
        let aside: Vec<_> = fs::read_dir(&dir)
            .unwrap()
            .filter_map(|e| e.ok())
            .map(|e| e.file_name().to_string_lossy().into_owned())
            .filter(|name| name.starts_with("config.toml.corrupt-"))
            .collect();
        assert_eq!(
            aside.len(),
            1,
            "damaged config must be kept aside: {aside:?}"
        );
        assert_eq!(
            fs::read_to_string(dir.join(&aside[0])).unwrap(),
            "theme = [\n"
        );

        fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn quarantine_unblocks_future_writes_after_continue_with_defaults() {
        let dir = tmp_dir("quarantine");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        fs::write(&path, "theme = [\n").unwrap();

        let aside = quarantine_if_corrupt(&path).unwrap().expect("quarantined");
        assert!(!path.exists());
        assert_eq!(fs::read_to_string(&aside).unwrap(), "theme = [\n");

        let updated = update_config_at(&path, |c| c.show_ip = false).unwrap();
        assert!(!updated.show_ip);
        assert!(load_config_from(&path).1.is_none());

        fs::remove_dir_all(&dir).ok();
    }

    #[test]
    fn ip_lookup_settings_default_to_dns_cloudflare() {
        let parsed: AppConfig = toml::from_str("theme = \"dracula\"\n").unwrap();
        assert_eq!(parsed.ip_lookup, "dns");
        assert_eq!(parsed.ip_provider, "cloudflare");
        let text = toml::to_string_pretty(&AppConfig::default()).unwrap();
        assert!(text.contains("ip_lookup = \"dns\""), "{text}");
        assert!(text.contains("ip_provider = \"cloudflare\""), "{text}");
    }

    #[test]
    fn concurrent_updates_do_not_lose_each_others_fields() {
        let dir = tmp_dir("concurrent");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("config.toml");
        fs::write(
            &path,
            toml::to_string_pretty(&AppConfig::default()).unwrap(),
        )
        .unwrap();
        let barrier = std::sync::Arc::new(std::sync::Barrier::new(2));

        let p1 = path.clone();
        let b1 = barrier.clone();
        let t1 = std::thread::spawn(move || {
            b1.wait();
            for _ in 0..30 {
                update_config_at(&p1, |c| {
                    c.theme = "dracula".into();
                })
                .unwrap();
            }
        });
        let p2 = path.clone();
        let b2 = barrier.clone();
        let t2 = std::thread::spawn(move || {
            b2.wait();
            for _ in 0..30 {
                update_config_at(&p2, |c| {
                    c.show_ip = false;
                })
                .unwrap();
            }
        });
        t1.join().unwrap();
        t2.join().unwrap();

        let (cfg, problem) = load_config_from(&path);
        assert!(problem.is_none());
        assert_eq!(cfg.theme, "dracula");
        assert!(!cfg.show_ip);

        fs::remove_dir_all(&dir).ok();
    }
}
