use std::hash::{BuildHasher, Hasher};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, ToSocketAddrs, UdpSocket};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use stun::addr::MappedAddress;
use stun::agent::TransactionId;
use stun::message::{BINDING_REQUEST, BINDING_SUCCESS, Getter, Message};
use stun::xoraddr::XorMappedAddress;

pub(crate) const DEFAULT_IP_LOOKUP: &str = "dns";
pub(crate) const DEFAULT_IP_PROVIDER: &str = "cloudflare";
pub(crate) const IP_LOOKUPS: &[&str] = &["dns", "stun"];
/// Union of providers exposed by the CLI; the TUI offers the subset for the
/// selected lookup method.
pub(crate) const IP_PROVIDERS: &[&str] = &["cloudflare", "google", "opendns", "twilio"];
pub(crate) const DNS_PROVIDERS: &[&str] = &["cloudflare", "google", "opendns"];
pub(crate) const STUN_PROVIDERS: &[&str] = &["cloudflare", "google", "twilio"];

const DNS_TIMEOUT: Duration = Duration::from_secs(3);
const DNS_TOTAL_TIMEOUT: Duration = Duration::from_secs(6);
const STUN_ATTEMPT_TIMEOUT: Duration = Duration::from_secs(3);
const STUN_TOTAL_TIMEOUT: Duration = Duration::from_secs(5);

