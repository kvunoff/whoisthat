package warp

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"whoisthat-core/structs"
)

// MaxConfigSize bounds a WireGuard config accepted from IPC (16 KiB).
const MaxConfigSize = 16 * 1024

// ParseWarpConfig parses and validates a wg-quick/wgcf WireGuard config.
func ParseWarpConfig(input string) (structs.WarpProfile, error) {
	if len(input) > MaxConfigSize {
		return structs.WarpProfile{}, errors.New("config exceeds maximum size of 16 KiB")
	}

	profile := structs.WarpProfile{MTU: 1280, KeepAlive: 25}
	seenSections := map[string]bool{}
	seenKeys := map[string]map[string]bool{"interface": {}, "peer": {}}
	section := ""
	sectionLabels := map[string]string{"interface": "Interface", "peer": "Peer"}
	var ifaceReserved, peerReserved []byte

	for i, raw := range strings.Split(input, "\n") {
		lineNo := i + 1
		line := raw
		if idx := strings.IndexAny(line, "#;"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return structs.WarpProfile{}, fmt.Errorf("line %d: malformed section header", lineNo)
			}
			rawName := strings.TrimSpace(line[1 : len(line)-1])
			name := strings.ToLower(rawName)
			if name != "interface" && name != "peer" {
				return structs.WarpProfile{}, fmt.Errorf("line %d: unknown section %s", lineNo, safeLabel(rawName))
			}
			if seenSections[name] {
				return structs.WarpProfile{}, fmt.Errorf("line %d: duplicate [%s] section", lineNo, sectionLabels[name])
			}
			seenSections[name] = true
			section = name
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return structs.WarpProfile{}, fmt.Errorf("line %d: expected key = value", lineNo)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if section == "" {
			return structs.WarpProfile{}, fmt.Errorf("line %d: key/value pair outside a section", lineNo)
		}

		lk := strings.ToLower(key)
		if !knownKey(section, lk) {
			return structs.WarpProfile{}, fmt.Errorf("line %d: unknown key %s in [%s]", lineNo, safeLabel(key), sectionLabels[section])
		}
		if !repeatableKey(section, lk) {
			if seenKeys[section][lk] {
				return structs.WarpProfile{}, fmt.Errorf("line %d: duplicate key %s in [%s]", lineNo, safeLabel(key), sectionLabels[section])
			}
			seenKeys[section][lk] = true
		}

		switch section {
		case "interface":
			switch lk {
			case "privatekey":
				profile.PrivateKey = value
			case "address":
				profile.Addresses = append(profile.Addresses, splitList(value)...)
			case "mtu":
				mtu, err := strconv.Atoi(value)
				if err != nil {
					return structs.WarpProfile{}, fmt.Errorf("line %d: MTU must be an integer", lineNo)
				}
				profile.MTU = mtu
			case "dns":
				// DNS is intentionally ignored: tunnel DNS is not part of WarpProfile.
			case "reserved":
				b, err := parseReserved(value)
				if err != nil {
					return structs.WarpProfile{}, fmt.Errorf("line %d: %w", lineNo, err)
				}
				ifaceReserved = b
			}
		case "peer":
			switch lk {
			case "publickey":
				profile.PeerPublicKey = value
			case "endpoint":
				profile.Endpoint = value
			case "presharedkey":
				profile.PeerPreSharedKey = value
			case "allowedips":
				profile.AllowedIPs = append(profile.AllowedIPs, splitList(value)...)
			case "persistentkeepalive":
				keepAlive, err := strconv.Atoi(value)
				if err != nil {
					return structs.WarpProfile{}, fmt.Errorf("line %d: PersistentKeepalive must be an integer", lineNo)
				}
				profile.KeepAlive = keepAlive
			case "reserved":
				b, err := parseReserved(value)
				if err != nil {
					return structs.WarpProfile{}, fmt.Errorf("line %d: %w", lineNo, err)
				}
				peerReserved = b
			}
		}
	}

	if !seenSections["interface"] {
		return structs.WarpProfile{}, errors.New("missing [Interface] section")
	}
	if !seenSections["peer"] {
		return structs.WarpProfile{}, errors.New("missing [Peer] section")
	}

	switch {
	case ifaceReserved != nil && peerReserved != nil:
		if !bytes.Equal(ifaceReserved, peerReserved) {
			return structs.WarpProfile{}, errors.New("Reserved in [Interface] and [Peer] do not match")
		}
		profile.Reserved = ifaceReserved
	case ifaceReserved != nil:
		profile.Reserved = ifaceReserved
	case peerReserved != nil:
		profile.Reserved = peerReserved
	}

	if err := ValidateWarpProfile(&profile); err != nil {
		return structs.WarpProfile{}, err
	}
	return profile, nil
}

