package xrayjson

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"whoisthat-core/lib/warp"
	"whoisthat-core/structs"
)

const (
	warpOutboundTag = "warp-out"
	// WarpProbeInboundTag is the loopback SOCKS inbound used to confirm the
	// WARP handshake before publishing connected/active.
	WarpProbeInboundTag = "warp-probe-in"
)

var warpReservedTags = map[string]bool{
	"direct": true, "block": true, "dns-out": true, "api": true,
	"loopback": true, warpOutboundTag: true, WarpProbeInboundTag: true, "whoisthat-user-proxy": true,
}

var warpCarrierProtocols = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "shadowsocks": true, "socks": true,
}

var warpCarrierTransports = map[string]bool{
	"": true, "tcp": true, "raw": true, "ws": true, "websocket": true,
	"grpc": true, "httpupgrade": true, "xhttp": true, "splithttp": true,
}

// ApplyWarp injects the wireguard warp-out chained to carrierTag via dialerProxy.
// profile.Endpoint is expected to already be a literal ip:port; no DNS lookups
// are performed here.
func ApplyWarp(configJSON []byte, profile structs.WarpProfile, carrierTag string) ([]byte, error) {
	p := profile
	p.Addresses = append([]string(nil), profile.Addresses...)
	p.Reserved = append([]byte(nil), profile.Reserved...)
	p.AllowedIPs = append([]string(nil), profile.AllowedIPs...)
	if err := warp.ValidateWarpProfile(&p); err != nil {
		return nil, fmt.Errorf("invalid warp profile: %w", err)
	}
	if len(p.AllowedIPs) == 0 {
		p.AllowedIPs = []string{"0.0.0.0/0", "::/0"}
	}

	var config map[string]interface{}
	if err := json.Unmarshal(configJSON, &config); err != nil {
		return nil, fmt.Errorf("parse xray config for WARP: %w", err)
	}
	if config == nil {
		return nil, errors.New("xray config for WARP must be a JSON object")
	}

	outbounds := asSlice(config["outbounds"])
	seenTags := make(map[string]bool, len(outbounds))
	var proxyTags []string
	carrierByTag := map[string]map[string]interface{}{}
	for i, raw := range outbounds {
		ob, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("outbound %d is not an object", i)
		}
		tag, _ := ob["tag"].(string)
		if tag != "" {
			if seenTags[tag] {
				return nil, fmt.Errorf("duplicate outbound tag %q", tag)
			}
			seenTags[tag] = true
		}
		if tag == warpOutboundTag {
			return nil, errors.New("warp-out tag already exists (WARP already applied)")
		}
		if !isWarpServiceOutbound(ob) {
			if strings.TrimSpace(tag) == "" {
				return nil, fmt.Errorf("non-service outbound %d has no tag", i)
			}
			proxyTags = append(proxyTags, tag)
			carrierByTag[tag] = ob
		}
	}

	if warpReservedTags[carrierTag] {
		return nil, fmt.Errorf("carrier tag %q is reserved", carrierTag)
	}
	if len(proxyTags) != 1 {
		return nil, fmt.Errorf("WARP requires exactly one proxy outbound, got %d (multi-outbound/balancer providers are not supported in this stage)", len(proxyTags))
	}
	if carrierTag == "" || carrierTag != proxyTags[0] {
		return nil, fmt.Errorf("carrierTag %q does not match the single proxy outbound %q", carrierTag, proxyTags[0])
	}

	carrier := carrierByTag[carrierTag]
	if err := validateWarpCarrier(carrier); err != nil {
		return nil, err
	}
	for _, raw := range outbounds {
		ob := raw.(map[string]interface{})
		dialer, _ := asMap(asMap(ob["streamSettings"])["sockopt"])["dialerProxy"].(string)
		if dialer == carrierTag {
			return nil, fmt.Errorf("outbound %v chains via dialerProxy to carrier %s, which is not supported with WARP", ob["tag"], carrierTag)
		}
		if proxyTag, _ := asMap(ob["proxySettings"])["tag"].(string); proxyTag == carrierTag {
			return nil, fmt.Errorf("outbound %v uses proxySettings.tag pointing to carrier %s, which is not supported with WARP", ob["tag"], carrierTag)
		}
	}

	if config["routing"] != nil {
		if _, ok := config["routing"].(map[string]interface{}); !ok {
			return nil, errors.New("WARP requires routing to be an object")
		}
	}
	routing := asMap(config["routing"])
	if warpNonEmpty(routing["script"]) {
		return nil, errors.New("WARP does not support routing.script in this stage")
	}
	if routing["rules"] != nil {
		if _, ok := routing["rules"].([]interface{}); !ok {
			return nil, errors.New("WARP requires routing.rules to be a list")
		}
	}
	rules := asSlice(routing["rules"])
	for i, raw := range rules {
		rule, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("routing rule %d is not an object", i)
		}
		if tag, _ := rule["outboundTag"].(string); tag == warpOutboundTag {
			return nil, errors.New("routing rule references reserved tag warp-out")
		}
		if tag, _ := rule["balancerTag"].(string); tag == warpOutboundTag {
			return nil, errors.New("routing rule references reserved balancer tag warp-out")
		}
		if warpNonEmpty(rule["balancerTag"]) {
			return nil, errors.New("WARP does not support routing rules with balancerTag in this stage")
		}
	}

	if routing["balancers"] != nil {
		if _, ok := routing["balancers"].([]interface{}); !ok {
			return nil, errors.New("WARP requires routing.balancers to be a list")
		}
	}
	for i, raw := range asSlice(routing["balancers"]) {
		balancer, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("routing balancer %d is not an object", i)
		}
		if balancer["tag"] == warpOutboundTag {
			return nil, errors.New("balancer tag warp-out is reserved")
		}
		selectors, ok := parseStringList(balancer["selector"])
		if !ok || len(selectors) == 0 {
			return nil, fmt.Errorf("balancer selector must be a non-empty string or string list")
		}
		for _, selector := range selectors {
			if strings.TrimSpace(selector) == "" || strings.HasPrefix(carrierTag, selector) || strings.HasPrefix(warpOutboundTag, selector) {
				return nil, fmt.Errorf("balancer selector %q can select carrier or warp-out, which is not supported with WARP", selector)
			}
		}
		if fallback, _ := balancer["fallbackTag"].(string); fallback == carrierTag || fallback == warpOutboundTag {
			return nil, fmt.Errorf("balancer fallbackTag %q points to carrier or warp-out", fallback)
		}
	}

	originalDefaultTag := ""
	if len(outbounds) > 0 {
		if first, ok := outbounds[0].(map[string]interface{}); ok {
			originalDefaultTag, _ = first["tag"].(string)
		}
	}

	peer := map[string]interface{}{
		"publicKey":  p.PeerPublicKey,
		"endpoint":   p.Endpoint,
		"keepAlive":  p.KeepAlive,
		"allowedIPs": p.AllowedIPs,
	}
	if p.PeerPreSharedKey != "" {
		peer["preSharedKey"] = p.PeerPreSharedKey
	}
	settings := map[string]interface{}{
		"secretKey":   p.PrivateKey,
		"address":     p.Addresses,
		"peers":       []interface{}{peer},
		"mtu":         p.MTU,
		"noKernelTun": true,
	}
	if len(p.Reserved) == 3 {
		settings["reserved"] = p.Reserved
	}
	warpOutbound := map[string]interface{}{
		"tag":      warpOutboundTag,
		"protocol": "wireguard",
		"settings": settings,
		"streamSettings": map[string]interface{}{
			"sockopt": map[string]interface{}{"dialerProxy": carrierTag},
		},
	}
	outbounds = append(outbounds, warpOutbound)
	config["outbounds"] = outbounds

	if rules == nil {
		rules = []interface{}{}
	}
	hasCatchAll := false
	for _, raw := range rules {
		rule := raw.(map[string]interface{})
		if tag, _ := rule["outboundTag"].(string); tag == carrierTag {
			rule["outboundTag"] = warpOutboundTag
		}
		if isCatchAll(rule) {
			hasCatchAll = true
		}
	}
	if originalDefaultTag == carrierTag && !hasCatchAll {
		rules = append(rules, map[string]interface{}{
			"type": "field", "network": "tcp,udp", "outboundTag": warpOutboundTag,
		})
	}
	routing["rules"] = rules
	config["routing"] = routing

	result, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("marshal xray config with WARP: %w", err)
	}
	return result, nil
}

