//! Redact credentials from URLs before they reach the screen or a log line.

/// Keep only the scheme and host. Drop userinfo, path, query and fragment.
/// Opaque `ss://<base64>` links have no host, so the whole payload is masked.
pub(crate) fn redact_url(url: &str) -> String {
    let Some((scheme, rest)) = url.split_once("://") else {
        return "…".to_string();
    };
    // Shadowsocks links are often an opaque base64 blob without userinfo.
    if scheme == "ss" && !rest.contains('@') {
        return "ss://…".to_string();
    }
    let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
    let host = authority.rsplit('@').next().unwrap_or(authority);
    if host.is_empty() {
        format!("{scheme}://…")
    } else {
        format!("{scheme}://{host}/…")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hides_path_tokens() {
        assert_eq!(
            redact_url("https://example.com/sub/secret-token"),
            "https://example.com/…"
        );
        assert!(!redact_url("https://example.com/sub/secret-token").contains("secret-token"));
    }

    #[test]
    fn hides_all_credentials_at_once() {
        assert_eq!(
            redact_url("https://user:pass@example.com/sub/secret?token=abc#node"),
            "https://example.com/…"
        );
    }

    #[test]
    fn keeps_proxy_urls_readable() {
        assert_eq!(
            redact_url("vless://uuid@example.com:443?type=tcp#Node"),
            "vless://example.com:443/…"
        );
    }

    #[test]
    fn masks_opaque_shadowsocks_payload() {
        assert_eq!(redact_url("ss://YWVzOnBhc3M"), "ss://…");
    }

    #[test]
    fn masks_input_without_scheme() {
        assert_eq!(redact_url("not-a-url"), "…");
    }
}
