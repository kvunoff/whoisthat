package mainproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"whoisthat-core/db"
	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	portpool "whoisthat-core/lib/PortPool"
	"whoisthat-core/lib/logger"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/lib/proxy/xray"
	"whoisthat-core/lib/traffic"
	"whoisthat-core/lib/xrayjson"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

// connect -> can also switch
// stop -> stops everything
// getStatus -> status
// test -> limit to 5 concurrent tests, but simple return interface

// coreProc is the interface mainproxy uses to drive the Xray subprocess.
// It is kept as an interface so tests can substitute a fake core.
type coreProc interface {
	Start(stdinConfig []byte, assetDir string) error
	Stop()
	IsRunning() bool
	ExitedCh() chan error
}

// Test seam: Connect replaces the process unconditionally, so tests need a
// way to inject a fake core.
var newCore = func() coreProc {
	return &xray.XrayCore{Exited: make(chan error, 1)}
}

type ProxyManager struct {
	status            structs.ProxyStatus
	statusSnapshot    atomic.Value // structs.ProxyStatus; lock-free GetStatus
	mu                sync.Mutex
	core              coreProc
	StatusChanged     chan structs.ProxyStatus
	StatsChanged      chan structs.TrafficSample
	testChannel       chan TestRequest
	TestResultChannel chan TestResult
	portPool          *portpool.PortPool
	statsApiPort      int
	warpProbePort     int
	DB                *db.DB
	proxyIPs          []string
	profileIPs        []string
	bootstrapHosts    map[string][]string
	warpConnectSeq    uint64 // guarded by p.mu; round-robin WARP ingress rotation per Connect
	tunEnabled        bool
	tunName           string

	// Traffic accounting. The meter owns sampling; trafficSnapshot is a
	// separate atomic copy for synchronous application-state reads, so the
	// broadcast channel is never consumed by a reader.
	trafficSnapshot atomic.Value
	trafficSeq      uint64
	meter           *traffic.Meter

	// Per-group batch progress tracker. SeedTestProgress initializes a
	// group's (tested, total) tuple; IncrementTestProgress atomically
	// bumps the tested count and returns the new value plus the total.
	// When tested == total the entry is cleared. The TCPServer broadcasts
	// a `test-progress` notification for each increment so the TUI can
	// render "Testing 12/30…".
	progressMu     sync.Mutex
	progressGroups map[int32]*struct {
		tested int64
		total  int
	}

	testMu        sync.RWMutex
	testConfig    structs.TestConfig
	testEndpoints []string

	exitHandlerMu    sync.RWMutex
	onUnexpectedExit func(string)

	// preStartMu guards the handler that runs after the profile's server IPs
	// are resolved and before Xray starts (the daemon uses it to install the
	// kill-switch allowlist).
	preStartMu sync.RWMutex
	onPreStart PreStartFunc

	// activeWarp is the lock-free session WARP snapshot (warpSnapshotBox).
	// Read by GetWarpState without p.mu so application-state never blocks on Connect.
	activeWarp atomic.Value
	// reloading is true while reloadCoreLocked swaps/probes cores. Active stays
	// false until the replacement is live, while Pending is computed from the
	// preserved snapshot instead of Active.
	reloading atomic.Bool

	// directTargets: destinations of direct-outbound rules, accepted by the
	// armed kill-switch. Refreshed on connect and on every routing reload.
	directTargets directTargetStore

	// tunActive mirrors tunEnabled for the kill-switch pre-start handler,
	// which runs while p.mu is held.
	tunActive atomic.Bool

	// exit-watcher state. The mutex is separate from p.mu so retire/start stay
	// safe from any caller, including Stop() which already holds p.mu.
	watchMu       sync.Mutex
	watchDone     chan struct{}
	watchGen      uint64
	watchStopping bool
}

// SetUnexpectedExitHandler registers a callback invoked when the proxy
// subprocess exits without a preceding Stop()/Connect(). The daemon uses it to
// tear down TUN state and re-arm the kill-switch instead of leaving the user
// with a half-configured network.
func (p *ProxyManager) SetUnexpectedExitHandler(fn func(string)) {
	p.exitHandlerMu.Lock()
	p.onUnexpectedExit = fn
	p.exitHandlerMu.Unlock()
}