const CLOUDFLARE_DNS_V4: &[IpAddr] = &[IpAddr::V4(Ipv4Addr::new(1, 1, 1, 1))];
const CLOUDFLARE_DNS_V6: &[IpAddr] = &[IpAddr::V6(Ipv6Addr::new(
    0x2606, 0x4700, 0x4700, 0, 0, 0, 0, 0x1111,
))];
const GOOGLE_DNS_V4: &[IpAddr] = &[IpAddr::V4(Ipv4Addr::new(216, 239, 32, 10))];
const GOOGLE_DNS_V6: &[IpAddr] = &[IpAddr::V6(Ipv6Addr::new(
    0x2001, 0x4860, 0x4802, 0x0034, 0, 0, 0, 0x000a,
))];
// Resolver1 can return NODATA for myip.opendns.com on some paths; try the
// other public OpenDNS resolvers in turn.
const OPENDNS_DNS_V4: &[IpAddr] = &[
    IpAddr::V4(Ipv4Addr::new(208, 67, 222, 220)),
    IpAddr::V4(Ipv4Addr::new(208, 67, 220, 222)),
    IpAddr::V4(Ipv4Addr::new(208, 67, 222, 222)),
    IpAddr::V4(Ipv4Addr::new(208, 67, 220, 220)),
];
const OPENDNS_DNS_V6: &[IpAddr] = &[
    IpAddr::V6(Ipv6Addr::new(0x2620, 0x0119, 0x0035, 0, 0, 0, 0, 0x0035)),
    IpAddr::V6(Ipv6Addr::new(0x2620, 0x0119, 0x0053, 0, 0, 0, 0, 0x0053)),
];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum IpLookupMethod {
    Dns,
    Stun,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum IpProvider {
    Cloudflare,
    Google,
    OpenDns,
    Twilio,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct IpLookup {
    pub method: IpLookupMethod,
    pub provider: IpProvider,
}

impl IpLookup {
    pub(crate) fn from_config(lookup: &str, provider: &str) -> Self {
        let lookup = lookup.trim();
        let method = if lookup.eq_ignore_ascii_case("stun") {
            IpLookupMethod::Stun
        } else {
            IpLookupMethod::Dns
        };
        let provider = match provider.trim().to_ascii_lowercase().as_str() {
            "google" => IpProvider::Google,
            "opendns" if method == IpLookupMethod::Dns => IpProvider::OpenDns,
            "twilio" if method == IpLookupMethod::Stun => IpProvider::Twilio,
            _ => IpProvider::Cloudflare,
        };
        Self { method, provider }
    }
}

pub(crate) fn providers_for_lookup(lookup: &str) -> &'static [&'static str] {
    if lookup.eq_ignore_ascii_case("stun") {
        STUN_PROVIDERS
    } else {
        DNS_PROVIDERS
    }
}

pub(crate) fn is_supported_lookup(value: &str) -> bool {
    IP_LOOKUPS
        .iter()
        .any(|lookup| lookup.eq_ignore_ascii_case(value))
}

pub(crate) fn is_known_provider(value: &str) -> bool {
    IP_PROVIDERS
        .iter()
        .any(|provider| provider.eq_ignore_ascii_case(value))
}

pub(crate) fn is_supported_provider(lookup: &str, provider: &str) -> bool {
    providers_for_lookup(lookup)
        .iter()
        .any(|candidate| candidate.eq_ignore_ascii_case(provider))
}

/// Public IP lookup over DNS or STUN (UDP, no HTTP echo services).
pub(crate) fn fetch_public_ipv4(lookup: IpLookup) -> Option<String> {
    fetch_public_ip(lookup, false)
}

pub(crate) fn fetch_public_ipv6(lookup: IpLookup) -> Option<String> {
    fetch_public_ip(lookup, true)
}

fn fetch_public_ip(lookup: IpLookup, want_v6: bool) -> Option<String> {
    let ip = match lookup.method {
        IpLookupMethod::Dns => query_dns(lookup.provider, want_v6)?,
        IpLookupMethod::Stun => query_stun(lookup.provider, want_v6)?,
    };
    (ip.is_ipv6() == want_v6).then(|| ip.to_string())
}

fn dns_spec(
    provider: IpProvider,
    want_v6: bool,
) -> Option<(&'static [IpAddr], &'static str, u16, u16)> {
    let (v4, v6, name, qtype, qclass) = match provider {
        // Cloudflare's whoami service requires class CH; others use IN.
        IpProvider::Cloudflare => (
            CLOUDFLARE_DNS_V4,
            CLOUDFLARE_DNS_V6,
            "whoami.cloudflare",
            16,
            3,
        ),
        // Google's o-o.myaddr.l.google.com returns the resolver IP when queried
        // recursively, so query its authoritative servers directly.
        IpProvider::Google => (
            GOOGLE_DNS_V4,
            GOOGLE_DNS_V6,
            "o-o.myaddr.l.google.com",
            16,
            1,
        ),
        IpProvider::OpenDns => (
            OPENDNS_DNS_V4,
            OPENDNS_DNS_V6,
            "myip.opendns.com",
            if want_v6 { 28 } else { 1 },
            1,
        ),
        IpProvider::Twilio => return None,
    };
    Some((if want_v6 { v6 } else { v4 }, name, qtype, qclass))
}

fn query_dns(provider: IpProvider, want_v6: bool) -> Option<IpAddr> {
    let (servers, name, qtype, qclass) = dns_spec(provider, want_v6)?;
    let addrs: Vec<SocketAddr> = servers
        .iter()
        .map(|server| SocketAddr::new(*server, 53))
        .collect();
    let ip = query_dns_servers(&addrs, name, qtype, qclass)?;
    (ip.is_ipv6() == want_v6).then_some(ip)
}

fn query_dns_servers(
    servers: &[SocketAddr],
    name: &str,
    qtype: u16,
    qclass: u16,
) -> Option<IpAddr> {
    let deadline = Instant::now() + DNS_TOTAL_TIMEOUT;
    for server in servers {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return None;
        }
        let timeout = remaining.min(DNS_TIMEOUT);
        if let Some(ip) = query_dns_server(*server, name, qtype, qclass, timeout) {
            return Some(ip);
        }
    }
    None
}

fn query_dns_server(
    server: SocketAddr,
    name: &str,
    qtype: u16,
    qclass: u16,
    timeout: Duration,
) -> Option<IpAddr> {
    let id = random_dns_id();
    let query = build_dns_query(id, name, qtype, qclass)?;
    let bind = if server.is_ipv6() {
        "[::]:0"
    } else {
        "0.0.0.0:0"
    };
    let socket = UdpSocket::bind(bind).ok()?;
    socket.connect(server).ok()?;
    socket.set_read_timeout(Some(timeout)).ok()?;
    socket.set_write_timeout(Some(timeout)).ok()?;
    if socket.send(&query).ok()? != query.len() {
        return None;
    }
    let mut buf = [0u8; 2048];
    let n = socket.recv(&mut buf).ok()?;
    let ip = parse_dns_response(&buf[..n], id, qtype, qclass)?;
    (ip.is_ipv6() == server.is_ipv6()).then_some(ip)
}

