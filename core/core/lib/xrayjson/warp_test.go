package xrayjson

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"whoisthat-core/lib/xraymgr"
	"whoisthat-core/structs"
)

func warpTestProfile() structs.WarpProfile {
	return structs.WarpProfile{
		PrivateKey:    base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
		Addresses:     []string{"172.16.0.2/32", "2606:4700:110:8000::2/128"},
		PeerPublicKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)),
		Endpoint:      "162.159.192.1:2408",
		AllowedIPs:    []string{"0.0.0.0/0", "::/0"},
		MTU:           1280,
		KeepAlive:     25,
	}
}

func warpTestCarrier() map[string]interface{} {
	return map[string]interface{}{
		"tag":      "proxy",
		"protocol": "vless",
		"settings": map[string]interface{}{
			"vnext": []interface{}{map[string]interface{}{
				"address": "10.10.0.1",
				"port":    443,
				"users": []interface{}{map[string]interface{}{
					"id": "00000000-0000-0000-0000-000000000000", "encryption": "none",
				}},
			}},
		},
		"streamSettings": map[string]interface{}{"network": "tcp"},
	}
}

func warpTestBase() map[string]interface{} {
	return map[string]interface{}{
		"outbounds": []interface{}{
			warpTestCarrier(),
			map[string]interface{}{"tag": "direct", "protocol": "freedom"},
			map[string]interface{}{"tag": "block", "protocol": "blackhole"},
			map[string]interface{}{"tag": "dns-out", "protocol": "dns"},
		},
		"routing": map[string]interface{}{
			"rules": []interface{}{
				map[string]interface{}{"type": "field", "inboundTag": []interface{}{"api"}, "outboundTag": "api"},

				map[string]interface{}{"type": "field", "port": "53", "outboundTag": "proxy"},
				map[string]interface{}{"type": "field", "domain": []interface{}{"example.com"}, "outboundTag": "proxy"},
				map[string]interface{}{"type": "field", "domain": []interface{}{"direct.example.com"}, "outboundTag": "direct"},
				map[string]interface{}{"type": "field", "ip": []interface{}{"10.0.0.0/8"}, "outboundTag": "block"},
				map[string]interface{}{"type": "field", "inboundTag": []interface{}{"tun-in"}, "port": "53", "outboundTag": "dns-out"},
			},
		},
	}
}

func warpMustJSON(t *testing.T, value interface{}) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return data
}

func warpDecode(t *testing.T, data []byte) map[string]interface{} {
	t.Helper()
	var cfg map[string]interface{}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return cfg
}

func warpFindOutbound(t *testing.T, cfg map[string]interface{}, tag string) map[string]interface{} {
	t.Helper()
	for _, raw := range asSlice(cfg["outbounds"]) {
		ob, ok := raw.(map[string]interface{})
		if ok && ob["tag"] == tag {
			return ob
		}
	}
	t.Fatalf("outbound %q not found", tag)
	return nil
}

func warpRules(cfg map[string]interface{}) []interface{} {
	return asSlice(asMap(cfg["routing"])["rules"])
}

func warpCatchAllCount(cfg map[string]interface{}) int {
	count := 0
	for _, raw := range warpRules(cfg) {
		if rule, ok := raw.(map[string]interface{}); ok && isCatchAll(rule) {
			count++
		}
	}
	return count
}

func TestApplyWarpShareLink(t *testing.T) {
	profile := warpTestProfile()
	profile.PeerPreSharedKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	profile.Reserved = []byte{0, 1, 2}
	out, err := ApplyWarp(warpMustJSON(t, warpTestBase()), profile, "proxy")
	if err != nil {
		t.Fatalf("ApplyWarp: %v", err)
	}
	cfg := warpDecode(t, out)

	outbounds := asSlice(cfg["outbounds"])
	wantTags := []string{"proxy", "direct", "block", "dns-out", "warp-out"}
	if len(outbounds) != len(wantTags) {
		t.Fatalf("outbounds count = %d, want %d", len(outbounds), len(wantTags))
	}
	for i, want := range wantTags {
		ob := outbounds[i].(map[string]interface{})
		if ob["tag"] != want {
			t.Fatalf("outbounds[%d] tag = %v, want %q", i, ob["tag"], want)
		}
	}

	warpOut := warpFindOutbound(t, cfg, "warp-out")
	settings := asMap(warpOut["settings"])
	if settings["noKernelTun"] != true {
		t.Errorf("noKernelTun = %v, want true", settings["noKernelTun"])
	}
	if settings["mtu"] != float64(1280) {
		t.Errorf("mtu = %v, want 1280", settings["mtu"])
	}
	if _, exists := settings["domainStrategy"]; exists {
		t.Error("wireguard settings must not contain domainStrategy")
	}
	if settings["reserved"] != "AAEC" {
		t.Errorf("reserved = %v, want AAEC (base64 of 0,1,2)", settings["reserved"])
	}
	peers := asSlice(settings["peers"])
	if len(peers) != 1 {
		t.Fatalf("peers count = %d", len(peers))
	}
	peer := peers[0].(map[string]interface{})
	if peer["preSharedKey"] != profile.PeerPreSharedKey {
		t.Errorf("preSharedKey = %v", peer["preSharedKey"])
	}
	sockopt := asMap(asMap(warpOut["streamSettings"])["sockopt"])
	if sockopt["dialerProxy"] != "proxy" {
		t.Errorf("sockopt.dialerProxy = %v, want proxy", sockopt["dialerProxy"])
	}
	if _, exists := sockopt["mark"]; exists {
		t.Error("warp-out sockopt must not set mark")
	}

	rules := warpRules(cfg)
	if len(rules) != 7 {
		t.Fatalf("rules count = %d, want 7 (6 rewritten + catch-all)", len(rules))
	}
	wantTargets := []string{"api", "warp-out", "warp-out", "direct", "block", "dns-out"}
	for i, want := range wantTargets {
		rule := rules[i].(map[string]interface{})
		if rule["outboundTag"] != want {
			t.Errorf("rule %d outboundTag = %v, want %q", i, rule["outboundTag"], want)
		}
	}
	last := rules[len(rules)-1].(map[string]interface{})
	if last["type"] != "field" || last["network"] != "tcp,udp" || last["outboundTag"] != "warp-out" {
		t.Errorf("terminal catch-all = %#v", last)
	}
	if warpCatchAllCount(cfg) != 1 {
		t.Errorf("catch-all count = %d, want 1", warpCatchAllCount(cfg))
	}

	if _, err := ApplyWarp(out, profile, "proxy"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "warp") {
		t.Fatalf("second ApplyWarp must fail with warp error, got %v", err)
	}
}