// ApplyWarpProbe adds the loopback SOCKS probe inbound and prepends a routing
// rule that sends probe traffic directly to warp-out. It must run after
// ApplyWarp (the inbound and rule are not part of ApplyWarp's rewrite).
func ApplyWarpProbe(configJSON []byte, probePort int) ([]byte, error) {
	if probePort < 1 || probePort > 65535 {
		return nil, fmt.Errorf("warp probe port %d is out of range", probePort)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(configJSON, &config); err != nil {
		return nil, fmt.Errorf("parse xray config for WARP probe: %w", err)
	}
	if config == nil {
		return nil, errors.New("xray config for WARP probe must be a JSON object")
	}

	if config["outbounds"] != nil {
		if _, ok := config["outbounds"].([]interface{}); !ok {
			return nil, errors.New("WARP probe requires outbounds to be a list")
		}
	}
	outbounds := asSlice(config["outbounds"])
	hasWarpOut := false
	for i, raw := range outbounds {
		ob, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("WARP probe: outbound %d is not an object", i)
		}
		tag, _ := ob["tag"].(string)
		if tag == WarpProbeInboundTag {
			return nil, fmt.Errorf("outbound tag %q is reserved for the WARP probe inbound", WarpProbeInboundTag)
		}
		if tag == warpOutboundTag {
			hasWarpOut = true
		}
	}
	if !hasWarpOut {
		return nil, errors.New("WARP probe requires the warp-out outbound (apply WARP first)")
	}

	if config["inbounds"] != nil {
		if _, ok := config["inbounds"].([]interface{}); !ok {
			return nil, errors.New("WARP probe requires inbounds to be a list")
		}
	}
	inbounds := asSlice(config["inbounds"])
	for i, raw := range inbounds {
		inbound, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("WARP probe: inbound %d is not an object", i)
		}
		if tag, _ := inbound["tag"].(string); tag == WarpProbeInboundTag {
			return nil, fmt.Errorf("inbound tag %q already exists (WARP probe already applied)", WarpProbeInboundTag)
		}
		portRanges, err := inboundPortRanges(inbound["port"])
		if err != nil {
			return nil, fmt.Errorf("WARP probe: inbound %v: %w", inbound["tag"], err)
		}
		for _, r := range portRanges {
			if probePort >= r.from && probePort <= r.to {
				return nil, fmt.Errorf("warp probe port %d collides with existing inbound %v", probePort, inbound["tag"])
			}
		}
	}

	if config["routing"] != nil {
		if _, ok := config["routing"].(map[string]interface{}); !ok {
			return nil, errors.New("WARP probe requires routing to be an object")
		}
	}
	routing := asMap(config["routing"])
	if routing == nil {
		routing = map[string]interface{}{}
	}
	if routing["rules"] != nil {
		if _, ok := routing["rules"].([]interface{}); !ok {
			return nil, errors.New("WARP probe requires routing.rules to be a list")
		}
	}
	rules := asSlice(routing["rules"])
	for i, raw := range rules {
		rule, ok := raw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("WARP probe: routing rule %d is not an object", i)
		}
		refs, err := inboundTagReferences(rule["inboundTag"])
		if err != nil {
			return nil, fmt.Errorf("WARP probe: routing rule %d: %w", i, err)
		}
		for _, tag := range refs {
			if tag == WarpProbeInboundTag {
				return nil, fmt.Errorf("routing rule %d references reserved inbound tag %q", i, WarpProbeInboundTag)
			}
		}
	}

	probeInbound := map[string]interface{}{
		"tag":      WarpProbeInboundTag,
		"listen":   "127.0.0.1",
		"port":     probePort,
		"protocol": "socks",
		"settings": map[string]interface{}{"udp": false},
	}
	inbounds = append(inbounds, probeInbound)
	config["inbounds"] = inbounds

	probeRule := map[string]interface{}{
		"type":        "field",
		"inboundTag":  []interface{}{WarpProbeInboundTag},
		"outboundTag": warpOutboundTag,
	}
	rules = append([]interface{}{probeRule}, rules...)
	routing["rules"] = rules
	config["routing"] = routing

	result, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("marshal xray config with WARP probe: %w", err)
	}
	return result, nil
}

