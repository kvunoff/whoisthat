package mainproxy

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	portpool "whoisthat-core/lib/PortPool"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

func stubWarpProbe(t *testing.T, fn func(coreProc, int, time.Time) error) {
	t.Helper()
	old := warpProbeFunc
	warpProbeFunc = fn
	t.Cleanup(func() { warpProbeFunc = old })
}

func stubOfficialWarpDNS(t *testing.T, ipv4 ...string) func() int64 {
	t.Helper()
	old := resolveDomainStrict
	var calls atomic.Int64
	resolveDomainStrict = func(_ context.Context, domain string, _ []string) (*utils.ResolvedIPs, error) {
		calls.Add(1)
		if domain != officialWarpHost {
			return nil, errors.New("unexpected DNS lookup: " + domain)
		}
		return &utils.ResolvedIPs{IPv4: append([]string(nil), ipv4...)}, nil
	}
	t.Cleanup(func() { resolveDomainStrict = old })
	return calls.Load
}

func nextCoreFactory(cores []coreProc) func() coreProc {
	idx := 0
	return func() coreProc {
		c := cores[idx]
		if idx < len(cores)-1 {
			idx++
		}
		return c
	}
}

func warpConfigEndpoint(t *testing.T, cfg []byte) string {
	t.Helper()
	ob := findWarpOutbound(t, cfg)
	if ob == nil {
		t.Fatalf("warp-out missing from config: %s", cfg)
	}
	peers := ob["settings"].(map[string]interface{})["peers"].([]interface{})
	return peers[0].(map[string]interface{})["endpoint"].(string)
}

func assertWarpProbeConfig(t *testing.T, cfg []byte, probePort int) {
	t.Helper()
	var doc map[string]interface{}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	var probeInbound map[string]interface{}
	for _, raw := range doc["inbounds"].([]interface{}) {
		ib, _ := raw.(map[string]interface{})
		if ib != nil && ib["tag"] == "warp-probe-in" {
			if probeInbound != nil {
				t.Fatal("duplicate warp-probe-in inbound")
			}
			probeInbound = ib
		}
	}
	if probeInbound == nil {
		t.Fatalf("warp-probe-in inbound missing from config: %s", cfg)
	}
	if probeInbound["listen"] != "127.0.0.1" || probeInbound["protocol"] != "socks" {
		t.Fatalf("probe inbound = %+v", probeInbound)
	}
	if int(probeInbound["port"].(float64)) != probePort {
		t.Fatalf("probe inbound port = %v, want %d", probeInbound["port"], probePort)
	}
	if udp, ok := probeInbound["settings"].(map[string]interface{})["udp"]; !ok || udp != false {
		t.Fatalf("probe inbound settings.udp = %v, want false", udp)
	}
	rules := doc["routing"].(map[string]interface{})["rules"].([]interface{})
	if len(rules) == 0 {
		t.Fatal("config has no routing rules")
	}
	first := rules[0].(map[string]interface{})
	tags, _ := first["inboundTag"].([]interface{})
	if len(tags) != 1 || tags[0] != "warp-probe-in" || first["outboundTag"] != "warp-out" {
		t.Fatalf("first rule = %+v, want warp-probe-in -> warp-out", first)
	}
	probeRules := 0
	for _, raw := range rules {
		rule, _ := raw.(map[string]interface{})
		for _, tag := range ruleInboundTags(rule) {
			if tag == "warp-probe-in" {
				probeRules++
			}
		}
	}
	if probeRules != 1 {
		t.Fatalf("warp-probe-in rules = %d, want 1", probeRules)
	}
}

