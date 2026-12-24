package mainproxy

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"time"
	"unicode"

	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

// activeWarpSnapshot is the immutable WARP state of a running session.
// record is the saved DB record before endpoint resolution (so GetWarpState
// compares user intent against DB state without DNS drift causing Pending).
type activeWarpSnapshot struct {
	record          structs.WarpRecord
	resolvedProfile structs.WarpProfile
	bootstrapHosts  map[string][]string
}

type warpSnapshotBox struct {
	cur *activeWarpSnapshot
}

var warpResolveTimeout = 5 * time.Second

var resolveDomainStrict = utils.ResolveDomainNoFallback

// officialWarpIngressFallbacks are official Cloudflare WARP ingress IPs used
// only for engage.cloudflareclient.com endpoints when per-session routes to the
// single DNS A record blackhole WireGuard handshakes on some provider paths.
// The peer PublicKey still authenticates the server regardless of ingress IP.
const officialWarpHost = "engage.cloudflareclient.com"

var officialWarpIngressFallbacks = []string{"188.114.97.1", "188.114.96.1", "188.114.99.1"}

func (p *ProxyManager) getActiveWarp() *activeWarpSnapshot {
	v := p.activeWarp.Load()
	if v == nil {
		return nil
	}
	return v.(warpSnapshotBox).cur
}

func (p *ProxyManager) setActiveWarp(snap *activeWarpSnapshot) {
	p.activeWarp.Store(warpSnapshotBox{cur: snap})
}

func (p *ProxyManager) clearActiveWarp() {
	p.activeWarp.Store(warpSnapshotBox{})
}

// GetWarpState builds the client-safe WARP status without taking p.mu: it is
// called from GetApplicationState, which must never wait on a running Connect.
func (p *ProxyManager) GetWarpState() structs.WarpState {
	connected := p.GetStatus().Connection == "connected"
	snap := p.getActiveWarp()
	// The snapshot survives a reload swap, but Active is only true while a
	// replacement core is live (not mid-swap/reload-probe).
	active := snap != nil && connected && !p.reloading.Load()

	if p.DB == nil {
		return structs.WarpState{Active: active}
	}

	rec, found, err := p.DB.LoadWarp()
	if err != nil {
		return structs.WarpState{
			Active: active,
			Error:  safeWarpError(err),
		}
	}

	savedEnabled := found && rec.Enabled
	pending := false
	if connected {
		// Compare saved intent against the preserved session snapshot, not
		// Active, so a reload swap keeps real pending changes visible while
		// matching state does not briefly flip to pending.
		hasSnap := snap != nil
		pending = savedEnabled != hasSnap || (savedEnabled && hasSnap && !reflect.DeepEqual(rec, snap.record))
	}

	if !found {
		return structs.WarpState{
			Active:  active,
			Pending: pending,
		}
	}

	return structs.WarpState{
		Enabled:    rec.Enabled,
		Active:     active,
		Pending:    pending,
		Configured: true,
		Endpoint:   rec.Profile.Endpoint,
		Addresses:  append([]string(nil), rec.Profile.Addresses...),
		MTU:        rec.Profile.MTU,
	}
}

// safeWarpError strips control characters (including newlines and ANSI
// escapes) so error text from the database is safe to render in UI and logs.
func safeWarpError(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, err.Error())
	return strings.TrimSpace(s)
}

func mergeBootstrapHosts(base, extra map[string][]string) map[string][]string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make(map[string][]string, len(base)+len(extra))
	for k, ips := range base {
		out[k] = append([]string(nil), ips...)
	}
	for k, ips := range extra {
		if _, exists := out[k]; !exists {
			out[k] = append([]string(nil), ips...)
		}
	}
	return out
}