fn random_dns_id() -> u16 {
    let mut hasher = std::collections::hash_map::RandomState::new().build_hasher();
    hasher.write_u32(std::process::id());
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    hasher.write_u128(nanos);
    hasher.finish() as u16
}

fn encode_dns_name(name: &str) -> Option<Vec<u8>> {
    let name = name.trim_end_matches('.');
    if name.is_empty() || name.len() > 253 {
        return None;
    }
    let mut out = Vec::with_capacity(name.len() + 2);
    for label in name.split('.') {
        let bytes = label.as_bytes();
        if bytes.is_empty() || bytes.len() > 63 {
            return None;
        }
        out.push(bytes.len() as u8);
        out.extend_from_slice(bytes);
    }
    out.push(0);
    Some(out)
}

fn build_dns_query(id: u16, name: &str, qtype: u16, qclass: u16) -> Option<Vec<u8>> {
    let mut query = vec![0u8; 12];
    query[0..2].copy_from_slice(&id.to_be_bytes());
    query[2..4].copy_from_slice(&0x0100u16.to_be_bytes()); // RD
    query[4..6].copy_from_slice(&1u16.to_be_bytes()); // QDCOUNT
    query.extend(encode_dns_name(name)?);
    query.extend(qtype.to_be_bytes());
    query.extend(qclass.to_be_bytes());
    Some(query)
}

fn skip_dns_name(buf: &[u8], mut pos: usize) -> Option<usize> {
    let mut labels = 0;
    loop {
        let len = *buf.get(pos)?;
        if len == 0 {
            return Some(pos + 1);
        }
        if len & 0xC0 == 0xC0 {
            return (pos + 2 <= buf.len()).then_some(pos + 2);
        }
        if len & 0xC0 != 0 {
            return None;
        }
        pos = pos.checked_add(1 + len as usize)?;
        if pos > buf.len() {
            return None;
        }
        labels += 1;
        if labels > 128 {
            return None;
        }
    }
}

fn parse_txt_ip(rdata: &[u8]) -> Option<IpAddr> {
    let mut text = Vec::with_capacity(rdata.len());
    let mut pos = 0;
    while pos < rdata.len() {
        let len = rdata[pos] as usize;
        pos += 1;
        let end = pos.checked_add(len)?;
        if end > rdata.len() {
            return None;
        }
        text.extend_from_slice(&rdata[pos..end]);
        pos = end;
        if let Ok(s) = std::str::from_utf8(&text)
            && let Ok(ip) = s.trim().trim_matches('"').parse::<IpAddr>()
        {
            return Some(ip);
        }
    }
    std::str::from_utf8(&text)
        .ok()?
        .trim()
        .trim_matches('"')
        .parse()
        .ok()
}