func ruleInboundTags(rule map[string]interface{}) []string {
	switch v := rule["inboundTag"].(type) {
	case string:
		return []string{v}
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, raw := range v {
			if s, ok := raw.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func drainStatusEvents(p *ProxyManager) {
	for {
		select {
		case <-p.StatusChanged:
		default:
			return
		}
	}
}

func TestWarpConnectProbeRotatesOnFailure(t *testing.T) {
	dnsCalls := stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))

	var probeCores []coreProc
	var probePorts []int
	stubWarpProbe(t, func(c coreProc, port int, deadline time.Time) error {
		probeCores = append(probeCores, c)
		probePorts = append(probePorts, port)
		if deadline.IsZero() || !time.Now().Before(deadline) {
			t.Fatalf("probe received expired/zero deadline: %v", deadline)
		}
		if len(probeCores) == 1 {
			return errors.New("first candidate blackholed")
		}
		return nil
	})

	oldBuild := buildPreflightConfig
	buildCalls := 0
	preflightProbePort := 0
	var preflightCfgBytes []byte
	buildPreflightConfig = func(profile structs.Profile, socksPort, httpPort, apiPort int, selection structs.RoutingSelection, withRouting bool, tunActive bool, rawConfig json.RawMessage, warpProf *structs.WarpProfile, probePort int) ([]byte, error) {
		buildCalls++
		preflightProbePort = probePort
		cfg, err := oldBuild(profile, socksPort, httpPort, apiPort, selection, withRouting, tunActive, rawConfig, warpProf, probePort)
		preflightCfgBytes = append([]byte(nil), cfg...)
		return cfg, err
	}
	t.Cleanup(func() { buildPreflightConfig = oldBuild })

	pool := portpool.CreatePortPool(34710, 34712) // exactly 2 ports: stats + probe
	p := newWarpPM(t, d, pool)
	p.warpConnectSeq = 1 // start at candidate index 1 (188.114.97.1)
	hookCalls := 0
	var hookIPs []string
	p.SetPreStartHandler(func(ips []string) error {
		hookCalls++
		hookIPs = append([]string(nil), ips...)
		return nil
	})
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	if buildCalls != 1 {
		t.Fatalf("buildPreflightConfig calls = %d, want 1", buildCalls)
	}
	if preflightProbePort == 0 || preflightProbePort != p.warpProbePort {
		t.Fatalf("preflight probe port = %d, session probe port = %d", preflightProbePort, p.warpProbePort)
	}
	assertWarpProbeConfig(t, preflightCfgBytes, p.warpProbePort)
	if len(probeCores) != 2 || probeCores[0] != fc1 || probeCores[1] != fc2 {
		t.Fatalf("probe cores = %v, want [fc1 fc2]", probeCores)
	}
	if probePorts[0] != p.warpProbePort || probePorts[1] != p.warpProbePort {
		t.Fatalf("probe ports = %v, want %d", probePorts, p.warpProbePort)
	}
	if fc1.starts() != 1 || fc1.stops() != 1 || fc1.IsRunning() {
		t.Errorf("failed candidate fc1 starts=%d stops=%d running=%v", fc1.starts(), fc1.stops(), fc1.IsRunning())
	}
	if fc2.starts() != 1 || fc2.stops() != 0 || !fc2.IsRunning() {
		t.Errorf("selected candidate fc2 starts=%d stops=%d running=%v", fc2.starts(), fc2.stops(), fc2.IsRunning())
	}
	if got := warpConfigEndpoint(t, fc2.config()); got != "188.114.96.1:2408" {
		t.Fatalf("selected endpoint = %q, want 188.114.96.1:2408", got)
	}
	assertWarpProbeConfig(t, fc2.config(), p.warpProbePort)
	if p.warpConnectSeq != 3 {
		t.Fatalf("warpConnectSeq = %d, want 3 (success at absolute index 2)", p.warpConnectSeq)
	}
	if hookCalls != 1 || !reflect.DeepEqual(hookIPs, []string{"203.0.113.10"}) {
		t.Fatalf("pre-start hook calls=%d ips=%v, want 1 call with VPN IP only", hookCalls, hookIPs)
	}
	if got := p.GetProxyIPs(); !reflect.DeepEqual(got, []string{"203.0.113.10"}) {
		t.Fatalf("GetProxyIPs = %v, want VPN IP only", got)
	}
	if !reflect.DeepEqual(p.profileIPs, []string{"203.0.113.10"}) {
		t.Fatalf("profileIPs = %v, want VPN IP only", p.profileIPs)
	}
	st := p.GetWarpState()
	if !st.Active || st.Pending || st.Endpoint != officialWarpHost+":2408" {
		t.Fatalf("warp state = %+v", st)
	}
	snap := p.getActiveWarp()
	if snap == nil {
		t.Fatal("active snapshot missing")
	}
	wantCandidates := []string{
		"162.159.192.1:2408", "188.114.97.1:2408", "188.114.96.1:2408", "188.114.99.1:2408",
	}
	if !reflect.DeepEqual(snap.candidates, wantCandidates) {
		t.Fatalf("snapshot candidates = %v, want %v", snap.candidates, wantCandidates)
	}
	if snap.resolvedProfile.Endpoint != "188.114.96.1:2408" || !reflect.DeepEqual(snap.record, rec) {
		t.Fatalf("snapshot = %+v, want selected endpoint and original record", snap)
	}
	if p.statsApiPort == 0 || p.warpProbePort == 0 || p.statsApiPort == p.warpProbePort {
		t.Fatalf("ports = stats:%d probe:%d, want two distinct values", p.statsApiPort, p.warpProbePort)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool still has a free port while session uses stats+probe")
	}
	if dnsCalls() != 1 {
		t.Fatalf("strict DNS calls = %d, want 1", dnsCalls())
	}

	p.Stop()
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports not released on Stop: %v %v", errA, errB)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after Stop")
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpConnectProbeAllFailAndCleanup(t *testing.T) {
	stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	cores := []coreProc{newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()}
	fakes := make([]*warpFakeCore, len(cores))
	for i := range cores {
		fakes[i] = cores[i].(*warpFakeCore)
	}
	stubWarpSeams(t, nextCoreFactory(cores))
	probes := 0
	stubWarpProbe(t, func(coreProc, int, time.Time) error {
		probes++
		return errors.New("relay unreachable")
	})

	pool := portpool.CreatePortPool(34712, 34714) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	hookCalls := 0
	p.SetPreStartHandler(func(ips []string) error {
		hookCalls++
		if !reflect.DeepEqual(ips, []string{"203.0.113.10"}) {
			t.Errorf("hook ips = %v", ips)
		}
		return nil
	})
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	err := p.Connect(profile, "", false)
	if err == nil || !strings.Contains(err.Error(), "warp handshake probe failed") {
		t.Fatalf("Connect err = %v, want warp handshake probe failure", err)
	}
	if strings.Contains(err.Error(), rec.Profile.PrivateKey) || strings.Contains(err.Error(), rec.Profile.PeerPublicKey) {
		t.Fatalf("Connect error leaked key material: %v", err)
	}
	if probes != 4 {
		t.Errorf("probe attempts = %d, want 4 candidates", probes)
	}
	for i, fc := range fakes {
		if fc.starts() != 1 || fc.stops() != 1 || fc.IsRunning() {
			t.Errorf("candidate %d starts=%d stops=%d running=%v, want 1/1/false", i, fc.starts(), fc.stops(), fc.IsRunning())
		}
	}
	if hookCalls != 1 {
		t.Errorf("pre-start hook calls = %d, want 1", hookCalls)
	}
	if p.warpConnectSeq != 1 {
		t.Errorf("warpConnectSeq = %d, want 1 (single advance on all-failed Connect)", p.warpConnectSeq)
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Errorf("ports = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
	}
	if p.getActiveWarp() != nil {
		t.Error("active snapshot published after all candidates failed")
	}
	st := p.GetWarpState()
	if p.GetStatus().Connection != "disconnected" || st.Active || st.Pending {
		t.Fatalf("state after all-failed Connect: status=%q warp=%+v", p.GetStatus().Connection, st)
	}
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after all-failed Connect: %v %v", errA, errB)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after failed Connect")
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)

	t.Run("Start error aborts candidates without probe", func(t *testing.T) {
		d := newWarpTestDB(t)
		rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
		if err := d.SaveWarp(rec); err != nil {
			t.Fatal(err)
		}
		fcBad, fcUnused := newWarpFakeCore(), newWarpFakeCore()
		fcBad.startErr = errors.New("xray start failed")
		stubWarpSeams(t, nextCoreFactory([]coreProc{fcBad, fcUnused}))
		probeCalls := 0
		stubWarpProbe(t, func(coreProc, int, time.Time) error {
			probeCalls++
			return nil
		})
		pool := portpool.CreatePortPool(34714, 34716)
		p := newWarpPM(t, d, pool)
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		err := p.Connect(profile, "", false)
		if err == nil || !strings.Contains(err.Error(), "xray start failed") {
			t.Fatalf("Connect err = %v, want Start error", err)
		}
		if probeCalls != 0 {
			t.Errorf("probe calls = %d, want 0 after Start error", probeCalls)
		}
		if fcBad.starts() != 1 || fcUnused.starts() != 0 {
			t.Errorf("starts bad=%d unused=%d, want 1/0", fcBad.starts(), fcUnused.starts())
		}
		if p.statsApiPort != 0 || p.warpProbePort != 0 {
			t.Errorf("ports = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("ports leaked after Start error: %v %v", errA, errB)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("total probe budget caps candidates", func(t *testing.T) {
		oldBudget, oldCap := warpProbeConnectBudget, warpProbeConnectCandidateCap
		warpProbeConnectBudget, warpProbeConnectCandidateCap = 140*time.Millisecond, 70*time.Millisecond
		t.Cleanup(func() {
			warpProbeConnectBudget, warpProbeConnectCandidateCap = oldBudget, oldCap
		})
		stubOfficialWarpDNS(t, "162.159.192.1")
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}); err != nil {
			t.Fatal(err)
		}
		cores := []coreProc{newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()}
		stubWarpSeams(t, nextCoreFactory(cores))
		probes := 0
		stubWarpProbe(t, func(_ coreProc, _ int, deadline time.Time) error {
			probes++
			if wait := time.Until(deadline); wait > 0 {
				time.Sleep(wait)
			}
			return errWarpProbeTimeout
		})
		pool := portpool.CreatePortPool(34716, 34718)
		p := newWarpPM(t, d, pool)
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		start := time.Now()
		err := p.Connect(profile, "", false)
		elapsed := time.Since(start)
		if err == nil || !strings.Contains(err.Error(), "warp handshake probe failed") {
			t.Fatalf("Connect err = %v, want probe timeout failure", err)
		}
		if probes < 2 || probes >= 4 {
			t.Fatalf("probe attempts = %d, want budget to stop before all 4 candidates", probes)
		}
		if elapsed < 100*time.Millisecond || elapsed > 900*time.Millisecond {
			t.Fatalf("Connect elapsed = %v, want bounded by ~140ms probe budget", elapsed)
		}
		if p.warpConnectSeq != 1 {
			t.Errorf("warpConnectSeq = %d, want 1", p.warpConnectSeq)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("ports leaked after budget failure: %v %v", errA, errB)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})
}

func TestWarpConnectProbePortAllocationFailClosed(t *testing.T) {
	d := newWarpTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
		t.Fatal(err)
	}
	fc := newWarpFakeCore()
	stubWarpSeams(t, func() coreProc { return fc })
	stubWarpProbe(t, func(coreProc, int, time.Time) error {
		t.Fatal("probe must not run without a probe port")
		return nil
	})
	pool := portpool.CreatePortPool(34718, 34719) // 1 port: stats takes it, probe allocation fails
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	err := p.Connect(profile, "", false)
	if err == nil || !strings.Contains(err.Error(), "warp probe port unavailable") {
		t.Fatalf("Connect err = %v, want probe port allocation failure", err)
	}
	if fc.starts() != 0 {
		t.Errorf("core started %d times without probe port", fc.starts())
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Errorf("ports = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
	}
	if _, err := pool.GetPort(); err != nil {
		t.Fatalf("stats port leaked after probe allocation failure: %v", err)
	}
}

func TestWarpConnectNonWarpConfigHasNoProbe(t *testing.T) {
	d := newWarpTestDB(t)
	fc := newWarpFakeCore()
	stubWarpSeams(t, func() coreProc { return fc })
	probeCalls := 0
	stubWarpProbe(t, func(coreProc, int, time.Time) error {
		probeCalls++
		return nil
	})
	p := newWarpPM(t, d, nil)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect without WARP: %v", err)
	}
	if probeCalls != 0 || p.warpProbePort != 0 {
		t.Fatalf("probe ran or allocated port without WARP: calls=%d port=%d", probeCalls, p.warpProbePort)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(fc.config(), &doc); err != nil {
		t.Fatal(err)
	}
	for _, raw := range doc["inbounds"].([]interface{}) {
		if ib, ok := raw.(map[string]interface{}); ok && ib["tag"] == "warp-probe-in" {
			t.Fatalf("probe inbound injected without WARP: %+v", ib)
		}
	}
}

func TestWarpReloadProbeRotationAndImmutableSnapshot(t *testing.T) {
	buf := captureMainproxyLogs(t)
	dnsCalls := stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fcConnect, fcPinned, fcNext, fcThird := newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fcConnect, fcPinned, fcNext, fcThird}))

	var probeCores []coreProc
	var probePorts []int
	stubWarpProbe(t, func(c coreProc, port int, deadline time.Time) error {
		probeCores = append(probeCores, c)
		probePorts = append(probePorts, port)
		if len(probeCores) == 2 {
			return errors.New("pinned endpoint blackholed")
		}
		return nil
	})
	pool := portpool.CreatePortPool(34720, 34722) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	oldSnap := p.getActiveWarp()
	if oldSnap == nil || oldSnap.resolvedProfile.Endpoint != "162.159.192.1:2408" {
		t.Fatalf("snapshot after Connect = %+v", oldSnap)
	}
	oldCandidates := append([]string(nil), oldSnap.candidates...)
	savedProbePort, savedStatsPort := p.warpProbePort, p.statsApiPort
	if p.warpConnectSeq != 1 {
		t.Fatalf("warpConnectSeq after Connect = %d, want 1", p.warpConnectSeq)
	}

	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting: %v", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "[DEBU] warp: reload candidate 1/") {
		t.Fatalf("missing DEBUG reload candidate failure log, got %q", logs)
	}
	if !strings.Contains(logs, "[INFO] warp: reload handshake probe verified via") {
		t.Fatalf("missing INFO reload verified endpoint log, got %q", logs)
	}
	for _, secret := range []string{rec.Profile.PrivateKey, rec.Profile.PeerPublicKey} {
		if strings.Contains(logs, secret) {
			t.Fatalf("WARP reload log leaked key material: %s", logs)
		}
	}
	if len(probeCores) != 3 || probeCores[1] != fcPinned || probeCores[2] != fcNext {
		t.Fatalf("probe cores = %v, want [connect pinned next]", probeCores)
	}
	for _, port := range probePorts {
		if port != savedProbePort {
			t.Fatalf("probe port = %d, want reused %d", port, savedProbePort)
		}
	}
	if fcPinned.starts() != 1 || fcPinned.stops() != 1 || fcPinned.IsRunning() {
		t.Errorf("pinned reload core starts=%d stops=%d running=%v", fcPinned.starts(), fcPinned.stops(), fcPinned.IsRunning())
	}
	if fcNext.starts() != 1 || fcNext.stops() != 0 || !fcNext.IsRunning() {
		t.Errorf("rotated reload core starts=%d stops=%d running=%v", fcNext.starts(), fcNext.stops(), fcNext.IsRunning())
	}
	if got := warpConfigEndpoint(t, fcNext.config()); got != "188.114.97.1:2408" {
		t.Fatalf("reloaded endpoint = %q, want 188.114.97.1:2408", got)
	}
	assertWarpProbeConfig(t, fcNext.config(), savedProbePort)

	newSnap := p.getActiveWarp()
	if newSnap == nil || newSnap == oldSnap {
		t.Fatal("reload must publish a new snapshot, not reuse/mutate the old pointer")
	}
	if oldSnap.resolvedProfile.Endpoint != "162.159.192.1:2408" || !reflect.DeepEqual(oldSnap.candidates, oldCandidates) {
		t.Fatalf("old snapshot mutated: %+v", oldSnap)
	}
	if newSnap.resolvedProfile.Endpoint != "188.114.97.1:2408" {
		t.Fatalf("new snapshot endpoint = %q", newSnap.resolvedProfile.Endpoint)
	}
	if !reflect.DeepEqual(newSnap.candidates, oldCandidates) || !reflect.DeepEqual(newSnap.record, oldSnap.record) {
		t.Fatalf("new snapshot changed record/candidates: %+v", newSnap)
	}
	if p.warpConnectSeq != 1 {
		t.Errorf("reload changed warpConnectSeq to %d, want 1", p.warpConnectSeq)
	}
	if p.statsApiPort != savedStatsPort || p.warpProbePort != savedProbePort {
		t.Errorf("reload changed ports: stats %d->%d probe %d->%d", savedStatsPort, p.statsApiPort, savedProbePort, p.warpProbePort)
	}
	if dnsCalls() != 1 {
		t.Fatalf("strict DNS calls = %d, want 1 (no fresh DNS on reload)", dnsCalls())
	}
	st := p.GetWarpState()
	if !st.Active || st.Pending || st.Endpoint != officialWarpHost+":2408" {
		t.Fatalf("state after rotating reload = %+v", st)
	}

	// A second reload pins the newly chosen endpoint.
	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("second ReloadRouting: %v", err)
	}
	if len(probeCores) != 4 || probeCores[3] != fcThird {
		t.Fatalf("probe cores after second reload = %v, want fcThird", probeCores)
	}
	if got := warpConfigEndpoint(t, fcThird.config()); got != "188.114.97.1:2408" {
		t.Fatalf("second reload endpoint = %q, want pinned 188.114.97.1:2408", got)
	}
	if fcNext.stops() != 1 || fcThird.starts() != 1 || !fcThird.IsRunning() {
		t.Errorf("second reload cores: fcNext stops=%d fcThird starts=%d running=%v", fcNext.stops(), fcThird.starts(), fcThird.IsRunning())
	}
	if newSnap.resolvedProfile.Endpoint != "188.114.97.1:2408" {
		t.Fatalf("previous new snapshot mutated: %+v", newSnap)
	}
	thirdSnap := p.getActiveWarp()
	if thirdSnap == newSnap || thirdSnap.resolvedProfile.Endpoint != "188.114.97.1:2408" {
		t.Fatalf("snapshot after second reload = %+v", thirdSnap)
	}
	if dnsCalls() != 1 {
		t.Fatalf("strict DNS calls after reloads = %d, want 1", dnsCalls())
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("reload allocated extra ports instead of reusing session ports")
	}

	p.Stop()
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports not released on Stop after reloads: %v %v", errA, errB)
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpReloadProbeAllFailAndPortCleanup(t *testing.T) {
	stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	cores := []coreProc{newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()}
	stubWarpSeams(t, nextCoreFactory(cores))
	probes := 0
	stubWarpProbe(t, func(coreProc, int, time.Time) error {
		probes++
		if probes == 1 {
			return nil // initial Connect
		}
		return errors.New("relay unreachable")
	})
	pool := portpool.CreatePortPool(34722, 34724) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	drainStatusEvents(p)

	err := p.ReloadRouting("")
	if err == nil || !strings.Contains(err.Error(), "warp handshake probe failed") {
		t.Fatalf("ReloadRouting err = %v, want probe failure", err)
	}
	if probes != 5 {
		t.Errorf("probe calls = %d, want 1 connect + 4 reload candidates", probes)
	}
	for i, c := range cores {
		fc := c.(*warpFakeCore)
		if i == 0 {
			if fc.stops() != 1 {
				t.Errorf("old core stops = %d, want 1", fc.stops())
			}
			continue
		}
		if fc.starts() != 1 || fc.stops() != 1 || fc.IsRunning() {
			t.Errorf("reload candidate %d starts=%d stops=%d running=%v, want 1/1/false", i, fc.starts(), fc.stops(), fc.IsRunning())
		}
	}
	if p.reloading.Load() {
		t.Error("reloading flag stuck true after failed reload")
	}
	if p.getActiveWarp() != nil {
		t.Error("active snapshot not cleared after all reload candidates failed")
	}
	st := p.GetWarpState()
	if p.GetStatus().Connection != "disconnected" || st.Active || st.Pending {
		t.Fatalf("state after all-failed reload: status=%q warp=%+v", p.GetStatus().Connection, st)
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Errorf("ports = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
	}
	select {
	case status := <-p.StatusChanged:
		if status.Connection != "disconnected" {
			t.Fatalf("last status broadcast = %+v, want disconnected", status)
		}
	case <-time.After(time.Second):
		t.Fatal("missing disconnected StatusChanged after failed reload")
	}
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after failed reload: %v %v", errA, errB)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after failed reload")
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)

	t.Run("Start error on rotated reload candidate aborts and cleans up", func(t *testing.T) {
		stubOfficialWarpDNS(t, "162.159.192.1")
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}); err != nil {
			t.Fatal(err)
		}
		fc1, fcPinned, fcBad, fcUnused := newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()
		fcBad.startErr = errors.New("start failed")
		stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fcPinned, fcBad, fcUnused}))
		probes := 0
		stubWarpProbe(t, func(coreProc, int, time.Time) error {
			probes++
			if probes == 1 {
				return nil
			}
			return errors.New("pinned failed")
		})
		pool := portpool.CreatePortPool(34724, 34726)
		p := newWarpPM(t, d, pool)
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		err := p.ReloadRouting("")
		if err == nil || !strings.Contains(err.Error(), "failed to restart xray") {
			t.Fatalf("ReloadRouting err = %v, want restart failure", err)
		}
		if fcPinned.stops() != 1 || fcBad.starts() != 1 || fcUnused.starts() != 0 {
			t.Errorf("cores: pinned stops=%d bad starts=%d unused starts=%d", fcPinned.stops(), fcBad.starts(), fcUnused.starts())
		}
		if p.GetStatus().Connection != "disconnected" || p.getActiveWarp() != nil || p.statsApiPort != 0 || p.warpProbePort != 0 {
			t.Errorf("state after Start failure on rotation: status=%q snap=%v ports=%d/%d", p.GetStatus().Connection, p.getActiveWarp(), p.statsApiPort, p.warpProbePort)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("ports leaked after rotation Start failure: %v %v", errA, errB)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})
}

