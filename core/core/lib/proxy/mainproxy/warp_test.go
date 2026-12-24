package mainproxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"whoisthat-core/db"
	appconfig "whoisthat-core/lib/AppConfig"
	portpool "whoisthat-core/lib/PortPool"
	"whoisthat-core/lib/traffic"
	"whoisthat-core/lib/warp"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

const warpTestVPNURI = "vless://uuid@203.0.113.10:443?type=tcp#WARPCarrier"

func warpTestProfile(t *testing.T, endpoint string) structs.WarpProfile {
	t.Helper()
	p := structs.WarpProfile{
		PrivateKey:    base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		Addresses:     []string{"172.16.0.2/32", "2606:4700:110:8000::2/128"},
		PeerPublicKey: base64.StdEncoding.EncodeToString([]byte("abcdef0123456789abcdef0123456789")),
		Endpoint:      endpoint,
		AllowedIPs:    []string{"0.0.0.0/0", "::/0"},
		MTU:           1280,
		KeepAlive:     25,
	}
	if err := warp.ValidateWarpProfile(&p); err != nil {
		t.Fatalf("test warp profile invalid: %v", err)
	}
	return p
}

func warpTestINI(p structs.WarpProfile) string {
	return "[Interface]\nPrivateKey = " + p.PrivateKey + "\nAddress = " + strings.Join(p.Addresses, ", ") +
		"\nMTU = 1280\n[Peer]\nPublicKey = " + p.PeerPublicKey + "\nEndpoint = " + p.Endpoint + "\nAllowedIPs = 0.0.0.0/0, ::/0\n"
}

type warpFakeCore struct {
	mu         sync.Mutex
	running    bool
	stopCount  int
	startCount int
	startErr   error
	lastConfig []byte
	exited     chan error
	startedCh  chan struct{}
	blockCh    chan struct{}
}

func newWarpFakeCore() *warpFakeCore {
	return &warpFakeCore{exited: make(chan error, 8)}
}

func (f *warpFakeCore) Start(cfg []byte, _ string) error {
	if f.startedCh != nil {
		select {
		case f.startedCh <- struct{}{}:
		default:
		}
	}
	if f.blockCh != nil {
		<-f.blockCh
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCount++
	if f.startErr != nil {
		return f.startErr
	}
	f.lastConfig = append([]byte(nil), cfg...)
	f.running = true
	return nil
}

func (f *warpFakeCore) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCount++
	f.running = false
}

func (f *warpFakeCore) IsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *warpFakeCore) ExitedCh() chan error { return f.exited }

func (f *warpFakeCore) starts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCount
}

func (f *warpFakeCore) stops() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopCount
}

func (f *warpFakeCore) config() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.lastConfig...)
}

func newWarpPM(t *testing.T, database *db.DB, pool *portpool.PortPool) *ProxyManager {
	t.Helper()
	if pool == nil {
		pool = portpool.CreatePortPool(34500, 34520)
	}
	p := &ProxyManager{
		DB:            database,
		portPool:      pool,
		StatusChanged: make(chan structs.ProxyStatus, 16),
		StatsChanged:  make(chan structs.TrafficSample, 16),
	}
	p.setStatusLocked(structs.ProxyStatus{Connection: "disconnected"})
	t.Cleanup(p.Stop)
	return p
}

func stubWarpSeams(t *testing.T, factory func() coreProc) {
	t.Helper()
	oldNew := newCore
	oldValidate := validateXrayConfig
	oldProbe := warpProbeFunc
	newCore = factory
	validateXrayConfig = func([]byte, string) error { return nil }
	warpProbeFunc = func(coreProc, int, time.Time) error { return nil }
	t.Cleanup(func() {
		newCore = oldNew
		validateXrayConfig = oldValidate
		warpProbeFunc = oldProbe
	})
}

func stubWarpValidate(t *testing.T, fn func([]byte, string) error) {
	t.Helper()
	old := validateXrayConfig
	validateXrayConfig = fn
	t.Cleanup(func() { validateXrayConfig = old })
}

func newWarpTestDB(t *testing.T) *db.DB {
	t.Helper()
	d := &db.DB{Path: t.TempDir()}
	d.Initialize()
	return d
}

func findWarpOutbound(t *testing.T, cfgJSON []byte) map[string]interface{} {
	t.Helper()
	var cfg map[string]interface{}
	if err := json.Unmarshal(cfgJSON, &cfg); err != nil {
		t.Fatalf("unmarshal xray config: %v", err)
	}
	for _, raw := range cfg["outbounds"].([]interface{}) {
		ob := raw.(map[string]interface{})
		if ob["tag"] == "warp-out" {
			return ob
		}
	}
	return nil
}

func warpOutboundTags(cfgJSON []byte) []string {
	var cfg map[string]interface{}
	_ = json.Unmarshal(cfgJSON, &cfg)
	var tags []string
	for _, raw := range cfg["outbounds"].([]interface{}) {
		ob := raw.(map[string]interface{})
		tags = append(tags, ob["tag"].(string))
	}
	return tags
}

func TestWarpConnectShareLinkAppliesOverlay(t *testing.T) {
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatalf("SaveWarp: %v", err)
	}

	p := newWarpPM(t, d, nil)
	fc := newWarpFakeCore()
	stubWarpSeams(t, func() coreProc { return fc })

	var preStartIPs []string
	p.SetPreStartHandler(func(ips []string) error {
		preStartIPs = append([]string(nil), ips...)
		return nil
	})

	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	cfgBytes := fc.config()
	warpOB := findWarpOutbound(t, cfgBytes)
	if warpOB == nil {
		t.Fatalf("warp-out missing from config: %s", cfgBytes)
	}
	if warpOB["protocol"] != "wireguard" {
		t.Errorf("warp-out protocol = %v", warpOB["protocol"])
	}
	settings := warpOB["settings"].(map[string]interface{})
	if settings["noKernelTun"] != true || settings["mtu"] != float64(1280) {
		t.Errorf("unexpected warp settings: %+v", settings)
	}
	if _, ok := settings["domainStrategy"]; ok {
		t.Errorf("warp-out settings must not set domainStrategy: %+v", settings)
	}
	dialer := warpOB["streamSettings"].(map[string]interface{})["sockopt"].(map[string]interface{})["dialerProxy"]
	if dialer != "proxy" {
		t.Errorf("dialerProxy = %v, want proxy", dialer)
	}

	var cfg map[string]interface{}
	_ = json.Unmarshal(cfgBytes, &cfg)
	rules := cfg["routing"].(map[string]interface{})["rules"].([]interface{})
	lastRule := rules[len(rules)-1].(map[string]interface{})
	if lastRule["outboundTag"] != "warp-out" || lastRule["network"] != "tcp,udp" {
		t.Errorf("terminal rule = %+v, want tcp,udp -> warp-out", lastRule)
	}
	for _, r := range rules {
		rule := r.(map[string]interface{})
		if rule["outboundTag"] == "proxy" {
			t.Errorf("rule still routes to carrier directly: %+v", rule)
		}
	}

	for _, ip := range append(append([]string{}, p.profileIPs...), preStartIPs...) {
		if ip == "162.159.192.1" {
			t.Errorf("WARP endpoint IP leaked into VPN/kill-switch IPs: %v (profileIPs=%v preStart=%v)", ip, p.profileIPs, preStartIPs)
		}
	}

	st := p.GetWarpState()
	if !st.Enabled || !st.Active || st.Pending || !st.Configured || st.Endpoint != "162.159.192.1:2408" || st.MTU != 1280 {
		t.Errorf("GetWarpState after connect = %+v", st)
	}

	b, _ := json.Marshal(st)
	if strings.Contains(string(b), rec.Profile.PrivateKey) || strings.Contains(string(b), rec.Profile.PeerPublicKey) {
		t.Errorf("WarpState JSON leaks key material: %s", b)
	}
}