func TestApplyWarpMinimalProfileDefaultsAndCopy(t *testing.T) {
	profile := warpTestProfile()
	profile.AllowedIPs = nil
	profile.Reserved = nil
	out, err := ApplyWarp(warpMustJSON(t, warpTestBase()), profile, "proxy")
	if err != nil {
		t.Fatalf("ApplyWarp: %v", err)
	}
	if profile.AllowedIPs != nil {
		t.Fatalf("caller profile mutated: AllowedIPs = %v", profile.AllowedIPs)
	}
	cfg := warpDecode(t, out)
	settings := asMap(warpFindOutbound(t, cfg, "warp-out")["settings"])
	peer := asSlice(settings["peers"])[0].(map[string]interface{})
	allowed := asStringSlice(peer["allowedIPs"])
	if !reflect.DeepEqual(allowed, []string{"0.0.0.0/0", "::/0"}) {
		t.Errorf("default allowedIPs = %v", allowed)
	}
	if _, exists := settings["reserved"]; exists {
		t.Error("reserved must be omitted when empty")
	}
	if _, exists := peer["preSharedKey"]; exists {
		t.Error("preSharedKey must be omitted when empty")
	}
}

func TestApplyWarpCatchAllCases(t *testing.T) {
	profile := warpTestProfile()

	t.Run("missing routing creates rules", func(t *testing.T) {
		base := warpTestBase()
		delete(base, "routing")
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		cfg := warpDecode(t, out)
		rules := warpRules(cfg)
		if len(rules) != 1 || !isCatchAll(rules[0].(map[string]interface{})) {
			t.Fatalf("rules = %#v, want one catch-all", rules)
		}
		last := rules[0].(map[string]interface{})
		if last["network"] != "tcp,udp" || last["outboundTag"] != "warp-out" {
			t.Fatalf("catch-all = %#v", last)
		}
		if _, exists := asMap(cfg["routing"])["domainStrategy"]; exists {
			t.Error("routing without domainStrategy must not gain one")
		}
	})

	t.Run("existing direct catch-all keeps priority", func(t *testing.T) {
		base := warpTestBase()
		rules := asSlice(asMap(base["routing"])["rules"])
		directCatchAll := map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "direct"}
		asMap(base["routing"])["rules"] = append([]interface{}{directCatchAll}, rules...)
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		cfg := warpDecode(t, out)
		if warpCatchAllCount(cfg) != 1 || len(warpRules(cfg)) != 7 {
			t.Fatalf("catch-all count=%d rules=%d", warpCatchAllCount(cfg), len(warpRules(cfg)))
		}
		if warpRules(cfg)[0].(map[string]interface{})["outboundTag"] != "direct" {
			t.Error("direct catch-all must remain first")
		}
	})

	t.Run("existing carrier catch-all rewritten once", func(t *testing.T) {
		base := warpTestBase()
		rules := asSlice(asMap(base["routing"])["rules"])
		asMap(base["routing"])["rules"] = append(rules, map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "proxy"})
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		cfg := warpDecode(t, out)
		gotRules := warpRules(cfg)
		last := gotRules[len(gotRules)-1].(map[string]interface{})
		if last["outboundTag"] != "warp-out" || len(gotRules) != 7 || warpCatchAllCount(cfg) != 1 {
			t.Fatalf("catch-all rewrite wrong: last=%#v count=%d catchAlls=%d", last, len(gotRules), warpCatchAllCount(cfg))
		}
	})

	t.Run("array network catch-all recognized", func(t *testing.T) {
		base := warpTestBase()
		rules := asSlice(asMap(base["routing"])["rules"])
		asMap(base["routing"])["rules"] = append(rules, map[string]interface{}{"network": []interface{}{"tcp", "udp"}, "outboundTag": "proxy"})
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		if cfg := warpDecode(t, out); len(warpRules(cfg)) != 7 {
			t.Fatalf("unexpected extra catch-all: %#v", warpRules(cfg))
		}
	})

	t.Run("default direct without catch-all adds none", func(t *testing.T) {
		base := warpTestBase()
		outbounds := asSlice(base["outbounds"])
		// Move freedom ahead of proxy while keeping carrierTag = proxy.
		base["outbounds"] = append([]interface{}{outbounds[1]}, append([]interface{}{outbounds[0]}, outbounds[2:]...)...)
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		cfg := warpDecode(t, out)
		if warpCatchAllCount(cfg) != 0 {
			t.Fatalf("unexpected catch-all with default direct: %#v", warpRules(cfg))
		}
		// Explicit proxy rules still go through WARP.
		if warpRules(cfg)[1].(map[string]interface{})["outboundTag"] != "warp-out" {
			t.Error("explicit carrier rule must be rewritten even with default direct")
		}
	})

	t.Run("default direct with direct catch-all preserved", func(t *testing.T) {
		base := warpTestBase()
		outbounds := asSlice(base["outbounds"])
		base["outbounds"] = append([]interface{}{outbounds[1]}, append([]interface{}{outbounds[0]}, outbounds[2:]...)...)
		rules := asSlice(asMap(base["routing"])["rules"])
		asMap(base["routing"])["rules"] = append(rules, map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "direct"})
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		cfg := warpDecode(t, out)
		last := warpRules(cfg)[len(warpRules(cfg))-1].(map[string]interface{})
		if last["outboundTag"] != "direct" || warpCatchAllCount(cfg) != 1 {
			t.Fatalf("direct catch-all not preserved: %#v", last)
		}
	})
}