func TestWarpReloadProbeBlocksKeepsPendingAndLockFreeState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		changeDB bool
		wantPend bool
	}{
		{name: "matching saved record", changeDB: false, wantPend: false},
		{name: "saved record changed while connected", changeDB: true, wantPend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubOfficialWarpDNS(t, "162.159.192.1")
			d := newWarpTestDB(t)
			rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
			if err := d.SaveWarp(rec); err != nil {
				t.Fatal(err)
			}
			fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
			stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))

			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			closeRelease := func() { once.Do(func() { close(release) }) }
			t.Cleanup(closeRelease)
			var enteredOnce sync.Once
			calls := 0
			stubWarpProbe(t, func(coreProc, int, time.Time) error {
				calls++
				if calls == 1 {
					return nil // Connect probe
				}
				enteredOnce.Do(func() { close(entered) })
				<-release
				return nil
			})

			p := newWarpPM(t, d, nil)
			profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
			if err := p.Connect(profile, "", false); err != nil {
				t.Fatalf("Connect: %v", err)
			}
			if tc.changeDB {
				changed := rec
				changed.Profile.KeepAlive = 60
				if err := d.SaveWarp(changed); err != nil {
					t.Fatal(err)
				}
			}

			done := make(chan error, 1)
			go func() { done <- p.ReloadRouting("") }()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("reload did not reach probe")
			}
			if !p.reloading.Load() {
				t.Error("reloading flag false while probe is blocked")
			}
			stateCh := make(chan structs.WarpState, 1)
			go func() { stateCh <- p.GetWarpState() }()
			var st structs.WarpState
			select {
			case st = <-stateCh:
			case <-time.After(500 * time.Millisecond):
				closeRelease()
				<-done
				t.Fatal("GetWarpState blocked while reload held p.mu during probe")
			}
			if st.Active || st.Pending != tc.wantPend {
				t.Fatalf("state during blocked probe = %+v, want Active=false Pending=%v", st, tc.wantPend)
			}
			closeRelease()
			if err := <-done; err != nil {
				t.Fatalf("ReloadRouting: %v", err)
			}
			if p.reloading.Load() {
				t.Error("reloading flag stuck true after reload")
			}
			st = p.GetWarpState()
			if !st.Active || st.Pending != tc.wantPend {
				t.Fatalf("state after reload = %+v, want Active=true Pending=%v", st, tc.wantPend)
			}
		})
	}
}

