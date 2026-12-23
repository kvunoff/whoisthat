package structs

// WarpProfile is the full WARP WireGuard profile. It is stored only in the
// encrypted database and is never serialized into application-state or logs.
type WarpProfile struct {
	PrivateKey       string   `json:"private_key"`
	Addresses        []string `json:"addresses"`
	PeerPublicKey    string   `json:"peer_public_key"`
	PeerPreSharedKey string   `json:"peer_pre_shared_key,omitempty"`
	Endpoint         string   `json:"endpoint"`
	Reserved         []byte   `json:"reserved,omitempty"`
	AllowedIPs       []string `json:"allowed_ips,omitempty"`
	MTU              int      `json:"mtu,omitempty"`
	KeepAlive        int      `json:"keep_alive,omitempty"`
}

// WarpState is the client-safe metadata for application-state and warp-updated.
type WarpState struct {
	Enabled    bool     `json:"enabled"`
	Active     bool     `json:"active,omitempty"`
	Pending    bool     `json:"pending,omitempty"`
	Configured bool     `json:"configured"`
	Endpoint   string   `json:"endpoint,omitempty"`
	Addresses  []string `json:"addresses,omitempty"`
	MTU        int      `json:"mtu,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// WarpRecord is the atomic database entry: enabled intent plus profile.
type WarpRecord struct {
	Enabled bool        `json:"enabled"`
	Profile WarpProfile `json:"profile"`
}

// SetWarpData is the payload of the set-warp command.
type SetWarpData struct {
	Enabled         *bool  `json:"enabled,omitempty"`
	WireGuardConfig string `json:"wireguard_config,omitempty"`
	Clear           bool   `json:"clear,omitempty"`
}

// WarpUpdated is the request-scoped reply to set-warp.
type WarpUpdated struct {
	State WarpState `json:"state"`
}