func TestApplyWarpCarrierAndTagErrors(t *testing.T) {
	profile := warpTestProfile()

	t.Run("multi proxy rejected with catch-all", func(t *testing.T) {
		base := warpTestBase()
		second := warpTestCarrier()
		second["tag"] = "proxy-2"
		base["outbounds"] = append(asSlice(base["outbounds"]), second)
		rules := asSlice(asMap(base["routing"])["rules"])
		asMap(base["routing"])["rules"] = append(rules, map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "proxy"})
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(err.Error(), "multi-outbound") {
			t.Fatalf("multi proxy error = %v", err)
		}
	})

	t.Run("custom single tag accepted", func(t *testing.T) {
		base := warpTestBase()
		warpFindOutbound(t, base, "proxy")["tag"] = "hk-node"
		for _, raw := range asSlice(asMap(base["routing"])["rules"]) {
			r := raw.(map[string]interface{})
			if r["outboundTag"] == "proxy" {
				r["outboundTag"] = "hk-node"
			}
		}
		out, err := ApplyWarp(warpMustJSON(t, base), profile, "hk-node")
		if err != nil {
			t.Fatalf("ApplyWarp custom tag: %v", err)
		}
		sockopt := asMap(asMap(warpFindOutbound(t, warpDecode(t, out), "warp-out")["streamSettings"])["sockopt"])
		if sockopt["dialerProxy"] != "hk-node" {
			t.Errorf("dialerProxy = %v", sockopt["dialerProxy"])
		}
	})

	for _, bad := range []string{"", "other", "direct", "block", "dns-out", "api", "loopback", "warp-out", "whoisthat-user-proxy"} {
		t.Run("bad carrierTag "+bad, func(t *testing.T) {
			if _, err := ApplyWarp(warpMustJSON(t, warpTestBase()), profile, bad); err == nil {
				t.Fatalf("carrierTag %q must be rejected", bad)
			}
		})
	}

	t.Run("untagged non-service rejected", func(t *testing.T) {
		base := warpTestBase()
		outbounds := asSlice(base["outbounds"])
		outbounds[0] = map[string]interface{}{"protocol": "vless", "settings": map[string]interface{}{}}
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(err.Error(), "tag") {
			t.Fatalf("untagged error = %v", err)
		}
	})

	t.Run("duplicate outbound tag rejected", func(t *testing.T) {
		base := warpTestBase()
		dup := map[string]interface{}{"tag": "direct", "protocol": "freedom"}
		base["outbounds"] = append(asSlice(base["outbounds"]), dup)
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("duplicate tag error = %v", err)
		}
	})

	t.Run("existing warp-out outbound rejected", func(t *testing.T) {
		base := warpTestBase()
		base["outbounds"] = append(asSlice(base["outbounds"]), map[string]interface{}{"tag": "warp-out", "protocol": "freedom"})
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "warp") {
			t.Fatalf("existing warp-out error = %v", err)
		}
	})

	t.Run("invalid JSON rejected", func(t *testing.T) {
		if _, err := ApplyWarp([]byte(`{"outbounds":`), profile, "proxy"); err == nil {
			t.Fatal("invalid JSON must fail")
		}
	})

	t.Run("invalid profile wrapped", func(t *testing.T) {
		bad := profile
		bad.PrivateKey = "invalid-key"
		_, err := ApplyWarp(warpMustJSON(t, warpTestBase()), bad, "proxy")
		if err == nil || !strings.Contains(err.Error(), "invalid warp profile") {
			t.Fatalf("invalid profile error = %v", err)
		}
	})
}

func TestApplyWarpRoutingAndBalancerRejects(t *testing.T) {
	profile := warpTestProfile()
	mutateRouting := func(fn func(r map[string]interface{})) []byte {
		base := warpTestBase()
		fn(asMap(base["routing"]))
		return warpMustJSON(t, base)
	}

	cases := map[string][]byte{
		"rule outboundTag warp-out": mutateRouting(func(r map[string]interface{}) {
			r["rules"] = []interface{}{map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "warp-out"}}
		}),
		"rule balancerTag warp-out": mutateRouting(func(r map[string]interface{}) {
			r["rules"] = []interface{}{map[string]interface{}{"type": "field", "network": "tcp,udp", "balancerTag": "warp-out"}}
		}),
		"rule balancerTag proxy-balancer": mutateRouting(func(r map[string]interface{}) {
			r["rules"] = []interface{}{map[string]interface{}{"type": "field", "domain": []interface{}{"example.com"}, "balancerTag": "proxy-balancer"}}
		}),
		"balancer tag warp-out": mutateRouting(func(r map[string]interface{}) {
			r["balancers"] = []interface{}{map[string]interface{}{"tag": "warp-out", "selector": []interface{}{"other"}}}
		}),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ApplyWarp(raw, profile, "proxy"); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	for name, mutate := range map[string]func(map[string]interface{}){
		"non-object rule": func(r map[string]interface{}) {
			r["rules"] = []interface{}{"not-an-object"}
		},
		"non-object balancer": func(r map[string]interface{}) {
			r["balancers"] = []interface{}{42}
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ApplyWarp(mutateRouting(mutate), profile, "proxy"); err == nil || !strings.Contains(err.Error(), "not an object") {
				t.Fatalf("error = %v, want not-an-object rejection", err)
			}
		})
	}

	selectors := []interface{}{
		"proxy", "", ",", "proxy,direct", "warp",
		[]interface{}{"proxy"}, []interface{}{"warp"}, []interface{}{""}, nil, 42,
	}
	for _, sel := range selectors {
		base := warpTestBase()
		asMap(base["routing"])["balancers"] = []interface{}{
			map[string]interface{}{"tag": "b1", "selector": sel},
		}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Errorf("selector %#v must be rejected", sel)
		}
	}

	for _, fallback := range []string{"proxy", "warp-out"} {
		base := warpTestBase()
		asMap(base["routing"])["balancers"] = []interface{}{
			map[string]interface{}{"tag": "b1", "selector": "nonexistent-prefix", "fallbackTag": fallback},
		}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Errorf("fallbackTag %q must be rejected", fallback)
		}
	}

	t.Run("safe unused selector and fallback allowed", func(t *testing.T) {
		base := warpTestBase()
		asMap(base["routing"])["balancers"] = []interface{}{
			map[string]interface{}{"tag": "b1", "selector": "nonexistent-prefix", "fallbackTag": "direct"},
		}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err != nil {
			t.Fatalf("safe balancer rejected: %v", err)
		}
	})

	for _, script := range []interface{}{"function route() { return 'proxy'; }", []interface{}{"return 'proxy'"}, map[string]interface{}{"src": "x"}} {
		base := warpTestBase()
		// Plan regression: script + domainStrategy null + default direct + empty rules.
		outbounds := asSlice(base["outbounds"])
		base["outbounds"] = append([]interface{}{outbounds[1]}, append([]interface{}{outbounds[0]}, outbounds[2:]...)...)
		base["routing"] = map[string]interface{}{"domainStrategy": nil, "script": script, "rules": []interface{}{}}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil || !strings.Contains(err.Error(), "script") {
			t.Errorf("routing.script %#v must be rejected, got %v", script, err)
		}
	}
}

