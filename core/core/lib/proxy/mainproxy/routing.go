package mainproxy

import (
	"encoding/json"
	"fmt"
	"time"

	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/xrayjson"
	"whoisthat-core/structs"
)

var injectRoutingConfig = func(configJSON []byte, selection structs.RoutingSelection, tunActive bool) ([]byte, error) {
	var config map[string]interface{}
	if err := json.Unmarshal(configJSON, &config); err != nil {
		return configJSON, err
	}

	userRules := buildUserRules(selection.Config.Rules)
	happDNS := selection.Source == "happ" && selection.Config.DNS != nil
	fakeDNS := fakeDNSActive(selection, tunActive)

	var rules []map[string]interface{}
	if happDNS {
		dnsSection, hasDomestic, hasRemote := buildHappDNSSection(selection, fakeDNS)

		if _, hasAPI := config["api"]; hasAPI {
			rules = append(rules, apiRule())
		}
		if tunActive {
			rules = append(rules, dnsCaptureRule())
		}
		if hasDomestic {
			rules = append(rules, inboundRule("domestic-dns", "direct"))
		}
		if hasRemote {
			rules = append(rules, inboundRule("remote-dns", "proxy"))
		}

		config["dns"] = dnsSection
		if fakeDNS {
			config["fakedns"] = fakeDNSPools()
		}
	} else {
		// Legacy behaviour for manual routing and Happ profiles without DNS:
		// keep DNS queries away from user domain rules. With Happ DNS active the
		// dns-capture/dns-out pair replaces this rule.
		rules = append(rules, legacyDNSRule())
		if _, hasAPI := config["api"]; hasAPI {
			rules = append(rules, apiRule())
		}

		// The freedom (direct) outbound needs a resolver. Preserve an existing
		// dns section, otherwise fall back to the configured servers. Bootstrap
		// hosts (VPN server + WARP endpoint) pin domains into dns.hosts without
		// overwriting any host the config already defines.
		dnsMap, _ := config["dns"].(map[string]interface{})
		if dnsMap == nil {
			dnsMap = map[string]interface{}{"servers": fallbackDNSServers()}
			config["dns"] = dnsMap
		}
		if len(selection.BootstrapHosts) > 0 {
			hosts, _ := dnsMap["hosts"].(map[string]interface{})
			if hosts == nil {
				hosts = make(map[string]interface{}, len(selection.BootstrapHosts))
			}
			for domain, ips := range selection.BootstrapHosts {
				if _, exists := hosts[domain]; exists || len(ips) == 0 {
					continue
				}
				if len(ips) == 1 {
					hosts[domain] = ips[0]
				} else {
					hosts[domain] = ips
				}
			}
			dnsMap["hosts"] = hosts
		}
		config["dns"] = dnsMap
	}

	rules = append(rules, userRules...)

	domainStrategy := selection.Config.DomainStrategy
	if domainStrategy == "" {
		domainStrategy = "IPIfNonMatch"
	}
	// Fake IPs break IP-based rules unless Xray resolves the real address after
	// sniffing. AsIs never does that, so force the next safest strategy.
	if fakeDNS && domainStrategy == "AsIs" {
		logger.Warn("fake DNS: forcing IPIfNonMatch instead of AsIs")
		domainStrategy = "IPIfNonMatch"
	}

	config["routing"] = map[string]interface{}{
		"domainStrategy": domainStrategy,
		"rules":          rules,
	}

	// Set routeOnly to false on all inbounds so sniffed domains replace
	// the original destination (needed for domain-based routing to work
	// when the client resolves DNS locally and sends IPs through SOCKS).
	if inbounds, ok := config["inbounds"].([]interface{}); ok {
		for _, ib := range inbounds {
			if inbound, ok := ib.(map[string]interface{}); ok {
				if sniffing, ok := inbound["sniffing"].(map[string]interface{}); ok {
					sniffing["routeOnly"] = false
					if fakeDNS && inbound["tag"] == "tun-in" {
						addDestOverride(sniffing, "fakedns")
					}
				}
			}
		}
	}

	// Add direct and block outbounds
	outboundsRaw, ok := config["outbounds"].([]interface{})
	if !ok {
		logger.Warn("outbounds not found in config, cannot inject routing outbounds")
		return json.Marshal(config)
	}

	// Tag the existing proxy outbound
	if len(outboundsRaw) > 0 {
		if ob, ok := outboundsRaw[0].(map[string]interface{}); ok {
			if ob["tag"] == nil || ob["tag"] == "" {
				ob["tag"] = "proxy"
			}
		}
	}

	direct := map[string]interface{}{
		"tag":      "direct",
		"protocol": "freedom",
		"settings": map[string]interface{}{
			"domainStrategy": "UseIP",
		},
		"streamSettings": map[string]interface{}{
			"sockopt": map[string]interface{}{
				"mark": 1,
			},
		},
	}
	block := map[string]interface{}{
		"tag":      "block",
		"protocol": "blackhole",
		"settings": map[string]interface{}{},
	}

	outboundsRaw = append(outboundsRaw, direct, block)
	if happDNS && tunActive && !outboundTagExists(outboundsRaw, "dns-out") {
		outboundsRaw = append(outboundsRaw, map[string]interface{}{
			"tag":      "dns-out",
			"protocol": "dns",
			"settings": map[string]interface{}{},
		})
	}
	config["outbounds"] = outboundsRaw

	result, err := json.Marshal(config)
	if err != nil {
		return configJSON, err
	}
	return result, nil
}

