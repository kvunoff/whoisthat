use crate::settings::registry::SettingsId;

#[derive(Debug, Clone, Copy, PartialEq)]
pub enum ActiveTab {
    Profiles,
    Routing,
    Traffic,
    Logs,
    Settings,
}

impl ActiveTab {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Profiles => "profiles",
            Self::Routing => "routing",
            Self::Traffic => "traffic",
            Self::Logs => "logs",
            Self::Settings => "settings",
        }
    }

    pub fn parse(value: &str) -> Option<Self> {
        match value {
            "profiles" => Some(Self::Profiles),
            "routing" => Some(Self::Routing),
            "traffic" => Some(Self::Traffic),
            "logs" => Some(Self::Logs),
            "settings" => Some(Self::Settings),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Focus {
    LeftPanel,
    RightPanel,
    Popup,
}

#[derive(Debug, Clone, PartialEq)]
pub enum Popup {
    Import {
        input: String,
        cursor: usize,
    },
    ConfirmDelete {
        gid: i32,
        pid: i32,
        name: String,
    },
    ConfirmDeleteGroup {
        gid: i32,
        name: String,
    },
    ConfirmClearLogs {
        source: crate::ui::logs::LogSource,
    },
    AddGroup {
        url: String,
        cursor: usize,
    },
    EditSubscription {
        name: String,
        url: String,
        group_id: i32,
        cursor: usize,
        field: usize,
        auto_update: bool,
        interval_hours: String,
        provider_interval_secs: i64,
    },
    EditSetting {
        id: SettingsId,
        input: String,
        cursor: usize,
    },
    EditProfileName {
        input: String,
        cursor: usize,
        group_id: i32,
        profile_id: i32,
    },
    Help,
    TabSwitcher {
        cursor: usize,
    },
    /// A newer stable release is available; `Enter` copies the update command.
    Update {
        info: crate::update_check::UpdateInfo,
    },
    /// Offered when the core could not read the settings file or the encrypted
    /// database. Enter restores from the last known good copy, Esc postpones.
    Recovery {
        config: bool,
        db: bool,
        day: String,
    },
    /// Offered when the client `config.toml` could not be parsed. Enter
    /// restores the last known good backup when available; Esc keeps defaults.
    ConfigRecovery {
        can_restore: bool,
        problem: String,
    },
    /// Full description/default/caution for the selected setting.
    SettingInfo {
        id: SettingsId,
        scroll: usize,
    },
    /// Path entry for importing a WARP WireGuard config (wgcf/wg-quick).
    WarpImport {
        input: String,
        cursor: usize,
    },
    /// Destructive action: delete saved WARP profile and disable WARP.
    ConfirmClearWarp,
    /// Destructive action: rotate the device HWID.
    ConfirmResetHwid,
    /// Choose an autostart backend (off + detected backends).
    AutostartPicker {
        cursor: usize,
    },
    /// Destructive action: force-remove kill-switch rules without inspection.
    ConfirmForceKillSwitch,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ItemMoveAction {
    ReorderProfiles {
        group_id: i32,
        profile_ids: Vec<i32>,
        profile_name: String,
        moved_up: bool,
    },
    ReorderGroups {
        group_ids: Vec<i32>,
        group_name: String,
        moved_up: bool,
    },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TreeNode {
    Group(usize),
    Profile(usize, usize),
}
