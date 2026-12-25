use std::collections::{HashSet, VecDeque};

use ratatui::Frame;
use ratatui::layout::{Constraint, Layout, Rect};
use ratatui::style::{Modifier, Style};
use ratatui::symbols::Marker;
use ratatui::text::{Line, Span};
use ratatui::widgets::{Axis, Block, BorderType, Borders, Chart, Dataset, GraphType, Paragraph};

use crate::core_client::protocol::TrafficSample;
use crate::ui::app::format_bytes;
use crate::ui::theme::*;

const DEFAULT_HISTORY_LEN: usize = 60;
const MIN_WINDOW_SECS: usize = 30;
const MAX_WINDOW_SECS: usize = 600;
/// Tick period for synthetic/fallback timestamps when the wall clock is behind.
const SYNTHETIC_STEP_MS: i64 = 1000;

static WINDOW_SECS: std::sync::atomic::AtomicUsize =
    std::sync::atomic::AtomicUsize::new(DEFAULT_HISTORY_LEN);

pub fn set_window_secs(secs: usize) {
    WINDOW_SECS.store(
        secs.clamp(MIN_WINDOW_SECS, MAX_WINDOW_SECS),
        std::sync::atomic::Ordering::Relaxed,
    );
}

pub fn window_secs() -> usize {
    WINDOW_SECS.load(std::sync::atomic::Ordering::Relaxed)
}

#[derive(Debug, Clone, Copy)]
pub struct TrafficPoint {
    /// Core sample time (ms). The chart is positioned by time, not by frame
    /// count, so a dropped broadcast shows as a gap instead of stretching the
    /// whole configured window (default 60 seconds).
    pub timestamp_ms: i64,
    pub proxy_down: f64,
    pub proxy_up: f64,
    pub direct_down: f64,
    pub direct_up: f64,
    /// Placeholder points that fill the empty window before real samples.
    synthetic: bool,
}

fn now_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

fn zero_point(timestamp_ms: i64) -> TrafficPoint {
    TrafficPoint {
        timestamp_ms,
        proxy_down: 0.0,
        proxy_up: 0.0,
        direct_down: 0.0,
        direct_up: 0.0,
        synthetic: true,
    }
}

pub type ChartPoints = Vec<(f64, f64)>;

#[derive(Debug, Clone)]
pub struct TrafficHistory {
    pub history: VecDeque<TrafficPoint>,
    /// Core-owned cumulative totals for the current session. Clients never
    /// accumulate deltas: a dropped frame cannot drift them.
    pub total_proxy_down: i64,
    pub total_proxy_up: i64,
    pub total_direct_down: i64,
    pub total_direct_up: i64,
    pub peak_down: f64,
    pub peak_up: f64,
    pub max_history: usize,
    /// Resets the view when the core starts a new connection generation.
    pub session_id: String,
    /// Timestamp of the last accepted real core sample. Stale and duplicate
    /// snapshots (for example an older application-state) are ignored so the
    /// chart never moves left.
    last_sample_ms: Option<i64>,
    /// Retired session ids: a delayed frame or state snapshot from one of
    /// these must never reset the current session.
    past_sessions: HashSet<String>,
}

impl Default for TrafficHistory {
    fn default() -> Self {
        Self::new()
    }
}

impl TrafficHistory {
    pub fn new() -> Self {
        let len = window_secs();
        let mut history = VecDeque::with_capacity(len);
        let now = now_ms();
        for i in 0..len {
            history.push_back(zero_point(now - (len as i64 - 1 - i as i64) * 1000));
        }
        Self {
            history,
            total_proxy_down: 0,
            total_proxy_up: 0,
            total_direct_down: 0,
            total_direct_up: 0,
            peak_down: 0.0,
            peak_up: 0.0,
            max_history: len,
            session_id: String::new(),
            last_sample_ms: None,
            past_sessions: HashSet::new(),
        }
    }

