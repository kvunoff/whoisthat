use serde::{Deserialize, Serialize};
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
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
    #[serde(default = "default_theme")]
    pub theme: String,
    #[serde(default)]
    pub log_enabled: bool,
    #[serde(default = "default_log_level")]
    pub log_level: String,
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
            theme: default_theme(),
            log_enabled: false,
            log_level: default_log_level(),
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

pub fn config_path() -> PathBuf {
    config_dir().join("config.toml")
}

pub fn load_config() -> AppConfig {
    let path = config_path();
    let existed = path.exists();
    if existed {
        match std::fs::read_to_string(&path) {
            Ok(content) => match toml::from_str(&content) {
                Ok(config) => return config,
                Err(e) => {
                    log::warn!(
                        "Failed to parse config: {}, backing up and using defaults",
                        e
                    );
                    let bak = path.with_file_name("config.toml.bak");
                    let _ = std::fs::copy(&path, &bak);
                }
            },
            Err(e) => {
                log::warn!("Failed to read config: {}, using defaults", e);
            }
        }
    }
    let default = AppConfig::default();
    if !existed {
        save_config(&default);
    }
    default
}

/// Serialize and atomically write the config to `path`.
fn save_config_at(path: &std::path::Path, cfg: &AppConfig) -> std::io::Result<()> {
    let content = toml::to_string_pretty(cfg).map_err(std::io::Error::other)?;
    write_atomic(path, content.as_bytes())
}

pub fn save_config(cfg: &AppConfig) {
    if let Err(e) = try_save_config(cfg) {
        log::warn!("failed to save config: {e}");
    }
}

/// Like [`save_config`], but surfaces the failure so callers can tell the user.
pub fn try_save_config(cfg: &AppConfig) -> std::io::Result<()> {
    save_config_at(&config_path(), cfg)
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
}
