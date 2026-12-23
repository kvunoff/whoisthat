use std::io::Read;

use crate::core_client::protocol::*;

use super::super::args::{GlobalArgs, WarpArgs, WarpCmd};
use super::super::client::Session;
use super::super::error::CliError;
use super::super::output::Out;

/// Matches `warp.MaxConfigSize` in the core.
pub(crate) const MAX_WARP_CONFIG_SIZE: usize = 16 * 1024;

pub async fn dispatch(g: &GlobalArgs, args: WarpArgs) -> Result<(), CliError> {
    match args.cmd {
        WarpCmd::Import(args) => import(g, &args.file).await,
        WarpCmd::Clear => clear(g).await,
        WarpCmd::Status => status(g).await,
    }
}

pub(crate) fn read_warp_config<R: Read>(reader: R) -> Result<String, CliError> {
    let mut buf = Vec::new();
    reader
        .take((MAX_WARP_CONFIG_SIZE + 1) as u64)
        .read_to_end(&mut buf)
        .map_err(|e| CliError::Usage(format!("failed to read WARP config: {e}")))?;
    if buf.len() > MAX_WARP_CONFIG_SIZE {
        return Err(CliError::Usage("WARP config exceeds 16 KiB limit".into()));
    }
    let text = String::from_utf8(buf)
        .map_err(|_| CliError::Usage("WARP config must be valid UTF-8".into()))?;
    if text.trim().is_empty() {
        return Err(CliError::Usage("WARP config is empty".into()));
    }
    Ok(text)
}

pub(crate) fn clean_text(s: &str) -> String {
    s.chars().filter(|c| !c.is_control()).collect()
}

pub(crate) fn warp_unsupported() -> CliError {
    CliError::Core("unsupported: running core does not support WARP; update whoisthat-core".into())
}

pub(crate) fn warp_cli_error(w: &WarpState) -> CliError {
    CliError::Core(format!("warp error: {}", clean_text(&w.error)))
}

fn print_warp_human(out: &Out, w: &WarpState) {
    if !w.error.is_empty() {
        out.line(format!("error: {}", clean_text(&w.error)));
    }
    out.line(format!("enabled: {}", w.enabled));
    out.line(format!("active: {}", w.active));
    out.line(format!("configured: {}", w.configured));
    if !w.endpoint.is_empty() {
        out.line(format!("endpoint: {}", clean_text(&w.endpoint)));
    }
    if !w.addresses.is_empty() {
        let addresses: Vec<String> = w.addresses.iter().map(|a| clean_text(a)).collect();
        out.line(format!("addresses: {}", addresses.join(", ")));
    }
    if w.mtu != 0 {
        out.line(format!("mtu: {}", w.mtu));
    }
    if w.pending {
        out.line("note: saved, applies on next connect");
    }
}

async fn import(g: &GlobalArgs, file: &str) -> Result<(), CliError> {
    // Validate the local input before touching (or spawning) the core.
    let text = if file == "-" {
        read_warp_config(std::io::stdin().lock())?
    } else {
        let handle = std::fs::File::open(file)
            .map_err(|e| CliError::Usage(format!("cannot open WARP config '{file}': {e}")))?;
        read_warp_config(handle).map_err(|e| CliError::Usage(format!("{file}: {e}")))?
    };

    let out = Out::new(g);
    let mut session = Session::open_or_spawn(g).await?;
    if session.state().await?.warp.is_none() {
        return Err(warp_unsupported());
    }
    let state = session
        .set_warp(SetWarpData {
            wireguard_config: text,
            ..Default::default()
        })
        .await?;
    if g.json {
        out.json(&state);
    } else {
        print_warp_human(&out, &state);
        if !state.enabled {
            out.line(
                "hint: run `whoisthat settings set warp on` to enable (applies on next connect)",
            );
        }
    }
    session.flush_warnings(&out);
    Ok(())
}

async fn clear(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let mut session = Session::open_or_spawn(g).await?;
    if session.state().await?.warp.is_none() {
        return Err(warp_unsupported());
    }
    let state = session
        .set_warp(SetWarpData {
            clear: true,
            ..Default::default()
        })
        .await?;
    if g.json {
        out.json(&state);
    } else {
        out.line("WARP profile cleared (WARP disabled)");
    }
    session.flush_warnings(&out);
    Ok(())
}

async fn status(g: &GlobalArgs) -> Result<(), CliError> {
    let out = Out::new(g);
    let mut session = Session::open(g).await?;
    let state = session.state().await?;
    let Some(w) = state.warp else {
        return Err(warp_unsupported());
    };
    if g.json {
        out.json(&w);
    } else {
        print_warp_human(&out, &w);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn read_warp_config_enforces_bounds_utf8_and_nonempty() {
        let base = "[Interface]\nPrivateKey = key\n";
        assert_eq!(read_warp_config(Cursor::new(base)).unwrap(), base);

        let exact = format!("{base}{}", "#".repeat(MAX_WARP_CONFIG_SIZE - base.len()));
        assert_eq!(exact.len(), MAX_WARP_CONFIG_SIZE);
        assert!(read_warp_config(Cursor::new(&exact)).is_ok());

        let too_big = format!("{exact}#");
        assert!(matches!(
            read_warp_config(Cursor::new(&too_big)),
            Err(CliError::Usage(m)) if m.contains("16 KiB")
        ));

        for empty in ["", "  \n\t  "] {
            assert!(matches!(
                read_warp_config(Cursor::new(empty)),
                Err(CliError::Usage(m)) if m.contains("empty")
            ));
        }

        assert!(matches!(
            read_warp_config(Cursor::new([0xff, 0xfe, 0x00])),
            Err(CliError::Usage(m)) if m.contains("UTF-8")
        ));
    }

    #[test]
    fn clean_text_strips_control_characters() {
        assert_eq!(clean_text("host\u{1b}[2J:2408\n"), "host[2J:2408");
    }
}