    /// Grow/shrink the visible history window, keeping the newest points.
    pub fn resize_window(&mut self, secs: usize) {
        let target = secs.clamp(MIN_WINDOW_SECS, MAX_WINDOW_SECS);
        if target == self.max_history {
            return;
        }
        if target < self.max_history {
            while self.history.len() > target {
                self.history.pop_front();
            }
        } else {
            let oldest = self
                .history
                .front()
                .map(|p| p.timestamp_ms)
                .unwrap_or_else(now_ms);
            for i in 1..=(target.saturating_sub(self.history.len())) {
                let ts = oldest.saturating_sub(i as i64 * 1000);
                self.history.push_front(zero_point(ts));
            }
        }
        self.max_history = target;
    }

    /// Apply a live `traffic-sample`. Rates feed the chart; cumulative totals
    /// are read directly from the snapshot, so a dropped broadcast cannot drift
    /// them. Returns false for a stale or duplicate sample that was ignored.
    pub fn push(&mut self, stats: &TrafficSample) -> bool {
        self.push_stats(stats, false)
    }

    /// Apply the `traffic` snapshot embedded in `application-state`. A state
    /// frame can be built before a newer live sample is broadcast, so an older
    /// snapshot (including one from a previous session) must not rewind the
    /// chart.
    pub fn push_snapshot(&mut self, stats: &TrafficSample) -> bool {
        self.push_stats(stats, true)
    }

    fn push_stats(&mut self, stats: &TrafficSample, snapshot: bool) -> bool {
        let mut timestamp_ms = if stats.timestamp_ms > 0 {
            stats.timestamp_ms
        } else {
            now_ms()
        };
        let session_changed = !stats.session_id.is_empty() && stats.session_id != self.session_id;

        if session_changed && self.past_sessions.contains(&stats.session_id) {
            return false;
        }
        if snapshot {
            if stats.timestamp_ms <= 0 {
                // Old core without sample timestamps: a state snapshot only
                // seeds an empty history; live frames own the chart afterwards.
                if self.last_sample_ms.is_some() {
                    return false;
                }
            } else if let Some(last) = self.last_sample_ms
                && (timestamp_ms <= last
                    || self
                        .history
                        .back()
                        .is_some_and(|p| !p.synthetic && p.timestamp_ms >= timestamp_ms))
            {
                return false;
            }
        } else if stats.timestamp_ms > 0 {
            if !session_changed && self.last_sample_ms.is_some_and(|last| timestamp_ms <= last) {
                return false;
            }
        } else if !session_changed && let Some(last) = self.last_sample_ms {
            timestamp_ms = timestamp_ms.max(last + SYNTHETIC_STEP_MS);
        }
        if session_changed {
            self.reset(&stats.session_id, timestamp_ms);
        }

        let down = stats.proxy_rate_down.max(0) as f64;
        let up = stats.proxy_rate_up.max(0) as f64;
        // Both freedom outbounds and kernel-level bypass count as direct.
        let dir_down = (stats.direct_rate_down + stats.bypass_rate_down).max(0) as f64;
        let dir_up = (stats.direct_rate_up + stats.bypass_rate_up).max(0) as f64;

        self.peak_down = self.peak_down.max(down);
        self.peak_up = self.peak_up.max(up);

        self.total_proxy_down = stats.proxy_down.max(0);
        self.total_proxy_up = stats.proxy_up.max(0);
        self.total_direct_down = (stats.direct_down + stats.bypass_down).max(0);
        self.total_direct_up = (stats.direct_up + stats.bypass_up).max(0);

        let accepted = self.push_point(TrafficPoint {
            timestamp_ms,
            proxy_down: down,
            proxy_up: up,
            direct_down: dir_down,
            direct_up: dir_up,
            synthetic: false,
        });
        if accepted {
            self.last_sample_ms = Some(timestamp_ms);
        }
        accepted
    }