// TunEnabled reports the mode of the last Connect/SetTunMode. It is atomic
// because the kill-switch pre-start handler reads it while p.mu is held.
func (p *ProxyManager) TunEnabled() bool { return p.tunActive.Load() }

func (p *ProxyManager) notifyUnexpectedExit(reason string) {
	p.exitHandlerMu.RLock()
	fn := p.onUnexpectedExit
	p.exitHandlerMu.RUnlock()
	if fn != nil {
		go fn(reason)
	}
}

// PreStartFunc runs after the profile's server IPs are resolved and before the
// Xray process starts. A non-nil error aborts the connect: the daemon must not
// report "connected" while an enabled kill-switch could not be armed.
type PreStartFunc func(proxyIPs []string) error

// ErrKillSwitchNotArmed marks a failure to install the enabled kill-switch, so
// the command layer can emit a specific warning instead of a generic
// "connect failed".
var ErrKillSwitchNotArmed = errors.New("kill-switch is enabled but could not be armed")

func (p *ProxyManager) SetPreStartHandler(fn PreStartFunc) {
	p.preStartMu.Lock()
	p.onPreStart = fn
	p.preStartMu.Unlock()
}

func (p *ProxyManager) runPreStartHandler(proxyIPs []string) error {
	p.preStartMu.RLock()
	fn := p.onPreStart
	p.preStartMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(proxyIPs)
}

func (p *ProxyManager) Init() {
	p.setStatusLocked(structs.ProxyStatus{
		Connection: "disconnected",
	})
	p.progressGroups = map[int32]*struct {
		tested int64
		total  int
	}{}
	p.StatusChanged = make(chan structs.ProxyStatus, 8)
	p.StatsChanged = make(chan structs.TrafficSample, 1)
	p.trafficSnapshot.Store(structs.TrafficSample{})
	p.activeWarp.Store(warpSnapshotBox{})
	p.testConfig = structs.TestConfig{
		Concurrency:    16,
		TimeoutSeconds: 5,
		SamplesPerTest: 3,
		TestEndpoint:   "https://cp.cloudflare.com/generate_204",
		AutoTestOnSub:  true,
	}
	p.testEndpoints = []string{
		"https://cp.cloudflare.com/generate_204",
		"https://www.gstatic.com/generate_204",
		"https://www.bing.com/",
	}
	test_channel := make(chan TestRequest, 256)
	go p.listenForTests(test_channel)
	p.testChannel = test_channel
	p.TestResultChannel = make(chan TestResult, 256)
	p.core = newCore()
	test_port_range := appconfig.GetConfig().TestPortRange
	p.portPool = portpool.CreatePortPool(test_port_range.Start, test_port_range.End)

	// In test mode the core has no Xray process, so a deterministic source
	// keeps the traffic contract observable end-to-end.
	if utils.TestMode() {
		p.startMeter(&traffic.SyntheticSource{})
	}
}

// GetTraffic returns the latest snapshot for application-state. It never reads
// the broadcast channel: doing so would swallow a frame and race the meter.
func (p *ProxyManager) GetTraffic() structs.TrafficSample {
	if v := p.trafficSnapshot.Load(); v != nil {
		return v.(structs.TrafficSample)
	}
	return structs.TrafficSample{}
}

func (p *ProxyManager) setTraffic(s structs.TrafficSample) {
	p.trafficSnapshot.Store(s)
}

// startMeter swaps the sampler for a new connection generation. Caller holds
// p.mu. The source is replaced with the real Xray/firewall sources in a later
// change; NopSource keeps the frame stream alive meanwhile.
func (p *ProxyManager) startMeter(src traffic.Source) {
	p.stopMeter()
	p.trafficSeq++
	session := fmt.Sprintf("%d-%d", p.trafficSeq, time.Now().UnixMilli())
	p.meter = traffic.New(src, session, p.StatsChanged, p.setTraffic)
	p.meter.Start()
}

func (p *ProxyManager) stopMeter() {
	if p.meter == nil {
		return
	}
	p.meter.Stop()
	p.meter = nil
}

// Test seam: tests capture the explicit WARP flag passed to classification.
var classifyOutbounds = traffic.ClassifyOutboundsForSession

