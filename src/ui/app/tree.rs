use ratatui::Frame;
use ratatui::layout::{Alignment, Constraint, Layout, Rect};
use ratatui::style::Style;
use ratatui::text::{Line, Span};
use ratatui::widgets::{Block, BorderType, Borders, List, ListItem, ListState, Paragraph};

use super::state::App;
use super::types::*;
use crate::ui::theme::*;
use crate::ui::uri::{self};

impl App {
    /// The rectangle occupied by list rows: the panel interior minus the
    /// bottom search input while the user is typing. Rendering, scrolling and
    /// mouse hit-testing must all use this one rect.
    pub(crate) fn tree_list_rect(&self) -> Rect {
        let block = Block::default().borders(Borders::ALL);
        let inner = block.inner(self.layout.tree_area);
        if self.search_query.is_some() && self.search_mode {
            Rect {
                height: inner.height.saturating_sub(1),
                ..inner
            }
        } else {
            inner
        }
    }

    /// Keep the absolute cursor inside a window with up to five rows of
    /// padding. The absolute tree_scroll remains authoritative; Ratatui only
    /// receives a local selected index with offset 0.
    fn sync_tree_scroll(&mut self, visible: usize) {
        let len = self.tree_len();
        if len == 0 || visible == 0 {
            self.tree_scroll = 0;
            return;
        }
        self.clamp_cursor();
        let padding = 5.min(visible.saturating_sub(1) / 2);
        if self.cursor < self.tree_scroll + padding {
            self.tree_scroll = self.cursor.saturating_sub(padding);
        } else if self.cursor + padding >= self.tree_scroll + visible {
            self.tree_scroll = (self.cursor + padding + 1).saturating_sub(visible);
        }
        self.tree_scroll = self.tree_scroll.min(len.saturating_sub(visible));
    }

    /// Absolute half-open range of rows this frame may materialize.
    pub(crate) fn visible_tree_range(&mut self, visible: usize) -> (usize, usize) {
        self.sync_tree_scroll(visible);
        let len = self.tree_len();
        let start = self.tree_scroll.min(len);
        (start, (start + visible).min(len))
    }

    pub(super) fn render_tree(&mut self, f: &mut Frame, area: Rect) {
        let left_focus = self.focus == Focus::LeftPanel;
        let border_color = if left_focus {
            border_active()
        } else {
            border()
        };

        let block = Block::default()
            .borders(Borders::ALL)
            .border_type(BorderType::Rounded)
            .border_style(Style::default().fg(border_color))
            .style(s_bg());

        let inner = block.inner(area);

        let title =
            if self.layout.profiles_mode == crate::ui::layout::ProfilesLayoutMode::SinglePanel {
                if self.search_query.is_some() {
                    " Search Results [Tab: Details] "
                } else {
                    " Profiles [Tab: Details] "
                }
            } else if self.search_query.is_some() {
                " Search Results "
            } else {
                " Profiles "
            };
        f.render_widget(block.title(title), area);

        if self.groups.is_empty() && self.search_query.is_none() {
            let msg = Paragraph::new("No groups.\nPress [a] to import profiles.")
                .style(s_dim())
                .alignment(Alignment::Center);
            f.render_widget(msg, inner);
            return;
        }

        if self.search_query.is_some() {
            let search_area = if self.search_mode {
                let chunks =
                    Layout::vertical([Constraint::Min(0), Constraint::Length(1)]).split(inner);
                f.render_widget(
                    Paragraph::new(format!("/{}█", self.search_input)).style(s_accent()),
                    chunks[1],
                );
                chunks[0]
            } else {
                inner
            };
            self.render_search_results(f, search_area, left_focus);
        } else {
            self.render_tree_normal(f, inner, left_focus);
        }
    }

    fn render_search_results(&mut self, f: &mut Frame, inner: Rect, left_focus: bool) {
        let (gid, pid) = self.connected_id().unwrap_or((-1, -1));
        let ql = self
            .search_query
            .as_ref()
            .map(|q| q.to_lowercase())
            .unwrap_or_default();

        let len = self.tree_len();
        let visible = inner.height as usize;
        if len == 0 || visible == 0 {
            if len == 0 {
                f.render_widget(
                    Paragraph::new(format!(
                        "No matches for \"{}\"",
                        self.search_query.as_deref().unwrap_or("")
                    ))
                    .style(s_dim())
                    .alignment(Alignment::Center),
                    inner,
                );
            }
            return;
        }
        let (start, end) = self.visible_tree_range(visible);

        let mut items: Vec<ListItem> = Vec::new();
        let mut pos = 0;
        for g in self.groups.iter() {
            for p in g.profiles.iter() {
                if !self.profile_matches(&ql, p) {
                    continue;
                }
                if pos >= end {
                    break;
                }
                if pos < start {
                    pos += 1;
                    continue;
                }
                pos += 1;

                let conn_mark = if p.group_id == gid && p.id == pid {
                    Span::styled("● ", s_success())
                } else {
                    Span::styled("  ", s_dim())
                };
                let name = if p.name.is_empty() {
                    if p.address.is_empty() {
                        "Unknown"
                    } else {
                        &p.address
                    }
                } else {
                    &p.name
                };
                let proto = if p.protocol.is_empty() {
                    "—"
                } else {
                    &p.protocol
                };
                let test = match p.test_result {
                    -2 => Span::styled(" ...", s_dim()),
                    -1 => Span::styled(" err", s_error()),
                    0 => Span::styled("", s_dim()),
                    ms if ms < 500 => Span::styled(format!(" {}ms", ms), s_success()),
                    ms if ms < 1000 => Span::styled(format!(" {}ms", ms), s_warn()),
                    ms => Span::styled(format!(" {}ms", ms), s_error()),
                };
                let style = if pos - 1 == self.cursor && left_focus {
                    s_text()
                } else {
                    s_dim()
                };
                let avail = (inner.width as usize).saturating_sub(18);
                let display_name = if avail > 3 && name.chars().count() > avail {
                    let truncated: String = name.chars().take(avail.saturating_sub(1)).collect();
                    format!("{}…", truncated)
                } else {
                    name.to_string()
                };
                items.push(ListItem::new(Line::from(vec![
                    conn_mark,
                    Span::styled(display_name, style),
                    Span::styled(format!(" [{}]", proto.to_uppercase()), s_faint()),
                    test,
                ])));
            }
            if pos >= end {
                break;
            }
        }

        if items.is_empty() {
            return;
        }
        let selected = self
            .cursor
            .saturating_sub(start)
            .min(items.len().saturating_sub(1));
        let mut list_state = ListState::default()
            .with_selected(Some(selected))
            .with_offset(0);
        let list = List::new(items).highlight_style(if left_focus {
            Style::default().bg(surface())
        } else {
            Style::default()
        });
        f.render_stateful_widget(list, inner, &mut list_state);
    }

