package warp

import (
	"encoding/base64"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"whoisthat-core/structs"
)

const (
	testPrivB64    = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	testPeerB64    = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8="
	testPSKB64     = "QEFCQ0RFRkdISUpLTE1OT1BRUlNUVVZXWFlaW1xdXl8="
	testPrivHex    = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testPeerHex    = "202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f"
	testPrivRawB64 = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
)

func minimalConfig() string {
	return `[Interface]
PrivateKey = ` + testPrivB64 + `
Address = 172.16.0.2/32
Address = 2606:4700:110:8::2/128

[Peer]
PublicKey = ` + testPeerB64 + `
Endpoint = engage.cloudflareclient.com:2408
`
}

func replaceLine(t *testing.T, cfg, prefix, replacement string) string {
	t.Helper()
	lines := strings.Split(cfg, "\n")
	found := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			if replacement == "" {
				lines = append(lines[:i], lines[i+1:]...)
			} else {
				lines[i] = replacement
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("line prefix %q not found in config", prefix)
	}
	return strings.Join(lines, "\n")
}

func TestParseWarpConfigFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/wgcf-warp.conf")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseWarpConfig(string(data))
	if err != nil {
		t.Fatalf("ParseWarpConfig(fixture): %v", err)
	}
	if p.PrivateKey != testPrivB64 || p.PeerPublicKey != testPeerB64 {
		t.Fatalf("unexpected keys parsed")
	}
	if !reflect.DeepEqual(p.Addresses, []string{"172.16.0.2/32", "2606:4700:110:8::2/128"}) {
		t.Fatalf("Addresses = %v", p.Addresses)
	}
	if !reflect.DeepEqual(p.AllowedIPs, []string{"0.0.0.0/0", "::/0"}) {
		t.Fatalf("AllowedIPs = %v", p.AllowedIPs)
	}
	if p.Endpoint != "engage.cloudflareclient.com:2408" || p.MTU != 1280 || p.KeepAlive != 25 {
		t.Fatalf("unexpected endpoint/mtu/keepalive: %+v", p)
	}
	if !reflect.DeepEqual(p.Reserved, []byte{1, 2, 3}) {
		t.Fatalf("Reserved = %v", p.Reserved)
	}
}

func TestParseWarpConfigMinimalDefaults(t *testing.T) {
	p, err := ParseWarpConfig(minimalConfig())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.MTU != 1280 || p.KeepAlive != 25 {
		t.Fatalf("defaults MTU=%d KeepAlive=%d, want 1280/25", p.MTU, p.KeepAlive)
	}
	if !reflect.DeepEqual(p.AllowedIPs, []string{"0.0.0.0/0", "::/0"}) {
		t.Fatalf("default AllowedIPs = %v", p.AllowedIPs)
	}
	if len(p.Reserved) != 0 || p.PeerPreSharedKey != "" {
		t.Fatalf("expected empty Reserved/PresharedKey, got %+v", p)
	}
}

