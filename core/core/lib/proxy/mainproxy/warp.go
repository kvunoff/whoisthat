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
	var activeRec *structs.WarpRecord
	if snap := p.getActiveWarp(); snap != nil && connected {
		rec := snap.record
		activeRec = &rec
	}
	active := activeRec != nil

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

	savedEnabled := false
	if found {
		savedEnabled = rec.Enabled
	}
	pending := false
	if connected {
		pending = savedEnabled != active || (savedEnabled && active && !reflect.DeepEqual(rec, *activeRec))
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

	res, err := utils.ResolveDomainNoFallback(ctx, host, dnsServers)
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
