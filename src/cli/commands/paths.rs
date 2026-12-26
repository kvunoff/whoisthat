use std::fs;
use std::path::{Path, PathBuf};

use serde::Serialize;

use crate::config;
use crate::doctor::checks::pinned_xray_version;

use super::super::args::GlobalArgs;
use super::super::error::CliError;
use super::super::output::Out;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
enum Kind {
    Directory,
    File,
    Socket,
    Pattern,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
enum Owner {
    Client,
    Core,
    Shared,
    System,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
enum Group {
    Roots,
    Client,
    Core,
    Database,
    Runtime,
    Logs,
    RuntimeAssets,
    Autostart,
    System,
}

const GROUPS: [Group; 9] = [
    Group::Roots,
    Group::Client,
    Group::Core,
    Group::Database,
    Group::Runtime,
    Group::Logs,
    Group::RuntimeAssets,
    Group::Autostart,
    Group::System,
];

impl Group {
    fn label(self) -> &'static str {
        match self {
            Group::Roots => "Roots",
            Group::Client => "Client configuration & state",
            Group::Core => "Core daemon configuration",
            Group::Database => "Encrypted database, snapshots & recovery",
            Group::Runtime => "Runtime IPC & locks",
            Group::Logs => "Logs",
            Group::RuntimeAssets => "Xray runtime & geo assets",
            Group::Autostart => "Autostart, desktop & shell integration",
            Group::System => "System integration",
        }
    }
}

#[derive(Debug, Serialize)]
struct PathEntry {
    id: &'static str,
    group: Group,
    kind: Kind,
    owner: Owner,
    path: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    exists: Option<bool>,
    description: &'static str,
}

impl PathEntry {
    fn status(&self) -> String {
        let kind = match self.kind {
            Kind::Directory => "directory",
            Kind::File => "file",
            Kind::Socket => "socket",
            Kind::Pattern => "pattern",
        };
        match self.exists {
            Some(true) => format!("{kind}, exists"),
            Some(false) => format!("{kind}, missing"),
            None if self.kind == Kind::Pattern => kind.to_string(),
            None => format!("{kind}, unknown"),
        }
    }
}

#[derive(Debug, Serialize)]
struct PathReport {
    paths: Vec<PathEntry>,
}

fn push(
    paths: &mut Vec<PathEntry>,
    id: &'static str,
    group: Group,
    kind: Kind,
    owner: Owner,
    path: impl AsRef<Path>,
    description: &'static str,
) {
    let path_ref = path.as_ref();
    let exists = match kind {
        Kind::Pattern => None,
        _ => match fs::symlink_metadata(path_ref) {
            Ok(_) => Some(true),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Some(false),
            Err(_) => None,
        },
    };
    paths.push(PathEntry {
        id,
        group,
        kind,
        owner,
        path: path_ref.to_string_lossy().into_owned(),
        exists,
        description,
    });
}

fn core_socket_path(config_dir: &Path, default: &Path) -> PathBuf {
    let Ok(raw) = fs::read_to_string(config_dir.join("config.json")) else {
        return default.to_path_buf();
    };
    let Ok(value) = serde_json::from_str::<serde_json::Value>(&raw) else {
        return default.to_path_buf();
    };
    match value
        .get("ipc-socket-path")
        .and_then(|v| v.as_str())
        .map(str::trim)
    {
        Some(path) if !path.is_empty() => PathBuf::from(path),
        _ => default.to_path_buf(),
    }
}

fn collect_paths() -> PathReport {
    let config_dir = config::config_dir();
    let data_dir = config::data_dir();
    let runtime_base = config::runtime_base();
    let runtime_dir = config::runtime_dir();
    let uid = config::uid();
    let tmp_dir = std::env::temp_dir();
    let fallback_dir = tmp_dir.join(format!("whoisthat-{uid}"));
    let fallback_runtime_dir = fallback_dir.join("whoisthat");
    let canonical_runtime_dir = PathBuf::from(format!("/run/whoisthat/{uid}/whoisthat"));
    let home = std::env::var("HOME")
        .map(PathBuf::from)
        .unwrap_or_else(|_| PathBuf::from("/tmp"));
    let xdg_config_home = config_dir
        .parent()
        .map(Path::to_path_buf)
        .unwrap_or_else(|| home.join(".config"));
    let xdg_data_home = data_dir
        .parent()
        .map(Path::to_path_buf)
        .unwrap_or_else(|| home.join(".local/share"));

    let db_dir = data_dir.join("db");
    let groups_dir = db_dir.join("groups");
    let group_dir = groups_dir.join("<group_id>");
    let backups_dir = data_dir.join("backups");
    let xray_ver = format!("v{}", pinned_xray_version());
    let xray_dir = data_dir.join("runtimes").join("xray").join(&xray_ver);
    let geo_dir = config_dir.join("geo");
    let core_socket = core_socket_path(&config_dir, &runtime_dir.join("core.sock"));

    let mut paths = Vec::new();

    // Roots and resolution helpers.
    push(
        &mut paths,
        "config_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &config_dir,
        "Configuration root ($XDG_CONFIG_HOME/whoisthat or ~/.config/whoisthat): settings, master key, geo assets, core log.",
    );
    push(
        &mut paths,
        "data_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &data_dir,
        "Data root ($XDG_DATA_HOME/whoisthat or ~/.local/share/whoisthat): encrypted database, snapshots, Xray runtime, TUI log.",
    );
    push(
        &mut paths,
        "runtime_base",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &runtime_base,
        "Runtime base: canonical /run/whoisthat/<uid> when private (0700), else $XDG_RUNTIME_DIR, else $TMPDIR/whoisthat-<uid>.",
    );
    push(
        &mut paths,
        "runtime_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &runtime_dir,
        "Active runtime directory (runtime base + /whoisthat): IPC socket, token, locks and transient state.",
    );
    push(
        &mut paths,
        "canonical_runtime_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &canonical_runtime_dir,
        "Canonical runtime directory preferred when it exists with mode 0700; required by the init backend.",
    );
    push(
        &mut paths,
        "temp_fallback_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &fallback_dir,
        "Per-user temp fallback ($TMPDIR/whoisthat-<uid>) for logs and runtime state when XDG directories are not writable.",
    );
    push(
        &mut paths,
        "runtime_fallback_dir",
        Group::Roots,
        Kind::Directory,
        Owner::Shared,
        &fallback_runtime_dir,
        "Last-resort runtime directory when neither the canonical nor the XDG runtime directory is usable.",
    );

    // Client configuration and session state.
    push(
        &mut paths,
        "config_toml",
        Group::Client,
        Kind::File,
        Owner::Client,
        config::config_path(),
        "TUI and CLI settings; comments, unknown keys and key order are preserved on updates.",
    );
    push(
        &mut paths,
        "config_toml_bak",
        Group::Client,
        Kind::File,
        Owner::Client,
        config_dir.join("config.toml.bak"),
        "Last known good config.toml, written before a valid configuration is replaced.",
    );
    push(
        &mut paths,
        "config_toml_lock",
        Group::Client,
        Kind::File,
        Owner::Client,
        config_dir.join("config.toml.lock"),
        "Advisory lock serializing concurrent config.toml updates.",
    );
    push(
        &mut paths,
        "config_toml_corrupt",
        Group::Client,
        Kind::Pattern,
        Owner::Client,
        config_dir.join("config.toml.corrupt-<timestamp>"),
        "Damaged config.toml kept aside (original permissions) when continuing with defaults or restoring .bak.",
    );
    push(
        &mut paths,
        "autostart_backend",
        Group::Client,
        Kind::File,
        Owner::Client,
        config_dir.join("autostart-backend"),
        "Selected autostart backend: systemd, init or desktop.",
    );
    push(
        &mut paths,
        "autostart_marker",
        Group::Client,
        Kind::File,
        Owner::Client,
        config_dir.join("autostart"),
        "Init-backend autostart marker (present while autostart is enabled).",
    );
    push(
        &mut paths,
        "lifecycle_markers",
        Group::Client,
        Kind::Pattern,
        Owner::Client,
        config_dir.join("core-<start|stop|restart|run>"),
        "Session-scoped init-wrapper lifecycle markers: core-start, core-stop, core-restart and core-run.",
    );
    push(
        &mut paths,
        "core_pid",
        Group::Client,
        Kind::File,
        Owner::Client,
        config_dir.join("core.pid"),
        "PID of the core started by the init wrapper; used for TERM/KILL fallback.",
    );

    // Core daemon configuration.
    push(
        &mut paths,
        "config_json",
        Group::Core,
        Kind::File,
        Owner::Core,
        config_dir.join("config.json"),
        "Daemon settings: proxy ports, tun-name/MTU, kill-switch intent, autoconnect, split-tunnel, tests and anti-DPI.",
    );
    push(
        &mut paths,
        "config_json_bak",
        Group::Core,
        Kind::File,
        Owner::Core,
        config_dir.join("config.json.bak"),
        "Last known good config.json, refreshed on each successful load.",
    );
    push(
        &mut paths,
        "config_json_bak_prev",
        Group::Core,
        Kind::File,
        Owner::Core,
        config_dir.join("config.json.bak.prev"),
        "Previous generation of config.json.bak kept for recovery.",
    );
    push(
        &mut paths,
        "config_json_corrupt",
        Group::Core,
        Kind::Pattern,
        Owner::Core,
        config_dir.join("config.json.corrupt-<timestamp>"),
        "Damaged config.json saved aside before the core overwrites it.",
    );

    // Encrypted database, snapshots and recovery artifacts.
    push(
        &mut paths,
        "db_key",
        Group::Database,
        Kind::File,
        Owner::Core,
        config_dir.join("db.key"),
        "32-byte AES-256-GCM master key; back it up with the database and never share it.",
    );
    push(
        &mut paths,
        "db_key_stale",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        config_dir.join("db.key.stale-<timestamp>"),
        "Quarantined key that failed to decrypt the database before the valid key was restored.",
    );
    push(
        &mut paths,
        "db_legacy_key",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        db_dir.join(".key"),
        "Legacy key co-located with the database; migrated to db.key and removed on startup.",
    );
    push(
        &mut paths,
        "db_dir",
        Group::Database,
        Kind::Directory,
        Owner::Core,
        &db_dir,
        "Encrypted profile, group, routing and WARP database.",
    );
    push(
        &mut paths,
        "db_config",
        Group::Database,
        Kind::File,
        Owner::Core,
        db_dir.join("config.json"),
        "Encrypted database index: last group id and group order.",
    );
    push(
        &mut paths,
        "db_routing",
        Group::Database,
        Kind::File,
        Owner::Core,
        db_dir.join("routing.json"),
        "Encrypted global manual routing rules shared by inheriting groups.",
    );
    push(
        &mut paths,
        "db_warp",
        Group::Database,
        Kind::File,
        Owner::Core,
        db_dir.join("warp.json"),
        "Optional encrypted Cloudflare WARP record (saved intent + WireGuard profile); strict AES-GCM, no plaintext fallback.",
    );
    push(
        &mut paths,
        "db_groups_dir",
        Group::Database,
        Kind::Directory,
        Owner::Core,
        &groups_dir,
        "Per-group directories containing configurations and profile files.",
    );
    push(
        &mut paths,
        "db_group_dir",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        &group_dir,
        "One subscription or manual profile group.",
    );
    push(
        &mut paths,
        "db_group_config",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir.join("group_config.json"),
        "Encrypted group metadata: subscription state, name, profile order and routing selection.",
    );
    push(
        &mut paths,
        "db_profile",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir.join("<profile_id>.json"),
        "Encrypted profile metadata: name, protocol, host/address, URI and test results.",
    );
    push(
        &mut paths,
        "db_profile_xray",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir.join("xray").join("<profile_id>.json"),
        "Encrypted provider Xray configuration for managed JSON-subscription profiles.",
    );
    push(
        &mut paths,
        "db_group_routing",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir.join("routing").join("manual.json"),
        "Encrypted custom manual routing rules for a group.",
    );
    push(
        &mut paths,
        "db_routing_profile",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir
            .join("routing")
            .join("profiles")
            .join("<routing_profile_id>.json"),
        "Encrypted Happ routing profile (rules, DNS and selectors).",
    );
    push(
        &mut paths,
        "db_group_geo",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        group_dir
            .join("routing")
            .join("geo")
            .join("<routing_profile_id>")
            .join("<version>"),
        "Plaintext provider geo assets for one routing profile: geoip.dat, geosite.dat and optional geoip-global.dat/geosite-global.dat links or copies.",
    );
    push(
        &mut paths,
        "db_group_staging",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        groups_dir.join(".new-<group_id>-<pid>-<nano>"),
        "Transient group swap staging; siblings .old-*, .del-* and .geo-staging-* are cleaned up on startup.",
    );
    push(
        &mut paths,
        "db_restore_staging",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        data_dir.join("db.restore-<pid>-<nano>"),
        "Interrupted snapshot-restore staging; reconciled on the next core start.",
    );
    push(
        &mut paths,
        "db_broken_dir",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        data_dir.join("db.broken-<timestamp>"),
        "Previous database kept aside after an import/restore or during interrupted-restore recovery.",
    );
    push(
        &mut paths,
        "db_orphan_dir",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        data_dir.join("db.orphan-<timestamp>"),
        "Quarantined incomplete restore or old database copy; safe to inspect before removal.",
    );
    push(
        &mut paths,
        "backups_dir",
        Group::Database,
        Kind::Directory,
        Owner::Core,
        &backups_dir,
        "Daily database snapshots (the last three are kept).",
    );
    push(
        &mut paths,
        "backup_snapshot",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        backups_dir.join("db-YYYYMMDD"),
        "One encrypted database snapshot (hardlink copy; includes warp.json when present).",
    );
    push(
        &mut paths,
        "backup_tmp",
        Group::Database,
        Kind::Pattern,
        Owner::Core,
        backups_dir.join("db-YYYYMMDD.tmp"),
        "In-progress snapshot staging directory; ignored and cleaned after a crash.",
    );

    // Runtime IPC and locks.
    push(
        &mut paths,
        "core_socket",
        Group::Runtime,
        Kind::Socket,
        Owner::Shared,
        &core_socket,
        "Unix Domain Socket IPC endpoint; config.json ipc-socket-path overrides the default runtime-dir path (client-side overrides live in config.toml).",
    );
    push(
        &mut paths,
        "core_lock",
        Group::Runtime,
        Kind::File,
        Owner::Core,
        runtime_dir.join("core.lock"),
        "Per-user flock file enforcing a single core instance per user session.",
    );
    push(
        &mut paths,
        "ipc_token",
        Group::Runtime,
        Kind::File,
        Owner::Core,
        runtime_dir.join("ipc.token"),
        "64-hex shared secret for the opt-in loopback TCP IPC transport.",
    );
    push(
        &mut paths,
        "runner_socket",
        Group::Runtime,
        Kind::Socket,
        Owner::Shared,
        runtime_dir.join("runner.sock"),
        "Per-user split-tunnel runner socket on non-systemd hosts (used by whoisthat run).",
    );
    push(
        &mut paths,
        "rp_filter_state",
        Group::Runtime,
        Kind::File,
        Owner::Core,
        runtime_dir.join("rp_filter.state"),
        "Saved rp_filter state used by TUN teardown and uninstall cleanup.",
    );

    // Logs.
    push(
        &mut paths,
        "core_log",
        Group::Logs,
        Kind::File,
        Owner::Core,
        config_dir.join("core.log"),
        "Primary daemon log (lumberjack, 20 MB, up to two rotated backups).",
    );
    push(
        &mut paths,
        "core_log_rotated",
        Group::Logs,
        Kind::Pattern,
        Owner::Core,
        config_dir.join("core-YYYY-MM-DDTHH-MM-SS.mmm.log"),
        "Rotated daemon log backup; up to two files are kept next to core.log.",
    );
    push(
        &mut paths,
        "core_log_fallback",
        Group::Logs,
        Kind::File,
        Owner::Core,
        fallback_dir.join("core.log"),
        "Daemon log fallback when the config directory is not writable.",
    );
    push(
        &mut paths,
        "core_log_fallback_rotated",
        Group::Logs,
        Kind::Pattern,
        Owner::Core,
        fallback_dir.join("core-YYYY-MM-DDTHH-MM-SS.mmm.log"),
        "Rotated fallback daemon log backup.",
    );
    push(
        &mut paths,
        "core_crash_log",
        Group::Logs,
        Kind::File,
        Owner::Core,
        data_dir.join("core-crash.log"),
        "Unhandled Go panic and fatal runtime output; rotated at core startup above 1 MB.",
    );
    push(
        &mut paths,
        "core_crash_log_backup",
        Group::Logs,
        Kind::File,
        Owner::Core,
        data_dir.join("core-crash.log.1"),
        "Previous core-crash.log after startup rotation.",
    );
    push(
        &mut paths,
        "tui_log",
        Group::Logs,
        Kind::File,
        Owner::Client,
        data_dir.join("tui.log"),
        "TUI/client log (rotated on write at 10 MiB, one .1 backup).",
    );
    push(
        &mut paths,
        "tui_log_backup",
        Group::Logs,
        Kind::File,
        Owner::Client,
        data_dir.join("tui.log.1"),
        "Previous tui.log; removed at startup when older than one week.",
    );
    push(
        &mut paths,
        "tui_log_fallback",
        Group::Logs,
        Kind::File,
        Owner::Client,
        fallback_dir.join("tui.log"),
        "TUI log fallback when the data directory is not writable.",
    );
    push(
        &mut paths,
        "tui_log_fallback_backup",
        Group::Logs,
        Kind::File,
        Owner::Client,
        fallback_dir.join("tui.log.1"),
        "Previous fallback TUI log.",
    );

    // Xray runtime and geo assets.
    push(
        &mut paths,
        "xray_runtimes_dir",
        Group::RuntimeAssets,
        Kind::Directory,
        Owner::Core,
        data_dir.join("runtimes").join("xray"),
        "Managed Xray runtime versions; current and one previous version are kept.",
    );
    push(
        &mut paths,
        "xray_runtime_dir",
        Group::RuntimeAssets,
        Kind::Directory,
        Owner::Core,
        &xray_dir,
        "Pinned Xray runtime directory for the current release.",
    );
    push(
        &mut paths,
        "xray_binary",
        Group::RuntimeAssets,
        Kind::File,
        Owner::Core,
        xray_dir.join("xray"),
        "Managed Xray binary; verified against xray.sha256 before execution.",
    );
    push(
        &mut paths,
        "xray_digest",
        Group::RuntimeAssets,
        Kind::File,
        Owner::Core,
        xray_dir.join("xray.sha256"),
        "SHA-256 digest of the managed Xray binary.",
    );
    push(
        &mut paths,
        "geo_dir",
        Group::RuntimeAssets,
        Kind::Directory,
        Owner::Core,
        &geo_dir,
        "Global geo databases used by Xray routing rules.",
    );
    push(
        &mut paths,
        "geoip",
        Group::RuntimeAssets,
        Kind::File,
        Owner::Core,
        geo_dir.join("geoip.dat"),
        "Global geoip database (~10 MiB minimum).",
    );
    push(
        &mut paths,
        "geosite",
        Group::RuntimeAssets,
        Kind::File,
        Owner::Core,
        geo_dir.join("geosite.dat"),
        "Global geosite/domain database (~1 MiB minimum).",
    );
    push(
        &mut paths,
        "geo_tags",
        Group::RuntimeAssets,
        Kind::File,
        Owner::Core,
        geo_dir.join(".geo-tags"),
        "Pinned geo tag sidecar used to refresh stale assets.",
    );

    // Autostart and desktop integration.
    push(
        &mut paths,
        "systemd_user_unit",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        xdg_config_home
            .join("systemd")
            .join("user")
            .join("whoisthat-core.service"),
        "Generated systemd user unit for the core daemon (systemd autostart).",
    );
    push(
        &mut paths,
        "desktop_autostart",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        xdg_config_home
            .join("autostart")
            .join("whoisthat-core.desktop"),
        "XDG desktop autostart entry for the core daemon.",
    );
    push(
        &mut paths,
        "desktop_launcher",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        home.join(".local/share/applications/whoisthat.desktop"),
        "Desktop launcher entry for the TUI (written by whoisthat link register).",
    );
    push(
        &mut paths,
        "desktop_url_handler",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        home.join(".local/share/applications/whoisthat-url.desktop"),
        "Hidden x-scheme-handler/wit deep-link handler.",
    );
    push(
        &mut paths,
        "desktop_icon",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        home.join(".local/share/icons/hicolor/scalable/apps/whoisthat.svg"),
        "Desktop integration icon installed for the current user.",
    );
    push(
        &mut paths,
        "completion_bash",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        xdg_data_home.join("bash-completion/completions/whoisthat"),
        "User bash completion script written when no system completion is installed.",
    );
    push(
        &mut paths,
        "completion_zsh",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        home.join(".zfunc/_whoisthat"),
        "User zsh completion script; add ~/.zfunc to fpath to load it.",
    );
    push(
        &mut paths,
        "completion_fish",
        Group::Autostart,
        Kind::File,
        Owner::Client,
        xdg_config_home.join("fish/completions/whoisthat.fish"),
        "User fish completion script written when no system completion is installed.",
    );

    // System-wide/root-owned integration paths.
    push(
        &mut paths,
        "authorized_dir",
        Group::System,
        Kind::Directory,
        Owner::System,
        config::AUTH_DIR,
        "Root-owned allowlist directory for cores with network capabilities.",
    );
    push(
        &mut paths,
        "authorized_entry",
        Group::System,
        Kind::File,
        Owner::System,
        format!("{}/{uid}", config::AUTH_DIR),
        "Allowlist entry permitting this uid to run whoisthat-core with CAP_NET_ADMIN and CAP_NET_RAW.",
    );
    push(
        &mut paths,
        "init_user_marker",
        Group::System,
        Kind::File,
        Owner::System,
        format!("/etc/whoisthat/init-user-{uid}"),
        "Init-service marker for the user configured by install-init on non-systemd hosts.",
    );
    push(
        &mut paths,
        "run_lock",
        Group::System,
        Kind::File,
        Owner::System,
        "/var/lib/whoisthat/run.lock",
        "Host-wide flock keeping exactly one capped core across all users.",
    );
    push(
        &mut paths,
        "split_cgroup",
        Group::System,
        Kind::Directory,
        Owner::System,
        format!("/sys/fs/cgroup/whoisthat-{uid}"),
        "Native cgroup v2 directory for split tunneling on non-systemd hosts; root-created by cgroup-setup and chowned to your uid/gid.",
    );

    PathReport { paths }
}

fn render_human(report: &PathReport) -> String {
    let mut text = String::from("WhoisThat files and directories\n");
    for group in GROUPS {
        text.push('\n');
        text.push_str(group.label());
        text.push('\n');
        for entry in report.paths.iter().filter(|e| e.group == group) {
            text.push_str(&format!(
                "  {}  [{}]  {}\n",
                entry.path,
                entry.status(),
                entry.description
            ));
        }
    }
    text
}

pub async fn run(g: &GlobalArgs) -> Result<(), CliError> {
    let report = collect_paths();
    let out = Out::new(g);
    if g.json {
        out.json(&report);
    } else {
        print!("{}", render_human(&report));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use std::collections::HashSet;

    use super::*;

    #[test]
    fn catalog_is_well_formed() {
        let report = collect_paths();
        let mut ids = HashSet::new();
        for entry in &report.paths {
            assert!(ids.insert(entry.id), "duplicate path id {}", entry.id);
            assert!(
                !entry.description.is_empty(),
                "{} has no description",
                entry.id
            );
            // A user-configured ipc-socket-path may be relative and is shown
            // verbatim because the core uses it verbatim.
            if !matches!(entry.id, "core_socket") {
                assert!(
                    Path::new(&entry.path).is_absolute(),
                    "{} path is not absolute: {}",
                    entry.id,
                    entry.path
                );
            }
            if entry.kind == Kind::Pattern {
                assert!(entry.exists.is_none());
            }
        }
        for group in GROUPS {
            assert!(
                report.paths.iter().any(|entry| entry.group == group),
                "{group:?} has no entries"
            );
        }
        for id in [
            "config_dir",
            "data_dir",
            "runtime_dir",
            "config_toml",
            "config_json",
            "core_pid",
            "db_key",
            "db_warp",
            "backups_dir",
            "core_socket",
            "core_log",
            "tui_log",
            "xray_binary",
            "geoip",
            "systemd_user_unit",
            "completion_bash",
            "authorized_entry",
            "run_lock",
        ] {
            assert!(ids.contains(id), "missing path entry {id}");
        }

        let xray = report
            .paths
            .iter()
            .find(|entry| entry.id == "xray_binary")
            .expect("xray_binary entry");
        let version = format!("v{}", pinned_xray_version());
        assert!(
            xray.path.contains(&version) && xray.path.ends_with("/xray"),
            "xray path {} must contain {version} and end with /xray",
            xray.path
        );
    }

    #[test]
    fn json_shape_omits_exists_for_patterns() {
        let report = collect_paths();
        let value = serde_json::to_value(&report).expect("serialize paths");
        let paths = value["paths"].as_array().expect("paths array");
        assert_eq!(paths.len(), report.paths.len());
        for entry in paths {
            assert!(entry.get("id").is_some());
            assert!(entry.get("group").is_some());
            assert!(entry.get("kind").is_some());
            assert!(entry.get("owner").is_some());
            assert!(entry.get("path").is_some());
            assert!(entry.get("description").is_some());
            if entry["kind"] == "pattern" {
                assert!(
                    entry.get("exists").is_none(),
                    "pattern {} must not have exists",
                    entry["id"]
                );
            }
        }
    }

    #[test]
    fn core_socket_honors_config_json_override() {
        let dir = std::env::temp_dir().join(format!("whoisthat-paths-test-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).expect("temp dir");
        let default = dir.join("core.sock");
        assert_eq!(core_socket_path(&dir, &default), default);

        fs::write(
            dir.join("config.json"),
            r#"{"ipc-socket-path":"/tmp/custom-whoisthat.sock"}"#,
        )
        .expect("write config");
        assert_eq!(
            core_socket_path(&dir, &default),
            PathBuf::from("/tmp/custom-whoisthat.sock")
        );

        fs::write(dir.join("config.json"), "{not json").expect("write bad config");
        assert_eq!(core_socket_path(&dir, &default), default);

        fs::write(
            dir.join("config.json"),
            r#"{"ipc-socket-path":"relative.sock"}"#,
        )
        .expect("write relative config");
        assert_eq!(
            core_socket_path(&dir, &default),
            PathBuf::from("relative.sock")
        );
        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn human_output_orders_groups() {
        let report = collect_paths();
        let text = render_human(&report);
        let mut last = 0;
        for group in GROUPS {
            let at = text
                .find(group.label())
                .unwrap_or_else(|| panic!("missing group heading {}", group.label()));
            assert!(at >= last, "group {} out of order", group.label());
            last = at;
        }
        assert!(text.contains("config.toml"));
    }
}