func TestWarpGetWarpStatePendingMatrix(t *testing.T) {
	d := newWarpTestDB(t)
	baseProf := warpTestProfile(t, "warp.example.test:2408")
	baseRec := structs.WarpRecord{Enabled: true, Profile: baseProf}

	seedActive := func(p *ProxyManager, rec structs.WarpRecord) {
		p.setActiveWarp(&activeWarpSnapshot{
			record:          rec,
			resolvedProfile: func() structs.WarpProfile { pr := rec.Profile; pr.Endpoint = "162.159.192.1:2408"; return pr }(),
		})
		p.setStatusLocked(structs.ProxyStatus{Connection: "connected"})
	}

	t.Run("zero value manager", func(t *testing.T) {
		st := (&ProxyManager{}).GetWarpState()
		if st.Enabled || st.Active || st.Pending || st.Configured || st.Error != "" {
			t.Fatalf("zero-value state = %+v", st)
		}
	})

	t.Run("nil DB", func(t *testing.T) {
		p := newWarpPM(t, nil, nil)
		seedActive(p, baseRec)
		st := p.GetWarpState()
		if st.Enabled || !st.Active || st.Pending || st.Configured || st.Error != "" {
			t.Fatalf("nil DB state = %+v", st)
		}
	})

	cases := []struct {
		name       string
		connected  bool
		active     bool
		saved      *structs.WarpRecord
		wantActive bool
		wantPend   bool
		wantEnab   bool
		wantConf   bool
	}{
		{"disconnected enabled saved", false, false, &baseRec, false, false, true, true},
		{"connected no warp saved enabled", true, false, &baseRec, false, true, true, true},
		{"connected no warp saved disabled", true, false, &[]structs.WarpRecord{{Enabled: false, Profile: baseProf}}[0], false, false, false, true},
		{"connected warp unchanged domain saved", true, true, &baseRec, true, false, true, true},
		{"connected warp disabled in db", true, true, &[]structs.WarpRecord{{Enabled: false, Profile: baseProf}}[0], true, true, false, true},
		{"connected no warp and no file", true, false, nil, false, false, false, false},
		{"connected active warp but file cleared", true, true, nil, true, true, false, false},
		{"disconnected cleared file", false, false, nil, false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbase := &db.DB{Path: dir}
			dbase.Initialize()
			if tc.saved != nil {
				if err := dbase.SaveWarp(*tc.saved); err != nil {
					t.Fatalf("SaveWarp: %v", err)
				}
			}
			p := &ProxyManager{DB: dbase}
			p.setStatusLocked(structs.ProxyStatus{Connection: map[bool]string{true: "connected", false: "disconnected"}[tc.connected]})
			if tc.active {
				p.setActiveWarp(&activeWarpSnapshot{
					record:          baseRec,
					resolvedProfile: structs.WarpProfile{Endpoint: "162.159.192.1:2408"},
				})
			}
			st := p.GetWarpState()
			if st.Active != tc.wantActive || st.Pending != tc.wantPend || st.Enabled != tc.wantEnab || st.Configured != tc.wantConf {
				t.Fatalf("GetWarpState = %+v; want Active=%v Pending=%v Enabled=%v Configured=%v", st, tc.wantActive, tc.wantPend, tc.wantEnab, tc.wantConf)
			}
			if st.Configured && st.Error == "" {
				if st.Endpoint != tc.saved.Profile.Endpoint {
					t.Errorf("Endpoint = %q, want saved endpoint %q (not resolved IP)", st.Endpoint, tc.saved.Profile.Endpoint)
				}
			}
		})
	}

	t.Run("connected warp profile replaced same enabled", func(t *testing.T) {
		_ = d
		dbase := newWarpTestDB(t)
		if err := dbase.SaveWarp(baseRec); err != nil {
			t.Fatal(err)
		}
		p := &ProxyManager{DB: dbase}
		seedActive(p, baseRec)
		replaced := baseRec
		replaced.Profile.KeepAlive = 60
		if err := dbase.SaveWarp(replaced); err != nil {
			t.Fatal(err)
		}
		st := p.GetWarpState()
		if !st.Active || !st.Pending {
			t.Fatalf("replaced profile: Active=%v Pending=%v, want both true", st.Active, st.Pending)
		}
	})

	t.Run("saved disabled connect then enabled pending", func(t *testing.T) {
		dbase := newWarpTestDB(t)
		recOff := baseRec
		recOff.Enabled = false
		if err := dbase.SaveWarp(recOff); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, dbase, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect without warp: %v", err)
		}
		if findWarpOutbound(t, fc.config()) != nil {
			t.Fatal("warp-out present when saved Enabled=false")
		}
		if err := dbase.SaveWarp(baseRec); err != nil {
			t.Fatal(err)
		}
		st := p.GetWarpState()
		if st.Active || !st.Pending {
			t.Fatalf("saved enabled=true on non-warp session: %+v, want Active=false Pending=true", st)
		}
	})

	t.Run("reloading keeps pending computed from snapshot", func(t *testing.T) {
		mk := func(t *testing.T, saved bool, seed bool, mutateSaved bool) *ProxyManager {
			t.Helper()
			dbase := newWarpTestDB(t)
			if saved {
				if err := dbase.SaveWarp(baseRec); err != nil {
					t.Fatal(err)
				}
			}
			p := &ProxyManager{DB: dbase}
			if seed {
				seedActive(p, baseRec)
			} else {
				p.setStatusLocked(structs.ProxyStatus{Connection: "connected"})
			}
			p.reloading.Store(true)
			if mutateSaved {
				changed := baseRec
				changed.Profile.KeepAlive = 60
				if err := dbase.SaveWarp(changed); err != nil {
					t.Fatal(err)
				}
			}
			return p
		}

		if st := mk(t, true, true, false).GetWarpState(); st.Active || st.Pending {
			t.Fatalf("matching snapshot during reload = %+v, want Active=false Pending=false", st)
		}
		if st := mk(t, true, true, true).GetWarpState(); st.Active || !st.Pending {
			t.Fatalf("changed saved record during reload = %+v, want Active=false Pending=true", st)
		}
		if st := mk(t, true, false, false).GetWarpState(); st.Active || !st.Pending {
			t.Fatalf("connected without WARP + saved enabled during reload = %+v, want Active=false Pending=true", st)
		}
		if st := mk(t, false, false, false).GetWarpState(); st.Active || st.Pending {
			t.Fatalf("no WARP saved during reload = %+v, want Active=false Pending=false", st)
		}
	})
}

