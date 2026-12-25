//! Centralized Unicode→ASCII post-processing for the TUI symbol set.
//!
//! Rendering keeps the normal Unicode widgets; when ASCII mode is active the
//! terminal buffer is rewritten cell-by-cell, so every screen (including
//! popups, charts and help) stays readable on fonts without wide glyphs.

use std::sync::atomic::{AtomicBool, Ordering};

use ratatui::buffer::Buffer;

static ASCII_MODE: AtomicBool = AtomicBool::new(false);

pub fn set_ascii(enabled: bool) {
    ASCII_MODE.store(enabled, Ordering::Relaxed);
}

pub fn is_ascii() -> bool {
    ASCII_MODE.load(Ordering::Relaxed)
}

pub fn apply_ascii(buf: &mut Buffer) {
    if !is_ascii() {
        return;
    }
    for cell in &mut buf.content {
        if let Some(replacement) = ascii_replacement(cell.symbol()) {
            cell.set_symbol(replacement);
        }
    }
}

/// ASCII replacement for one rendered cell symbol, or `None` if unchanged.
pub fn ascii_replacement(symbol: &str) -> Option<&'static str> {
    if let Some(repl) = match symbol {
        "●" => Some("*"),
        "○" => Some("o"),
        "▲" => Some("^"),
        "▼" => Some("v"),
        "✎" => Some("*"),
        "⏎" => Some(">"),
        "▾" => Some("v"),
        "▸" => Some(">"),
        "•" => Some("*"),
        "↑" => Some("^"),
        "↓" => Some("v"),
        "←" => Some("<"),
        "→" => Some(">"),
        "↔" => Some("="),
        "│" => Some("|"),
        "─" | "━" | "═" => Some("-"),
        "┌" | "┐" | "└" | "┘" | "├" | "┤" | "┬" | "┴" | "┼" | "╭" | "╮" | "╰" | "╯" => {
            Some("+")
        }
        "·" | "…" => Some("."),
        "—" | "–" => Some("-"),
        "×" => Some("x"),
        "✓" => Some("v"),
        "⚠" => Some("!"),
        "█" => Some("#"),
        "▄" => Some("_"),
        "▀" => Some("^"),
        "▁" => Some("."),
        "▂" => Some(":"),
        "▃" => Some("-"),
        "▅" => Some("="),
        "▆" => Some("+"),
        "▇" => Some("*"),
        _ => None,
    } {
        return Some(repl);
    }
    let mut chars = symbol.chars();
    let ch = chars.next()?;
    if chars.next().is_some() {
        return None;
    }
    // Braille chart cells: map dot density to an ASCII ramp so charts remain
    // recognizable instead of becoming solid blocks.
    if ('\u{2800}'..='\u{28ff}').contains(&ch) {
        const RAMP: [&str; 9] = [" ", ".", ":", "-", "=", "+", "*", "#", "%"];
        let dots = (ch as u32 - 0x2800).count_ones() as usize;
        return Some(RAMP[dots.min(8)]);
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ascii_replacements_cover_ui_glyphs_and_braille() {
        assert_eq!(ascii_replacement("●"), Some("*"));
        assert_eq!(ascii_replacement("○"), Some("o"));
        assert_eq!(ascii_replacement("⏎"), Some(">"));
        assert_eq!(ascii_replacement("│"), Some("|"));
        assert_eq!(ascii_replacement("e"), None);
        assert_eq!(ascii_replacement("\u{2800}"), Some(" "));
        assert_eq!(ascii_replacement("\u{28ff}"), Some("%"));
    }

    #[test]
    fn ascii_buffer_pass_respects_flag_and_restores_state() {
        let mut buf = Buffer::empty(ratatui::layout::Rect::new(0, 0, 3, 1));
        buf[(0, 0)].set_symbol("●");
        buf[(1, 0)].set_symbol("│");
        buf[(2, 0)].set_symbol("x");
        set_ascii(false);
        apply_ascii(&mut buf);
        assert_eq!(buf[(0, 0)].symbol(), "●");
        set_ascii(true);
        apply_ascii(&mut buf);
        assert_eq!(buf[(0, 0)].symbol(), "*");
        assert_eq!(buf[(1, 0)].symbol(), "|");
        assert_eq!(buf[(2, 0)].symbol(), "x");
        set_ascii(false);
    }
}
