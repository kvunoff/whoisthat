use ratatui::layout::{Constraint, Layout, Rect};
use ratatui::text::{Line, Span};

use crate::ui::theme::*;

pub fn section_header(title: &str) -> Line<'static> {
    Line::from(Span::styled(format!("─── {} ───", title), s_accent()))
}

pub fn kv_row(key: &str, val: impl Into<String>) -> Line<'static> {
    Line::from(vec![
        Span::styled(format!("{:>11}  ", key), s_faint()),
        Span::styled(val.into(), s_text()),
    ])
}

pub fn kv_row_span<'a>(key: &str, val: Span<'a>) -> Line<'a> {
    Line::from(vec![Span::styled(format!("{:>11}  ", key), s_faint()), val])
}

pub fn format_bytes(bytes: i64) -> String {
    format_bytes_with(bytes, traffic_bits())
}

static TRAFFIC_BITS: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);

pub fn set_traffic_bits(enabled: bool) {
    TRAFFIC_BITS.store(enabled, std::sync::atomic::Ordering::Relaxed);
}

pub fn traffic_bits() -> bool {
    TRAFFIC_BITS.load(std::sync::atomic::Ordering::Relaxed)
}

/// Format a byte count in either bytes (default) or bits (`traffic-units=bits`).
pub fn format_bytes_with(bytes: i64, bits: bool) -> String {
    if !bits {
        if bytes == 0 {
            return "0".to_string();
        }
        let b = bytes as f64;
        if b < 1024.0 {
            format!("{} B", bytes)
        } else if b < 1024.0 * 1024.0 {
            format!("{:.1} KB", b / 1024.0)
        } else if b < 1024.0 * 1024.0 * 1024.0 {
            format!("{:.1} MB", b / (1024.0 * 1024.0))
        } else if b < 1024.0 * 1024.0 * 1024.0 * 1024.0 {
            format!("{:.1} GB", b / (1024.0 * 1024.0 * 1024.0))
        } else {
            format!("{:.1} TB", b / (1024.0 * 1024.0 * 1024.0 * 1024.0))
        }
    } else {
        let b = bytes as f64 * 8.0;
        if b == 0.0 {
            return "0".to_string();
        }
        if b < 1024.0 {
            format!("{} b", b as i64)
        } else if b < 1024.0 * 1024.0 {
            format!("{:.1} Kb", b / 1024.0)
        } else if b < 1024.0 * 1024.0 * 1024.0 {
            format!("{:.1} Mb", b / (1024.0 * 1024.0))
        } else if b < 1024.0 * 1024.0 * 1024.0 * 1024.0 {
            format!("{:.1} Gb", b / (1024.0 * 1024.0 * 1024.0))
        } else {
            format!("{:.1} Tb", b / (1024.0 * 1024.0 * 1024.0 * 1024.0))
        }
    }
}

#[cfg(test)]
mod symbols_tests {
    use super::*;

    #[test]
    fn format_bytes_with_supports_bits_and_bytes() {
        assert_eq!(format_bytes_with(0, false), "0");
        assert_eq!(format_bytes_with(1024, false), "1.0 KB");
        assert_eq!(format_bytes_with(1024, true), "8.0 Kb");
        assert_eq!(format_bytes_with(1, true), "8 b");
    }
}

pub fn format_relative(unix_ts: i64) -> String {
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    let diff = now - unix_ts;
    if diff < 0 {
        return "just now".to_string();
    }
    if diff < 60 {
        return format!("{}s ago", diff);
    }
    if diff < 3600 {
        return format!("{}m ago", diff / 60);
    }
    if diff < 86400 {
        return format!("{}h ago", diff / 3600);
    }
    format!("{}d ago", diff / 86400)
}

pub fn format_interval_secs(secs: i64) -> String {
    if secs <= 0 {
        return "—".to_string();
    }
    if secs < 3600 {
        return format!("{}m", secs / 60);
    }
    let hours = secs / 3600;
    if hours % 24 == 0 {
        format!("{}d", hours / 24)
    } else {
        format!("{}h", hours)
    }
}