func TestWarpGetWarpStateLockFreeDuringConnect(t *testing.T) {
	d := newWarpTestDB(t)
	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
		t.Fatal(err)
	}
	p := newWarpPM(t, d, nil)
	fc := newWarpFakeCore()
	fc.startedCh = make(chan struct{}, 1)
	fc.blockCh = make(chan struct{})
	stubWarpSeams(t, func() coreProc { return fc })

	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	connectDone := make(chan error, 1)
	go func() { connectDone <- p.Connect(profile, "", false) }()

	select {
	case <-fc.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("Connect did not reach fake core Start")
	}

	gotCh := make(chan structs.WarpState, 1)
	go func() { gotCh <- p.GetWarpState() }()
	select {
	case st := <-gotCh:
		if !st.Enabled || st.Active {
			t.Errorf("state during connect = %+v", st)
		}
	case <-time.After(500 * time.Millisecond):
		close(fc.blockCh)
		<-connectDone
		t.Fatal("GetWarpState blocked on p.mu during Connect")
	}

	close(fc.blockCh)
	if err := <-connectDone; err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if st := p.GetWarpState(); !st.Active || st.Pending {
		t.Fatalf("post-connect state = %+v", st)
	}
}

func TestWarpTrafficClassificationExplicitFlag(t *testing.T) {
	d := newWarpTestDB(t)
	fc1, fc2, fc3, fc4 := newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()
	cores := []coreProc{fc1, fc2, fc3, fc4}
	idx := 0
	stubWarpSeams(t, func() coreProc {
		c := cores[idx]
		if idx < len(cores)-1 {
			idx++
		}
		return c
	})

	oldClassify := classifyOutbounds
	var flags []bool
	classifyOutbounds = func(cfg []byte, warpApplied bool) (map[string]traffic.Category, error) {
		flags = append(flags, warpApplied)
		return oldClassify(cfg, warpApplied)
	}
	t.Cleanup(func() { classifyOutbounds = oldClassify })

	p := newWarpPM(t, d, nil)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect without WARP: %v", err)
	}
	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting without WARP: %v", err)
	}
	p.Stop()

	if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
		t.Fatal(err)
	}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect with WARP: %v", err)
	}
	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting with WARP: %v", err)
	}

	want := []bool{false, false, true, true}
	if !reflect.DeepEqual(flags, want) {
		t.Fatalf("classify warpApplied flags = %v, want %v (connect/reload without and with WARP)", flags, want)
	}
}

func TestWarpResolveProfileEndpoint(t *testing.T) {
	prof := warpTestProfile(t, "162.159.192.1:2408")

	t.Run("literal IPv4 no DNS", func(t *testing.T) {
		got, hosts, err := resolveWarpProfileEndpoint(prof, nil)
		if err != nil || got.Endpoint != "162.159.192.1:2408" || hosts != nil {
			t.Fatalf("got=%+v hosts=%v err=%v", got, hosts, err)
		}
	})

	t.Run("literal IPv6 brackets", func(t *testing.T) {
		p6 := prof
		p6.Endpoint = "[2001:db8::1]:2408"
		got, hosts, err := resolveWarpProfileEndpoint(p6, nil)
		if err != nil || got.Endpoint != "[2001:db8::1]:2408" || hosts != nil {
			t.Fatalf("got=%+v hosts=%v err=%v", got, hosts, err)
		}
	})

	t.Run("empty dns servers fails immediately without system fallback", func(t *testing.T) {
		pd := prof
		pd.Endpoint = "nonexistent-host-that-would-resolve-via-system.invalid:2408"
		start := time.Now()
		_, _, err := resolveWarpProfileEndpoint(pd, nil)
		if err == nil {
			t.Fatal("expected error for empty dnsServers")
		}
		if time.Since(start) > time.Second {
			t.Fatalf("empty dnsServers took too long: %v", time.Since(start))
		}
	})

	t.Run("blackhole dns fails within budget", func(t *testing.T) {
		oldTimeout := warpResolveTimeout
		warpResolveTimeout = 150 * time.Millisecond
		t.Cleanup(func() { warpResolveTimeout = oldTimeout })
		pd := prof
		pd.Endpoint = "warp.example.test:2408"
		start := time.Now()
		_, _, err := resolveWarpProfileEndpoint(pd, []string{"192.0.2.1"})
		if err == nil {
			t.Fatal("expected error for unreachable dns server")
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("resolve took too long: %v", time.Since(start))
		}
	})

	t.Run("ip preference and hosts map", func(t *testing.T) {
		res := &utils.ResolvedIPs{IPv4: []string{"203.0.113.9", "203.0.113.9"}, IPv6: []string{"2001:db8::9"}}
		if pick := pickWarpIP(res); pick != "203.0.113.9" {
			t.Errorf("pickWarpIP = %q, want IPv4 first", pick)
		}
		hosts := warpBootstrapForHost("warp.example.test", res)
		if !reflect.DeepEqual(hosts["warp.example.test"], []string{"203.0.113.9", "2001:db8::9"}) {
			t.Errorf("hosts = %v", hosts)
		}
		v6only := &utils.ResolvedIPs{IPv6: []string{"2001:db8::7"}}
		if pick := pickWarpIP(v6only); pick != "2001:db8::7" || net.JoinHostPort(pick, "2408") != "[2001:db8::7]:2408" {
			t.Errorf("IPv6-only pick = %q", pick)
		}
	})
}