fn parse_dns_response(
    resp: &[u8],
    expected_id: u16,
    expected_qtype: u16,
    expected_qclass: u16,
) -> Option<IpAddr> {
    if resp.len() < 12 {
        return None;
    }
    let id = u16::from_be_bytes([resp[0], resp[1]]);
    let flags = u16::from_be_bytes([resp[2], resp[3]]);
    let qdcount = u16::from_be_bytes([resp[4], resp[5]]);
    let ancount = u16::from_be_bytes([resp[6], resp[7]]);
    if id != expected_id
        || flags & 0x8000 == 0 // QR
        || flags & 0x0200 != 0 // truncated
        || flags & 0x000f != 0 // RCODE
        || qdcount != 1
        || ancount == 0
    {
        return None;
    }
    let mut pos = 12;
    pos = skip_dns_name(resp, pos)?;
    if pos + 4 > resp.len() {
        return None;
    }
    let qtype = u16::from_be_bytes([resp[pos], resp[pos + 1]]);
    let qclass = u16::from_be_bytes([resp[pos + 2], resp[pos + 3]]);
    if qtype != expected_qtype || qclass != expected_qclass {
        return None;
    }
    pos += 4;

    for _ in 0..ancount {
        pos = skip_dns_name(resp, pos)?;
        if pos + 10 > resp.len() {
            return None;
        }
        let rtype = u16::from_be_bytes([resp[pos], resp[pos + 1]]);
        let rclass = u16::from_be_bytes([resp[pos + 2], resp[pos + 3]]);
        let rdlen = u16::from_be_bytes([resp[pos + 8], resp[pos + 9]]) as usize;
        pos += 10;
        let end = pos.checked_add(rdlen)?;
        if end > resp.len() {
            return None;
        }
        let rdata = &resp[pos..end];
        pos = end;
        if rclass != expected_qclass {
            continue;
        }
        match (expected_qtype, rtype) {
            (1, 1) if rdata.len() == 4 => {
                return Some(IpAddr::V4(Ipv4Addr::new(
                    rdata[0], rdata[1], rdata[2], rdata[3],
                )));
            }
            (28, 28) if rdata.len() == 16 => {
                let mut octets = [0u8; 16];
                octets.copy_from_slice(rdata);
                return Some(IpAddr::V6(Ipv6Addr::from(octets)));
            }
            (16, 16) => {
                if let Some(ip) = parse_txt_ip(rdata) {
                    return Some(ip);
                }
            }
            _ => {}
        }
    }
    None
}

fn stun_spec(provider: IpProvider) -> Option<(&'static str, &'static [u16])> {
    match provider {
        IpProvider::Cloudflare => Some(("stun.cloudflare.com", &[3478, 53])),
        IpProvider::Google => Some(("stun.l.google.com", &[19302])),
        IpProvider::Twilio => Some(("global.stun.twilio.com", &[3478])),
        IpProvider::OpenDns => None,
    }
}

fn query_stun(provider: IpProvider, want_v6: bool) -> Option<IpAddr> {
    let (host, ports) = stun_spec(provider)?;
    let deadline = Instant::now() + STUN_TOTAL_TIMEOUT;
    let ips = resolve_host(host, want_v6, deadline);
    if ips.is_empty() {
        return None;
    }
    for port in ports {
        for ip in &ips {
            let remaining = deadline.saturating_duration_since(Instant::now());
            if remaining.is_zero() {
                return None;
            }
            let timeout = remaining.min(STUN_ATTEMPT_TIMEOUT);
            if let Some(ip) = query_stun_server(SocketAddr::new(*ip, *port), timeout)
                && ip.is_ipv6() == want_v6
            {
                return Some(ip);
            }
        }
    }
    None
}

fn resolve_host(host: &str, want_v6: bool, deadline: Instant) -> Vec<IpAddr> {
    let remaining = deadline.saturating_duration_since(Instant::now());
    if remaining.is_zero() {
        return Vec::new();
    }
    let (tx, rx) = std::sync::mpsc::channel();
    let host = host.to_string();
    // Bound getaddrinfo with the lookup deadline; a hung resolver thread is
    // detached and cannot delay the caller past the deadline.
    std::thread::spawn(move || {
        let addrs = (host.as_str(), 0u16)
            .to_socket_addrs()
            .map(|iter| {
                let mut out = Vec::new();
                for addr in iter {
                    let ip = addr.ip();
                    if ip.is_ipv6() == want_v6 && !out.contains(&ip) {
                        out.push(ip);
                    }
                }
                out
            })
            .unwrap_or_default();
        let _ = tx.send(addrs);
    });
    rx.recv_timeout(remaining).unwrap_or_default()
}

fn build_stun_request() -> Option<(Vec<u8>, TransactionId)> {
    let transaction_id = TransactionId::new();
    let mut msg = Message::new();
    msg.transaction_id = transaction_id;
    msg.build(&[Box::new(BINDING_REQUEST)]).ok()?;
    let raw = msg.marshal_binary().ok()?;
    Some((raw, transaction_id))
}