    fn push_point(&mut self, point: TrafficPoint) -> bool {
        // Placeholder zeros only fill the empty past window; drop any at or
        // after a real sample so the queue stays strictly chronological.
        while self
            .history
            .back()
            .is_some_and(|p| p.synthetic && p.timestamp_ms >= point.timestamp_ms)
        {
            self.history.pop_back();
        }
        if self
            .history
            .back()
            .is_some_and(|p| p.timestamp_ms >= point.timestamp_ms)
        {
            return false;
        }
        self.history.push_back(point);
        // The queue is chronological, so trimming from the front drops only
        // samples outside the configured window.
        let window_ms = self.max_history as i64 * 1000;
        let newest = self.history.back().map(|p| p.timestamp_ms).unwrap_or(0);
        while self
            .history
            .front()
            .is_some_and(|p| newest - p.timestamp_ms > window_ms)
        {
            self.history.pop_front();
        }
        while self.history.len() > self.max_history {
            self.history.pop_front();
        }
        true
    }

    fn reset(&mut self, session_id: &str, end_ms: i64) {
        if !self.session_id.is_empty() && self.session_id != session_id {
            self.past_sessions.insert(self.session_id.clone());
        }
        self.history.clear();
        for i in 0..self.max_history {
            self.history.push_back(zero_point(
                end_ms - (self.max_history as i64 - 1 - i as i64) * 1000,
            ));
        }
        self.total_proxy_down = 0;
        self.total_proxy_up = 0;
        self.total_direct_down = 0;
        self.total_direct_up = 0;
        self.peak_down = 0.0;
        self.peak_up = 0.0;
        self.session_id = session_id.to_string();
        self.last_sample_ms = None;
    }

    pub fn push_zero(&mut self) {
        let now = now_ms();
        let timestamp_ms = self
            .history
            .back()
            .map(|p| now.max(p.timestamp_ms + SYNTHETIC_STEP_MS))
            .unwrap_or(now);
        self.push_point(zero_point(timestamp_ms));
    }

    pub fn chart_points(&self) -> (ChartPoints, ChartPoints) {
        let newest = self
            .history
            .iter()
            .map(|p| p.timestamp_ms)
            .max()
            .unwrap_or(0);
        let mut down = Vec::with_capacity(self.history.len());
        let mut up = Vec::with_capacity(self.history.len());
        let max_x = self.max_history.saturating_sub(1) as f64;
        for p in &self.history {
            // Right edge = now, left edge = configured window seconds ago.
            let age_s = ((newest - p.timestamp_ms).max(0) as f64) / 1000.0;
            let x = (max_x - age_s).max(0.0);
            down.push((x, p.proxy_down));
            up.push((x, p.proxy_up));
        }
        (down, up)
    }

    pub fn max_y_bound(&self) -> f64 {
        let max_val = self
            .history
            .iter()
            .map(|p| p.proxy_down.max(p.proxy_up))
            .fold(0.0f64, f64::max);

        (max_val * 1.15).max(10.0 * 1024.0)
    }
}

pub fn render_traffic_tab(
    f: &mut Frame,
    area: Rect,
    history: &TrafficHistory,
    is_connected: bool,
    connected_profile: Option<&str>,
    is_tun: bool,
    tun_name: &str,
) {
    let show_footer = area.height >= 18;
    let is_compact = area.width < 85;

    let cards_h = if is_compact {
        if area.height < 18 { 3 } else { 5 }
    } else {
        4
    };

    let chunks = if show_footer {
        Layout::vertical([
            Constraint::Length(cards_h),
            Constraint::Min(6),
            Constraint::Length(3),
        ])
        .split(area)
    } else {
        Layout::vertical([Constraint::Length(cards_h), Constraint::Min(6)]).split(area)
    };

    render_stat_cards(
        f,
        chunks[0],
        history,
        is_connected,
        connected_profile,
        is_compact,
    );
    render_traffic_chart(f, chunks[1], history);
    if show_footer && chunks.len() > 2 {
        render_footer(f, chunks[2], history, is_tun, tun_name);
    }
}

