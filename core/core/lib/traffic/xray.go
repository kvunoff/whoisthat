package traffic

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"whoisthat-core/lib/traffic/statsproto"
)

// Category classifies an outbound by what its bytes mean to the user.
type Category string

const (
	CategoryProxy  Category = "proxy"
	CategoryDirect Category = "direct"
	CategoryOther  Category = "other"
)

type outboundStatConfig struct {
	Tag            string      `json:"tag"`
	Protocol       string      `json:"protocol"`
	StreamSettings interface{} `json:"streamSettings"`
}

// ClassifyOutbounds derives categories from the config that is actually handed
// to Xray, so provider JSON, balancers and chained outbounds are all covered.
// Service outbounds (dns, blackhole, api) never carry user traffic.
func ClassifyOutbounds(configJSON []byte) (map[string]Category, error) {
	return ClassifyOutboundsForSession(configJSON, false)
}

// ClassifyOutboundsForSession classifies the config for a session whose WARP
// overlay state is known explicitly. warpApplied is true only when the running
// session actually appended warp-out, so an unrelated provider config that
// happens to contain a warp-out-looking outbound keeps its normal categories.
func ClassifyOutboundsForSession(configJSON []byte, warpApplied bool) (map[string]Category, error) {
	var cfg struct {
		Outbounds []outboundStatConfig `json:"outbounds"`
		Routing   interface{}          `json:"routing"`
	}
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return nil, err
	}
	categories := make(map[string]Category, len(cfg.Outbounds))
	for _, ob := range cfg.Outbounds {
		tag := strings.TrimSpace(ob.Tag)
		if tag == "" || tag == "api" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(ob.Protocol)) {
		case "freedom":
			categories[tag] = CategoryDirect
		case "blackhole", "dns", "loopback":
			categories[tag] = CategoryOther
		default:
			categories[tag] = CategoryProxy
		}
	}

	if !warpApplied {
		return categories, nil
	}

	// In a WARP chain only warp-out carries user payload bytes; the carrier's
	// counters hold the encapsulated WireGuard transport and would double-count.
	dialerTag := warpCarrierTag(cfg.Outbounds)
	if dialerTag != "" && dialerTag != "warp-out" && len(cfg.Outbounds) > 0 && categories[dialerTag] == CategoryProxy {
		routing, _ := cfg.Routing.(map[string]interface{})
		if warpCarrierUnselected(dialerTag, routing, cfg.Outbounds[0].Tag) {
			categories[dialerTag] = CategoryOther
		}
	}
	return categories, nil
}

func warpCarrierTag(outbounds []outboundStatConfig) string {
	for _, ob := range outbounds {
		if strings.TrimSpace(ob.Tag) != "warp-out" || strings.ToLower(strings.TrimSpace(ob.Protocol)) != "wireguard" {
			continue
		}
		stream, _ := ob.StreamSettings.(map[string]interface{})
		sockopt, _ := stream["sockopt"].(map[string]interface{})
		if dialer, _ := sockopt["dialerProxy"].(string); dialer != "" {
			return dialer
		}
	}
	return ""
}

func warpCarrierUnselected(dialerTag string, routing map[string]interface{}, firstTag string) bool {
	rules, _ := routing["rules"].([]interface{})
	hasCatchAll := false
	for _, raw := range rules {
		rule, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if tag, _ := rule["outboundTag"].(string); tag == dialerTag {
			return false
		}
		if warpNonEmptyTag(rule["balancerTag"]) {
			return false
		}
		if isCatchAllRule(rule) {
			hasCatchAll = true
		}
	}
	if balancers, ok := routing["balancers"].([]interface{}); ok {
		for _, raw := range balancers {
			balancer, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			if tag, _ := balancer["fallbackTag"].(string); tag == dialerTag {
				return false
			}
			for _, selector := range stringListValues(balancer["selector"]) {
				if strings.HasPrefix(dialerTag, selector) {
					return false
				}
			}
		}
	}
	return strings.TrimSpace(firstTag) != dialerTag || hasCatchAll
}

func warpNonEmptyTag(value interface{}) bool {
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

func stringListValues(value interface{}) []string {
	switch v := value.(type) {
	case string:
		return strings.Split(v, ",")
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func isCatchAllRule(rule map[string]interface{}) bool {
	for key, value := range rule {
		switch key {
		case "type", "ruleTag", "outboundTag", "balancerTag":
		case "network":
			if !isFullNetworkRule(value) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isFullNetworkRule(value interface{}) bool {
	set := map[string]bool{}
	add := func(raw string) {
		if part := strings.ToLower(strings.TrimSpace(raw)); part != "" {
			set[part] = true
		}
	}
	switch v := value.(type) {
	case string:
		for _, part := range strings.Split(v, ",") {
			add(part)
		}
	case []interface{}:
		for _, raw := range v {
			part, ok := raw.(string)
			if !ok {
				return false
			}
			add(part)
		}
	default:
		return false
	}
	return len(set) == 2 && set["tcp"] && set["udp"]
}

// XraySource reads the per-outbound cumulative counters from Xray's
// StatsService. The gRPC connection is reused across samples.
type XraySource struct {
	apiPort    int
	categories map[string]Category

	mu   sync.Mutex
	conn *grpc.ClientConn
}

func NewXraySource(apiPort int, categories map[string]Category) *XraySource {
	return &XraySource{apiPort: apiPort, categories: categories}
}

// Close releases the gRPC connection. Called when a meter is retired.
func (s *XraySource) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
}

func (s *XraySource) Read(ctx context.Context) (Counters, error) {
	if s.apiPort <= 0 {
		return Counters{XrayOK: false, FirewallOK: false}, nil
	}

	s.mu.Lock()
	if s.conn == nil {
		conn, err := grpc.NewClient(
			fmt.Sprintf("127.0.0.1:%d", s.apiPort),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			s.mu.Unlock()
			return Counters{XrayOK: false, FirewallOK: false}, err
		}
		s.conn = conn
	}
	conn := s.conn
	s.mu.Unlock()

	// An empty pattern matches every counter (Xray uses strings.Contains).
	// Inbound counters are intentionally ignored: under R3 totals are wire
	// bytes measured at the outbound dispatcher.
	resp := &statsproto.QueryStatsResponse{}
	err := conn.Invoke(
		ctx,
		"/xray.app.stats.command.StatsService/QueryStats",
		&statsproto.QueryStatsRequest{Pattern: "", Reset_: false},
		resp,
	)
	if err != nil {
		s.Close()
		return Counters{XrayOK: false, FirewallOK: false}, err
	}

	var counters Counters
	for _, stat := range resp.Stat {
		parts := strings.Split(stat.Name, ">>>")
		if len(parts) < 2 || parts[0] != "outbound" {
			continue
		}
		var up, down *int64
		switch s.categories[parts[1]] {
		case CategoryProxy:
			up, down = &counters.ProxyUp, &counters.ProxyDown
		case CategoryDirect:
			up, down = &counters.DirectUp, &counters.DirectDown
		default:
			continue
		}
		switch {
		case strings.HasSuffix(stat.Name, "uplink"):
			*up += stat.Value
		case strings.HasSuffix(stat.Name, "downlink"):
			*down += stat.Value
		}
	}
	counters.XrayOK = true
	// Firewall counters are wired by FirewallSource; until then the sample is
	// explicitly partial rather than claiming complete coverage.
	counters.FirewallOK = false
	return counters, nil
}