type inboundPortRange struct {
	from int
	to   int
}

// inboundPortRanges parses the Xray PortList forms accepted for inbound.port:
// a JSON number, a single port string, comma-separated entries, and ranges
// "from-to". Environment-based ports cannot be resolved deterministically, so
// they are rejected rather than silently skipped.
func inboundPortRanges(value interface{}) ([]inboundPortRange, error) {
	if value == nil {
		return nil, nil
	}
	switch v := value.(type) {
	case float64:
		port := int(v)
		if float64(port) != v || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid inbound port %v", v)
		}
		return []inboundPortRange{{from: port, to: port}}, nil
	case int:
		if v < 1 || v > 65535 {
			return nil, fmt.Errorf("invalid inbound port %d", v)
		}
		return []inboundPortRange{{from: v, to: v}}, nil
	case string:
		if strings.Contains(v, "env:") {
			return nil, errors.New("environment-based inbound ports are not supported with WARP probe validation")
		}
		var out []inboundPortRange
		for _, raw := range strings.Split(v, ",") {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			if strings.Contains(item, "env:") {
				return nil, errors.New("environment-based inbound ports are not supported with WARP probe validation")
			}
			if dash := strings.IndexByte(item, '-'); dash >= 0 {
				from, okFrom := parseInboundPort(strings.TrimSpace(item[:dash]))
				to, okTo := parseInboundPort(strings.TrimSpace(item[dash+1:]))
				if !okFrom || !okTo || from > to {
					return nil, fmt.Errorf("invalid inbound port range %q", item)
				}
				out = append(out, inboundPortRange{from: from, to: to})
				continue
			}
			port, ok := parseInboundPort(item)
			if !ok {
				return nil, fmt.Errorf("invalid inbound port %q", item)
			}
			out = append(out, inboundPortRange{from: port, to: port})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("inbound port must be a number or Xray port string, got %T", value)
	}
}