func TestWarpUnexpectedExitReleasesProbeAndStatsPorts(t *testing.T) {
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc := newWarpFakeCore()
	stubWarpSeams(t, func() coreProc { return fc })
	pool := portpool.CreatePortPool(34726, 34728) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if p.statsApiPort == 0 || p.warpProbePort == 0 {
		t.Fatalf("ports after Connect = stats:%d probe:%d", p.statsApiPort, p.warpProbePort)
	}
	drainStatusEvents(p)
	fc.exited <- errors.New("unexpected exit")

	select {
	case status := <-p.StatusChanged:
		if status.Connection != "disconnected" {
			t.Fatalf("status after unexpected exit = %+v", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unexpected exit did not emit disconnected status")
	}
	p.mu.Lock()
	statsPort, probePort := p.statsApiPort, p.warpProbePort
	p.mu.Unlock()
	if statsPort != 0 || probePort != 0 {
		t.Fatalf("ports after unexpected exit = stats:%d probe:%d, want 0/0", statsPort, probePort)
	}
	if st := p.GetWarpState(); st.Active {
		t.Fatalf("Active still true after unexpected exit: %+v", st)
	}
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after unexpected exit: %v %v", errA, errB)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after unexpected exit")
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpReloadProbePortUnavailableKeepsOldSession(t *testing.T) {
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))
	stubWarpProbe(t, func(coreProc, int, time.Time) error { return nil })
	pool := portpool.CreatePortPool(34728, 34730) // exactly 2 ports, both held by session
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	oldProbePort := p.warpProbePort
	// Simulate a session without a recorded probe port while the pool is exhausted.
	p.warpProbePort = 0
	t.Cleanup(func() { p.warpProbePort = oldProbePort })

	err := p.ReloadRouting("")
	if err == nil || !strings.Contains(err.Error(), "warp probe port unavailable") {
		t.Fatalf("ReloadRouting err = %v, want probe port unavailable", err)
	}
	if fc1.stops() != 0 || !fc1.IsRunning() || fc2.starts() != 0 {
		t.Errorf("old core disturbed: stops=%d running=%v new starts=%d", fc1.stops(), fc1.IsRunning(), fc2.starts())
	}
	if st := p.GetWarpState(); !st.Active {
		t.Fatalf("Active lost on pre-Stop probe port failure: %+v", st)
	}
	if p.statsApiPort == 0 {
		t.Fatal("statsApiPort cleared on pre-Stop probe port failure")
	}
}