func TestWarpConnectFailClosed(t *testing.T) {
	t.Run("plaintext warp.json fails even when previously disabled and stops old core", func(t *testing.T) {
		d := newWarpTestDB(t)
		off := structs.WarpRecord{Enabled: false, Profile: warpTestProfile(t, "162.159.192.1:2408")}
		if err := d.SaveWarp(off); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d.Path, "warp.json"), []byte(`{"enabled":false,"profile":{}}`), 0600); err != nil {
			t.Fatal(err)
		}

		pool := portpool.CreatePortPool(34600, 34602) // 2 ports
		p := newWarpPM(t, d, pool)
		oldFC := newWarpFakeCore()
		oldFC.running = true
		p.core = oldFC
		p.setStatusLocked(structs.ProxyStatus{Connection: "connected"})
		heldPort, err := pool.GetPort()
		if err != nil {
			t.Fatal(err)
		}
		p.statsApiPort = heldPort

		newFC := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return newFC })

		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("Connect succeeded with corrupt warp.json")
		}
		if oldFC.stops() != 1 {
			t.Errorf("old core stop count = %d, want 1", oldFC.stops())
		}
		if newFC.starts() != 0 {
			t.Errorf("new core Start called %d times", newFC.starts())
		}
		if st := p.GetStatus().Connection; st != "disconnected" {
			t.Errorf("status = %q, want disconnected", st)
		}
		ws := p.GetWarpState()
		if ws.Active || ws.Error == "" || ws.Enabled {
			t.Errorf("GetWarpState on corrupt file = %+v", ws)
		}
		if p.statsApiPort != 0 {
			t.Errorf("statsApiPort = %d, want 0", p.statsApiPort)
		}
		// Both pool ports must be free now (old statsApiPort released at step 0, no new leak).
		a, err1 := pool.GetPort()
		b, err2 := pool.GetPort()
		if err1 != nil || err2 != nil {
			t.Fatalf("ports leaked after failed connect: %v %v", err1, err2)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("undecryptable warp.json degrades DB", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := os.WriteFile(filepath.Join(d.Path, "warp.json"), []byte(`{"ciphertext":"AAAA"}`), 0600); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("Connect succeeded with undecryptable warp.json")
		}
		if d.Status().State != "read-only" {
			t.Errorf("db status = %+v, want read-only", d.Status())
		}
		if fc.starts() != 0 || p.GetWarpState().Error == "" {
			t.Errorf("fc starts = %d, warp state = %+v", fc.starts(), p.GetWarpState())
		}
	})

	t.Run("domain endpoint with unreachable DNS fails closed in Connect", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "warp.example.test:2408")}); err != nil {
			t.Fatal(err)
		}
		oldCfg := appconfig.GetConfig()
		if err := appconfig.SetNetworkSettings(structs.NetworkSettings{TunMTU: oldCfg.TunMTU, DnsServers: []string{"192.0.2.1"}}); err != nil {
			t.Fatalf("SetNetworkSettings: %v", err)
		}
		t.Cleanup(func() {
			_ = appconfig.SetNetworkSettings(structs.NetworkSettings{TunMTU: oldCfg.TunMTU, DnsServers: oldCfg.DnsServers})
		})
		oldTimeout := warpResolveTimeout
		warpResolveTimeout = 150 * time.Millisecond
		t.Cleanup(func() { warpResolveTimeout = oldTimeout })

		pool := portpool.CreatePortPool(34610, 34611) // 1 port
		p := newWarpPM(t, d, pool)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("Connect succeeded with unreachable WARP DNS")
		}
		if fc.starts() != 0 || p.GetStatus().Connection != "disconnected" {
			t.Errorf("starts=%d status=%q", fc.starts(), p.GetStatus().Connection)
		}
		port, err := pool.GetPort()
		if err != nil {
			t.Fatalf("api port leaked on DNS failure: %v", err)
		}
		pool.ReleasePort(port)
	})

	t.Run("unsupported carrier hysteria fails closed", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "hy", Protocol: "hysteria2", Address: "127.0.0.1", Uri: "hysteria2://pw@127.0.0.1:443?sni=x#hy2"}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("Connect succeeded with hysteria carrier and WARP enabled")
		}
		if fc.starts() != 0 || p.GetStatus().Connection != "disconnected" || p.GetWarpState().Active {
			t.Errorf("starts=%d status=%q active=%v", fc.starts(), p.GetStatus().Connection, p.GetWarpState().Active)
		}
	})

	t.Run("preflight validate failure fails closed with WARP", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		pool := portpool.CreatePortPool(34620, 34622) // 2 ports: stats + probe
		p := newWarpPM(t, d, pool)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		stubWarpValidate(t, func([]byte, string) error { return errors.New("xray rejected config") })

		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("Connect succeeded despite preflight failure")
		}
		if fc.starts() != 0 || p.GetStatus().Connection != "disconnected" || p.GetWarpState().Active {
			t.Errorf("starts=%d status=%q active=%v", fc.starts(), p.GetStatus().Connection, p.GetWarpState().Active)
		}
		// Both stats and probe ports must be released after preflight failure.
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("ports leaked after preflight failure: %v %v", errA, errB)
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("preflight build failure is fatal for WARP and warn-skip for non-WARP", func(t *testing.T) {
		d := newWarpTestDB(t)
		rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
		if err := d.SaveWarp(rec); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		oldBuild := buildPreflightConfig
		buildPreflightConfig = func(structs.Profile, int, int, int, structs.RoutingSelection, bool, bool, json.RawMessage, *structs.WarpProfile, int) ([]byte, error) {
			return nil, errors.New("synthetic preflight build failure")
		}
		t.Cleanup(func() { buildPreflightConfig = oldBuild })

		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil {
			t.Fatal("WARP Connect succeeded despite preflight build failure")
		}
		if fc.starts() != 0 {
			t.Fatalf("core started on WARP preflight build failure")
		}

		rec.Enabled = false
		if err := d.SaveWarp(rec); err != nil {
			t.Fatal(err)
		}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("non-WARP Connect should keep warning+skip behavior, got %v", err)
		}
		if fc.starts() != 1 {
			t.Fatalf("non-WARP core starts = %d, want 1", fc.starts())
		}
	})
}

func TestWarpReloadUsesActiveSnapshotAndLifecycle(t *testing.T) {
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}

	fc1, fc2, fc3 := newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()
	cores := []coreProc{fc1, fc2, fc3}
	idx := 0
	stubWarpSeams(t, func() coreProc {
		c := cores[idx]
		if idx < len(cores)-1 {
			idx++
		}
		return c
	})

	pool := portpool.CreatePortPool(34630, 34640)
	p := newWarpPM(t, d, pool)
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	savedStatsPort := p.statsApiPort

	// Change saved WARP off in DB mid-session: reload keeps ACTIVE session WARP.
	rec.Enabled = false
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting: %v", err)
	}
	if fc1.stops() != 1 || fc2.starts() != 1 {
		t.Fatalf("fc1 stops=%d fc2 starts=%d, want 1 and 1", fc1.stops(), fc2.starts())
	}
	if findWarpOutbound(t, fc2.config()) == nil {
		t.Fatal("reload dropped active WARP even though DB changed")
	}
	if p.statsApiPort != savedStatsPort {
		t.Errorf("statsApiPort changed from %d to %d", savedStatsPort, p.statsApiPort)
	}
	if st := p.GetWarpState(); !st.Active || !st.Pending || st.Enabled {
		t.Errorf("state after reload with DB disabled = %+v, want Active=true Pending=true Enabled=false", st)
	}

	// Stop clears Active/Pending; next Connect uses new DB setting (WARP off).
	p.Stop()
	if st := p.GetWarpState(); st.Active || st.Pending {
		t.Fatalf("state after Stop = %+v", st)
	}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if findWarpOutbound(t, fc3.config()) != nil {
		t.Fatal("second Connect still applied WARP after disabled in DB")
	}
	if st := p.GetWarpState(); st.Active || st.Pending {
		t.Fatalf("state after second Connect = %+v", st)
	}
}

func TestWarpReloadDomainSnapshotBootstrapAndPending(t *testing.T) {
	d := newWarpTestDB(t)
	domainRec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "warp.example.test:2408")}
	if err := d.SaveWarp(domainRec); err != nil {
		t.Fatal(err)
	}
	p := newWarpPM(t, d, nil)
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, func() coreProc { return fc2 })

	resolvedProf := domainRec.Profile
	resolvedProf.Endpoint = "162.159.192.1:2408"
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "vpn.example.test", Uri: "vless://uuid@203.0.113.10:443?type=tcp#VPN"}
	// Seed a connected session directly (domain DNS already resolved to resolvedProf).
	p.profileIPs = []string{"203.0.113.10"}
	p.core = fc1
	fc1.running = true
	p.setStatusLocked(structs.ProxyStatus{Connection: "connected", Profile: profile})
	p.setActiveWarp(&activeWarpSnapshot{
		record:          domainRec,
		resolvedProfile: resolvedProf,
		bootstrapHosts:  map[string][]string{"warp.example.test": {"162.159.192.1"}},
	})

	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting: %v", err)
	}
	if st := p.GetWarpState(); !st.Active || st.Pending {
		t.Fatalf("domain snapshot state after reload = %+v, want Active=true Pending=false", st)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(fc2.config(), &cfg); err != nil {
		t.Fatal(err)
	}
	hosts := cfg["dns"].(map[string]interface{})["hosts"].(map[string]interface{})
	if hosts["warp.example.test"] == nil {
		t.Errorf("WARP host missing from reload dns.hosts: %v", hosts)
	}
}