fn parse_stun_response(buf: &[u8], expected: &TransactionId) -> Option<IpAddr> {
    let mut msg = Message::new();
    msg.write(buf).ok()?;
    if msg.typ != BINDING_SUCCESS || msg.transaction_id != *expected {
        return None;
    }
    let mut xor = XorMappedAddress::default();
    if xor.get_from(&msg).is_ok() {
        return Some(normalize_stun_ip(xor.ip));
    }
    let mut mapped = MappedAddress::default();
    if mapped.get_from(&msg).is_ok() {
        return Some(normalize_stun_ip(mapped.ip));
    }
    None
}

fn normalize_stun_ip(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map(IpAddr::V4).unwrap_or(ip),
        ip => ip,
    }
}

fn query_stun_server(server: SocketAddr, timeout: Duration) -> Option<IpAddr> {
    let (request, transaction_id) = build_stun_request()?;
    let bind = if server.is_ipv6() {
        "[::]:0"
    } else {
        "0.0.0.0:0"
    };
    let socket = UdpSocket::bind(bind).ok()?;
    socket.connect(server).ok()?;
    socket.set_read_timeout(Some(timeout)).ok()?;
    socket.set_write_timeout(Some(timeout)).ok()?;
    if socket.send(&request).ok()? != request.len() {
        return None;
    }
    let mut buf = [0u8; 576];
    let n = socket.recv(&mut buf).ok()?;
    let ip = parse_stun_response(&buf[..n], &transaction_id)?;
    (ip.is_ipv6() == server.is_ipv6()).then_some(ip)
}

