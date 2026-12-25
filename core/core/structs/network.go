package structs

// NetworkSettings is the TUN/DNS block shared with clients. It is optional in
// application-state: an older core never sends it, and a newer client must
// degrade instead of substituting defaults.
type NetworkSettings struct {
	TunMTU     int      `json:"tun_mtu"`
	DnsServers []string `json:"dns_servers"`
}

type SetNetworkSettingsData struct {
	Config NetworkSettings `json:"config"`
}

type NetworkSettingsUpdated struct {
	Config NetworkSettings `json:"config"`
}

// SetProxyPortsData updates the loopback SOCKS/HTTP proxy listen ports.
// Applied on the next connect/reload; active sessions keep their ports.
type SetProxyPortsData struct {
	SocksPort int `json:"socks_port"`
	HttpPort  int `json:"http_port"`
}

type ProxyPortsUpdated struct {
	SocksPort int `json:"socks_port"`
	HttpPort  int `json:"http_port"`
}