func TestInjectRoutingConfigLegacyBootstrapHosts(t *testing.T) {
	input := []byte(`{"outbounds":[{"tag":"proxy","protocol":"vless"}],"dns":{"servers":["1.1.1.1"],"hosts":{"keep.example":"9.9.9.9"}}}`)
	sel := structs.RoutingSelection{
		Source: "manual",
		BootstrapHosts: map[string][]string{
			"keep.example":  {"1.1.1.1"},
			"one.example":   {"203.0.113.1"},
			"multi.example": {"203.0.113.2", "203.0.113.3"},
		},
	}
	out, err := injectRoutingConfig(input, sel, false)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	hosts := cfg["dns"].(map[string]interface{})["hosts"].(map[string]interface{})
	if hosts["keep.example"] != "9.9.9.9" {
		t.Errorf("existing host overwritten: %v", hosts["keep.example"])
	}
	if hosts["one.example"] != "203.0.113.1" {
		t.Errorf("single IP host = %v, want string", hosts["one.example"])
	}
	if !reflect.DeepEqual(hosts["multi.example"], []interface{}{"203.0.113.2", "203.0.113.3"}) {
		t.Errorf("multi IP host = %v", hosts["multi.example"])
	}
}

func TestWarpReloadPendingWithoutActiveWarp(t *testing.T) {
	d := newWarpTestDB(t)
	off := structs.WarpRecord{Enabled: false, Profile: warpTestProfile(t, "162.159.192.1:2408")}
	if err := d.SaveWarp(off); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	fc2.startedCh = make(chan struct{}, 1)
	fc2.blockCh = make(chan struct{})
	cores := []coreProc{fc1, fc2}
	idx := 0
	stubWarpSeams(t, func() coreProc {
		c := cores[idx]
		if idx < len(cores)-1 {
			idx++
		}
		return c
	})

	p := newWarpPM(t, d, portpool.CreatePortPool(34699, 34701))
	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect without WARP: %v", err)
	}
	if st := p.GetWarpState(); st.Active || st.Pending {
		t.Fatalf("initial non-WARP state = %+v", st)
	}
	// Enable WARP in the DB while connected without WARP: pending must persist
	// through the routing reload swap instead of being masked by reloading.
	on := off
	on.Enabled = true
	if err := d.SaveWarp(on); err != nil {
		t.Fatal(err)
	}
	if st := p.GetWarpState(); st.Active || !st.Pending {
		t.Fatalf("pending before reload = %+v, want Active=false Pending=true", st)
	}

	done := make(chan error, 1)
	var once sync.Once
	unblock := func() { once.Do(func() { close(fc2.blockCh) }) }
	t.Cleanup(unblock)
	go func() { done <- p.ReloadRouting("") }()
	select {
	case <-fc2.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("reload did not reach replacement Start")
	}
	if st := p.GetWarpState(); st.Active || !st.Pending {
		t.Fatalf("state during reload without active WARP = %+v, want Active=false Pending=true", st)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatalf("ReloadRouting: %v", err)
	}
	if st := p.GetWarpState(); st.Active || !st.Pending {
		t.Fatalf("state after reload without active WARP = %+v, want Active=false Pending=true", st)
	}
}