func TestApplyWarpProtocolAndTransportAllowlists(t *testing.T) {
	profile := warpTestProfile()

	for _, proto := range []string{"vless", "vmess", "trojan", "shadowsocks", "socks"} {
		base := warpTestBase()
		ob := warpTestCarrier()
		ob["protocol"] = proto
		base["outbounds"].([]interface{})[0] = ob
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err != nil {
			t.Errorf("protocol %q rejected: %v", proto, err)
		}
	}

	for _, proto := range []string{"http", "h2", "wireguard", "hysteria", "hysteria2", "unknown-proto"} {
		base := warpTestBase()
		ob := warpTestCarrier()
		ob["protocol"] = proto
		base["outbounds"].([]interface{})[0] = ob
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Errorf("protocol %q must be rejected", proto)
		}
	}

	for _, network := range []string{"", "tcp", "raw", "ws", "websocket", "grpc", "httpupgrade", "xhttp", "splithttp"} {
		base := warpTestBase()
		stream := map[string]interface{}{}
		if network != "" {
			stream["network"] = network
		}
		warpTestCarrierIn(base)["streamSettings"] = stream
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err != nil {
			t.Errorf("transport %q rejected: %v", network, err)
		}
	}

	for _, network := range []string{"quic", "kcp", "hysteria", "h3", "http", "h2", "masque", "unknown-net"} {
		base := warpTestBase()
		warpTestCarrierIn(base)["streamSettings"] = map[string]interface{}{"network": network}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Errorf("transport %q must be rejected", network)
		}
	}

	methodCases := []struct {
		network, method string
		wantOK          bool
	}{
		{"tcp", "kcp", false},
		{"tcp", "hysteria", false},
		{"ws", "xhttp", true},
		{"quic", "tcp", true}, // Effective method overrides network.
	}
	for _, tc := range methodCases {
		base := warpTestBase()
		warpTestCarrierIn(base)["streamSettings"] = map[string]interface{}{"network": tc.network, "method": tc.method}
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if (err == nil) != tc.wantOK {
			t.Errorf("network=%q method=%q err=%v, wantOK=%v", tc.network, tc.method, err, tc.wantOK)
		}
	}
}

func warpTestCarrierIn(base map[string]interface{}) map[string]interface{} {
	return asSlice(base["outbounds"])[0].(map[string]interface{})
}

func TestApplyWarpXHTTPTransportChecks(t *testing.T) {
	profile := warpTestProfile()
	withStream := func(stream map[string]interface{}) []byte {
		base := warpTestBase()
		warpTestCarrierIn(base)["streamSettings"] = stream
		return warpMustJSON(t, base)
	}

	for _, alpn := range []interface{}{"h3", "h3,h2", []interface{}{"h3", "h2"}, []interface{}{"h3"}} {
		for _, network := range []string{"xhttp", "splithttp"} {
			stream := map[string]interface{}{"network": network, "tlsSettings": map[string]interface{}{"alpn": alpn}}
			if _, err := ApplyWarp(withStream(stream), profile, "proxy"); err == nil {
				t.Errorf("%s alpn %#v must be rejected", network, alpn)
			}
		}
	}
	for _, alpn := range []interface{}{"h2", "http/1.1", []interface{}{"h2"}} {
		stream := map[string]interface{}{"network": "xhttp", "tlsSettings": map[string]interface{}{"alpn": alpn}}
		if _, err := ApplyWarp(withStream(stream), profile, "proxy"); err != nil {
			t.Errorf("safe alpn %#v rejected: %v", alpn, err)
		}
	}
	if _, err := ApplyWarp(withStream(map[string]interface{}{"network": "splithttp"}), profile, "proxy"); err != nil {
		t.Errorf("splithttp without tlsSettings rejected: %v", err)
	}
	if _, err := ApplyWarp(withStream(map[string]interface{}{
		"network": "tcp", "xhttpSettings": map[string]interface{}{},
		"tlsSettings": map[string]interface{}{"alpn": []interface{}{"h3"}},
	}), profile, "proxy"); err == nil {
		t.Error("xhttpSettings present with ALPN h3 must be rejected even on network tcp")
	}

	extraJSON, _ := json.Marshal(map[string]interface{}{"downloadSettings": map[string]interface{}{"network": "h3"}})
	downloadCases := []map[string]interface{}{
		{"xhttpSettings": map[string]interface{}{"downloadSettings": map[string]interface{}{"address": "10.0.0.2"}}},
		{"splithttpSettings": map[string]interface{}{"downloadSettings": map[string]interface{}{}}},
		{"xhttpSettings": map[string]interface{}{"extra": map[string]interface{}{"downloadSettings": map[string]interface{}{}}}},
		{"splithttpSettings": map[string]interface{}{"extra": map[string]interface{}{"nested": map[string]interface{}{"downloadSettings": map[string]interface{}{}}}}},
		{"xhttpSettings": map[string]interface{}{"extra": string(extraJSON)}},
	}
	for i, extra := range downloadCases {
		stream := map[string]interface{}{"network": "xhttp"}
		for k, v := range extra {
			stream[k] = v
		}
		if _, err := ApplyWarp(withStream(stream), profile, "proxy"); err == nil {
			t.Errorf("downloadSettings case %d must be rejected", i)
		}
	}
	// Both xhttpSettings and splithttpSettings are inspected for a xhttp carrier.
	if _, err := ApplyWarp(withStream(map[string]interface{}{
		"network":           "xhttp",
		"xhttpSettings":     map[string]interface{}{"path": "/ok"},
		"splithttpSettings": map[string]interface{}{"extra": string(extraJSON)},
	}), profile, "proxy"); err == nil {
		t.Error("splithttpSettings downloadSettings must fail xhttp carrier too")
	}
	// Non-JSON text that merely mentions the key name is not downloadSettings.
	if _, err := ApplyWarp(withStream(map[string]interface{}{
		"network": "xhttp", "xhttpSettings": map[string]interface{}{"extra": "mention downloadSettings in text"},
	}), profile, "proxy"); err != nil {
		t.Errorf("plain extra string rejected: %v", err)
	}
}

func TestApplyWarpForeignChaining(t *testing.T) {
	profile := warpTestProfile()

	t.Run("dialerProxy to carrier rejected on service outbound", func(t *testing.T) {
		base := warpTestBase()
		dnsOut := warpFindOutbound(t, base, "dns-out")
		dnsOut["streamSettings"] = map[string]interface{}{"sockopt": map[string]interface{}{"dialerProxy": "proxy"}}
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(err.Error(), "dialerProxy") {
			t.Fatalf("foreign dialerProxy error = %v", err)
		}
	})

	t.Run("proxySettings tag to carrier rejected", func(t *testing.T) {
		base := warpTestBase()
		dnsOut := warpFindOutbound(t, base, "dns-out")
		dnsOut["proxySettings"] = map[string]interface{}{"tag": "proxy"}
		_, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err == nil || !strings.Contains(err.Error(), "proxySettings") {
			t.Fatalf("foreign proxySettings error = %v", err)
		}
	})

	t.Run("dialerProxy to other outbound allowed by this check", func(t *testing.T) {
		base := warpTestBase()
		dnsOut := warpFindOutbound(t, base, "dns-out")
		dnsOut["streamSettings"] = map[string]interface{}{"sockopt": map[string]interface{}{"dialerProxy": "direct"}}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err != nil {
			t.Fatalf("unrelated dialerProxy rejected: %v", err)
		}
	})
}

