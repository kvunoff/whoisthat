use std::ffi::OsString;
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Mutex, MutexGuard};

static ENV_LOCK: Mutex<()> = Mutex::new(());
static NEXT: AtomicU64 = AtomicU64::new(0);

/// Serializes tests that change `HOME`/`XDG_*` and keeps config, markers and
/// runtime sockets inside a throwaway tree.
pub(crate) struct IsolatedEnv {
    _guard: MutexGuard<'static, ()>,
    root: PathBuf,
    saved: Vec<(&'static str, Option<OsString>)>,
}

impl IsolatedEnv {
    pub(crate) fn socket_path(&self, name: &str) -> PathBuf {
        self.root.join(name)
    }
}

impl Drop for IsolatedEnv {
    fn drop(&mut self) {
        for (key, value) in self.saved.drain(..) {
            // SAFETY: all tests touching these vars hold ENV_LOCK.
            unsafe {
                match value {
                    Some(value) => std::env::set_var(key, value),
                    None => std::env::remove_var(key),
                }
            }
        }
        let _ = std::fs::remove_dir_all(&self.root);
    }
}

pub(crate) fn isolated_env(name: &str) -> IsolatedEnv {
    let guard = ENV_LOCK.lock().unwrap_or_else(|e| e.into_inner());
    let root = std::env::temp_dir().join(format!(
        "wh-{}-{}-{}",
        std::process::id(),
        name,
        NEXT.fetch_add(1, Ordering::Relaxed)
    ));
    let _ = std::fs::remove_dir_all(&root);
    std::fs::create_dir_all(root.join("config/whoisthat")).unwrap();
    std::fs::create_dir_all(root.join("data")).unwrap();
    std::fs::create_dir_all(root.join("run")).unwrap();
    // Keep effective_backend deterministic and away from /etc or systemd.
    std::fs::write(root.join("config/whoisthat/autostart-backend"), "desktop").unwrap();

    let values = [
        ("HOME", root.clone().into_os_string()),
        ("XDG_CONFIG_HOME", root.join("config").into_os_string()),
        ("XDG_DATA_HOME", root.join("data").into_os_string()),
        ("XDG_RUNTIME_DIR", root.join("run").into_os_string()),
    ];
    let mut saved = Vec::new();
    for (key, value) in values {
        let old = std::env::var_os(key);
        saved.push((key, old));
        // SAFETY: all tests touching these vars hold ENV_LOCK.
        unsafe { std::env::set_var(key, value) };
    }

    IsolatedEnv {
        _guard: guard,
        root,
        saved,
    }
}