func TestWarpSetTunModeRearmFailureStopsSession(t *testing.T) {
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))
	stubWarpProbe(t, func(coreProc, int, time.Time) error { return nil })
	pool := portpool.CreatePortPool(34730, 34732) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	calls := 0
	p.SetPreStartHandler(func(ips []string) error {
		calls++
		if calls == 1 {
			return nil
		}
		return errors.New("nft rearm denied")
	})
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := p.SetTunMode("whoisthattun", true); err == nil || !strings.Contains(err.Error(), "kill-switch") {
		t.Fatalf("SetTunMode err = %v, want kill-switch rearm failure", err)
	}
	if p.GetStatus().Connection != "disconnected" {
		t.Errorf("status after SetTunMode rearm failure = %q, want disconnected", p.GetStatus().Connection)
	}
	if st := p.GetWarpState(); st.Active {
		t.Errorf("Active after SetTunMode rearm failure = %+v, want false", st)
	}
	if fc2.stops() != 1 {
		t.Errorf("replacement core stops = %d, want 1", fc2.stops())
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Errorf("ports after SetTunMode rearm failure = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
	}
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after SetTunMode rearm failure: %v %v", errA, errB)
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpProbeAppliesToLiteralAndCustomEndpoint(t *testing.T) {
	t.Run("literal endpoint still probed and fails closed", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		probes := 0
		stubWarpProbe(t, func(coreProc, int, time.Time) error {
			probes++
			return errors.New("literal probe failed")
		})
		pool := portpool.CreatePortPool(34732, 34734)
		p := newWarpPM(t, d, pool)
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		err := p.Connect(profile, "", false)
		if err == nil || !strings.Contains(err.Error(), "warp handshake probe failed") {
			t.Fatalf("Connect err = %v, want probe failure", err)
		}
		if probes != 1 {
			t.Fatalf("probe calls = %d, want 1 for literal endpoint", probes)
		}
		if fc.starts() != 1 || fc.stops() != 1 || p.GetWarpState().Active {
			t.Errorf("literal endpoint failure state: starts=%d stops=%d warp=%+v", fc.starts(), fc.stops(), p.GetWarpState())
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("ports leaked after literal probe failure: %v %v", errA, errB)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("custom domain yields one candidate and is probed", func(t *testing.T) {
		oldStrict := resolveDomainStrict
		resolveDomainStrict = func(_ context.Context, domain string, _ []string) (*utils.ResolvedIPs, error) {
			if domain != "warp.custom.example" {
				return nil, errors.New("unexpected DNS lookup: " + domain)
			}
			return &utils.ResolvedIPs{IPv4: []string{"203.0.113.7"}}, nil
		}
		t.Cleanup(func() { resolveDomainStrict = oldStrict })

		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "warp.custom.example:2408")}); err != nil {
			t.Fatal(err)
		}
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		probes := 0
		stubWarpProbe(t, func(_ coreProc, _ int, _ time.Time) error {
			probes++
			return nil
		})
		p := newWarpPM(t, d, nil)
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if probes != 1 {
			t.Fatalf("probe calls = %d, want 1", probes)
		}
		if got := warpConfigEndpoint(t, fc.config()); got != "203.0.113.7:2408" {
			t.Fatalf("endpoint = %q, want 203.0.113.7:2408", got)
		}
		snap := p.getActiveWarp()
		if snap == nil || !reflect.DeepEqual(snap.candidates, []string{"203.0.113.7:2408"}) {
			t.Fatalf("snapshot = %+v, want single custom-domain candidate", snap)
		}
		if p.warpConnectSeq != 1 {
			t.Fatalf("warpConnectSeq = %d, want 1", p.warpConnectSeq)
		}
	})
}