func TestApplyWarpAntiDPIOrder(t *testing.T) {
	opts := Options{
		AntiDPI: structs.AntiDPIConfig{
			Fragment: structs.AntiDPIFragment{Enabled: true, Packets: "tlshello", Length: "100-200", Interval: "10-20"},
			Noise:    structs.AntiDPINoise{Enabled: true, Type: "rand", Delay: "10-16"},
		},
	}
	prepared, err := Prepare(warpMustJSON(t, warpTestBase()), opts)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	out, err := ApplyWarp(prepared.Config, warpTestProfile(), "proxy")
	if err != nil {
		t.Fatalf("ApplyWarp: %v", err)
	}
	cfg := warpDecode(t, out)
	proxyStream := asMap(warpFindOutbound(t, cfg, "proxy")["streamSettings"])
	if len(asMap(proxyStream["finalmask"])) == 0 {
		t.Fatal("carrier must keep its anti-DPI masks")
	}
	warpStream := asMap(warpFindOutbound(t, cfg, "warp-out")["streamSettings"])
	if _, exists := warpStream["finalmask"]; exists {
		t.Error("warp-out must not receive anti-DPI masks")
	}
}

func TestStringListBalancerSelectorNonWarp(t *testing.T) {
	cases := []struct {
		value interface{}
		want  []string
	}{
		{"proxy", []string{"proxy"}},
		{"", []string{""}},
		{",", []string{"", ""}},
		{"proxy,direct", []string{"proxy", "direct"}},
		{[]interface{}{"proxy", "direct"}, []string{"proxy", "direct"}},
		{[]string{"proxy"}, []string{"proxy"}},
	}
	for _, tc := range cases {
		if got := asStringSlice(tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("asStringSlice(%#v) = %#v, want %#v", tc.value, got, tc.want)
		}
	}

	outbounds := []interface{}{
		map[string]interface{}{"tag": "proxy", "protocol": "vless"},
		map[string]interface{}{"tag": "direct", "protocol": "freedom"},
	}
	for _, tc := range []struct {
		selector string
		want     bool
	}{
		{"proxy", true}, {"", false}, {",", false}, {"proxy,direct", false},
	} {
		balancers := []interface{}{map[string]interface{}{"tag": "b", "selector": tc.selector}}
		if got := balancerSelectsOnlyProxy(balancers, outbounds, "b", []string{"proxy"}); got != tc.want {
			t.Errorf("balancerSelectsOnlyProxy(%q) = %v, want %v", tc.selector, got, tc.want)
		}
	}

	for _, tc := range []struct {
		selector string
		want     string
	}{
		{"proxy", "Provider_Main"},
		{"", "whoisthat-user-proxy"},
		{",", "whoisthat-user-proxy"},
		{"proxy,direct", "whoisthat-user-proxy"},
	} {
		raw := jsonTestProvider(
			`[{"tag":"proxy-a","protocol":"vless"},{"tag":"proxy-b","protocol":"vless"},{"tag":"direct","protocol":"freedom"}]`,
			`[{"type":"field","network":"tcp,udp","balancerTag":"Provider_Main"}]`,
			`[{"tag":"Provider_Main","selector":`+mustQuoteString(tc.selector)+`}]`,
		)
		manual, _ := jsonTestPrepareManual(t, raw, structs.RoutingRule{
			Enabled: true, Type: "field", Domain: "example.com", OutboundTag: "proxy",
		})
		if manual["balancerTag"] != tc.want {
			t.Errorf("selector %q manual rule = %#v, want balancerTag %q", tc.selector, manual, tc.want)
		}
	}
}