func parseInboundPort(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, false
	}
	return n, true
}

func inboundTagReferences(value interface{}) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	switch v := value.(type) {
	case string:
		return []string{v}, nil
	case []interface{}:
		out := make([]string, 0, len(v))
		for i, raw := range v {
			s, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("inboundTag entry %d is not a string", i)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errors.New("inboundTag must be a string or string list")
	}
}

// isWarpServiceOutbound matches collectProxyTags/serviceProtocols so Prepare
// and ApplyWarp count the same proxy candidates regardless of tag names.
func isWarpServiceOutbound(ob map[string]interface{}) bool {
	protocol, _ := ob["protocol"].(string)
	return serviceProtocols[strings.ToLower(strings.TrimSpace(protocol))]
}

func validateWarpCarrier(carrier map[string]interface{}) error {
	protocol, _ := carrier["protocol"].(string)
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if !warpCarrierProtocols[protocol] {
		return fmt.Errorf("WARP does not support carrier protocol %q (supported: vless, vmess, trojan, shadowsocks, socks)", protocol)
	}
	stream := asMap(carrier["streamSettings"])
	method := ""
	if rawMethod, has := stream["method"]; has && rawMethod != nil {
		// Xray's Method is a pointer that overrides Network whenever non-nil,
		// and an explicit "" method is rejected by Xray itself.
		s, ok := rawMethod.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return errors.New("WARP carrier streamSettings.method must be a non-empty string when set")
		}
		method = strings.ToLower(strings.TrimSpace(s))
	} else {
		network, _ := stream["network"].(string)
		method = strings.ToLower(strings.TrimSpace(network))
	}
	if !warpCarrierTransports[method] {
		return fmt.Errorf("WARP does not support carrier transport %q (supported TCP-like transports only)", method)
	}
	if method != "xhttp" && method != "splithttp" && stream["xhttpSettings"] == nil && stream["splithttpSettings"] == nil {
		return nil
	}

	tlsSettings := asMap(stream["tlsSettings"])
	if rawALPN, exists := tlsSettings["alpn"]; exists {
		alpn, ok := parseStringList(rawALPN)
		if !ok {
			return errors.New("WARP carrier tlsSettings.alpn must be a string or string list")
		}
		for _, entry := range alpn {
			if strings.TrimSpace(entry) == "h3" {
				return errors.New("WARP carrier xhttp/splithttp ALPN h3 (UDP) is not supported in this stage")
			}
		}
	}
	for _, key := range []string{"xhttpSettings", "splithttpSettings"} {
		if warpHasDownloadSettings(stream[key]) {
			return fmt.Errorf("WARP carrier %s downloadSettings (separate transport/H3) is not supported", key)
		}
	}
	return nil
}

func warpNonEmpty(value interface{}) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []interface{}:
		return len(v) > 0
	case map[string]interface{}:
		return len(v) > 0
	default:
		return true
	}
}

func warpHasDownloadSettings(value interface{}) bool {
	switch v := value.(type) {
	case map[string]interface{}:
		for key, child := range v {
			if key == "downloadSettings" {
				return true
			}
			if warpHasDownloadSettings(child) {
				return true
			}
		}
	case []interface{}:
		for _, child := range v {
			if warpHasDownloadSettings(child) {
				return true
			}
		}
	case string:
		if strings.Contains(v, "downloadSettings") {
			var decoded interface{}
			if json.Unmarshal([]byte(v), &decoded) == nil && warpHasDownloadSettings(decoded) {
				return true
			}
		}
	}
	return false
}