func TestWarpReloadProbeBudgetCapsCandidates(t *testing.T) {
	oldBudget, oldCap := warpProbeReloadBudget, warpProbeReloadCandidateCap
	warpProbeReloadBudget, warpProbeReloadCandidateCap = 140*time.Millisecond, 70*time.Millisecond
	t.Cleanup(func() {
		warpProbeReloadBudget, warpProbeReloadCandidateCap = oldBudget, oldCap
	})
	stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}); err != nil {
		t.Fatal(err)
	}
	cores := []coreProc{newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()}
	stubWarpSeams(t, nextCoreFactory(cores))
	probes := 0
	stubWarpProbe(t, func(_ coreProc, _ int, deadline time.Time) error {
		probes++
		if probes == 1 {
			return nil // Connect
		}
		if wait := time.Until(deadline); wait > 0 {
			time.Sleep(wait)
		}
		return errWarpProbeTimeout
	})
	pool := portpool.CreatePortPool(34734, 34736)
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	start := time.Now()
	err := p.ReloadRouting("")
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "warp handshake probe failed") {
		t.Fatalf("ReloadRouting err = %v, want probe failure", err)
	}
	reloadProbes := probes - 1
	if reloadProbes < 2 || reloadProbes >= 4 {
		t.Fatalf("reload probe attempts = %d, want budget to stop before all 4 candidates", reloadProbes)
	}
	if elapsed < 100*time.Millisecond || elapsed > 900*time.Millisecond {
		t.Fatalf("reload elapsed = %v, want bounded by ~140ms probe budget", elapsed)
	}
	if p.GetStatus().Connection != "disconnected" || p.getActiveWarp() != nil {
		t.Fatalf("state after failed reload budget: status=%q snap=%v", p.GetStatus().Connection, p.getActiveWarp())
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Fatalf("ports after failed reload budget = %d/%d", p.statsApiPort, p.warpProbePort)
	}
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after reload budget failure: %v %v", errA, errB)
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpConnectReleasesOldProbePortOnReconnect(t *testing.T) {
	d := newWarpTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))
	stubWarpProbe(t, func(coreProc, int, time.Time) error { return nil })
	pool := portpool.CreatePortPool(34736, 34738) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("first Connect: %v", err)
	}
	firstStats, firstProbe := p.statsApiPort, p.warpProbePort
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if fc1.stops() < 1 || !fc2.IsRunning() {
		t.Errorf("reconnect cores: fc1 stops=%d fc2 running=%v", fc1.stops(), fc2.IsRunning())
	}
	if p.statsApiPort == 0 || p.warpProbePort == 0 || p.statsApiPort == p.warpProbePort {
		t.Fatalf("ports after reconnect = stats:%d probe:%d", p.statsApiPort, p.warpProbePort)
	}
	if firstStats == firstProbe {
		t.Fatal("initial stats and probe ports collided")
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("pool has free port while second session should hold both ports")
	}
	p.Stop()
	a, errA := pool.GetPort()
	b, errB := pool.GetPort()
	if errA != nil || errB != nil {
		t.Fatalf("ports leaked after reconnect+Stop: %v %v", errA, errB)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after reconnect+Stop")
	}
	pool.ReleasePort(a)
	pool.ReleasePort(b)
}