// resolveWarpProfileEndpoint resolves a domain WARP endpoint strictly through
// configured DNS servers (never the system resolver, which TUN would hijack).
// Literal IP endpoints pass through without DNS or a bootstrap entry.
func resolveWarpProfileEndpoint(profile structs.WarpProfile, dnsServers []string) (structs.WarpProfile, map[string][]string, error) {
	host, portStr, err := net.SplitHostPort(profile.Endpoint)
	if err != nil {
		return structs.WarpProfile{}, nil, fmt.Errorf("invalid warp endpoint: %w", err)
	}

	if ip := net.ParseIP(host); ip != nil {
		profile.Endpoint = net.JoinHostPort(ip.String(), portStr)
		return profile, nil, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), warpResolveTimeout)
	defer cancel()

	res, err := resolveDomainStrict(ctx, host, dnsServers)
	if err != nil {
		return structs.WarpProfile{}, nil, fmt.Errorf("warp endpoint resolve failed: %w", err)
	}
	if res == nil || (len(res.IPv4) == 0 && len(res.IPv6) == 0) {
		return structs.WarpProfile{}, nil, fmt.Errorf("warp endpoint resolve failed: no addresses found for %s", host)
	}

	profile.Endpoint = net.JoinHostPort(pickWarpIP(res), portStr)
	return profile, warpBootstrapForHost(host, res), nil
}

func pickWarpIP(res *utils.ResolvedIPs) string {
	if len(res.IPv4) > 0 {
		return res.IPv4[0]
	}
	return res.IPv6[0]
}

// resolveWarpForConnect resolves the profile endpoint for a new Connect under
// p.mu. Literal IPs and non-official domains never rotate. For the official
// engage.cloudflareclient.com domain the strict DNS IPs come first, followed by
// official Cloudflare ingress fallbacks (deduplicated), and consecutive connects
// rotate round-robin through them so a user stuck on a blackholed path only has
// to reconnect — without editing the imported file. The chosen literal endpoint
// is pinned in the session snapshot, so reloads keep using it.
func (p *ProxyManager) resolveWarpForConnect(profile structs.WarpProfile, dnsServers []string) (structs.WarpProfile, map[string][]string, error) {
	host, portStr, err := net.SplitHostPort(profile.Endpoint)
	if err != nil {
		return structs.WarpProfile{}, nil, fmt.Errorf("invalid warp endpoint: %w", err)
	}
	isOfficialDomain := net.ParseIP(host) == nil &&
		strings.TrimSuffix(strings.ToLower(host), ".") == officialWarpHost
	if !isOfficialDomain {
		return resolveWarpProfileEndpoint(profile, dnsServers)
	}

	// Still run the strict resolver for official domains: DNS failure stays
	// fail-closed, and bootstrap hosts carry the original domain's answers.
	ctx, cancel := context.WithTimeout(context.Background(), warpResolveTimeout)
	defer cancel()
	res, err := resolveDomainStrict(ctx, host, dnsServers)
	if err != nil {
		return structs.WarpProfile{}, nil, fmt.Errorf("warp endpoint resolve failed: %w", err)
	}
	if res == nil || (len(res.IPv4) == 0 && len(res.IPv6) == 0) {
		return structs.WarpProfile{}, nil, fmt.Errorf("warp endpoint resolve failed: no addresses found for %s", host)
	}

	ordered := append([]string{}, res.IPv4...)
	ordered = append(ordered, res.IPv6...)
	ordered = dedupIPs(ordered)
	ordered = dedupIPs(append(ordered, officialWarpIngressFallbacks...))

	chosen := ordered[int(p.warpConnectSeq%uint64(len(ordered)))]
	p.warpConnectSeq++

	profile.Endpoint = net.JoinHostPort(chosen, portStr)
	return profile, warpBootstrapForHost(host, res), nil
}

func warpBootstrapForHost(host string, res *utils.ResolvedIPs) map[string][]string {
	return map[string][]string{host: dedupIPs(append(append([]string{}, res.IPv4...), res.IPv6...))}
}

func dedupIPs(ips []string) []string {
	seen := make(map[string]bool, len(ips))
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		if ip != "" && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}