func TestWarpReloadFailuresAndPortCleanup(t *testing.T) {
	connectWithWarp := func(t *testing.T, pool *portpool.PortPool, cores []coreProc) *ProxyManager {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, pool)
		idx := 0
		stubWarpSeams(t, func() coreProc {
			c := cores[idx]
			if idx < len(cores)-1 {
				idx++
			}
			return c
		})
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		return p
	}

	t.Run("validate failure before Stop keeps old core and reused port", func(t *testing.T) {
		pool := portpool.CreatePortPool(34650, 34652) // 2 ports: stats + probe
		fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
		p := connectWithWarp(t, pool, []coreProc{fc1, fc2})
		savedPort := p.statsApiPort
		savedProbePort := p.warpProbePort
		if savedPort == 0 || savedProbePort == 0 || savedPort == savedProbePort {
			t.Fatalf("ports after connect = stats:%d probe:%d, want two distinct ports", savedPort, savedProbePort)
		}
		stubWarpValidate(t, func([]byte, string) error { return errors.New("bad config") })

		if err := p.ReloadRouting(""); err == nil {
			t.Fatal("ReloadRouting succeeded despite validation failure")
		}
		if fc1.stops() != 0 || !fc1.IsRunning() || fc2.starts() != 0 {
			t.Errorf("old core disturbed: fc1 stops=%d running=%v fc2 starts=%d", fc1.stops(), fc1.IsRunning(), fc2.starts())
		}
		if !p.GetWarpState().Active {
			t.Error("Active became false after pre-Stop reload failure")
		}
		if p.statsApiPort != savedPort || p.warpProbePort != savedProbePort {
			t.Errorf("ports changed to stats:%d probe:%d, want %d/%d", p.statsApiPort, p.warpProbePort, savedPort, savedProbePort)
		}
		// Both reused ports must NOT have been released into the 2-port pool.
		if _, err := pool.GetPort(); err == nil {
			t.Fatal("reused stats/probe port leaked into pool while old core still uses it")
		}
	})

	t.Run("newly allocated port released on pre-Stop failure", func(t *testing.T) {
		pool := portpool.CreatePortPool(34660, 34662) // 2 ports
		fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
		p := connectWithWarp(t, pool, []coreProc{fc1, fc2})
		// Simulate a session with no ports assigned (e.g. pool was exhausted at Connect).
		oldPort := p.statsApiPort
		oldProbe := p.warpProbePort
		p.stopMeter()
		pool.ReleasePort(oldPort)
		pool.ReleasePort(oldProbe)
		p.statsApiPort = 0
		p.warpProbePort = 0

		stubWarpValidate(t, func([]byte, string) error { return errors.New("bad config") })
		if err := p.ReloadRouting(""); err == nil {
			t.Fatal("ReloadRouting succeeded despite validation failure")
		}
		if fc1.stops() != 0 || p.statsApiPort != 0 || p.warpProbePort != 0 {
			t.Errorf("fc1 stops=%d statsApiPort=%d warpProbePort=%d", fc1.stops(), p.statsApiPort, p.warpProbePort)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("freshly allocated reload ports leaked: %v %v", errA, errB)
		}
		if _, err := pool.GetPort(); err == nil {
			t.Fatal("2-port pool yielded three ports: double release occurred")
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("SetTunMode preflight build failure before swap keeps Active true", func(t *testing.T) {
		pool := portpool.CreatePortPool(34670, 34672)
		fc1 := newWarpFakeCore()
		p := connectWithWarp(t, pool, []coreProc{fc1})
		oldBuild := buildPreflightConfig
		buildPreflightConfig = func(structs.Profile, int, int, int, structs.RoutingSelection, bool, bool, json.RawMessage, *structs.WarpProfile, int) ([]byte, error) {
			return nil, errors.New("tun preflight build failed")
		}
		t.Cleanup(func() { buildPreflightConfig = oldBuild })

		if err := p.SetTunMode("whoisthattun", true); err == nil {
			t.Fatal("SetTunMode succeeded despite preflight build failure with WARP")
		}
		if fc1.stops() != 0 || !p.GetWarpState().Active {
			t.Errorf("Active lost on pre-swap SetTunMode failure: stops=%d state=%+v", fc1.stops(), p.GetWarpState())
		}
	})

	t.Run("Start failure after Stop clears Active and releases reused ports once", func(t *testing.T) {
		pool := portpool.CreatePortPool(34680, 34682) // 2 ports: stats + probe
		fc1 := newWarpFakeCore()
		fcBad := newWarpFakeCore()
		fcBad.startErr = errors.New("xray start failed")
		p := connectWithWarp(t, pool, []coreProc{fc1, fcBad})

		if err := p.ReloadRouting(""); err == nil {
			t.Fatal("ReloadRouting succeeded despite Start failure")
		}
		st := p.GetWarpState()
		if p.GetStatus().Connection != "disconnected" || st.Active || st.Pending {
			t.Errorf("state after failed reload Start: status=%q active=%v pending=%v", p.GetStatus().Connection, st.Active, st.Pending)
		}
		if p.statsApiPort != 0 || p.warpProbePort != 0 {
			t.Errorf("ports = stats:%d probe:%d, want both 0", p.statsApiPort, p.warpProbePort)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("reused ports not released after failed Start: %v %v", errA, errB)
		}
		if _, err := pool.GetPort(); err == nil {
			t.Fatal("2-port pool yielded three ports: double release occurred")
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("Start failure after Stop releases freshly allocated ports once", func(t *testing.T) {
		pool := portpool.CreatePortPool(34690, 34692) // 2 ports
		fc1 := newWarpFakeCore()
		fcBad := newWarpFakeCore()
		fcBad.startErr = errors.New("xray start failed")
		p := connectWithWarp(t, pool, []coreProc{fc1, fcBad})
		p.stopMeter()
		pool.ReleasePort(p.statsApiPort)
		pool.ReleasePort(p.warpProbePort)
		p.statsApiPort = 0
		p.warpProbePort = 0

		if err := p.ReloadRouting(""); err == nil {
			t.Fatal("ReloadRouting succeeded despite Start failure")
		}
		if p.statsApiPort != 0 || p.warpProbePort != 0 {
			t.Errorf("ports = stats:%d probe:%d, want both 0", p.statsApiPort, p.warpProbePort)
		}
		a, errA := pool.GetPort()
		b, errB := pool.GetPort()
		if errA != nil || errB != nil {
			t.Fatalf("freshly allocated ports not released after failed Start: %v %v", errA, errB)
		}
		if _, err := pool.GetPort(); err == nil {
			t.Fatal("double release into 2-port pool")
		}
		pool.ReleasePort(a)
		pool.ReleasePort(b)
	})

	t.Run("Active is false while reload swaps cores and restored after Start", func(t *testing.T) {
		pool := portpool.CreatePortPool(34695, 34697)
		fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
		fc2.startedCh = make(chan struct{}, 1)
		fc2.blockCh = make(chan struct{})
		p := connectWithWarp(t, pool, []coreProc{fc1, fc2})
		if !p.GetWarpState().Active {
			t.Fatal("Active should be true after initial WARP Connect")
		}

		done := make(chan error, 1)
		var unblockOnce sync.Once
		unblock := func() { unblockOnce.Do(func() { close(fc2.blockCh) }) }
		t.Cleanup(unblock)
		go func() { done <- p.ReloadRouting("") }()
		select {
		case <-fc2.startedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("reload did not reach replacement Start")
		}
		if st := p.GetWarpState(); st.Active || st.Pending {
			t.Fatalf("state during swap = %+v, want Active=false Pending=false", st)
		}
		unblock()
		if err := <-done; err != nil {
			t.Fatalf("ReloadRouting: %v", err)
		}
		if st := p.GetWarpState(); !st.Active || st.Pending {
			t.Fatalf("state after successful reload = %+v, want Active=true Pending=false", st)
		}
	})

	t.Run("changed saved record stays Pending during reload swap", func(t *testing.T) {
		pool := portpool.CreatePortPool(34697, 34699)
		fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
		fc2.startedCh = make(chan struct{}, 1)
		fc2.blockCh = make(chan struct{})
		p := connectWithWarp(t, pool, []coreProc{fc1, fc2})
		rec, found, err := p.DB.LoadWarp()
		if err != nil || !found {
			t.Fatalf("LoadWarp: found=%v err=%v", found, err)
		}
		rec.Profile.KeepAlive = 60
		if err := p.DB.SaveWarp(rec); err != nil {
			t.Fatal(err)
		}

		done := make(chan error, 1)
		var unblockOnce sync.Once
		unblock := func() { unblockOnce.Do(func() { close(fc2.blockCh) }) }
		t.Cleanup(unblock)
		go func() { done <- p.ReloadRouting("") }()
		select {
		case <-fc2.startedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("reload did not reach replacement Start")
		}
		if st := p.GetWarpState(); st.Active || !st.Pending {
			t.Fatalf("state during swap with changed saved record = %+v, want Active=false Pending=true", st)
		}
		unblock()
		if err := <-done; err != nil {
			t.Fatalf("ReloadRouting: %v", err)
		}
		if st := p.GetWarpState(); !st.Active || !st.Pending {
			t.Fatalf("state after reload with changed saved record = %+v, want Active=true Pending=true", st)
		}
	})
}

func TestWarpUnexpectedExitAndNilDBConnect(t *testing.T) {
	t.Run("unexpected exit clears Active", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatal(err)
		}
		fc.exited <- errors.New("xray crashed")
		deadline := time.After(2 * time.Second)
		for p.GetStatus().Connection != "disconnected" {
			select {
			case <-deadline:
				t.Fatal("watcher did not mark disconnected after crash")
			default:
				time.Sleep(10 * time.Millisecond)
			}
		}
		if st := p.GetWarpState(); st.Active {
			t.Fatalf("Active still true after unexpected exit: %+v", st)
		}
		p.retireExitWatcher()
	})

	t.Run("nil DB connect has WARP disabled", func(t *testing.T) {
		p := newWarpPM(t, nil, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect with nil DB: %v", err)
		}
		if findWarpOutbound(t, fc.config()) != nil || p.GetWarpState().Enabled {
			t.Fatal("WARP enabled with nil DB")
		}
	})
}

func TestWarpBuildPreflightConfig(t *testing.T) {
	prof := warpTestProfile(t, "162.159.192.1:2408")
	sel := structs.RoutingSelection{
		Source: "manual",
		Config: structs.RoutingConfig{DomainStrategy: "IPIfNonMatch"},
	}

	t.Run("share link includes warp-out", func(t *testing.T) {
		profile := structs.Profile{Id: 1, GroupId: 1, Uri: warpTestVPNURI}
		raw, err := buildPreflightConfig(profile, 3090, 3091, 0, sel, true, false, nil, &prof, 31082)
		if err != nil {
			t.Fatalf("buildPreflightConfig: %v", err)
		}
		if findWarpOutbound(t, raw) == nil {
			t.Fatal("preflight config missing warp-out")
		}
	})

	t.Run("managed uses prepared single ProxyTags", func(t *testing.T) {
		rawCfg := json.RawMessage(`{
			"outbounds": [
				{"tag":"node-a","protocol":"vless","settings":{"vnext":[{"address":"1.2.3.4","port":443}]}}
			]
		}`)
		raw, err := buildPreflightConfig(structs.Profile{}, 3090, 3091, 0, sel, true, false, rawCfg, &prof, 31082)
		if err != nil {
			t.Fatalf("buildPreflightConfig managed: %v", err)
		}
		wob := findWarpOutbound(t, raw)
		if wob == nil {
			t.Fatal("managed preflight missing warp-out")
		}
		dialer := wob["streamSettings"].(map[string]interface{})["sockopt"].(map[string]interface{})["dialerProxy"]
		if dialer != "node-a" {
			t.Errorf("managed dialerProxy = %v, want node-a", dialer)
		}
	})

	t.Run("managed with two proxy outbounds errors", func(t *testing.T) {
		rawCfg := json.RawMessage(`{
			"outbounds": [
				{"tag":"node-a","protocol":"vless","settings":{"vnext":[{"address":"1.2.3.4","port":443}]}},
				{"tag":"node-b","protocol":"vless","settings":{"vnext":[{"address":"5.6.7.8","port":443}]}}
			]
		}`)
		if _, err := buildPreflightConfig(structs.Profile{}, 3090, 3091, 0, sel, true, false, rawCfg, &prof, 31082); err == nil {
			t.Fatal("expected error for multi-outbound provider with WARP")
		}
	})

	t.Run("preflight warp-out tags helper", func(t *testing.T) {
		profile := structs.Profile{Id: 1, GroupId: 1, Uri: warpTestVPNURI}
		raw, err := buildPreflightConfig(profile, 3090, 3091, 0, sel, true, false, nil, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range warpOutboundTags(raw) {
			if tag == "warp-out" {
				t.Fatal("non-WARP preflight contains warp-out")
			}
		}
	})
}

func TestSafeWarpErrorAndMergeBootstrap(t *testing.T) {
	msg := safeWarpError(errors.New("decrypt failed\n\x1b[31mred\x1b[0m\r\n"))
	if strings.ContainsAny(msg, "\n\r\x1b") {
		t.Fatalf("safeWarpError kept control characters: %q", msg)
	}
	if safeWarpError(nil) != "" {
		t.Fatal("safeWarpError(nil) non-empty")
	}
	base := map[string][]string{"a.example": {"1.1.1.1"}}
	extra := map[string][]string{"a.example": {"2.2.2.2"}, "b.example": {"3.3.3.3", "3.3.3.4"}}
	merged := mergeBootstrapHosts(base, extra)
	if !reflect.DeepEqual(merged["a.example"], []string{"1.1.1.1"}) {
		t.Errorf("merge overwrote base host: %v", merged)
	}
	merged["a.example"][0] = "9.9.9.9"
	if base["a.example"][0] != "1.1.1.1" {
		t.Error("mergeBootstrapHosts did not copy slices")
	}
	if mergeBootstrapHosts(nil, nil) != nil {
		t.Error("expected nil for empty merge")
	}
}

func TestWarpInjectRoutingAndRearmKillSwitch(t *testing.T) {
	t.Run("injectRoutingConfig error fatal only with WARP", func(t *testing.T) {
		oldInject := injectRoutingConfig
		t.Cleanup(func() { injectRoutingConfig = oldInject })
		injectRoutingConfig = func(configJSON []byte, _ structs.RoutingSelection, _ bool) ([]byte, error) {
			return configJSON, errors.New("injected routing failure")
		}

		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err == nil || !strings.Contains(err.Error(), "inject routing") {
			t.Fatalf("WARP Connect with injectRoutingConfig error = %v, want fatal error", err)
		}
		if fc.starts() != 0 || p.GetStatus().Connection != "disconnected" {
			t.Fatalf("WARP Connect started core on routing error: starts=%d status=%s", fc.starts(), p.GetStatus().Connection)
		}

		// Without WARP active the legacy warn-and-continue behavior remains.
		d2 := newWarpTestDB(t)
		p2 := newWarpPM(t, d2, nil)
		fc2 := newWarpFakeCore()
		oldNew := newCore
		newCore = func() coreProc { return fc2 }
		t.Cleanup(func() { newCore = oldNew })
		if err := p2.Connect(profile, "", false); err != nil || fc2.starts() != 1 {
			t.Fatalf("non-WARP Connect should warn and continue on injectRoutingConfig error: err=%v starts=%d", err, fc2.starts())
		}
	})

	t.Run("reload rearmKillSwitch failure after Start keeps live WARP port", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		var mu sync.Mutex
		var cores []*warpFakeCore
		stubWarpSeams(t, func() coreProc {
			mu.Lock()
			defer mu.Unlock()
			fc := newWarpFakeCore()
			cores = append(cores, fc)
			return fc
		})
		calls := 0
		p.SetPreStartHandler(func([]string) error {
			calls++
			if calls == 1 {
				return nil
			}
			return errors.New("nft rearm denied")
		})
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("initial Connect: %v", err)
		}
		if len(p.proxyIPs) == 0 {
			t.Fatal("expected resolved VPN proxyIPs for kill-switch re-arm")
		}
		err := p.ReloadRouting("")
		if err == nil || !strings.Contains(err.Error(), "kill-switch") {
			t.Fatalf("ReloadRouting error = %v, want kill-switch re-arm error", err)
		}
		if p.GetStatus().Connection != "connected" || !p.GetWarpState().Active {
			t.Fatalf("live replacement core lost status/activeWarp: status=%s warp=%+v", p.GetStatus().Connection, p.GetWarpState())
		}
		if p.statsApiPort == 0 {
			t.Fatal("statsApiPort released while replacement core is running")
		}
	})

	t.Run("injectRoutingConfig error during WARP reload keeps old core alive", func(t *testing.T) {
		d := newWarpTestDB(t)
		if err := d.SaveWarp(structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, "162.159.192.1:2408")}); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		fc := newWarpFakeCore()
		stubWarpSeams(t, func() coreProc { return fc })
		profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
		if err := p.Connect(profile, "", false); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		oldInject := injectRoutingConfig
		injectRoutingConfig = func(configJSON []byte, _ structs.RoutingSelection, _ bool) ([]byte, error) {
			return configJSON, errors.New("injected reload routing failure")
		}
		t.Cleanup(func() { injectRoutingConfig = oldInject })
		err := p.ReloadRouting("")
		if err == nil || !strings.Contains(err.Error(), "inject routing") {
			t.Fatalf("ReloadRouting = %v, want fatal routing error under WARP", err)
		}
		if fc.stops() != 0 || !p.GetWarpState().Active {
			t.Fatalf("old core stopped or Active cleared on pre-Stop reload failure: stops=%d warp=%+v", fc.stops(), p.GetWarpState())
		}
	})
}