func buildUserRules(configured []structs.RoutingRule) []map[string]interface{} {
	var rules []map[string]interface{}
	for _, r := range configured {
		if !r.Enabled {
			continue
		}
		rule := map[string]interface{}{
			"type":        r.Type,
			"outboundTag": r.OutboundTag,
		}
		if r.Domain != "" {
			rule["domain"] = splitAndTrim(r.Domain)
		}
		if r.IP != "" {
			rule["ip"] = splitAndTrim(r.IP)
		}
		if r.Protocol != "" {
			rule["protocol"] = []string{r.Protocol}
		}
		if r.Port != "" {
			rule["port"] = r.Port
		}
		if r.Network != "" {
			rule["network"] = r.Network
		}
		rules = append(rules, rule)
	}
	return rules
}

// apiRule routes xray StatsService gRPC traffic to the api outbound before any
// other rule. Only emitted when injectStatsConfig actually added the api
// service; otherwise it would reference a nonexistent outbound.
func apiRule() map[string]interface{} {
	return map[string]interface{}{
		"type":        "field",
		"outboundTag": "api",
		"inboundTag":  []string{"api"},
	}
}

// dnsCaptureRule intercepts DNS arriving through the TUN inbound and hands it to
// Xray's DNS module instead of proxying the raw query.
func dnsCaptureRule() map[string]interface{} {
	return map[string]interface{}{
		"type":        "field",
		"inboundTag":  []string{"tun-in"},
		"port":        "53",
		"network":     "tcp,udp",
		"outboundTag": "dns-out",
	}
}

func inboundRule(inboundTag, outboundTag string) map[string]interface{} {
	return map[string]interface{}{
		"type":        "field",
		"inboundTag":  []string{inboundTag},
		"outboundTag": outboundTag,
	}
}

func legacyDNSRule() map[string]interface{} {
	return map[string]interface{}{
		"type":        "field",
		"port":        "53",
		"network":     "udp",
		"outboundTag": "proxy",
	}
}

// buildHappDNSSection returns the dns object plus which tagged servers were
// actually emitted. Rules are only generated for existing servers so we never
// reference a missing tag.
const (
	fakeDNSPool4    = "198.19.0.0/16"
	fakeDNSPool6    = "fc00::/18"
	fakeDNSPoolSize = 32768
)

// fakeDNSActive decides whether fake IP allocation is safe for this selection.
// Fake DNS is only used when the tunnel is up, the profile explicitly requests
// it, all unmatched traffic is proxied, and split-include is not active.
func fakeDNSActive(selection structs.RoutingSelection, tunActive bool) bool {
	if !tunActive || selection.Source != "happ" || selection.Config.DNS == nil {
		return false
	}
	if !selection.Config.DNS.FakeDNSEnabled || !selection.GlobalProxy {
		return false
	}
	return appconfig.GetConfig().SplitTunnel.Mode != "include"
}

func fakeDNSPools() []map[string]interface{} {
	return []map[string]interface{}{
		{"ipPool": fakeDNSPool4, "poolSize": fakeDNSPoolSize},
		{"ipPool": fakeDNSPool6, "poolSize": fakeDNSPoolSize},
	}
}

func addDestOverride(sniffing map[string]interface{}, value string) {
	var overrides []interface{}
	if raw, ok := sniffing["destOverride"].([]interface{}); ok {
		overrides = append(overrides, raw...)
	}
	for _, item := range overrides {
		if existing, ok := item.(string); ok && existing == value {
			return
		}
	}
	sniffing["destOverride"] = append(overrides, value)
}