fn render_stat_cards(
    f: &mut Frame,
    area: Rect,
    history: &TrafficHistory,
    is_connected: bool,
    connected_profile: Option<&str>,
    is_compact: bool,
) {
    let current = history.history.back();
    let cur_down = current.map(|c| c.proxy_down as i64).unwrap_or(0);
    let cur_up = current.map(|c| c.proxy_up as i64).unwrap_or(0);

    if is_compact {
        let block = Block::default()
            .borders(Borders::ALL)
            .border_type(BorderType::Rounded)
            .border_style(Style::default().fg(border()))
            .title(" Traffic Stats ")
            .style(s_bg());

        let inner = block.inner(area);
        f.render_widget(block, area);

        let (status_icon, status_style) = if is_connected {
            ("●", s_success())
        } else {
            ("○", s_disconnected())
        };

        if inner.height <= 1 {
            let line = Line::from(vec![
                Span::styled(
                    "▼ ",
                    Style::default()
                        .fg(traffic_down())
                        .add_modifier(Modifier::BOLD),
                ),
                Span::styled(
                    format!("{}/s ", format_bytes(cur_down)),
                    Style::default().fg(traffic_down()),
                ),
                Span::styled(
                    "▲ ",
                    Style::default()
                        .fg(traffic_up())
                        .add_modifier(Modifier::BOLD),
                ),
                Span::styled(
                    format!("{}/s ", format_bytes(cur_up)),
                    Style::default().fg(traffic_up()),
                ),
                Span::styled(format!("│ {} ", status_icon), status_style),
                Span::styled(
                    format!(
                        "↓{} ↑{}",
                        format_bytes(history.total_proxy_down),
                        format_bytes(history.total_proxy_up)
                    ),
                    s_dim(),
                ),
            ]);
            f.render_widget(Paragraph::new(line), inner);
            return;
        }

        let rows = Layout::vertical([
            Constraint::Length(1),
            Constraint::Length(1),
            Constraint::Length(1),
        ])
        .split(inner);

        let r0 = Line::from(vec![
            Span::styled(
                "▼ RX: ",
                Style::default()
                    .fg(traffic_down())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("{}/s ", format_bytes(cur_down)),
                Style::default()
                    .fg(traffic_down())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("(Peak: {}/s)", format_bytes(history.peak_down as i64)),
                s_dim(),
            ),
        ]);
        let r1 = Line::from(vec![
            Span::styled(
                "▲ TX: ",
                Style::default()
                    .fg(traffic_up())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("{}/s ", format_bytes(cur_up)),
                Style::default()
                    .fg(traffic_up())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("(Peak: {}/s)", format_bytes(history.peak_up as i64)),
                s_dim(),
            ),
        ]);
        let r2 = Line::from(vec![
            Span::styled(format!("{} ", status_icon), status_style),
            Span::styled("Total: ", s_dim()),
            Span::styled(
                format!(
                    "↓{} ↑{}",
                    format_bytes(history.total_proxy_down),
                    format_bytes(history.total_proxy_up)
                ),
                s_text(),
            ),
        ]);
        if !rows.is_empty() {
            f.render_widget(Paragraph::new(r0), rows[0]);
        }
        if rows.len() > 1 {
            f.render_widget(Paragraph::new(r1), rows[1]);
        }
        if rows.len() > 2 {
            f.render_widget(Paragraph::new(r2), rows[2]);
        }
        return;
    }

    let cards = Layout::horizontal([
        Constraint::Percentage(33),
        Constraint::Percentage(33),
        Constraint::Percentage(34),
    ])
    .split(area);

    let down_block = Block::default()
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border()))
        .title(" Download (RX) ")
        .style(s_bg());
    let down_text = vec![
        Line::from(vec![
            Span::styled(
                "▼ ",
                Style::default()
                    .fg(traffic_down())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("{}/s", format_bytes(cur_down)),
                Style::default()
                    .fg(traffic_down())
                    .add_modifier(Modifier::BOLD),
            ),
        ]),
        Line::from(vec![
            Span::styled("Peak: ", s_dim()),
            Span::styled(
                format!("{}/s", format_bytes(history.peak_down as i64)),
                s_text(),
            ),
        ]),
    ];
    f.render_widget(Paragraph::new(down_text).block(down_block), cards[0]);

    let up_block = Block::default()
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border()))
        .title(" Upload (TX) ")
        .style(s_bg());
    let up_text = vec![
        Line::from(vec![
            Span::styled(
                "▲ ",
                Style::default()
                    .fg(traffic_up())
                    .add_modifier(Modifier::BOLD),
            ),
            Span::styled(
                format!("{}/s", format_bytes(cur_up)),
                Style::default()
                    .fg(traffic_up())
                    .add_modifier(Modifier::BOLD),
            ),
        ]),
        Line::from(vec![
            Span::styled("Peak: ", s_dim()),
            Span::styled(
                format!("{}/s", format_bytes(history.peak_up as i64)),
                s_text(),
            ),
        ]),
    ];
    f.render_widget(Paragraph::new(up_text).block(up_block), cards[1]);

    let total_block = Block::default()
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border()))
        .title(" Session Totals ")
        .style(s_bg());

    let (status_icon, status_style, profile_label) = if is_connected {
        ("●", s_success(), connected_profile.unwrap_or("Connected"))
    } else {
        ("○", s_disconnected(), "Disconnected")
    };

    let total_text = vec![
        Line::from(vec![
            Span::styled("↓ Total: ", s_dim()),
            Span::styled(format_bytes(history.total_proxy_down), s_text()),
            Span::styled("  ↑ Total: ", s_dim()),
            Span::styled(format_bytes(history.total_proxy_up), s_text()),
        ]),
        Line::from(vec![
            Span::styled(format!("{} ", status_icon), status_style),
            Span::styled(profile_label, s_text()),
        ]),
    ];
    f.render_widget(Paragraph::new(total_text).block(total_block), cards[2]);
}

