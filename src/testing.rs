use crate::config;
use crate::core_client::CoreClient;
use crate::ui;

pub(crate) fn build_test_list(app: &ui::App, focused_only: bool) -> Vec<(i32, i32)> {
    let mut list = Vec::new();
    let mut seen = std::collections::HashSet::new();

    let mut add_profile = |gid: i32, pid: i32| {
        if seen.insert((gid, pid)) {
            list.push((gid, pid));
        }
    };

    if focused_only {
        if app.on_group() {
            if let Some(g) = app.current_group() {
                for p in &g.profiles {
                    add_profile(g.group.id, p.id);
                }
            }
        } else if let Some(p) = app.selected_profile() {
            add_profile(p.group_id, p.id);
        }
        return list;
    }

    if let Some(p) = app.selected_profile() {
        add_profile(p.group_id, p.id);
    } else if let Some(g) = app.current_group() {
        for p in &g.profiles {
            add_profile(g.group.id, p.id);
        }
    }

    for g in &app.groups {
        for p in &g.profiles {
            add_profile(g.group.id, p.id);
        }
    }

    list
}

pub(crate) async fn run_test_batch(app: &mut ui::App, client: &CoreClient, list: &[(i32, i32)]) {
    if list.is_empty() {
        return;
    }
    for (gid, pid) in list {
        app.mark_pending(*gid, *pid);
    }
    let method = app.test_method.clone();
    let samples = app.test_config.samples_per_test;

    if list.len() == 1 {
        let (gid, pid) = list[0];
        let _ = client.test_profile(gid, pid, &method).await;
    } else {
        let first_gid = list[0].0;
        let is_single_group = list.iter().all(|(gid, _)| *gid == first_gid);
        let group_profile_count = app
            .groups
            .iter()
            .find(|g| g.group.id == first_gid)
            .map_or(0, |g| g.profiles.len());

        if is_single_group && list.len() == group_profile_count {
            let _ = client.test_group(first_gid, &method, samples).await;
        } else {
            for (gid, pid) in list {
                let _ = client.test_profile(*gid, *pid, &method).await;
            }
        }
    }
    app.msg(format!("Testing {} profiles...", list.len()));
}

pub(crate) async fn persist_and_sync_test_config(
    app: &mut ui::App,
    cfg: &mut config::AppConfig,
    client: &CoreClient,
) {
    let tc = app.test_config.clone();
    let update = tc.clone();
    match config::update_config(move |c| {
        c.test_concurrency = update.concurrency;
        c.test_timeout_seconds = update.timeout_seconds;
        c.test_samples = update.samples_per_test;
        c.test_endpoint = update.test_endpoint.clone();
        c.auto_test_on_subscribe = update.auto_test_on_subscribe;
    }) {
        Ok(updated) => *cfg = updated,
        Err(e) => app.msg(format!("Config not saved: {e}")),
    }
    if let Err(e) = client.set_test_config(&tc).await {
        app.msg(format!("Error: {e}"));
    }
}