func (p *ProxyManager) ReloadRouting(tunName string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.status.Connection != "connected" || p.core == nil || !p.core.IsRunning() {
		return nil
	}

	return p.reloadCoreLocked(tunName)
}

// rearmKillSwitch publishes the new direct-rule targets and re-arms the
// switch. The handler itself is a no-op while the kill-switch is off. A failed
// re-arm means a rule the user just added is not live, so the reload reports
// it instead of only logging.
func (p *ProxyManager) rearmKillSwitch(rules []structs.RoutingRule) error {
	p.directTargets.set(directTargetsFromRules(rules))
	if len(p.proxyIPs) == 0 {
		logger.Debug("kill-switch: no proxy IPs, skipping re-arm after routing reload")
		return nil
	}
	if err := p.runPreStartHandler(p.proxyIPs); err != nil {
		logger.Warnf("kill-switch: re-arm after routing reload failed: %v", err)
		return fmt.Errorf("routing applied, but the kill-switch could not be re-armed: %w", err)
	}
	return nil
}

// reloadCoreLocked regenerates xray configuration with current routing and tun settings,
// pre-flight tests it, and swaps the active core instance. Caller must hold p.mu.
func (p *ProxyManager) reloadCoreLocked(tunName string) error {
	profile := p.status.Profile

	app_config := appconfig.GetConfig()
	tunArg := ""
	if p.tunEnabled {
		tunArg = tunName
	}

	// Reload uses the session's active WARP snapshot (resolved endpoint and
	// bootstrap hosts from Connect), never LoadWarp or fresh DNS lookups.
	// A reload failure must leave the running session — and its WARP — intact.
	activeSnap := p.getActiveWarp()
	var warpPreflightProf *structs.WarpProfile
	var snapBootstrap map[string][]string
	var snapResolved structs.WarpProfile
	if activeSnap != nil {
		prof := activeSnap.resolvedProfile
		warpPreflightProf = &prof
		snapBootstrap = activeSnap.bootstrapHosts
		snapResolved = activeSnap.resolvedProfile
	}

	apiPort := p.statsApiPort
	portAllocatedNew := false
	if apiPort == 0 && p.portPool != nil {
		allocated, apiErr := p.portPool.GetPort()
		if apiErr == nil {
			apiPort = allocated
			portAllocatedNew = true
		}
	}
	probePort := 0
	probeAllocatedNew := false
	if activeSnap != nil {
		probePort = p.warpProbePort
		if probePort == 0 {
			if p.portPool == nil {
				return fmt.Errorf("warp probe port unavailable: port pool not initialized")
			}
			allocated, probeErr := p.portPool.GetPort()
			if probeErr != nil {
				if portAllocatedNew && apiPort != 0 {
					p.portPool.ReleasePort(apiPort)
				}
				return fmt.Errorf("warp probe port unavailable: %w", probeErr)
			}
			probePort = allocated
			probeAllocatedNew = true
		}
	}
	stoppedCore := false
	keepPort := false
	defer func() {
		if keepPort {
			return
		}
		if stoppedCore {
			// Old core is gone and the replacement did not take over: release
			// both ports exactly once; keepPort stays false.
			if apiPort != 0 && p.portPool != nil {
				p.portPool.ReleasePort(apiPort)
			}
			p.statsApiPort = 0
			if probePort != 0 && p.portPool != nil {
				p.portPool.ReleasePort(probePort)
			}
			if activeSnap != nil {
				p.warpProbePort = 0
			}
			return
		}
		// Failed before Stop(): old core still uses p.statsApiPort and its
		// probe port; release only ports newly allocated by this reload.
		if portAllocatedNew && apiPort != 0 && p.portPool != nil {
			p.portPool.ReleasePort(apiPort)
		}
		if probeAllocatedNew && probePort != 0 && p.portPool != nil {
			p.portPool.ReleasePort(probePort)
		}
	}()

	var xray_config []byte
	var selection structs.RoutingSelection
	carrierTag := "proxy"

	if profile.Managed && p.DB != nil {
		manual, _, _ := p.DB.LoadEffectiveManualRouting(profile.GroupId)
		geoDir, _ := p.DB.ResolveGroupGeoDir(profile.GroupId)
		bootstrap := mergeBootstrapHosts(p.bootstrapHosts, snapBootstrap)
		selection = structs.RoutingSelection{
			Config:         manual,
			Source:         "manual",
			GeoDir:         geoDir,
			BootstrapHosts: bootstrap,
		}
		cfg, proxyTags, err := p.prepareManagedConfig(profile, app_config.SocksPort, app_config.HttpPort, tunArg, apiPort, geoDir, manual, bootstrap)
		if err != nil {
			return fmt.Errorf("failed to build provider JSON config: %w", err)
		}
		if len(proxyTags) == 1 {
			carrierTag = proxyTags[0]
		} else {
			carrierTag = ""
		}
		xray_config = cfg
		logger.Infof("routing: reload provider JSON (%d outbounds, %d manual rules, source=manual)",
			countOutbounds(xray_config), len(manual.Rules))
	} else {
		var err error
		xray_config, err = lib.ParseUriWithTun(profile.Uri, app_config.SocksPort, app_config.HttpPort, tunArg, app_config.TunMTU)
		if err != nil {
			return fmt.Errorf("failed to parse profile uri: %w", err)
		}

		xray_config, err = injectStatsConfig(xray_config, apiPort)
		if err != nil {
			logger.Warnf("failed to inject stats config: %v", err)
		}

		if p.DB != nil {
			var selErr error
			selection, selErr = p.DB.ResolveRouting(profile.GroupId)
			if selErr != nil {
				logger.Warnf("reloadCoreLocked: failed to resolve routing for group %d: %v", profile.GroupId, selErr)
			}
			selection.BootstrapHosts = mergeBootstrapHosts(bootstrapHosts(profile.Address, p.profileIPs), snapBootstrap)
		} else {
			selection = structs.RoutingSelection{Source: "manual"}
		}

		if p.DB != nil {
			prevOutboundsCount := countOutbounds(xray_config)
			xray_config, err = injectRoutingConfig(xray_config, selection, p.tunEnabled)
			if err != nil {
				if activeSnap != nil {
					return fmt.Errorf("failed to inject routing config: %w", err)
				}
				logger.Warnf("failed to inject routing config: %v", err)
			}
			afterOutboundsCount := countOutbounds(xray_config)
			logger.Infof("routing: reload outbounds %d → %d (source=%s)", prevOutboundsCount, afterOutboundsCount, selection.Source)
		}
	}

	baseWarpConfig := xray_config
	applyWarpConfig := func(pf structs.WarpProfile) ([]byte, error) {
		applied, warpErr := xrayjson.ApplyWarp(baseWarpConfig, pf, carrierTag)
		if warpErr != nil {
			return nil, fmt.Errorf("warp config: %w", warpErr)
		}
		applied, probeErr := xrayjson.ApplyWarpProbe(applied, probePort)
		if probeErr != nil {
			return nil, fmt.Errorf("warp probe config: %w", probeErr)
		}
		return applied, nil
	}
	if activeSnap != nil {
		applied, warpErr := applyWarpConfig(snapResolved)
		if warpErr != nil {
			return warpErr
		}
		xray_config = applied
	}

	// Pre-flight test the new configuration before terminating the active core.
	// If xray detects an invalid rule (e.g. malformed geoip/geosite or a broken
	// DNS section), the running connection is preserved intact.
	validate := true
	testConfigBytes := xray_config
	if p.tunEnabled {
		var rawConfig json.RawMessage
		if profile.Managed && p.DB != nil {
			rawConfig, _ = p.DB.LoadProfileXrayConfig(profile.GroupId, profile.Id)
		}
		if testBase, buildErr := buildPreflightConfig(profile, app_config.SocksPort, app_config.HttpPort, apiPort, selection, p.DB != nil, true, rawConfig, warpPreflightProf, probePort); buildErr != nil {
			if activeSnap != nil {
				return fmt.Errorf("preflight build failed: %w", buildErr)
			}
			logger.Warnf("preflight: could not build tun-less test config, skipping validation: %v", buildErr)
			validate = false
		} else {
			testConfigBytes = testBase
		}
	}
	if validate {
		if err := validateXrayConfig(testConfigBytes, selection.GeoDir); err != nil {
			return err
		}
	}

	// Retire the active exit-watcher so it doesn't fire on intentional Stop().
	// Stop the sampler first so its gRPC client is closed before Xray exits.
	p.retireExitWatcher()
	p.stopMeter()

	// Keep the active snapshot across the swap so Pending is computed from
	// saved intent; Active is gated by reloading until the replacement runs and
	// passes the WARP handshake probe. Clear reloading before rearmKillSwitch so
	// clients see active:true as soon as the replacement is live.
	p.reloading.Store(true)
	reloadingCleared := false
	clearReloading := func() {
		if !reloadingCleared {
			reloadingCleared = true
			p.reloading.Store(false)
		}
	}
	defer clearReloading()

	p.core.Stop()
	stoppedCore = true
	time.Sleep(30 * time.Millisecond)

	failAfterStop := func(err error) error {
		p.clearActiveWarp()
		p.setStatusLocked(structs.ProxyStatus{
			Connection: "disconnected",
		})
		if p.StatusChanged != nil {
			select {
			case p.StatusChanged <- p.status:
			default:
			}
		}
		// keepPort is still false and stoppedCore is true, so the deferred
		// cleanup releases apiPort and the probe port exactly once.
		return err
	}

	finalConfig := xray_config
	if activeSnap != nil {
		endpoints := warpReloadEndpoints(activeSnap)
		if len(endpoints) == 0 {
			return failAfterStop(fmt.Errorf("failed to restart xray: warp reload has no endpoint candidates"))
		}
		attempts := len(endpoints)
		if attempts > maxWarpProbeCandidates {
			attempts = maxWarpProbeCandidates
		}
		probeDeadline := time.Now().Add(warpProbeReloadBudget)
		var selectedConfig []byte
		var selectedProfile structs.WarpProfile
		var lastProbeErr error
		selected := false
		for j := 0; j < attempts; j++ {
			if !time.Now().Before(probeDeadline) {
				lastProbeErr = errWarpProbeTimeout
				break
			}
			endpoint := endpoints[j]
			var cfg []byte
			var prof structs.WarpProfile
			if j == 0 {
				// Pinned endpoint config was built and validated before Stop.
				cfg = xray_config
				prof = snapResolved
			} else {
				prof = warpProfileWithEndpoint(snapResolved, endpoint)
				var cfgErr error
				cfg, cfgErr = applyWarpConfig(prof)
				if cfgErr != nil {
					return failAfterStop(cfgErr)
				}
			}
			nc := newCore()
			p.core = nc
			if err := nc.Start(cfg, selection.GeoDir); err != nil {
				return failAfterStop(fmt.Errorf("failed to restart xray: %w", err))
			}
			candidateDeadline := time.Now().Add(warpProbeReloadCandidateCap)
			if candidateDeadline.After(probeDeadline) {
				candidateDeadline = probeDeadline
			}
			if err := warpProbeFunc(nc, probePort, candidateDeadline); err != nil {
				lastProbeErr = err
				logger.Debugf("warp: reload candidate %d/%d %s probe failed: %s",
					j+1, attempts, prof.Endpoint, safeWarpError(err))
				nc.Stop()
				continue
			}
			logger.Infof("warp: reload handshake probe verified via %s", prof.Endpoint)
			selected = true
			selectedProfile = prof
			selectedConfig = cfg
			break
		}
		if !selected {
			if lastProbeErr != nil {
				return failAfterStop(fmt.Errorf("failed to restart xray: warp handshake probe failed after %d attempt(s): %w", attempts, lastProbeErr))
			}
			return failAfterStop(fmt.Errorf("failed to restart xray: warp handshake probe failed after %d attempt(s)", attempts))
		}
		finalConfig = selectedConfig
		// Publish a new immutable snapshot (never mutate the old one); record
		// and candidates stay unchanged so Pending compares the original intent.
		newSnap := &activeWarpSnapshot{
			record:          activeSnap.record,
			resolvedProfile: selectedProfile,
			candidates:      append([]string(nil), activeSnap.candidates...),
			bootstrapHosts:  activeSnap.bootstrapHosts,
		}
		p.setActiveWarp(newSnap)
		activeSnap = newSnap
	} else {
		nc := newCore()
		p.core = nc
		if err := nc.Start(xray_config, selection.GeoDir); err != nil {
			return failAfterStop(fmt.Errorf("failed to restart xray: %w", err))
		}
	}

	keepPort = true
	p.statsApiPort = apiPort
	if activeSnap != nil {
		p.warpProbePort = probePort
	}

	// Restart the traffic sampler for the new core generation.
	p.startMeter(p.newTrafficSource(apiPort, finalConfig, p.tunEnabled, activeSnap != nil))

	p.startExitWatcher()

	logger.Infof("core reloaded successfully for %s (tun=%v)", profile.Name, p.tunEnabled)
	clearReloading()
	return p.rearmKillSwitch(selection.Config.Rules)
}