    fn render_tree_normal(&mut self, f: &mut Frame, inner: Rect, left_focus: bool) {
        let (gid, pid) = self.connected_id().unwrap_or((-1, -1));
        let len = self.tree_len();
        let visible = inner.height as usize;
        if len == 0 || visible == 0 {
            self.sync_tree_scroll(visible);
            return;
        }
        let (start, end) = self.visible_tree_range(visible);

        let mut items: Vec<ListItem> = Vec::new();
        let mut pos = 0;
        for g in self.groups.iter() {
            if pos >= end {
                break;
            }
            if pos >= start {
                let is_collapsed = self.is_group_collapsed(g.group.id);
                let has_sub = !g.group.subscription_url.is_empty();
                let marker = if has_sub { " ↻" } else { "" };
                let has_conn = g.profiles.iter().any(|p| p.group_id == gid && p.id == pid);
                let fold_icon = if is_collapsed { "▸" } else { "▾" };
                let group_style = if pos == self.cursor && left_focus {
                    s_accent_bold()
                } else {
                    s_accent()
                };
                let json_marker = if g.group.subscription_format == "json" {
                    " [JSON]"
                } else {
                    ""
                };
                let mut spans = vec![
                    Span::styled(format!("{}{}", fold_icon, marker), group_style),
                    Span::styled(
                        format!(" {}{} ({})", g.group.name, json_marker, g.profiles.len()),
                        s_text(),
                    ),
                ];
                if has_conn {
                    spans.push(Span::styled(" ●", s_success()));
                }
                items.push(ListItem::new(Line::from(spans)));
            }
            pos += 1;

            if self.is_group_collapsed(g.group.id) {
                continue;
            }

            for p in g.profiles.iter() {
                if pos >= end {
                    break;
                }
                if pos < start {
                    pos += 1;
                    continue;
                }
                pos += 1;

                let conn_mark = if p.group_id == gid && p.id == pid {
                    Span::styled("● ", s_success())
                } else {
                    Span::styled("  ", s_dim())
                };
                let name = if p.name.is_empty() {
                    if p.address.is_empty() {
                        "Unknown"
                    } else {
                        &p.address
                    }
                } else {
                    &p.name
                };
                let proto = if p.protocol.is_empty() {
                    "—"
                } else {
                    &p.protocol
                };
                let test = match p.test_result {
                    -2 => Span::styled(" ...", s_dim()),
                    -1 => Span::styled(" err", s_error()),
                    0 => Span::styled("", s_dim()),
                    ms if ms < 500 => Span::styled(format!(" {}ms", ms), s_success()),
                    ms if ms < 1000 => Span::styled(format!(" {}ms", ms), s_warn()),
                    ms => Span::styled(format!(" {}ms", ms), s_error()),
                };
                let style = if pos - 1 == self.cursor && left_focus {
                    s_text()
                } else {
                    s_dim()
                };
                let warn = if p.uri.starts_with("ss://") {
                    if let Some(method) = uri::parse_ss_method(&p.uri) {
                        if uri::is_insecure_ss_cipher(&method) {
                            Span::styled(" ⚠", s_error())
                        } else {
                            Span::styled("", s_dim())
                        }
                    } else {
                        Span::styled("", s_dim())
                    }
                } else {
                    Span::styled("", s_dim())
                };
                let avail = (inner.width as usize).saturating_sub(18);
                let display_name = if avail > 3 && name.chars().count() > avail {
                    let truncated: String = name.chars().take(avail.saturating_sub(1)).collect();
                    format!("{}…", truncated)
                } else {
                    name.to_string()
                };
                items.push(ListItem::new(Line::from(vec![
                    Span::styled("  ", s_dim()),
                    conn_mark,
                    Span::styled(display_name, style),
                    warn,
                    Span::styled(format!(" [{}]", proto.to_uppercase()), s_faint()),
                    test,
                ])));
            }
        }

        if items.is_empty() {
            return;
        }
        let selected = self
            .cursor
            .saturating_sub(start)
            .min(items.len().saturating_sub(1));
        let mut list_state = ListState::default()
            .with_selected(Some(selected))
            .with_offset(0);
        let list = List::new(items).highlight_style(if left_focus {
            Style::default().bg(surface())
        } else {
            Style::default()
        });

        f.render_stateful_widget(list, inner, &mut list_state);
    }
}
