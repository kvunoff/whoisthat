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
// candidates is the ordered list of resolved literal endpoints for this
// session so reloads can rotate without fresh DNS lookups.
type activeWarpSnapshot struct {
	record          structs.WarpRecord
	resolvedProfile structs.WarpProfile
	candidates      []string
	bootstrapHosts  map[string][]string
}

func warpProfileWithEndpoint(profile structs.WarpProfile, endpoint string) structs.WarpProfile {
	p := profile
	p.Endpoint = endpoint
	p.Addresses = append([]string(nil), profile.Addresses...)
	p.Reserved = append([]byte(nil), profile.Reserved...)
	p.AllowedIPs = append([]string(nil), profile.AllowedIPs...)
	return p
}

// warpReloadEndpoints orders the session's stored candidates for a reload:
// the pinned endpoint first, then the remaining candidates in their stored
// order (wrapping around from the pinned position when it is present).
func warpReloadEndpoints(snap *activeWarpSnapshot) []string {
	if snap == nil {
		return nil
	}
	pinned := snap.resolvedProfile.Endpoint
	if len(snap.candidates) == 0 {
		if pinned == "" {
			return nil
		}
		return []string{pinned}
	}
	out := make([]string, 0, len(snap.candidates))
	seen := make(map[string]bool, len(snap.candidates))
	add := func(ep string) {
		if ep != "" && !seen[ep] {
			seen[ep] = true
			out = append(out, ep)
		}
	}
	add(pinned)
	pinnedIdx := -1
	for i, ep := range snap.candidates {
		if ep == pinned {
			pinnedIdx = i
			break
		}
	}
	if pinnedIdx >= 0 {
		for k := 1; k < len(snap.candidates); k++ {
			add(snap.candidates[(pinnedIdx+k)%len(snap.candidates)])
		}
	} else {
		for _, ep := range snap.candidates {
			add(ep)
		}
	}
	return out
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
	// Load reloading first: a failed reload clears the snapshot and status
	// before clearing reloading, so this order cannot observe a stale
	// snapshot/connected pair with reloading already false.
	reloading := p.reloading.Load()
	connected := p.GetStatus().Connection == "connected"
	snap := p.getActiveWarp()
	// The snapshot survives a reload swap, but Active is only true while a
	// replacement core is live (not mid-swap/reload-probe).
	active := snap != nil && connected && !reloading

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

// resolveWarpCandidates resolves the saved profile endpoint into an ordered,
// deduplicated list of literal host:port endpoints for a Connect attempt.
// Literal IPs and non-official domains yield one candidate (no rotation); the
// official engage.cloudflareclient.com domain yields strict DNS answers
// followed by official Cloudflare ingress fallbacks. No fallback to the system
// resolver happens here. The caller chooses the starting index and advances
// warpConnectSeq only after a candidate passes the handshake probe.
func (p *ProxyManager) resolveWarpCandidates(profile structs.WarpProfile, dnsServers []string) ([]string, map[string][]string, error) {
	host, portStr, err := net.SplitHostPort(profile.Endpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid warp endpoint: %w", err)
	}
	isOfficialDomain := net.ParseIP(host) == nil &&
		strings.TrimSuffix(strings.ToLower(host), ".") == officialWarpHost
	if !isOfficialDomain {
		resolved, hosts, err := resolveWarpProfileEndpoint(profile, dnsServers)
		if err != nil {
			return nil, nil, err
		}
		return []string{resolved.Endpoint}, hosts, nil
	}

	// Still run the strict resolver for official domains: DNS failure stays
	// fail-closed, and bootstrap hosts carry the original domain's answers.
	ctx, cancel := context.WithTimeout(context.Background(), warpResolveTimeout)
	defer cancel()
	res, err := resolveDomainStrict(ctx, host, dnsServers)
	if err != nil {
		return nil, nil, fmt.Errorf("warp endpoint resolve failed: %w", err)
	}
	if res == nil || (len(res.IPv4) == 0 && len(res.IPv6) == 0) {
		return nil, nil, fmt.Errorf("warp endpoint resolve failed: no addresses found for %s", host)
	}

	ordered := append([]string{}, res.IPv4...)
	ordered = append(ordered, res.IPv6...)
	ordered = dedupIPs(ordered)
	ordered = dedupIPs(append(ordered, officialWarpIngressFallbacks...))
	candidates := make([]string, 0, len(ordered))
	for _, ip := range ordered {
		candidates = append(candidates, net.JoinHostPort(ip, portStr))
	}
	return candidates, warpBootstrapForHost(host, res), nil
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