func TestWarpReloadEndpointsOrderAndDedup(t *testing.T) {
	if got := warpReloadEndpoints(nil); got != nil {
		t.Fatalf("nil snapshot endpoints = %v, want nil", got)
	}
	if got := warpReloadEndpoints(&activeWarpSnapshot{}); len(got) != 0 {
		t.Fatalf("empty snapshot endpoints = %v, want none", got)
	}
	if got := warpReloadEndpoints(&activeWarpSnapshot{resolvedProfile: structs.WarpProfile{Endpoint: "pinned"}}); !reflect.DeepEqual(got, []string{"pinned"}) {
		t.Fatalf("legacy snapshot endpoints = %v, want [pinned]", got)
	}
	snap := &activeWarpSnapshot{
		resolvedProfile: structs.WarpProfile{Endpoint: "c"},
		candidates:      []string{"a", "b", "c", "d"},
	}
	if got, want := warpReloadEndpoints(snap), []string{"c", "d", "a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("wrapped endpoints = %v, want %v", got, want)
	}
	dedup := &activeWarpSnapshot{
		resolvedProfile: structs.WarpProfile{Endpoint: "b"},
		candidates:      []string{"a", "b", "b", "c", "a", "b"},
	}
	if got, want := warpReloadEndpoints(dedup), []string{"b", "c", "a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dedup endpoints = %v, want %v", got, want)
	}
	missingPinned := &activeWarpSnapshot{
		resolvedProfile: structs.WarpProfile{Endpoint: "x"},
		candidates:      []string{"a", "b", "a"},
	}
	if got, want := warpReloadEndpoints(missingPinned), []string{"x", "a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pinned-not-in-list endpoints = %v, want %v", got, want)
	}
}