// newTrafficSource classifies the exact config handed to Xray, so provider
// JSON, balancers and chained outbounds all map to the right category. Bypass
// counters only exist while TUN is up; without them the sample is still
// complete, not degraded. warpApplied must reflect whether this session
// actually appended warp-out.
func (p *ProxyManager) newTrafficSource(apiPort int, configJSON []byte, tunEnabled bool, warpApplied bool) traffic.Source {
	categories, err := classifyOutbounds(configJSON, warpApplied)
	if err != nil {
		logger.Warnf("traffic: cannot classify outbounds, stats disabled: %v", err)
		return traffic.NopSource{}
	}
	var firewall traffic.FirewallReader
	if tunEnabled {
		firewall = tunmode.BypassCounters
	}
	return traffic.NewCompositeSource(traffic.NewXraySource(apiPort, categories), firewall)
}

// retireExitWatcher signals the active exit-watcher goroutine to stop.
// Idempotent and nil-safe.
func (p *ProxyManager) retireExitWatcher() {
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	// Mark the stop as intentional *before* closing done: the watcher may win
	// the select race against the closed channel and observe the subprocess
	// exit, which must not be reported as a crash.
	p.watchStopping = true
	if p.watchDone != nil {
		close(p.watchDone)
		p.watchDone = nil
	}
	p.watchGen++
}

// startExitWatcher registers a fresh done channel for this Connect cycle and
// spawns the watcher goroutine. The previous watcher (if any) must already
// have been retired by the caller.
func (p *ProxyManager) startExitWatcher() chan struct{} {
	done := make(chan struct{})
	p.watchMu.Lock()
	p.watchStopping = false
	p.watchDone = done
	p.watchGen++
	gen := p.watchGen
	p.watchMu.Unlock()
	go p.watchExit(done, gen, p.core.ExitedCh())
	return done
}

// watcherIsStale reports whether gen belongs to a watcher that has been retired
// or superseded. This closes the window where a retired goroutine wins the
// select race against a closed done channel and reports an intentional Stop as
// a crash.
func (p *ProxyManager) watcherIsStale(gen uint64) bool {
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	return gen != p.watchGen || p.watchStopping
}

// watchExit is the Exited-watcher goroutine body. On xray exit it flips the
// status to disconnected and emits a non-blocking StatusChanged update (the
// channel is buffered at 8; if full we drop rather than deadlock the daemon).
// It returns when done is closed (retire) or Exited is closed.
func (p *ProxyManager) watchExit(done chan struct{}, gen uint64, exited <-chan error) {
	for {
		select {
		case <-done:
			return
		case _, ok := <-exited:
			if !ok {
				return
			}
			reason := "proxy process exited unexpectedly"
			p.mu.Lock()
			if p.watcherIsStale(gen) {
				p.mu.Unlock()
				return
			}
			p.clearActiveWarp()
			if p.warpProbePort != 0 {
				if p.portPool != nil {
					p.portPool.ReleasePort(p.warpProbePort)
				}
				p.warpProbePort = 0
			}
			if p.statsApiPort != 0 {
				if p.portPool != nil {
					p.portPool.ReleasePort(p.statsApiPort)
				}
				p.statsApiPort = 0
			}
			p.setStatusLocked(structs.ProxyStatus{
				Connection: "disconnected",
				Reason:     reason,
			})
			p.stopMeter()
			status := p.status
			// Non-blocking send: StatusChanged is buffered (8) and the
			// server's handleStatusChange drains it; if it's somehow
			// full we'd rather drop than deadlock the daemon.
			select {
			case p.StatusChanged <- status:
			default:
				logger.Warn("StatusChanged full; dropping disconnected event")
			}
			p.mu.Unlock()
			logger.Warn("proxy: " + reason + "; tearing down TUN state")
			p.notifyUnexpectedExit(reason)
		}
	}
}

// isHysteriaProtocol reports whether the profile uses the hysteria2 transport.
// Xray runs it natively, but it is UDP, so the tester must skip the TCP probe.
func isHysteriaProtocol(protocol string) bool {
	return protocol == "hysteria2" || protocol == "hy2"
}

