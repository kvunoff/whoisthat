//go:build integration

package tunmode

import (
	"strings"
	"testing"

	appconfig "whoisthat-core/lib/AppConfig"
)

// WARP runs in userspace inside Xray with noKernelTun and reaches its ingress
// endpoints through the VPN carrier (dialerProxy). Core therefore passes only
// the carrier IPs to TUN and kill-switch, never the WARP endpoint. This test
// drives the low-level TUN manager and kill-switch scripts with carrier-only
// inputs and checks the resulting kernel route/nftables state in a throwaway
// netns, asserting WARP ingress IPs get no bypass route or allowlist entry. It
// neither spawns Xray nor sends packets; production Connect/ReloadRouting
// wiring is covered by mainproxy unit tests.
func TestNetnsWarpTunAndKillSwitchIsolation(t *testing.T) {
	enterTestNetns(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	appconfig.LoadConfig()

	const (
		tunName  = "wittestwarp"
		carrier4 = "198.51.100.10"
		warp4A   = "188.114.97.1"
		warp4B   = "162.159.192.1"
	)
	if err := appconfig.SetTunName(tunName); err != nil {
		t.Fatal(err)
	}
	if _, err := runScriptWithSh(`
set -e
ip link add phys0 type dummy
ip addr add 192.0.2.2/24 dev phys0
ip link set phys0 up
ip route add default via 192.0.2.1 dev phys0 metric 600
`); err != nil {
		t.Fatal(err)
	}

	var manager TunModeManager
	manager.Init()
	if err := manager.Start([]string{carrier4}, nil, DnsHijack{}); err != nil {
		t.Fatalf("TunModeManager.Start: %v", err)
	}
	drainStatus := func() {
		select {
		case <-manager.StatusChanged:
		default:
		}
	}
	t.Cleanup(func() {
		drainStatus()
		_ = manager.Stop()
	})

	arm := func() {
		t.Helper()
		if err := SetupKillSwitchBlock([]string{carrier4}, tunName, []string{"1.1.1.1"}); err != nil {
			t.Fatalf("SetupKillSwitchBlock: %v", err)
		}
	}
	arm()
	t.Cleanup(func() { _ = RemoveKillSwitchBlock() })

	assertRoutesAndFirewall := func(t *testing.T) {
		t.Helper()
		// Carrier gets a physical bypass route so the VPN tunnel itself does
		// not recurse; WARP ingress must follow the TUN default instead.
		carrierOut, err := runScriptWithSh("ip route get " + carrier4)
		if err != nil {
			t.Fatalf("ip route get carrier: %v", err)
		}
		if !strings.Contains(carrierOut, "dev phys0") {
			t.Errorf("carrier %s must use phys0, got: %s", carrier4, carrierOut)
		}
		for _, warpIP := range []string{warp4A, warp4B} {
			out, err := runScriptWithSh("ip route get " + warpIP)
			if err != nil {
				t.Fatalf("ip route get %s: %v", warpIP, err)
			}
			if !strings.Contains(out, "dev "+tunName) {
				t.Errorf("route to WARP ingress %s must go via %s, got: %s", warpIP, tunName, out)
			}
		}
		// WARP ingress IPs must not get a direct physical bypass route.
		mainRoutes, err := runScriptWithSh("ip route show dev phys0")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(mainRoutes, carrier4) {
			t.Errorf("missing carrier physical route %s: %s", carrier4, mainRoutes)
		}
		for _, warpIP := range []string{warp4A, warp4B} {
			if strings.Contains(mainRoutes, warpIP) {
				t.Errorf("WARP ingress %s must not have a direct physical bypass route: %s", warpIP, mainRoutes)
			}
		}

		armed, err := KillSwitchArmed()
		if err != nil || !armed {
			t.Fatalf("KillSwitchArmed = %v, %v; want true", armed, err)
		}
		rules, err := runScriptWithSh("nft list chain inet whoisthat_ks output")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rules, carrier4) || !strings.Contains(rules, `oifname "`+tunName+`" accept`) {
			t.Errorf("kill-switch missing carrier or TUN allow rules: %s", rules)
		}
		for _, warpIP := range []string{warp4A, warp4B} {
			if strings.Contains(rules, warpIP) {
				t.Errorf("kill-switch must not whitelist WARP endpoint %s for direct egress: %s", warpIP, rules)
			}
		}
	}
	// Must run in this goroutine: t.Run starts a new goroutine, which is not
	// locked to the thread that unshared into the test network namespace.
	assertRoutesAndFirewall(t)

	// Re-arming with the same carrier-only IP list (the kill-switch re-arm
	// input used on routing reloads) must not add WARP endpoints to either
	// TUN routes or the allowlist.
	arm()
	assertRoutesAndFirewall(t)

	// Proxy mode (no TUN): kill-switch armed with no TUN allow rule. WARP
	// ingress follows phys0 and must not be allowlisted; packet dropping is
	// not exercised here.
	drainStatus()
	if err := manager.Stop(); err != nil {
		t.Fatalf("manager.Stop: %v", err)
	}
	drainStatus()
	if err := SetupKillSwitchBlock([]string{carrier4}, "", []string{"1.1.1.1"}); err != nil {
		t.Fatalf("proxy-mode SetupKillSwitchBlock: %v", err)
	}
	out, err := runScriptWithSh("ip route get " + warp4A)
	if err != nil || !strings.Contains(out, "dev phys0") {
		t.Fatalf("proxy-mode route to WARP ingress should use phys0, got %q (%v)", out, err)
	}
	rules, err := runScriptWithSh("nft list chain inet whoisthat_ks output")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rules, warp4A) || strings.Contains(rules, warp4B) {
		t.Fatalf("proxy-mode kill-switch whitelisted a WARP ingress IP: %s", rules)
	}
	if !strings.Contains(rules, carrier4) {
		t.Fatalf("proxy-mode kill-switch lost carrier IP allow rule: %s", rules)
	}
}