fn render_traffic_chart(f: &mut Frame, area: Rect, history: &TrafficHistory) {
    let (down_data, up_data) = history.chart_points();
    let max_y = history.max_y_bound();

    let y_labels = vec![
        Span::styled("0", s_dim()),
        Span::styled(format!("{}/s", format_bytes((max_y * 0.5) as i64)), s_dim()),
        Span::styled(format!("{}/s", format_bytes(max_y as i64)), s_dim()),
    ];

    let window = history.max_history.max(1);
    let x_labels = vec![
        Span::styled(format!("-{}s", window), s_dim()),
        Span::styled(format!("-{}s", window / 2), s_dim()),
        Span::styled("now", s_dim()),
    ];

    let datasets = vec![
        Dataset::default()
            .name("Download (Proxy)")
            .marker(Marker::Braille)
            .graph_type(GraphType::Line)
            .style(Style::default().fg(traffic_down()))
            .data(&down_data),
        Dataset::default()
            .name("Upload (Proxy)")
            .marker(Marker::Braille)
            .graph_type(GraphType::Line)
            .style(Style::default().fg(traffic_up()))
            .data(&up_data),
    ];

    let chart = Chart::new(datasets)
        .block(
            Block::default()
                .title(format!(" Traffic History ({}s) ", window))
                .borders(Borders::ALL)
                .border_type(BorderType::Rounded)
                .border_style(Style::default().fg(border()))
                .style(s_bg()),
        )
        .x_axis(
            Axis::default()
                .title(Span::styled("Time", s_dim()))
                .style(Style::default().fg(border()))
                .bounds([0.0, (window - 1) as f64])
                .labels(x_labels),
        )
        .y_axis(
            Axis::default()
                .title(Span::styled("Rate", s_dim()))
                .style(Style::default().fg(border()))
                .bounds([0.0, max_y])
                .labels(y_labels),
        );

    f.render_widget(chart, area);
}