func TestWarpOfficialIngressRotationKeepsEndpointOutOfVPNIPs(t *testing.T) {
	oldStrict := resolveDomainStrict
	t.Cleanup(func() { resolveDomainStrict = oldStrict })
	resolveDomainStrict = func(_ context.Context, domain string, _ []string) (*utils.ResolvedIPs, error) {
		if domain != officialWarpHost {
			return nil, errors.New("unexpected DNS lookup: " + domain)
		}
		return &utils.ResolvedIPs{IPv4: []string{"162.159.192.1"}}, nil
	}

	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc1, fc2, fc3 := newWarpFakeCore(), newWarpFakeCore(), newWarpFakeCore()
	cores := []coreProc{fc1, fc2, fc3}
	idx := 0
	stubWarpSeams(t, func() coreProc {
		c := cores[idx]
		if idx < len(cores)-1 {
			idx++
		}
		return c
	})
	p := newWarpPM(t, d, nil)
	var hookCalls [][]string
	p.SetPreStartHandler(func(ips []string) error {
		hookCalls = append(hookCalls, append([]string(nil), ips...))
		return nil
	})

	profile := structs.Profile{Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless", Address: "203.0.113.10", Uri: warpTestVPNURI}
	wantVPNIPs := []string{"203.0.113.10"}
	warpEndpoint := func(cfg []byte) string {
		ob := findWarpOutbound(t, cfg)
		if ob == nil {
			t.Fatal("warp-out missing from config")
		}
		peers := ob["settings"].(map[string]interface{})["peers"].([]interface{})
		return peers[0].(map[string]interface{})["endpoint"].(string)
	}
	assertOnlyVPNIPs := func(cfg []byte, wantEndpoint string, wantHookCalls int) {
		t.Helper()
		if got := p.GetProxyIPs(); !reflect.DeepEqual(got, wantVPNIPs) {
			t.Errorf("GetProxyIPs() = %v, want %v", got, wantVPNIPs)
		}
		if !reflect.DeepEqual(p.profileIPs, wantVPNIPs) {
			t.Errorf("profileIPs = %v, want %v", p.profileIPs, wantVPNIPs)
		}
		if len(hookCalls) != wantHookCalls || !reflect.DeepEqual(hookCalls[len(hookCalls)-1], wantVPNIPs) {
			t.Errorf("pre-start hook IPs = %v, want %d call(s) with %v", hookCalls, wantHookCalls, wantVPNIPs)
		}
		if got := warpEndpoint(cfg); got != wantEndpoint {
			t.Errorf("warp endpoint = %q, want %q", got, wantEndpoint)
		}
	}

	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	assertOnlyVPNIPs(fc1.config(), "162.159.192.1:2408", 1)

	if err := p.ReloadRouting(""); err != nil {
		t.Fatalf("ReloadRouting: %v", err)
	}
	assertOnlyVPNIPs(fc2.config(), "162.159.192.1:2408", 2)

	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	assertOnlyVPNIPs(fc3.config(), "188.114.97.1:2408", 3)
}

func TestWarpOfficialIngressCandidates(t *testing.T) {
	oldStrict := resolveDomainStrict
	t.Cleanup(func() { resolveDomainStrict = oldStrict })
	resolveDomainStrict = func(_ context.Context, domain string, _ []string) (*utils.ResolvedIPs, error) {
		if domain != officialWarpHost {
			return &utils.ResolvedIPs{IPv4: []string{"203.0.113.7"}}, nil
		}
		return &utils.ResolvedIPs{IPv4: []string{"162.159.192.1"}}, nil
	}

	t.Run("official domain yields ordered ingress candidates and bootstrap hosts", func(t *testing.T) {
		p := &ProxyManager{}
		prof := warpTestProfile(t, officialWarpHost+":2408")
		cands, hosts, err := p.resolveWarpCandidates(prof, []string{"1.1.1.1"})
		if err != nil {
			t.Fatalf("resolveWarpCandidates: %v", err)
		}
		want := []string{"162.159.192.1:2408", "188.114.97.1:2408", "188.114.96.1:2408", "188.114.99.1:2408"}
		if !reflect.DeepEqual(cands, want) {
			t.Fatalf("candidates = %v, want %v", cands, want)
		}
		if len(hosts[officialWarpHost]) == 0 {
			t.Fatalf("missing bootstrap hosts: %v", hosts)
		}
		// Port from profile is preserved on every candidate.
		prof4500 := warpTestProfile(t, officialWarpHost+":4500")
		cands, _, err = p.resolveWarpCandidates(prof4500, []string{"1.1.1.1"})
		if err != nil || len(cands) != 4 {
			t.Fatalf("resolveWarpCandidates custom port: %v err=%v", cands, err)
		}
		for _, ep := range cands {
			if !strings.HasSuffix(ep, ":4500") {
				t.Fatalf("rotation lost custom port: %v", cands)
			}
		}
	})

	t.Run("snapshot rotation does not trigger Pending or change display endpoint", func(t *testing.T) {
		d := newWarpTestDB(t)
		rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
		if err := d.SaveWarp(rec); err != nil {
			t.Fatal(err)
		}
		p := newWarpPM(t, d, nil)
		cands, hosts, err := p.resolveWarpCandidates(rec.Profile, []string{"1.1.1.1"})
		if err != nil || len(cands) < 2 {
			t.Fatalf("candidates = %v err=%v", cands, err)
		}
		prof := warpProfileWithEndpoint(rec.Profile, cands[1])
		p.setStatusLocked(structs.ProxyStatus{Connection: "connected"})
		p.setActiveWarp(&activeWarpSnapshot{record: rec, resolvedProfile: prof, candidates: cands, bootstrapHosts: hosts})
		st := p.GetWarpState()
		if !st.Active || st.Pending || st.Endpoint != officialWarpHost+":2408" {
			t.Fatalf("rotation marked Pending or changed display endpoint: %+v", st)
		}
	})

	t.Run("literal IP and custom domain yield one candidate without rotation", func(t *testing.T) {
		p := &ProxyManager{}
		for _, ep := range []string{"162.159.192.1:2408", "[2001:db8::9]:2408"} {
			prof := warpTestProfile(t, ep)
			for i := 0; i < 6; i++ {
				cands, _, err := p.resolveWarpCandidates(prof, nil)
				if err != nil || len(cands) != 1 || cands[0] != ep {
					t.Fatalf("literal %s: candidates=%v err=%v", ep, cands, err)
				}
			}
		}
		profCustom := warpTestProfile(t, "warp.custom.example:2408")
		for i := 0; i < 6; i++ {
			cands, _, err := p.resolveWarpCandidates(profCustom, []string{"1.1.1.1"})
			if err != nil || len(cands) != 1 || cands[0] != "203.0.113.7:2408" {
				t.Fatalf("custom domain rotated: candidates=%v err=%v", cands, err)
			}
		}
	})

	t.Run("strict DNS failure on official domain stays fail-closed", func(t *testing.T) {
		resolveDomainStrict = func(_ context.Context, _ string, _ []string) (*utils.ResolvedIPs, error) {
			return nil, errors.New("strict DNS unreachable")
		}
		p := &ProxyManager{}
		prof := warpTestProfile(t, officialWarpHost+":2408")
		if _, _, err := p.resolveWarpCandidates(prof, []string{"192.0.2.1"}); err == nil {
			t.Fatal("expected fail-closed error on strict DNS failure, not silent pool fallback")
		}
	})
}