func (p *ProxyManager) Connect(profile structs.Profile, tunName string, tunEnabled bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.tunEnabled = tunEnabled
	p.tunActive.Store(tunEnabled)
	p.tunName = tunName

	if p.core != nil && p.core.IsRunning() {
		p.core.Stop()
	}

	// Stop the previous Exited-watcher goroutine before swapping core
	// out from under it. Without this, every Connect leaked one goroutine,
	// and all of them raced on the swapped field reading the latest Exited.
	p.retireExitWatcher()

	wasConnected := p.status.Connection == "connected"
	p.setStatusLocked(structs.ProxyStatus{Connection: "disconnected"})
	if wasConnected && p.StatusChanged != nil {
		select {
		case p.StatusChanged <- p.status:
		default:
		}
	}
	p.clearActiveWarp()

	// Retire the previous sampler and release its StatsService and WARP probe
	// ports up front, even when p.core was not running (e.g. after a failed reload).
	p.stopMeter()
	if p.statsApiPort != 0 {
		if p.portPool != nil {
			p.portPool.ReleasePort(p.statsApiPort)
		}
		p.statsApiPort = 0
	}
	if p.warpProbePort != 0 {
		if p.portPool != nil {
			p.portPool.ReleasePort(p.warpProbePort)
		}
		p.warpProbePort = 0
	}

	app_config := appconfig.GetConfig()

	// Load and strictly resolve WARP before assembling the config: a corrupt
	// warp.json or an unresolvable WARP endpoint fails closed (no Xray start).
	warpEnabled := false
	var origWarpRec structs.WarpRecord
	var warpCandidates []string
	var warpStart int
	var warpHosts map[string][]string
	if p.DB != nil {
		rec, found, err := p.DB.LoadWarp()
		if err != nil {
			return fmt.Errorf("warp load failed: %w", err)
		}
		if found && rec.Enabled {
			candidates, hosts, err := p.resolveWarpCandidates(rec.Profile, app_config.DnsServers)
			if err != nil {
				return fmt.Errorf("warp endpoint: %w", err)
			}
			if len(candidates) == 0 {
				return errors.New("warp endpoint: no candidates resolved")
			}
			warpEnabled = true
			origWarpRec = rec
			warpCandidates = candidates
			warpStart = int(p.warpConnectSeq % uint64(len(candidates)))
			warpHosts = hosts
		}
	}

	tunArg := ""
	if tunEnabled {
		tunArg = tunName
	}

	// Allocate a port for xray's gRPC StatsService listener. On failure
	// (pool exhausted) we fall back to ss-based stats — apiPort stays 0,
	// which disables injection of the api inbound/outbound and routes the
	// collector to the legacy ss -tie path. The port is released in Stop().
	apiPort := 0
	if p.portPool != nil {
		allocated, apiErr := p.portPool.GetPort()
		if apiErr != nil {
			logger.Warnf("stats: port pool exhausted, falling back to ss -tie: %v", apiErr)
		} else {
			apiPort = allocated
		}
	}
	releaseAPIOnError := true
	defer func() {
		if releaseAPIOnError && apiPort != 0 && p.portPool != nil {
			p.portPool.ReleasePort(apiPort)
		}
	}()

	// WARP requires a dedicated loopback probe port; allocation failure is
	// fail-closed (no silent skip of handshake verification).
	probePort := 0
	if warpEnabled {
		if p.portPool == nil {
			return errors.New("warp probe port unavailable: port pool not initialized")
		}
		allocated, probeErr := p.portPool.GetPort()
		if probeErr != nil {
			return fmt.Errorf("warp probe port unavailable: %w", probeErr)
		}
		probePort = allocated
	}
	releaseProbeOnError := probePort != 0
	defer func() {
		if releaseProbeOnError && probePort != 0 && p.portPool != nil {
			p.portPool.ReleasePort(probePort)
		}
	}()

	var xray_config []byte
	var profileIPs []string
	var selection structs.RoutingSelection
	var mergedHosts map[string][]string
	carrierTag := "proxy"

	if profile.Managed && p.DB != nil {
		// JSON subscription: the provider config is the routing baseline and
		// manual rules are prepended by xrayjson.Prepare.
		ips, hosts, err := p.managedSource(profile)
		if err != nil {
			return err
		}
		mergedHosts = mergeBootstrapHosts(hosts, warpHosts)
		profileIPs = ips
		manual, _, _ := p.DB.LoadEffectiveManualRouting(profile.GroupId)
		geoDir, _ := p.DB.ResolveGroupGeoDir(profile.GroupId)

		selection = structs.RoutingSelection{
			Config:         manual,
			Source:         "manual",
			GeoDir:         geoDir,
			BootstrapHosts: mergedHosts,
		}
		p.bootstrapHosts = mergedHosts

		cfg, proxyTags, err := p.prepareManagedConfig(profile, app_config.SocksPort, app_config.HttpPort, tunArg, apiPort, geoDir, manual, mergedHosts)
		if err != nil {
			return err
		}
		if len(proxyTags) == 1 {
			carrierTag = proxyTags[0]
		} else {
			carrierTag = ""
		}
		xray_config = cfg
		logger.Infof("routing: provider JSON (%d outbounds, %d manual rules, source=manual)",
			countOutbounds(xray_config), len(manual.Rules))
	} else {
		var err error
		xray_config, err = lib.ParseUriWithTun(profile.Uri, app_config.SocksPort, app_config.HttpPort, tunArg, app_config.TunMTU)
		if err != nil {
			return err
		}

		// Inject stats tracking config (policy + stats counters, optional
		// dokodemo-door API inbound when apiPort > 0).
		xray_config, err = injectStatsConfig(xray_config, apiPort)
		if err != nil {
			logger.Warnf("failed to inject stats config: %v", err)
		}

		// Resolve the VPN server address before Xray starts: once TUN is up the
		// system resolver points at the tunnel and the server domain must already
		// be available as a DNS bootstrap entry.
		profileIPs = resolveProfileIPs(profile.Address, app_config.DnsServers)

		if p.DB != nil {
			sel, selErr := p.DB.ResolveRouting(profile.GroupId)
			if selErr != nil {
				logger.Warnf("failed to resolve routing for group %d: %v", profile.GroupId, selErr)
				selection = structs.RoutingSelection{Source: "manual"}
			} else {
				selection = sel
			}
			selection.BootstrapHosts = mergeBootstrapHosts(bootstrapHosts(profile.Address, profileIPs), warpHosts)
			mergedHosts = selection.BootstrapHosts

			prevOutboundsCount := countOutbounds(xray_config)
			xray_config, err = injectRoutingConfig(xray_config, selection, tunEnabled)
			if err != nil {
				if warpEnabled {
					return fmt.Errorf("failed to inject routing config: %w", err)
				}
				logger.Warnf("failed to inject routing config: %v", err)
			}
			afterOutboundsCount := countOutbounds(xray_config)
			logger.Infof("routing: outbounds %d → %d (source=%s)", prevOutboundsCount, afterOutboundsCount, selection.Source)
		}
	}

	p.profileIPs = profileIPs

	// Pre-flight: validate the generated config before spawning xray so a bad
	// profile/routing/DNS config surfaces as an actionable connect error instead
	// of a silent immediate disconnect. The TUN inbound is omitted from the test
	// config (see buildPreflightConfig).
	var warpPreflightProf *structs.WarpProfile
	if warpEnabled {
		prof := warpProfileWithEndpoint(origWarpRec.Profile, warpCandidates[warpStart])
		warpPreflightProf = &prof
	}
	var rawConfig json.RawMessage
	if profile.Managed && p.DB != nil {
		rawConfig, _ = p.DB.LoadProfileXrayConfig(profile.GroupId, profile.Id)
	}
	if preflightCfg, buildErr := buildPreflightConfig(profile, app_config.SocksPort, app_config.HttpPort, apiPort, selection, p.DB != nil, tunEnabled, rawConfig, warpPreflightProf, probePort); buildErr != nil {
		if warpEnabled {
			return fmt.Errorf("preflight build failed: %w", buildErr)
		}
		logger.Warnf("preflight: could not build test config, skipping validation: %v", buildErr)
	} else if testErr := validateXrayConfig(preflightCfg, selection.GeoDir); testErr != nil {
		return testErr
	}

	// Install the enabled kill-switch allowlist with the exact IPs Xray is
	// about to use, before it starts. The block is never removed around the
	// connect, so there is no unprotected window. The handler also reads the
	// direct-rule exceptions, so publish them first. Only VPN server IPs are
	// allowlisted: WARP's endpoint is reached through the carrier, never direct.
	p.directTargets.set(directTargetsFromRules(selection.Config.Rules))
	if err := p.runPreStartHandler(profileIPs); err != nil {
		return err
	}

	var pendingSnap *activeWarpSnapshot
	if warpEnabled {
		applyWarpConfig := func(pf structs.WarpProfile) ([]byte, error) {
			applied, warpErr := xrayjson.ApplyWarp(xray_config, pf, carrierTag)
			if warpErr != nil {
				return nil, fmt.Errorf("warp config: %w", warpErr)
			}
			applied, probeErr := xrayjson.ApplyWarpProbe(applied, probePort)
			if probeErr != nil {
				return nil, fmt.Errorf("warp probe config: %w", probeErr)
			}
			return applied, nil
		}

		probeDeadline := time.Now().Add(warpProbeConnectBudget)
		attempts := len(warpCandidates)
		if attempts > maxWarpProbeCandidates {
			attempts = maxWarpProbeCandidates
		}
		var selectedConfig []byte
		var selectedProfile structs.WarpProfile
		var selectedIndex int
		var lastProbeErr error
		selected := false
		for j := 0; j < attempts; j++ {
			if !time.Now().Before(probeDeadline) {
				lastProbeErr = errWarpProbeTimeout
				break
			}
			i := (warpStart + j) % len(warpCandidates)
			pf := warpProfileWithEndpoint(origWarpRec.Profile, warpCandidates[i])
			cfg, cfgErr := applyWarpConfig(pf)
			if cfgErr != nil {
				return cfgErr
			}
			nc := newCore()
			p.core = nc
			if err := nc.Start(cfg, selection.GeoDir); err != nil {
				// Config/local start failure is not path-specific: abort candidates.
				return err
			}
			candidateDeadline := time.Now().Add(warpProbeConnectCandidateCap)
			if candidateDeadline.After(probeDeadline) {
				candidateDeadline = probeDeadline
			}
			if err := warpProbeFunc(nc, probePort, candidateDeadline); err != nil {
				lastProbeErr = err
				logger.Debugf("warp: candidate %d/%d %s probe failed: %s",
					j+1, attempts, pf.Endpoint, safeWarpError(err))
				nc.Stop()
				continue
			}
			logger.Infof("warp: handshake probe verified via %s", pf.Endpoint)
			selected = true
			selectedIndex = i
			selectedProfile = pf
			selectedConfig = cfg
			break
		}
		if !selected {
			p.warpConnectSeq++
			if lastProbeErr != nil {
				return fmt.Errorf("warp handshake probe failed after %d attempt(s): %w", attempts, lastProbeErr)
			}
			return fmt.Errorf("warp handshake probe failed after %d attempt(s)", attempts)
		}
		p.warpConnectSeq = uint64(selectedIndex + 1)
		xray_config = selectedConfig
		pendingSnap = &activeWarpSnapshot{
			record:          origWarpRec,
			resolvedProfile: selectedProfile,
			candidates:      append([]string(nil), warpCandidates...),
			bootstrapHosts:  mergedHosts,
		}
	} else {
		p.core = newCore()
		if err := p.core.Start(xray_config, selection.GeoDir); err != nil {
			return err
		}
	}

	p.proxyIPs = profileIPs

	logger.Infof("connected to %s (%s://%s)",
		profile.Name, profile.Protocol, profile.Address)

	p.statsApiPort = apiPort
	if warpEnabled {
		p.warpProbePort = probePort
	}
	releaseAPIOnError = false
	releaseProbeOnError = false
	p.startMeter(p.newTrafficSource(apiPort, xray_config, tunEnabled, warpEnabled))
	if pendingSnap != nil {
		p.setActiveWarp(pendingSnap)
	}

	p.setStatusLocked(structs.ProxyStatus{
		Connection:  "connected",
		Profile:     profile,
		ConnectedAt: time.Now().Unix(),
	})
	select {
	case p.StatusChanged <- p.status:
	default:
	}

	// Spawn a single Exited-watcher for this core instance. The done
	// channel lets the next Connect (or Stop) retire it cleanly.
	p.startExitWatcher()

	return nil
}