func knownKey(section, lk string) bool {
	switch section {
	case "interface":
		switch lk {
		case "privatekey", "address", "mtu", "dns", "reserved":
			return true
		}
	case "peer":
		switch lk {
		case "publickey", "endpoint", "presharedkey", "allowedips", "persistentkeepalive", "reserved":
			return true
		}
	}
	return false
}

func repeatableKey(section, lk string) bool {
	return (section == "interface" && (lk == "address" || lk == "dns")) ||
		(section == "peer" && lk == "allowedips")
}

func splitList(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseReserved(value string) ([]byte, error) {
	parts := strings.Split(value, ",")
	if len(parts) != 3 {
		return nil, errors.New("Reserved must have exactly 3 decimal bytes (a,b,c)")
	}
	out := make([]byte, 3)
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || !isDigits(p) {
			return nil, errors.New("Reserved bytes must be decimal integers in 0..255")
		}
		n, err := strconv.Atoi(p)
		if err != nil || n > 255 {
			return nil, errors.New("Reserved bytes must be decimal integers in 0..255")
		}
		out[i] = byte(n)
	}
	return out, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// safeLabel renders a short identifier for error messages without echoing
// arbitrary input (which could embed key material or terminal escapes).
func safeLabel(s string) string {
	if len(s) == 0 || len(s) > 32 {
		return "<invalid>"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return "<invalid>"
		}
	}
	return strconv.Quote(s)
}

func isKey32(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return true
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return true
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return true
	}
	return false
}

// ValidateWarpProfile validates a profile and normalizes empty AllowedIPs to
// full-tunnel defaults in place.
func ValidateWarpProfile(profile *structs.WarpProfile) error {
	if profile == nil {
		return errors.New("nil WARP profile")
	}
	if !isKey32(profile.PrivateKey) {
		return errors.New("private key must be a 32-byte base64 or hex key")
	}
	if !isKey32(profile.PeerPublicKey) {
		return errors.New("peer public key must be a 32-byte base64 or hex key")
	}
	if profile.PeerPreSharedKey != "" && !isKey32(profile.PeerPreSharedKey) {
		return errors.New("peer preshared key must be a 32-byte base64 or hex key")
	}

	if len(profile.Addresses) == 0 {
		return errors.New("addresses must include both an IPv4 and an IPv6 address")
	}
	normalized := make([]string, 0, len(profile.Addresses))
	hasV4, hasV6 := false, false
	for i, item := range profile.Addresses {
		s := strings.TrimSpace(item)
		if prefix, err := netip.ParsePrefix(s); err == nil {
			if prefix.Addr().Is4() {
				hasV4 = true
			} else if prefix.Addr().Is6() {
				hasV6 = true
			}
			normalized = append(normalized, prefix.String())
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			if addr.Is4() {
				hasV4 = true
				normalized = append(normalized, addr.String()+"/32")
			} else if addr.Is6() {
				hasV6 = true
				normalized = append(normalized, addr.String()+"/128")
			}
			continue
		}
		return fmt.Errorf("address entry %d is not a valid CIDR prefix or IP", i+1)
	}
	if !hasV4 || !hasV6 {
		return errors.New("addresses must include both an IPv4 and an IPv6 address")
	}
	profile.Addresses = normalized

	if len(profile.AllowedIPs) == 0 {
		profile.AllowedIPs = []string{"0.0.0.0/0", "::/0"}
	} else {
		hasV4All, hasV6All := false, false
		for _, item := range profile.AllowedIPs {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
			if err != nil {
				return errors.New("allowed IPs entries must be valid CIDR prefixes")
			}
			if prefix.Bits() == 0 {
				if prefix.Addr().Is4() {
					hasV4All = true
				} else if prefix.Addr().Is6() {
					hasV6All = true
				}
			}
		}
		if !hasV4All || !hasV6All {
			return errors.New("allowed IPs must cover both 0.0.0.0/0 and ::/0")
		}
	}

	host, port, err := net.SplitHostPort(profile.Endpoint)
	if err != nil {
		return errors.New("endpoint must be in host:port form")
	}
	if host == "" {
		return errors.New("endpoint host must not be empty")
	}
	if strings.IndexFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("endpoint host must not contain whitespace or control characters")
	}
	if !isDigits(port) {
		return errors.New("endpoint port must be numeric")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return errors.New("endpoint port must be in 1..65535")
	}

	if len(profile.Reserved) != 0 && len(profile.Reserved) != 3 {
		return errors.New("reserved must be 0 or 3 bytes")
	}
	if profile.MTU != 1280 {
		return errors.New("MTU must be 1280")
	}
	if profile.KeepAlive < 0 || profile.KeepAlive > 3600 {
		return errors.New("keepalive must be between 0 and 3600")
	}
	return nil
}