func mustQuoteString(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func TestWarpConfigWithXray(t *testing.T) {
	requirePin := os.Getenv("WHOISTHAT_XRAY_REQUIRE_PIN") == "1" || os.Getenv("WHOISTHAT_XRAY_REQUIRE_PIN") == "true"
	bin := xrayBinary()
	if bin == "" {
		if requirePin {
			t.Fatal("xray binary not found and WHOISTHAT_XRAY_REQUIRE_PIN is set")
		}
		t.Skip("xray binary not found; set WHOISTHAT_XRAY_BIN or run make test-xray")
	}
	matches, actual, err := xraymgr.CheckBinaryVersion(bin, xraymgr.PinnedVersion)
	if err != nil || !matches {
		if requirePin {
			t.Fatalf("pinned Xray %s required, got version %q (err=%v)", xraymgr.PinnedVersion, actual, err)
		}
		t.Skipf("xray version %q (err=%v) does not match pinned %s", actual, err, xraymgr.PinnedVersion)
	}

	profile := warpTestProfile()
	withEndpoint := func(ep string) structs.WarpProfile {
		p := profile
		p.Endpoint = ep
		return p
	}
	withReserved := profile
	withReserved.Reserved = []byte{0, 1, 2}

	shareRules := warpTestBase()
	happBase := warpTestBase()
	happBase["inbounds"] = []interface{}{
		map[string]interface{}{"tag": "remote-dns", "protocol": "socks", "port": 10808},
		map[string]interface{}{"tag": "domestic-dns", "protocol": "socks", "port": 10809},
	}
	happBase["routing"] = map[string]interface{}{"rules": []interface{}{
		map[string]interface{}{"type": "field", "inboundTag": []interface{}{"remote-dns"}, "outboundTag": "proxy"},
		map[string]interface{}{"type": "field", "inboundTag": []interface{}{"domestic-dns"}, "outboundTag": "direct"},
	}}

	minimal := map[string]interface{}{"outbounds": []interface{}{warpTestCarrier()}}
	directCatch := warpTestBase()
	directRules := asSlice(asMap(directCatch["routing"])["rules"])
	asMap(directCatch["routing"])["rules"] = append([]interface{}{
		map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "direct"},
	}, directRules...)

	xhttpH2 := warpTestCarrier()
	xhttpH2["streamSettings"] = map[string]interface{}{
		"network": "xhttp", "method": "xhttp", "security": "tls",
		"tlsSettings":   map[string]interface{}{"serverName": "example.com", "alpn": "h2"},
		"xhttpSettings": map[string]interface{}{"path": "/xhttp"},
	}
	xhttpBase := warpTestBase()
	xhttpBase["outbounds"].([]interface{})[0] = xhttpH2

	cases := []struct {
		name    string
		base    map[string]interface{}
		profile structs.WarpProfile
	}{
		{"share-link legacy rewrite and catch-all", shareRules, profile},
		{"Happ DNS rules", happBase, profile},
		{"reserved and no reserved", warpTestBase(), withReserved},
		{"IPv6 endpoint", warpTestBase(), withEndpoint("[2001:db8::1]:2408")},
		{"existing direct catch-all", directCatch, profile},
		{"xhttp ALPN h2 carrier", xhttpBase, profile},
		{"minimal config without routing", minimal, profile},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ApplyWarp(warpMustJSON(t, tc.base), tc.profile, "proxy")
			if err != nil {
				t.Fatalf("ApplyWarp: %v", err)
			}
			got, err = ApplyWarpProbe(got, 31082)
			if err != nil {
				t.Fatalf("ApplyWarpProbe: %v", err)
			}
			cfg := warpDecode(t, got)
			settings := asMap(warpFindOutbound(t, cfg, "warp-out")["settings"])
			if _, exists := settings["domainStrategy"]; exists {
				t.Fatal("wireguard settings contains domainStrategy")
			}
			if settings["noKernelTun"] != true {
				t.Fatal("wireguard settings noKernelTun != true")
			}
			assertProbeInboundAndRule(t, cfg, 31082)
			if err := runXrayTest(t, bin, got); err != nil {
				t.Fatalf("xray run -test rejected config: %v", err)
			}
		})
	}

	t.Run("all allowed carrier protocols pass preflight", func(t *testing.T) {
		settingsByProto := map[string]map[string]interface{}{
			"vless": warpTestCarrier()["settings"].(map[string]interface{}),
			"vmess": {"vnext": []interface{}{map[string]interface{}{
				"address": "10.10.0.1", "port": 443,
				"users": []interface{}{map[string]interface{}{"id": "00000000-0000-0000-0000-000000000000", "security": "auto"}},
			}}},
			"trojan":      {"servers": []interface{}{map[string]interface{}{"address": "10.10.0.1", "port": 443, "password": "pw"}}},
			"shadowsocks": {"servers": []interface{}{map[string]interface{}{"address": "10.10.0.1", "port": 443, "method": "aes-256-gcm", "password": "pw"}}},
			"socks":       {"servers": []interface{}{map[string]interface{}{"address": "10.10.0.1", "port": 1080}}},
		}
		for proto, settings := range settingsByProto {
			ob := warpTestCarrier()
			ob["protocol"] = proto
			ob["settings"] = settings
			base := map[string]interface{}{"outbounds": []interface{}{ob, map[string]interface{}{"tag": "direct", "protocol": "freedom"}}}
			got, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
			if err != nil {
				t.Fatalf("%s ApplyWarp: %v", proto, err)
			}
			got, err = ApplyWarpProbe(got, 31082)
			if err != nil {
				t.Fatalf("%s ApplyWarpProbe: %v", proto, err)
			}
			if err := runXrayTest(t, bin, got); err != nil {
				t.Errorf("%s xray run -test: %v", proto, err)
			}
		}
	})

	t.Run("single-proxy managed config via Prepare with custom tag", func(t *testing.T) {
		provider := map[string]interface{}{
			"outbounds": []interface{}{
				map[string]interface{}{
					"tag":      "node-a",
					"protocol": "vless",
					"settings": map[string]interface{}{
						"vnext": []interface{}{map[string]interface{}{
							"address": "10.10.0.5", "port": 443,
							"users": []interface{}{map[string]interface{}{"id": "00000000-0000-0000-0000-000000000000", "encryption": "none"}},
						}},
					},
					"streamSettings": map[string]interface{}{"network": "tcp", "security": "none"},
				},
				map[string]interface{}{"tag": "direct", "protocol": "freedom"},
			},
			"routing": map[string]interface{}{"rules": []interface{}{
				map[string]interface{}{"type": "field", "network": "tcp,udp", "outboundTag": "node-a"},
			}},
		}
		prepared, err := Prepare(warpMustJSON(t, provider), Options{SocksPort: 31080, HttpPort: 31081, DNSServers: []string{"1.1.1.1"}})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		if len(prepared.ProxyTags) != 1 || prepared.ProxyTags[0] != "node-a" {
			t.Fatalf("ProxyTags = %v, want [node-a]", prepared.ProxyTags)
		}
		got, err := ApplyWarp(prepared.Config, profile, prepared.ProxyTags[0])
		if err != nil {
			t.Fatalf("ApplyWarp on managed prepared config: %v", err)
		}
		got, err = ApplyWarpProbe(got, 31082)
		if err != nil {
			t.Fatalf("ApplyWarpProbe on managed prepared config: %v", err)
		}
		wob := warpFindOutbound(t, warpDecode(t, got), "warp-out")
		dp := asMap(asMap(wob["streamSettings"])["sockopt"])["dialerProxy"]
		if dp != "node-a" {
			t.Fatalf("dialerProxy = %v, want node-a", dp)
		}
		if settings := asMap(wob["settings"]); settings["noKernelTun"] != true {
			t.Fatal("managed warp-out missing noKernelTun: true")
		}
		assertProbeInboundAndRule(t, warpDecode(t, got), 31082)
		if err := runXrayTest(t, bin, got); err != nil {
			t.Fatalf("xray run -test rejected managed single-proxy WARP config: %v", err)
		}
	})

	t.Run("catch-all has network and fieldless rule is rejected", func(t *testing.T) {
		got, err := ApplyWarp(warpMustJSON(t, minimal), profile, "proxy")
		if err != nil {
			t.Fatal(err)
		}
		cfg := warpDecode(t, got)
		last := warpRules(cfg)[len(warpRules(cfg))-1].(map[string]interface{})
		if last["network"] != "tcp,udp" {
			t.Fatalf("generated catch-all lacks network: %#v", last)
		}
		cfg["routing"] = map[string]interface{}{"rules": []interface{}{
			map[string]interface{}{"type": "field", "outboundTag": "warp-out"},
		}}
		if err := runXrayTest(t, bin, warpMustJSON(t, cfg)); err == nil {
			t.Fatal("Xray must reject rule without effective fields")
		}
	})
}