// SetTunMode updates the TUN mode status and hot-reloads Xray if currently connected.
func (p *ProxyManager) SetTunMode(tunName string, enabled bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	previousEnabled, previousName, previousCore := p.tunEnabled, p.tunName, p.core
	p.tunEnabled = enabled
	// The kill-switch pre-start hook needs the mode being applied.
	p.tunActive.Store(enabled)
	p.tunName = tunName
	if p.status.Connection == "connected" && p.core != nil && p.core.IsRunning() {
		if err := p.reloadCoreLocked(tunName); err != nil {
			if p.core != previousCore && p.status.Connection == "connected" {
				p.stopLocked()
			}
			p.tunEnabled = previousEnabled && p.status.Connection == "connected"
			p.tunName = previousName
			p.tunActive.Store(p.tunEnabled)
			return err
		}
	}
	return nil
}

func (p *ProxyManager) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
}

func (p *ProxyManager) stopLocked() {
	logger.Info("disconnecting")
	p.tunEnabled = false
	p.tunActive.Store(false)
	// Retire the Exited-watcher goroutine and the traffic sampler. The meter
	// publishes one final frame with connected=false.
	p.retireExitWatcher()
	p.stopMeter()
	if p.statsApiPort != 0 {
		if p.portPool != nil {
			p.portPool.ReleasePort(p.statsApiPort)
		}
		p.statsApiPort = 0
	}
	if p.warpProbePort != 0 {
		if p.portPool != nil {
			p.portPool.ReleasePort(p.warpProbePort)
		}
		p.warpProbePort = 0
	}
	p.clearActiveWarp()
	if p.core != nil {
		p.core.Stop()
	}
	p.setStatusLocked(structs.ProxyStatus{
		Connection: "disconnected",
	})
	select {
	case p.StatusChanged <- p.status:
	default:
	}
}