pub(crate) fn check_sudo_env() -> Option<&'static str> {
    if std::env::var("SUDO_UID").is_ok() && std::env::var("HOME").unwrap_or_default() == "/root" {
        Some("Restart with: sudo -E whoisthat")
    } else {
        None
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fake_dns_response(request: &[u8], rtype: u16, rdata: &[u8]) -> Vec<u8> {
        let question = &request[12..];
        let qclass = &question[question.len() - 2..];
        let mut resp = Vec::new();
        resp.extend_from_slice(&request[..2]);
        resp.extend_from_slice(&0x8180u16.to_be_bytes());
        resp.extend_from_slice(&1u16.to_be_bytes());
        resp.extend_from_slice(&1u16.to_be_bytes());
        resp.extend_from_slice(&0u16.to_be_bytes());
        resp.extend_from_slice(&0u16.to_be_bytes());
        resp.extend_from_slice(question);
        resp.extend_from_slice(&[0xc0, 0x0c]);
        resp.extend_from_slice(&rtype.to_be_bytes());
        resp.extend_from_slice(qclass);
        resp.extend_from_slice(&0u32.to_be_bytes());
        resp.extend_from_slice(&(rdata.len() as u16).to_be_bytes());
        resp.extend_from_slice(rdata);
        resp
    }

    fn fake_dns_nodata(request: &[u8]) -> Vec<u8> {
        let mut resp = Vec::new();
        resp.extend_from_slice(&request[..2]);
        resp.extend_from_slice(&0x8180u16.to_be_bytes());
        resp.extend_from_slice(&1u16.to_be_bytes());
        resp.extend_from_slice(&0u16.to_be_bytes());
        resp.extend_from_slice(&0u16.to_be_bytes());
        resp.extend_from_slice(&0u16.to_be_bytes());
        resp.extend_from_slice(&request[12..]);
        resp
    }

    #[test]
    fn lookup_defaults_to_dns_cloudflare_and_normalizes_invalid_pairs() {
        assert_eq!(
            IpLookup::from_config("", ""),
            IpLookup {
                method: IpLookupMethod::Dns,
                provider: IpProvider::Cloudflare,
            }
        );
        assert_eq!(
            IpLookup::from_config("dns", "opendns").provider,
            IpProvider::OpenDns
        );
        assert_eq!(
            IpLookup::from_config("stun", "twilio").provider,
            IpProvider::Twilio
        );
        assert_eq!(
            IpLookup::from_config("dns", "twilio").provider,
            IpProvider::Cloudflare
        );
        assert_eq!(
            IpLookup::from_config("stun", "opendns").provider,
            IpProvider::Cloudflare
        );
        assert_eq!(
            IpLookup::from_config("stun", "google").method,
            IpLookupMethod::Stun
        );
        assert_eq!(
            IpLookup::from_config("STUN", "Google").provider,
            IpProvider::Google
        );
    }

    #[test]
    fn provider_lists_match_lookup_methods() {
        assert_eq!(IP_LOOKUPS, &["dns", "stun"]);
        assert_eq!(
            providers_for_lookup("dns"),
            &["cloudflare", "google", "opendns"]
        );
        assert_eq!(
            providers_for_lookup("stun"),
            &["cloudflare", "google", "twilio"]
        );
        assert!(is_supported_provider("dns", "opendns"));
        assert!(!is_supported_provider("dns", "twilio"));
        assert!(is_supported_provider("stun", "twilio"));
        assert!(!is_supported_provider("stun", "opendns"));
        assert!(is_supported_provider("STUN", "Google"));
        assert!(is_known_provider("Twilio"));
        assert!(!is_known_provider("bogus"));
    }

    #[test]
    fn dns_query_parses_txt_response_over_udp() {
        let server = UdpSocket::bind("127.0.0.1:0").unwrap();
        server
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let addr = server.local_addr().unwrap();
        let handle = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = server.recv_from(&mut request).unwrap();
            let mut rdata = vec![9];
            rdata.extend_from_slice(b"192.0.2.7");
            let resp = fake_dns_response(&request[..n], 16, &rdata);
            server.send_to(&resp, peer).unwrap();
        });
        let ip = query_dns_server(addr, "whoami.example", 16, 3, Duration::from_secs(1)).unwrap();
        handle.join().unwrap();
        assert_eq!(ip, "192.0.2.7".parse::<IpAddr>().unwrap());
    }

    #[test]
    fn dns_query_falls_back_after_nodata_response() {
        let first = UdpSocket::bind("127.0.0.1:0").unwrap();
        let second = UdpSocket::bind("127.0.0.1:0").unwrap();
        first
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        second
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let addr1 = first.local_addr().unwrap();
        let addr2 = second.local_addr().unwrap();
        let h1 = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = first.recv_from(&mut request).unwrap();
            let resp = fake_dns_nodata(&request[..n]);
            first.send_to(&resp, peer).unwrap();
        });
        let h2 = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = second.recv_from(&mut request).unwrap();
            let resp = fake_dns_response(&request[..n], 1, &[192, 0, 2, 11]);
            second.send_to(&resp, peer).unwrap();
        });
        let ip = query_dns_servers(&[addr1, addr2], "ip.example", 1, 1).unwrap();
        h1.join().unwrap();
        h2.join().unwrap();
        assert_eq!(ip, "192.0.2.11".parse::<IpAddr>().unwrap());
    }

    #[test]
    fn dns_query_parses_aaaa_response_over_ipv6_loopback() {
        let Ok(server) = UdpSocket::bind("[::1]:0") else {
            return;
        };
        server
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let addr = server.local_addr().unwrap();
        let expected: Ipv6Addr = "2001:db8::7".parse().unwrap();
        let handle = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = server.recv_from(&mut request).unwrap();
            let resp = fake_dns_response(&request[..n], 28, &expected.octets());
            server.send_to(&resp, peer).unwrap();
        });
        let ip = query_dns_server(addr, "ip6.example", 28, 1, Duration::from_secs(1)).unwrap();
        handle.join().unwrap();
        assert_eq!(ip, IpAddr::V6(expected));
    }

    #[test]
    fn dns_query_parses_a_and_aaaa_answers() {
        let question = {
            let mut q = vec![0u8; 12];
            q[4..6].copy_from_slice(&1u16.to_be_bytes());
            q.extend(encode_dns_name("ip.example").unwrap());
            q.extend(1u16.to_be_bytes());
            q.extend(1u16.to_be_bytes());
            q
        };
        let a_resp = fake_dns_response(&question, 1, &[192, 0, 2, 8]);
        assert_eq!(
            parse_dns_response(&a_resp, 0, 1, 1),
            Some("192.0.2.8".parse().unwrap())
        );

        let mut question6 = question.clone();
        let qlen = question6.len();
        question6[qlen - 4..qlen - 2].copy_from_slice(&28u16.to_be_bytes());
        let v6: Ipv6Addr = "2001:db8::7".parse().unwrap();
        let aaaa_resp = fake_dns_response(&question6, 28, &v6.octets());
        assert_eq!(
            parse_dns_response(&aaaa_resp, 0, 28, 1),
            Some(IpAddr::V6(v6))
        );

        // Mismatched transaction id, rcode or truncated responses are rejected.
        assert_eq!(parse_dns_response(&a_resp, 1, 1, 1), None);
        let mut nxdomain = a_resp.clone();
        nxdomain[3] = 0x83;
        assert_eq!(parse_dns_response(&nxdomain, 0, 1, 1), None);
        let mut truncated = a_resp;
        truncated[2] |= 0x02;
        assert_eq!(parse_dns_response(&truncated, 0, 1, 1), None);
    }

    #[test]
    fn stun_query_parses_xor_mapped_address_over_udp() {
        let server = UdpSocket::bind("127.0.0.1:0").unwrap();
        server
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let addr = server.local_addr().unwrap();
        let handle = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = server.recv_from(&mut request).unwrap();
            let mut req_msg = Message::new();
            req_msg.write(&request[..n]).unwrap();
            assert_eq!(req_msg.typ, BINDING_REQUEST);
            let mut resp = Message::new();
            resp.transaction_id = req_msg.transaction_id;
            let xor = XorMappedAddress {
                ip: "192.0.2.9".parse().unwrap(),
                port: 4242,
            };
            resp.build(&[Box::new(BINDING_SUCCESS), Box::new(xor)])
                .unwrap();
            let raw = resp.marshal_binary().unwrap();
            server.send_to(&raw, peer).unwrap();
        });
        let ip = query_stun_server(addr, Duration::from_secs(1)).unwrap();
        handle.join().unwrap();
        assert_eq!(ip, "192.0.2.9".parse::<IpAddr>().unwrap());
    }

    #[test]
    fn stun_query_parses_ipv6_xor_mapped_address_over_ipv6_loopback() {
        let Ok(server) = UdpSocket::bind("[::1]:0") else {
            return;
        };
        server
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let addr = server.local_addr().unwrap();
        let mapped: Ipv6Addr = "2001:db8::9".parse().unwrap();
        let handle = std::thread::spawn(move || {
            let mut request = [0u8; 512];
            let (n, peer) = server.recv_from(&mut request).unwrap();
            let mut req_msg = Message::new();
            req_msg.write(&request[..n]).unwrap();
            let mut resp = Message::new();
            resp.transaction_id = req_msg.transaction_id;
            let xor = XorMappedAddress {
                ip: IpAddr::V6(mapped),
                port: 4242,
            };
            resp.build(&[Box::new(BINDING_SUCCESS), Box::new(xor)])
                .unwrap();
            let raw = resp.marshal_binary().unwrap();
            server.send_to(&raw, peer).unwrap();
        });
        let ip = query_stun_server(addr, Duration::from_secs(1)).unwrap();
        handle.join().unwrap();
        assert_eq!(ip, IpAddr::V6(mapped));
    }

    #[test]
    fn stun_response_rejects_mismatched_transaction_and_type() {
        let mut resp = Message::new();
        resp.transaction_id = TransactionId([7; 12]);
        let xor = XorMappedAddress {
            ip: "192.0.2.10".parse().unwrap(),
            port: 1,
        };
        resp.build(&[Box::new(BINDING_SUCCESS), Box::new(xor)])
            .unwrap();
        let raw = resp.marshal_binary().unwrap();
        assert_eq!(
            parse_stun_response(&raw, &TransactionId([7; 12])),
            Some("192.0.2.10".parse().unwrap())
        );
        assert_eq!(parse_stun_response(&raw, &TransactionId([8; 12])), None);

        let mut bad_type = Message::new();
        bad_type.transaction_id = TransactionId([7; 12]);
        let xor = XorMappedAddress {
            ip: "192.0.2.10".parse().unwrap(),
            port: 1,
        };
        bad_type
            .build(&[Box::new(BINDING_REQUEST), Box::new(xor)])
            .unwrap();
        assert_eq!(
            parse_stun_response(&bad_type.marshal_binary().unwrap(), &TransactionId([7; 12])),
            None
        );
    }
}