func TestApplyWarpServiceMethodAndSelectorEdges(t *testing.T) {
	profile := warpTestProfile()

	t.Run("service classification follows protocol not tag", func(t *testing.T) {
		if isWarpServiceOutbound(map[string]interface{}{"tag": "direct", "protocol": "vless"}) {
			t.Fatal("vless outbound tagged direct must be treated as proxy, matching collectProxyTags")
		}
		if !isWarpServiceOutbound(map[string]interface{}{"tag": "anything", "protocol": "freedom"}) {
			t.Fatal("freedom outbound must be service even with nonstandard tag")
		}
		base := warpTestBase()
		base["outbounds"] = append(base["outbounds"].([]interface{}),
			map[string]interface{}{"tag": "direct", "protocol": "vless", "settings": warpTestCarrier()["settings"]})
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Fatal("second non-service vless outbound (even tagged direct) must be rejected as multi-proxy")
		}
	})

	t.Run("explicit invalid method rejected even when network is tcp", func(t *testing.T) {
		for _, m := range []interface{}{"", 123, "kcp"} {
			ob := warpTestCarrier()
			ss := map[string]interface{}{"network": "tcp", "method": m}
			ob["streamSettings"] = ss
			base := warpTestBase()
			base["outbounds"].([]interface{})[0] = ob
			if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
				t.Fatalf("method %#v with network tcp must be rejected", m)
			}
		}
		// JSON null method maps to nil *TransportProtocol in Xray: network applies.
		ob := warpTestCarrier()
		ob["streamSettings"] = map[string]interface{}{"network": "tcp", "method": nil}
		base := warpTestBase()
		base["outbounds"].([]interface{})[0] = ob
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err != nil {
			t.Fatalf("method: null should fall back to network: %v", err)
		}
	})

	t.Run("empty selector array rejected", func(t *testing.T) {
		base := warpTestBase()
		base["routing"].(map[string]interface{})["balancers"] = []interface{}{
			map[string]interface{}{"tag": "b1", "selector": []interface{}{}},
		}
		if _, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy"); err == nil {
			t.Fatal("selector: [] must be rejected")
		}
	})
}

func assertProbeInboundAndRule(t *testing.T, cfg map[string]interface{}, probePort int) {
	t.Helper()
	var probeInbound map[string]interface{}
	for _, raw := range asSlice(cfg["inbounds"]) {
		ib, ok := raw.(map[string]interface{})
		if ok && ib["tag"] == WarpProbeInboundTag {
			probeInbound = ib
		}
	}
	if probeInbound == nil {
		t.Fatal("warp-probe-in inbound missing")
	}
	if probeInbound["listen"] != "127.0.0.1" || probeInbound["protocol"] != "socks" {
		t.Fatalf("probe inbound listen/protocol = %v/%v", probeInbound["listen"], probeInbound["protocol"])
	}
	if probeInbound["port"] != float64(probePort) {
		t.Fatalf("probe inbound port = %v, want %d", probeInbound["port"], probePort)
	}
	if udp, ok := asMap(probeInbound["settings"])["udp"]; !ok || udp != false {
		t.Fatalf("probe inbound settings.udp = %v, want false", udp)
	}
	rules := warpRules(cfg)
	if len(rules) == 0 {
		t.Fatal("routing rules missing after ApplyWarpProbe")
	}
	first, ok := rules[0].(map[string]interface{})
	if !ok {
		t.Fatalf("first rule is not an object: %T", rules[0])
	}
	tags, err := inboundTagReferences(first["inboundTag"])
	if err != nil || len(tags) != 1 || tags[0] != WarpProbeInboundTag {
		t.Fatalf("first rule inboundTag = %v (err=%v), want [%s]", first["inboundTag"], err, WarpProbeInboundTag)
	}
	if first["outboundTag"] != warpOutboundTag {
		t.Fatalf("first rule outboundTag = %v, want %s", first["outboundTag"], warpOutboundTag)
	}
}