// setStatusLocked publishes a copy for lock-free GetStatus reads. Callers must
// hold p.mu; status remains the source of truth for logic under the lock.
func (p *ProxyManager) setStatusLocked(next structs.ProxyStatus) {
	p.status = next
	p.statusSnapshot.Store(next)
}

func (p *ProxyManager) GetStatus() structs.ProxyStatus {
	if snapshot := p.statusSnapshot.Load(); snapshot != nil {
		return snapshot.(structs.ProxyStatus)
	}
	// A zero-value manager (before Init) reports disconnected, matching the
	// application-state.connection-status contract. Do not take p.mu here:
	// callers read state while Connect may hold it for the whole Xray start.
	// A nil receiver is not supported.
	return structs.ProxyStatus{Connection: "disconnected"}
}

func (p *ProxyManager) UpdateMovedProfile(oldId structs.ProfileID, newProfile structs.Profile) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status.Connection == "connected" && p.status.Profile.Id == oldId.Id && p.status.Profile.GroupId == oldId.GroupId {
		next := p.status
		next.Profile = newProfile
		p.setStatusLocked(next)
		select {
		case p.StatusChanged <- p.status:
		default:
		}
	}
}

func countOutbounds(configJSON []byte) int {
	var cfg map[string]interface{}
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return -1
	}
	obs, ok := cfg["outbounds"].([]interface{})
	if !ok {
		return 0
	}
	return len(obs)
}

func (p *ProxyManager) KillSwitchEnabled() bool {
	return appconfig.GetConfig().KillSwitchEnabled
}

func (p *ProxyManager) GetProxyIPs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.proxyIPs
}

// resolveProfileIPs resolves the VPN server through the configured DNS servers
// first: with the kill-switch armed, the system resolver's upstream may not be
// on the allowlist, while cfg.DnsServers always are.
func resolveProfileIPs(address string, dnsServers []string) []string {
	resolved, err := utils.ResolveDomain(address, dnsServers)
	if err != nil {
		return nil
	}
	return append(append([]string{}, resolved.IPv4...), resolved.IPv6...)
}

// bootstrapHosts returns a dns.hosts entry for a VPN server addressed by name.
// Literal IPs need no bootstrap, and failed resolutions are simply skipped.
func bootstrapHosts(address string, ips []string) map[string][]string {
	address = strings.TrimSpace(address)
	if address == "" || net.ParseIP(address) != nil || len(ips) == 0 {
		return nil
	}
	return map[string][]string{address: ips}
}