pub fn format_expiry(unix_ts: i64) -> String {
    let dt = chrono::DateTime::from_timestamp(unix_ts, 0);
    let Some(dt) = dt else {
        return "—".to_string();
    };
    let now = chrono::Utc::now();
    let days = (dt - now).num_days();
    if days < 0 {
        format!("{} (expired)", dt.format("%Y-%m-%d"))
    } else if days == 0 {
        format!("{} (today)", dt.format("%Y-%m-%d"))
    } else if days == 1 {
        format!("{} (tomorrow)", dt.format("%Y-%m-%d"))
    } else {
        format!("{} ({}d left)", dt.format("%Y-%m-%d"), days)
    }
}

/// Provider-controlled labels end up in the terminal verbatim. Strip control
/// characters (ANSI escapes, CR/LF, tabs) and cap the length so a hostile
/// subscription cannot clear the screen or wrap the layout.
///
/// shortcut: strips all control chars, including tabs/newlines that a provider
/// might use for formatting; names are single-line labels.
pub fn clean_label(s: &str) -> String {
    const MAX_LABEL: usize = 200;
    s.chars()
        .filter(|c| !c.is_control())
        .take(MAX_LABEL)
        .collect()
}

#[allow(dead_code)]
pub fn centered_rect(percent_x: u16, percent_y: u16, r: Rect) -> Rect {
    let popup_layout = Layout::vertical([
        Constraint::Percentage((100 - percent_y) / 2),
        Constraint::Percentage(percent_y),
        Constraint::Percentage((100 - percent_y) / 2),
    ])
    .split(r);

    Layout::horizontal([
        Constraint::Percentage((100 - percent_x) / 2),
        Constraint::Percentage(percent_x),
        Constraint::Percentage((100 - percent_x) / 2),
    ])
    .split(popup_layout[1])[1]
}

pub fn centered_rect_fixed(width: u16, height: u16, r: Rect) -> Rect {
    let w = width.min(r.width.saturating_sub(2));
    let h = height.min(r.height.saturating_sub(2));
    let x = r.x + (r.width.saturating_sub(w)) / 2;
    let y = r.y + (r.height.saturating_sub(h)) / 2;
    Rect::new(x, y, w, h)
}

pub fn responsive_rect(
    preferred_w: u16,
    preferred_h: u16,
    max_pct_w: u16,
    max_pct_h: u16,
    screen: Rect,
) -> Rect {
    let max_w = ((screen.width as u32 * max_pct_w.clamp(10, 100) as u32) / 100) as u16;
    let max_h = ((screen.height as u32 * max_pct_h.clamp(10, 100) as u32) / 100) as u16;
    let available_w = screen.width.saturating_sub(2).max(1);
    let available_h = screen.height.saturating_sub(2).max(1);

    let w = preferred_w.min(max_w).min(available_w).max(1);
    let h = preferred_h.min(max_h).min(available_h).max(1);

    let x = screen.x + (screen.width.saturating_sub(w)) / 2;
    let y = screen.y + (screen.height.saturating_sub(h)) / 2;
    Rect::new(x, y, w, h)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_responsive_rect_large_screen() {
        let screen = Rect::new(0, 0, 140, 50);
        let r = responsive_rect(60, 16, 90, 80, screen);
        assert_eq!(r.width, 60);
        assert_eq!(r.height, 16);
        assert_eq!(r.x, 40);
        assert_eq!(r.y, 17);
    }

    #[test]
    fn test_responsive_rect_small_screen() {
        let screen = Rect::new(0, 0, 50, 15);
        let r = responsive_rect(70, 20, 95, 90, screen);
        assert!(r.width <= 48);
        assert!(r.height <= 13);
        assert!(r.x >= 1);
        assert!(r.y >= 1);
    }
}