fn render_footer(
    f: &mut Frame,
    area: Rect,
    history: &TrafficHistory,
    is_tun: bool,
    tun_name: &str,
) {
    let block = Block::default()
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border()))
        .style(s_bg());

    let current = history.history.back();
    let dir_down = current.map(|c| c.direct_down as i64).unwrap_or(0);
    let dir_up = current.map(|c| c.direct_up as i64).unwrap_or(0);

    let (tun_badge, tun_style) = if is_tun {
        (format!("TUN: active ({})", tun_name), s_success())
    } else {
        ("TUN: disabled".to_string(), s_dim())
    };

    let line = Line::from(vec![
        Span::styled(" Direct Bypass: ", s_dim()),
        Span::styled(format!("↓{}/s ", format_bytes(dir_down)), s_text()),
        Span::styled(format!("↑{}/s", format_bytes(dir_up)), s_text()),
        Span::styled("  │  Total Direct: ", s_faint()),
        Span::styled(
            format!("↓{} ", format_bytes(history.total_direct_down)),
            s_dim(),
        ),
        Span::styled(
            format!("↑{}", format_bytes(history.total_direct_up)),
            s_dim(),
        ),
        Span::styled("  │  ", s_faint()),
        Span::styled(tun_badge, tun_style),
    ]);

    f.render_widget(Paragraph::new(line).block(block), area);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_traffic_history_initialization() {
        let th = TrafficHistory::new();
        assert_eq!(th.history.len(), DEFAULT_HISTORY_LEN);
        assert_eq!(th.total_proxy_down, 0);
        assert_eq!(th.total_proxy_up, 0);
        assert_eq!(th.peak_down, 0.0);
        assert_eq!(th.peak_up, 0.0);
        assert_eq!(th.session_id, "");

        let (down, up) = th.chart_points();
        assert_eq!(down.len(), DEFAULT_HISTORY_LEN);
        assert_eq!(up.len(), DEFAULT_HISTORY_LEN);
        assert_eq!(down[0].1, 0.0);
    }

    fn sample(session: &str, proxy_down: i64, proxy_up: i64) -> TrafficSample {
        TrafficSample {
            session_id: session.to_string(),
            proxy_down,
            proxy_up,
            proxy_rate_down: proxy_down,
            proxy_rate_up: proxy_up,
            ..TrafficSample::default()
        }
    }

    #[test]
    fn test_traffic_history_push() {
        let mut th = TrafficHistory::new();
        th.push(&sample("1-1000", 1024 * 1024, 512 * 1024));

        assert_eq!(th.history.len(), DEFAULT_HISTORY_LEN);
        assert_eq!(th.total_proxy_down, 1024 * 1024);
        assert_eq!(th.total_proxy_up, 512 * 1024);
        assert_eq!(th.total_direct_down, 0);
        assert_eq!(th.total_direct_up, 0);
        assert_eq!(th.peak_down, (1024 * 1024) as f64);
        assert_eq!(th.peak_up, (512 * 1024) as f64);

        let (down, up) = th.chart_points();
        assert_eq!(down.last().unwrap().1, (1024 * 1024) as f64);
        assert_eq!(up.last().unwrap().1, (512 * 1024) as f64);
    }

    #[test]
    fn test_traffic_history_totals_come_from_snapshot() {
        let mut th = TrafficHistory::new();
        th.push(&sample("1-1000", 1000, 500));
        // A later snapshot carries the session total, not a delta: totals must
        // not grow by summing frames.
        th.push(&TrafficSample {
            session_id: "1-1000".to_string(),
            proxy_down: 4000,
            proxy_up: 900,
            proxy_rate_down: 3000,
            proxy_rate_up: 400,
            ..TrafficSample::default()
        });
        assert_eq!(th.total_proxy_down, 4000);
        assert_eq!(th.total_proxy_up, 900);
    }

    #[test]
    fn test_traffic_history_resets_on_new_session() {
        let mut th = TrafficHistory::new();
        th.push(&sample("1-1000", 1000, 500));
        th.push(&sample("2-2000", 10, 5));
        assert_eq!(th.session_id, "2-2000");
        assert_eq!(th.total_proxy_down, 10);
        assert_eq!(th.peak_down, 10.0);
        assert_eq!(th.history.len(), DEFAULT_HISTORY_LEN);
    }

    #[test]
    fn test_resize_window_keeps_newest_points() {
        let mut th = TrafficHistory::new();
        let base = th.max_history;
        th.push(&sample("1-1000", 1234, 567));
        th.resize_window(base + 60);
        assert_eq!(th.max_history, base + 60);
        assert_eq!(th.history.len(), base + 60);
        assert_eq!(th.history.back().unwrap().proxy_down, 1234.0);

        th.resize_window(30);
        assert_eq!(th.max_history, 30);
        assert_eq!(th.history.len(), 30);
        assert_eq!(th.history.back().unwrap().proxy_down, 1234.0);
    }

    #[test]
    fn test_max_y_bound() {
        let mut th = TrafficHistory::new();
        assert_eq!(th.max_y_bound(), 10.0 * 1024.0);

        th.push(&sample("1-1000", 100 * 1024, 0));
        assert!((th.max_y_bound() - 115.0 * 1024.0).abs() < 0.01);
    }

    #[test]
    fn test_chart_is_positioned_by_time() {
        let mut th = TrafficHistory::new();
        th.session_id = "1-1000".to_string();
        th.history.clear();
        for (ts, rate) in [(100_000, 100), (105_000, 200)] {
            th.push(&TrafficSample {
                session_id: "1-1000".to_string(),
                timestamp_ms: ts,
                proxy_rate_down: rate,
                proxy_down: rate,
                ..TrafficSample::default()
            });
        }
        // The initial zero points are outside this synthetic window.
        assert_eq!(th.history.len(), 2);
        let (down, _) = th.chart_points();
        let gap = down.last().unwrap().0 - down[down.len() - 2].0;
        assert!(
            (gap - 5.0).abs() < 0.01,
            "5-second gap must be 5 chart units, got {gap}"
        );
    }

    fn sample_at(session: &str, timestamp_ms: i64, proxy_down: i64) -> TrafficSample {
        TrafficSample {
            session_id: session.to_string(),
            timestamp_ms,
            proxy_down,
            proxy_rate_down: proxy_down,
            ..TrafficSample::default()
        }
    }

    fn assert_x_non_decreasing(down: &ChartPoints) {
        assert!(
            down.windows(2).all(|w| w[0].0 <= w[1].0),
            "chart went left: {down:?}"
        );
    }

    #[test]
    fn test_stale_and_duplicate_snapshots_are_ignored() {
        let mut th = TrafficHistory::new();
        th.session_id = "1-1000".to_string();
        th.history.clear();
        assert!(th.push(&sample_at("1-1000", 100_000, 100)));
        assert!(th.push(&sample_at("1-1000", 102_000, 200)));
        // An application-state snapshot built before the latest live frame.
        assert!(!th.push_snapshot(&sample_at("1-1000", 101_000, 999)));
        assert!(!th.push_snapshot(&sample_at("1-1000", 102_000, 999)));
        assert!(!th.push(&sample_at("1-1000", 101_500, 999)));
        assert_eq!(th.history.len(), 2);
        assert_eq!(th.total_proxy_down, 200);

        let (down, _) = th.chart_points();
        assert_x_non_decreasing(&down);
        assert_eq!(down.last().unwrap().1, 200.0);
    }

    #[test]
    fn test_stale_cross_session_snapshot_does_not_reset_chart() {
        let mut th = TrafficHistory::new();
        th.session_id = "2-2000".to_string();
        th.history.clear();
        assert!(th.push(&sample_at("2-2000", 100_000, 200)));
        // application-state captured the previous session before this frame.
        assert!(!th.push_snapshot(&sample_at("1-1000", 99_000, 500)));
        assert_eq!(th.session_id, "2-2000");
        assert_eq!(th.total_proxy_down, 200);

        let (down, _) = th.chart_points();
        assert_x_non_decreasing(&down);
        // A genuinely newer state snapshot is still accepted.
        assert!(th.push_snapshot(&sample_at("2-2000", 101_000, 300)));
        assert_eq!(th.total_proxy_down, 300);
    }

    #[test]
    fn test_old_core_snapshots_without_timestamps_are_ignored_once_started() {
        let mut th = TrafficHistory::new();
        assert!(th.push_snapshot(&sample("1-1000", 1000, 500)));
        assert!(!th.push_snapshot(&sample("1-1000", 9999, 9999)));
        assert_eq!(th.total_proxy_down, 1000);

        assert!(th.push(&sample("1-1000", 2000, 600)));
        assert_eq!(th.total_proxy_down, 2000);
        let (down, _) = th.chart_points();
        assert_x_non_decreasing(&down);
    }

    #[test]
    fn test_push_zero_advances_when_wall_clock_is_behind() {
        let mut th = TrafficHistory::new();
        th.history.clear();
        let future = now_ms() + 1_000_000;
        th.history.push_back(zero_point(future));
        th.push_zero();
        assert_eq!(th.history.len(), 2);
        assert_eq!(
            th.history.back().unwrap().timestamp_ms,
            future + SYNTHETIC_STEP_MS
        );
    }

    #[test]
    fn test_retired_session_snapshot_is_rejected_even_if_newer() {
        let mut th = TrafficHistory::new();
        th.session_id = "1-1000".to_string();
        th.history.clear();
        assert!(th.push(&sample_at("1-1000", 200_000, 100)));
        // A live frame from a new session is accepted even with an older wall
        // clock; the old session becomes retired.
        assert!(th.push(&sample_at("2-190000", 190_000, 200)));
        assert_eq!(th.session_id, "2-190000");
        // A late old-session snapshot with a newer timestamp must not reset.
        assert!(!th.push_snapshot(&sample_at("1-1000", 210_000, 999)));
        assert!(!th.push(&sample_at("1-1000", 220_000, 999)));
        assert_eq!(th.session_id, "2-190000");
        assert_eq!(th.total_proxy_down, 200);
    }

    #[test]
    fn test_final_snapshot_after_push_zero_is_accepted() {
        let mut th = TrafficHistory::new();
        th.session_id = "1-1000".to_string();
        th.history.clear();
        let base = now_ms();
        assert!(th.push(&sample_at("1-1000", base - 5_000, 100)));
        th.push_zero();
        assert!(th.history.back().unwrap().synthetic);
        // The final application-state snapshot arrives after a disconnect tick.
        assert!(th.push_snapshot(&sample_at("1-1000", base - 4_000, 300)));
        assert_eq!(th.total_proxy_down, 300);
        let (down, _) = th.chart_points();
        assert_eq!(down.len(), 2);
        assert_x_non_decreasing(&down);
        assert!(!th.history.back().unwrap().synthetic);
        assert_eq!(down.last().unwrap().1, 300.0);
    }

    #[test]
    fn test_session_reset_aligns_zero_points_with_first_sample() {
        let mut th = TrafficHistory::new();
        let sample_ts = now_ms() - 5_000;
        assert!(th.push(&sample_at("1-1000", sample_ts, 123)));

        let (down, _) = th.chart_points();
        assert_eq!(down.len(), th.max_history);
        assert_x_non_decreasing(&down);
        assert_eq!(down.last().unwrap().0, th.max_history as f64 - 1.0);
        assert_eq!(down.last().unwrap().1, 123.0);
    }

    #[test]
    fn test_clock_rollback_does_not_rewind_chart() {
        let mut th = TrafficHistory::new();
        th.session_id = "1-1000".to_string();
        th.history.clear();
        assert!(th.push(&sample_at("1-1000", 100_000, 100)));
        // Wall clock stepped back.
        assert!(!th.push(&sample_at("1-1000", 99_000, 500)));
        assert!(th.push(&sample_at("1-1000", 101_000, 200)));
        assert_eq!(th.total_proxy_down, 200);

        let (down, _) = th.chart_points();
        assert_eq!(down.len(), 2);
        assert_x_non_decreasing(&down);

        // A new session resets cleanly even if its timestamp is older (clock
        // moved back between sessions); zeros are anchored to the sample.
        assert!(th.push(&sample_at("2-90000", 90_000, 300)));
        assert_eq!(th.session_id, "2-90000");
        assert_eq!(th.total_proxy_down, 300);
        let (down, _) = th.chart_points();
        assert_eq!(down.len(), th.max_history);
        assert_x_non_decreasing(&down);
        assert_eq!(down.last().unwrap().1, 300.0);
    }
}