func TestWarpReloadProbePortAllocationFailureReleasesNewStatsPort(t *testing.T) {
	d := newWarpTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))
	stubWarpProbe(t, func(coreProc, int, time.Time) error { return nil })
	pool := portpool.CreatePortPool(34738, 34740) // exactly 2 ports
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	// Simulate an old session without recorded ports while only one pool port is
	// free: reload allocates a new stats port first, then fails allocating the
	// probe port and must release the newly allocated stats port.
	p.stopMeter()
	pool.ReleasePort(p.statsApiPort)
	pool.ReleasePort(p.warpProbePort)
	p.statsApiPort = 0
	p.warpProbePort = 0
	held, err := pool.GetPort()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.ReleasePort(held) })

	err = p.ReloadRouting("")
	if err == nil || !strings.Contains(err.Error(), "warp probe port unavailable") {
		t.Fatalf("ReloadRouting err = %v, want probe port unavailable", err)
	}
	if fc1.stops() != 0 || !fc1.IsRunning() || fc2.starts() != 0 {
		t.Errorf("old core disturbed: stops=%d running=%v new starts=%d", fc1.stops(), fc1.IsRunning(), fc2.starts())
	}
	if p.GetStatus().Connection != "connected" || !p.GetWarpState().Active {
		t.Fatalf("old session lost on pre-Stop probe port failure: status=%q warp=%+v", p.GetStatus().Connection, p.GetWarpState())
	}
	if p.statsApiPort != 0 || p.warpProbePort != 0 {
		t.Errorf("ports = stats:%d probe:%d, want 0/0", p.statsApiPort, p.warpProbePort)
	}
	released, err := pool.GetPort()
	if err != nil {
		t.Fatalf("newly allocated stats port leaked after probe allocation failure: %v", err)
	}
	if _, err := pool.GetPort(); err == nil {
		t.Fatal("2-port pool yielded three ports after probe allocation failure")
	}
	pool.ReleasePort(released)
}