func TestParseWarpConfigFullAndSyntaxVariants(t *testing.T) {
	cfg := `# leading comment
  ; semicolon comment
[interface] ; inline comment
privatekey = ` + testPrivHex + ` # inline hex key
address = 172.16.0.2, 2606:4700:110:8::2
dns = 1.1.1.1
DNS = 1.0.0.1, 8.8.8.8
mtu = 1280

[PEER]
publickey = ` + testPeerHex + `
presharedkey = ` + testPSKB64 + `
allowedips = 0.0.0.0/0
AllowedIPs = ::0/0
endpoint = [2001:db8::1]:2408
persistentkeepalive = 0
`
	p, err := ParseWarpConfig(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(p.Addresses, []string{"172.16.0.2/32", "2606:4700:110:8::2/128"}) {
		t.Fatalf("normalized Addresses = %v", p.Addresses)
	}
	if p.PeerPreSharedKey != testPSKB64 || p.KeepAlive != 0 || p.Endpoint != "[2001:db8::1]:2408" {
		t.Fatalf("unexpected profile fields: %+v", p)
	}
	if !reflect.DeepEqual(p.AllowedIPs, []string{"0.0.0.0/0", "::0/0"}) {
		t.Fatalf("AllowedIPs = %v", p.AllowedIPs)
	}
}

func TestReservedPlacementAndSyntax(t *testing.T) {
	withIfaceRes := replaceLine(t, minimalConfig(), "Address = 172.16.0.2", "Address = 172.16.0.2/32\nReserved = 1, 2, 3")

	p, err := ParseWarpConfig(withIfaceRes)
	if err != nil || !reflect.DeepEqual(p.Reserved, []byte{1, 2, 3}) {
		t.Fatalf("interface Reserved: %v %v", p.Reserved, err)
	}

	withPeerRes := strings.Replace(minimalConfig(), "Endpoint =", "Reserved = 0,128,255\nEndpoint =", 1)
	p, err = ParseWarpConfig(withPeerRes)
	if err != nil || !reflect.DeepEqual(p.Reserved, []byte{0, 128, 255}) {
		t.Fatalf("peer Reserved: %v %v", p.Reserved, err)
	}

	both := strings.Replace(minimalConfig(), "Address = 172.16.0.2/32", "Address = 172.16.0.2/32\nReserved = 7, 8, 9", 1)
	both = strings.Replace(both, "Endpoint =", "Reserved = 7, 8, 9\nEndpoint =", 1)
	p, err = ParseWarpConfig(both)
	if err != nil || !reflect.DeepEqual(p.Reserved, []byte{7, 8, 9}) {
		t.Fatalf("matching both Reserved: %v %v", p.Reserved, err)
	}

	mismatch := strings.Replace(both, "Reserved = 7, 8, 9\nEndpoint", "Reserved = 7, 8, 10\nEndpoint", 1)
	if _, err := ParseWarpConfig(mismatch); err == nil {
		t.Fatal("mismatching Reserved in both sections must fail")
	}

	for _, bad := range []string{"1,2", "1,2,3,4", "1,2,256", "1,2,-1", "1,2,a", "0x1,2,3", "1,+2,3", ""} {
		cfg := strings.Replace(minimalConfig(), "Address = 172.16.0.2/32", "Address = 172.16.0.2/32\nReserved = "+bad, 1)
		if _, err := ParseWarpConfig(cfg); err == nil {
			t.Errorf("Reserved %q must fail", bad)
		}
	}
}

func TestParseWarpConfigErrors(t *testing.T) {
	shortKey := base64.StdEncoding.EncodeToString(make([]byte, 16))
	cases := []struct {
		name string
		cfg  string
	}{
		{"missing private key", replaceLine(t, minimalConfig(), "PrivateKey", "")},
		{"missing ipv4 address", strings.Replace(minimalConfig(), "Address = 172.16.0.2/32\n", "", 1)},
		{"missing all addresses", replaceLine(t, replaceLine(t, minimalConfig(), "Address = 172.16.0.2", ""), "Address = 2606", "")},
		{"missing peer public key", replaceLine(t, minimalConfig(), "PublicKey", "")},
		{"missing endpoint", replaceLine(t, minimalConfig(), "Endpoint", "")},
		{"missing interface section", strings.Replace(minimalConfig(), "[Interface]", "# no interface", 1)},
		{"missing peer section", strings.Replace(minimalConfig(), "[Peer]", "# no peer", 1)},
		{"bad private base64", replaceLine(t, minimalConfig(), "PrivateKey", "PrivateKey = !!!not-base64!!!")},
		{"private wrong decoded length", replaceLine(t, minimalConfig(), "PrivateKey", "PrivateKey = "+shortKey)},
		{"peer key wrong decoded length", replaceLine(t, minimalConfig(), "PublicKey", "PublicKey = "+shortKey)},
		{"preshared wrong length", strings.Replace(minimalConfig(), "Endpoint =", "PresharedKey = "+shortKey+"\nEndpoint =", 1)},
		{"preshared garbage key", strings.Replace(minimalConfig(), "Endpoint =", "PresharedKey = zzz\nEndpoint =", 1)},
		{"bad address", replaceLine(t, minimalConfig(), "Address = 172.16.0.2", "Address = not-a-cidr")},
		{"ipv4 only addresses", replaceLine(t, minimalConfig(), "Address = 2606", "")},
		{"ipv6 only addresses", replaceLine(t, minimalConfig(), "Address = 172.16.0.2", "")},
		{"allowedips not-a-cidr", replaceLine(t, minimalConfig(), "Endpoint", "AllowedIPs = not-a-cidr\nEndpoint")},
		{"allowedips bare ip", replaceLine(t, minimalConfig(), "Endpoint", "AllowedIPs = 1.2.3.4\nEndpoint")},
		{"allowedips v4 only", replaceLine(t, minimalConfig(), "Endpoint", "AllowedIPs = 0.0.0.0/0\nEndpoint")},
		{"allowedips v6 only", replaceLine(t, minimalConfig(), "Endpoint", "AllowedIPs = ::/0\nEndpoint")},
		{"allowedips narrower v4", replaceLine(t, minimalConfig(), "Endpoint", "AllowedIPs = 1.0.0.0/8, ::/0\nEndpoint")},
		{"endpoint without port", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = engage.cloudflareclient.com")},
		{"endpoint service port", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = example.com:http")},
		{"endpoint port zero", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = example.com:0")},
		{"endpoint port too large", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = example.com:70000")},
		{"endpoint negative port", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = example.com:-1")},
		{"endpoint empty host", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = :2408")},
		{"endpoint host space", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = my host:2408")},
		{"endpoint host escape", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = \x1b[31m.example.com:2408")},
		{"endpoint host tab", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = a\tb.example.com:2408")},
		{"ipv6 endpoint unbracketed", replaceLine(t, minimalConfig(), "Endpoint", "Endpoint = 2001:db8::1:2408")},
		{"multiple peer sections", minimalConfig() + "\n[Peer]\nPublicKey = " + testPeerB64 + "\n"},
		{"multiple interface sections", minimalConfig() + "\n[Interface]\nMTU = 1280\n"},
		{"duplicate scalar MTU", strings.Replace(minimalConfig(), "[Peer]", "MTU = 1280\nMTU = 1280\n\n[Peer]", 1)},
		{"duplicate private key", replaceLine(t, minimalConfig(), "PrivateKey", "PrivateKey = "+testPrivB64+"\nPrivateKey = "+testPrivB64)},
		{"duplicate reserved", strings.Replace(minimalConfig(), "Address = 172.16.0.2/32", "Address = 172.16.0.2/32\nReserved = 1,2,3\nReserved = 1,2,3", 1)},
		{"unknown key", strings.Replace(minimalConfig(), "[Peer]", "SecretExtra = SuperSecretValue123\n\n[Peer]", 1)},
		{"unknown peer key", strings.Replace(minimalConfig(), "Endpoint =", "PublicKeyExtra = SuperSecretValue123\nEndpoint =", 1)},
		{"unknown section", minimalConfig() + "\n[SuperSecretSection]\nFoo = bar\n"},
		{"line without equals", strings.Replace(minimalConfig(), "[Peer]", "garbage line without equals\n[Peer]", 1)},
		{"key before section", "PrivateKey = " + testPrivB64 + "\n" + minimalConfig()},
		{"malformed section", strings.Replace(minimalConfig(), "[Peer]", "[Peer", 1)},
		{"mtu 1420", strings.Replace(minimalConfig(), "[Peer]", "MTU = 1420\n\n[Peer]", 1)},
		{"mtu 1281", strings.Replace(minimalConfig(), "[Peer]", "MTU = 1281\n\n[Peer]", 1)},
		{"mtu non-integer", strings.Replace(minimalConfig(), "[Peer]", "MTU = abc\n\n[Peer]", 1)},
		{"keepalive negative", strings.Replace(minimalConfig(), "Endpoint =", "PersistentKeepalive = -1\nEndpoint =", 1)},
		{"keepalive too big", strings.Replace(minimalConfig(), "Endpoint =", "PersistentKeepalive = 3601\nEndpoint =", 1)},
		{"keepalive non-integer", strings.Replace(minimalConfig(), "Endpoint =", "PersistentKeepalive = often\nEndpoint =", 1)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseWarpConfig(tc.cfg)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			msg := err.Error()
			for _, secret := range []string{testPrivB64, testPrivRawB64, testPrivHex, testPeerB64, testPeerHex, testPSKB64, "SuperSecretValue123"} {
				if strings.Contains(msg, secret) {
					t.Fatalf("error message leaks secret %q: %s", secret, msg)
				}
			}
		})
	}
}

func TestParseWarpConfigLineNumbersAndKnownNames(t *testing.T) {
	cfg := minimalConfig() + "\nUnknownThing = SuperSecretValue123\n"
	_, err := ParseWarpConfig(cfg)
	if err == nil {
		t.Fatal("expected unknown key error")
	}
	wantLine := "line " + strconv.Itoa(strings.Count(cfg[:strings.Index(cfg, "UnknownThing")], "\n")+1)
	if !strings.Contains(err.Error(), "UnknownThing") || !strings.Contains(err.Error(), wantLine) {
		t.Fatalf("unknown key error should name key and %s: %v", wantLine, err)
	}

	cfg2 := minimalConfig() + "\n[BadSectionName]\n"
	_, err = ParseWarpConfig(cfg2)
	wantLine2 := "line " + strconv.Itoa(strings.Count(cfg2[:strings.Index(cfg2, "[BadSectionName]")], "\n")+1)
	if err == nil || !strings.Contains(err.Error(), "BadSectionName") || !strings.Contains(err.Error(), wantLine2) {
		t.Fatalf("unknown section error should name section and %s: %v", wantLine2, err)
	}
}

func TestParseWarpConfigSizeLimit(t *testing.T) {
	padding := strings.Repeat("# pad\n", 3000) // 18000 bytes
	if len(minimalConfig()+padding) <= MaxConfigSize {
		t.Fatal("test padding too small")
	}
	if _, err := ParseWarpConfig(minimalConfig() + padding); err == nil {
		t.Fatal("expected size limit error")
	}
}

func TestParseWarpConfigKeepAliveAndRepeatedKeys(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want int
	}{
		{"0", 0},
		{"3600", 3600},
		{"25", 25},
	} {
		cfg := strings.Replace(minimalConfig(), "Endpoint =", "PersistentKeepalive = "+tc.val+"\nEndpoint =", 1)
		p, err := ParseWarpConfig(cfg)
		if err != nil || p.KeepAlive != tc.want {
			t.Errorf("KeepAlive %s: got %d err=%v", tc.val, p.KeepAlive, err)
		}
	}

	repeated := strings.Replace(minimalConfig(), "Endpoint =", "AllowedIPs = 0.0.0.0/0\nAllowedIPs = ::/0\nEndpoint =", 1)
	repeated = strings.Replace(repeated, "[Interface]", "[Interface]\nDNS = 1.1.1.1\nDNS = 1.0.0.1", 1)
	p, err := ParseWarpConfig(repeated)
	if err != nil {
		t.Fatalf("repeated AllowedIPs/DNS should be accepted: %v", err)
	}
	if !reflect.DeepEqual(p.AllowedIPs, []string{"0.0.0.0/0", "::/0"}) {
		t.Fatalf("AllowedIPs = %v", p.AllowedIPs)
	}
}

func TestValidateWarpProfileDirect(t *testing.T) {
	valid := func() *structs.WarpProfile {
		return &structs.WarpProfile{
			PrivateKey:    testPrivB64,
			PeerPublicKey: testPeerB64,
			Addresses:     []string{"172.16.0.2/32", "2606:4700:110:8::2/128"},
			Endpoint:      "engage.cloudflareclient.com:2408",
			MTU:           1280,
			KeepAlive:     25,
		}
	}

	if err := ValidateWarpProfile(nil); err == nil {
		t.Fatal("nil profile must fail")
	}

	p := valid()
	if err := ValidateWarpProfile(p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.AllowedIPs, []string{"0.0.0.0/0", "::/0"}) {
		t.Fatalf("nil AllowedIPs not normalized: %v", p.AllowedIPs)
	}

	p = valid()
	p.AllowedIPs = []string{}
	if err := ValidateWarpProfile(p); err != nil || len(p.AllowedIPs) != 2 {
		t.Fatalf("empty AllowedIPs not normalized: %v %v", p.AllowedIPs, err)
	}

	p = valid()
	p.Addresses = []string{"172.16.0.2", "2606:4700:110:8::2"}
	if err := ValidateWarpProfile(p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Addresses, []string{"172.16.0.2/32", "2606:4700:110:8::2/128"}) {
		t.Fatalf("bare IPs not normalized: %v", p.Addresses)
	}

	// RawStdEncoding (unpadded base64) accepted.
	p = valid()
	p.PrivateKey = testPrivRawB64
	if err := ValidateWarpProfile(p); err != nil {
		t.Fatalf("unpadded base64 key should be accepted: %v", err)
	}

	// Hex keys accepted directly.
	p = valid()
	p.PrivateKey, p.PeerPublicKey = testPrivHex, testPeerHex
	if err := ValidateWarpProfile(p); err != nil {
		t.Fatalf("hex keys should be accepted: %v", err)
	}

	// KeepAlive 0 valid when called directly.
	p = valid()
	p.KeepAlive = 0
	if err := ValidateWarpProfile(p); err != nil {
		t.Fatalf("KeepAlive 0 must pass: %v", err)
	}

	p = valid()
	p.Reserved = []byte{1, 2}
	if err := ValidateWarpProfile(p); err == nil {
		t.Fatal("2-byte Reserved must fail")
	}
}