func TestApplyWarpProbeValidation(t *testing.T) {
	profile := warpTestProfile()
	baseWithWarp := func(t *testing.T) []byte {
		t.Helper()
		out, err := ApplyWarp(warpMustJSON(t, warpTestBase()), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		return out
	}

	t.Run("adds probe inbound and first rule", func(t *testing.T) {
		base := baseWithWarp(t)
		before := warpDecode(t, base)
		out, err := ApplyWarpProbe(base, 31082)
		if err != nil {
			t.Fatalf("ApplyWarpProbe: %v", err)
		}
		cfg := warpDecode(t, out)
		assertProbeInboundAndRule(t, cfg, 31082)
		// All pre-existing rules remain after the prepended probe rule.
		wantRules := len(warpRules(before)) + 1
		if len(warpRules(cfg)) != wantRules {
			t.Fatalf("rules = %d, want %d", len(warpRules(cfg)), wantRules)
		}
		if warpCatchAllCount(cfg) != warpCatchAllCount(before) {
			t.Fatal("probe injection changed catch-all count")
		}
	})

	t.Run("creates missing inbounds and routing", func(t *testing.T) {
		raw := warpMustJSON(t, map[string]interface{}{
			"outbounds": []interface{}{
				map[string]interface{}{"tag": "warp-out", "protocol": "wireguard"},
			},
		})
		out, err := ApplyWarpProbe(raw, 31082)
		if err != nil {
			t.Fatalf("ApplyWarpProbe: %v", err)
		}
		assertProbeInboundAndRule(t, warpDecode(t, out), 31082)
	})

	t.Run("invalid port rejected", func(t *testing.T) {
		for _, port := range []int{0, -1, 65536} {
			if _, err := ApplyWarpProbe(baseWithWarp(t), port); err == nil {
				t.Fatalf("port %d must be rejected", port)
			}
		}
	})

	t.Run("requires warp-out and rejects reserved outbound tag", func(t *testing.T) {
		noWarp := warpMustJSON(t, warpTestBase())
		if _, err := ApplyWarpProbe(noWarp, 31082); err == nil {
			t.Fatal("config without warp-out must be rejected")
		}
		base := warpTestBase()
		base["outbounds"] = append(base["outbounds"].([]interface{}), map[string]interface{}{"tag": WarpProbeInboundTag, "protocol": "freedom"})
		if _, err := ApplyWarpProbe(warpMustJSON(t, base), 31082); err == nil {
			t.Fatal("outbound tagged warp-probe-in must be rejected")
		}
	})

	t.Run("duplicate probe and existing inbound collisions rejected", func(t *testing.T) {
		once, err := ApplyWarpProbe(baseWithWarp(t), 31082)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyWarpProbe(once, 31082); err == nil {
			t.Fatal("second ApplyWarpProbe must be rejected")
		}
		withInbound := warpTestBase()
		withInbound["inbounds"] = []interface{}{
			map[string]interface{}{"tag": "http-in", "protocol": "http", "listen": "127.0.0.1", "port": 31082},
		}
		warped, err := ApplyWarp(warpMustJSON(t, withInbound), profile, "proxy")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyWarpProbe(warped, 31082); err == nil {
			t.Fatal("port collision with existing inbound must be rejected")
		}
		tagged := warpTestBase()
		tagged["inbounds"] = []interface{}{
			map[string]interface{}{"tag": WarpProbeInboundTag, "protocol": "http", "listen": "127.0.0.1", "port": 31083},
		}
		warped, err = ApplyWarp(warpMustJSON(t, tagged), profile, "proxy")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyWarpProbe(warped, 31082); err == nil {
			t.Fatal("existing inbound tagged warp-probe-in must be rejected")
		}
	})

	t.Run("routing rules referencing probe inbound rejected", func(t *testing.T) {
		for name, inboundTag := range map[string]interface{}{
			"string":     WarpProbeInboundTag,
			"stringList": []interface{}{WarpProbeInboundTag},
			"mixedList":  []interface{}{"socks-in", WarpProbeInboundTag},
		} {
			base := warpTestBase()
			rules := asSlice(asMap(base["routing"])["rules"])
			rules = append(rules, map[string]interface{}{"type": "field", "inboundTag": inboundTag, "outboundTag": "direct"})
			asMap(base["routing"])["rules"] = rules
			warped, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
			if err != nil {
				t.Fatalf("%s ApplyWarp: %v", name, err)
			}
			if _, err := ApplyWarpProbe(warped, 31082); err == nil {
				t.Fatalf("%s inboundTag reference to warp-probe-in must be rejected", name)
			}
		}
	})

	t.Run("malformed config types rejected", func(t *testing.T) {
		validOutbounds := []interface{}{map[string]interface{}{"tag": "warp-out", "protocol": "wireguard"}}
		cases := map[string]map[string]interface{}{
			"inbounds not list":  {"outbounds": validOutbounds, "inbounds": map[string]interface{}{}},
			"inbound not object": {"outbounds": validOutbounds, "inbounds": []interface{}{42}},
			"routing not object": {"outbounds": validOutbounds, "routing": []interface{}{}},
			"rules not list":     {"outbounds": validOutbounds, "routing": map[string]interface{}{"rules": map[string]interface{}{}}},
			"rule not object":    {"outbounds": validOutbounds, "routing": map[string]interface{}{"rules": []interface{}{"bad"}}},
			"inboundTag bad": {
				"outbounds": validOutbounds,
				"routing":   map[string]interface{}{"rules": []interface{}{map[string]interface{}{"type": "field", "inboundTag": 42, "outboundTag": "direct"}}},
			},
			"inboundTag entry bad": {
				"outbounds": validOutbounds,
				"routing":   map[string]interface{}{"rules": []interface{}{map[string]interface{}{"type": "field", "inboundTag": []interface{}{42}, "outboundTag": "direct"}}},
			},
			"outbounds not list":  {"outbounds": map[string]interface{}{}},
			"outbound not object": {"outbounds": []interface{}{"bad"}},
		}
		for name, raw := range cases {
			if _, err := ApplyWarpProbe(warpMustJSON(t, raw), 31082); err == nil {
				t.Errorf("%s: expected error", name)
			}
		}
		if _, err := ApplyWarpProbe([]byte(`not json`), 31082); err == nil {
			t.Error("invalid JSON must be rejected")
		}
		if _, err := ApplyWarpProbe([]byte(`null`), 31082); err == nil {
			t.Error("null JSON must be rejected")
		}
	})

	t.Run("managed prepared config gets probe with free port", func(t *testing.T) {
		provider := map[string]interface{}{
			"outbounds": []interface{}{
				map[string]interface{}{
					"tag":      "node-a",
					"protocol": "vless",
					"settings": map[string]interface{}{
						"vnext": []interface{}{map[string]interface{}{
							"address": "10.10.0.5", "port": 443,
							"users": []interface{}{map[string]interface{}{"id": "00000000-0000-0000-0000-000000000000", "encryption": "none"}},
						}},
					},
					"streamSettings": map[string]interface{}{"network": "tcp", "security": "none"},
				},
			},
		}
		prepared, err := Prepare(warpMustJSON(t, provider), Options{SocksPort: 31080, HttpPort: 31081, DNSServers: []string{"1.1.1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		warped, err := ApplyWarp(prepared.Config, profile, "node-a")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyWarpProbe(warped, 31080); err == nil {
			t.Fatal("managed config probe port colliding with socks port must be rejected")
		}
		out, err := ApplyWarpProbe(warped, 31082)
		if err != nil {
			t.Fatalf("ApplyWarpProbe managed: %v", err)
		}
		assertProbeInboundAndRule(t, warpDecode(t, out), 31082)
	})
}

func TestApplyWarpProbeInboundPortForms(t *testing.T) {
	profile := warpTestProfile()
	withInboundPort := func(t *testing.T, value interface{}) []byte {
		t.Helper()
		base := warpTestBase()
		base["inbounds"] = []interface{}{
			map[string]interface{}{"tag": "provider-in", "protocol": "socks", "listen": "127.0.0.1", "port": value},
		}
		warped, err := ApplyWarp(warpMustJSON(t, base), profile, "proxy")
		if err != nil {
			t.Fatalf("ApplyWarp: %v", err)
		}
		return warped
	}

	collisions := map[string]interface{}{
		"numeric string":    "31082",
		"range":             "31080-31090",
		"range edges":       "31082-31082",
		"comma list":        "1080, 31082, 8080",
		"comma list ranges": "1000-2000,31000-31100",
	}
	for name, value := range collisions {
		t.Run("collision "+name, func(t *testing.T) {
			if _, err := ApplyWarpProbe(withInboundPort(t, value), 31082); err == nil || !strings.Contains(err.Error(), "collides") {
				t.Fatalf("ApplyWarpProbe err = %v, want port collision", err)
			}
		})
	}
	nonCollisions := map[string]interface{}{
		"numeric string": "31083",
		"range":          "31000-31010",
		"comma list":     "80, 443, 8080",
	}
	for name, value := range nonCollisions {
		t.Run("no collision "+name, func(t *testing.T) {
			if _, err := ApplyWarpProbe(withInboundPort(t, value), 31082); err != nil {
				t.Fatalf("ApplyWarpProbe err = %v, want success", err)
			}
		})
	}
	for name, value := range map[string]interface{}{
		"malformed string": "not-a-port",
		"reverse range":    "31090-31080",
		"out of range":     "70000",
		"zero":             float64(0),
		"fractional":       float64(31082.5),
		"env-based":        "env:PROBE_PORT",
		"wrong type":       true,
		"empty range side": "31082-",
	} {
		t.Run("invalid "+name, func(t *testing.T) {
			if _, err := ApplyWarpProbe(withInboundPort(t, value), 31082); err == nil {
				t.Fatalf("ApplyWarpProbe accepted invalid inbound port %#v", value)
			}
		})
	}
}
