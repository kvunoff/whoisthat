package tunmode

import (
	"strings"
	"testing"
)

func TestBuildResolvectlScript(t *testing.T) {
	script := buildResolvectlScript("whoisthattun", "198.18.0.53", true)
	if script == "" {
		t.Fatal("empty script for valid inputs")
	}
	for _, want := range []string{
		`resolvectl dnsovertls "whoisthattun" no`,
		`resolvectl dns "whoisthattun" "198.18.0.53"`,
		`resolvectl domain "whoisthattun" "~."`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	// DoT must be disabled before resolved is pointed at the plain-DNS sink.
	order := []string{"resolvectl dnsovertls", `resolvectl dns "`, "resolvectl domain"}
	prev := -1
	for _, cmd := range order {
		idx := strings.Index(script, cmd)
		if idx < 0 {
			t.Fatalf("script missing %q:\n%s", cmd, script)
		}
		if idx <= prev {
			t.Errorf("script commands out of order (%s at %d after %d):\n%s", cmd, idx, prev, script)
		}
		prev = idx
	}
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasSuffix(line, "2>/dev/null || true") {
			t.Errorf("script line is not failure-tolerant: %q", line)
		}
	}
}

func TestBuildResolvectlScriptLegacyKeepsDoT(t *testing.T) {
	script := buildResolvectlScript("whoisthattun", "1.1.1.1", false)
	if script == "" {
		t.Fatal("empty script for valid inputs")
	}
	if strings.Contains(script, "dnsovertls") {
		t.Errorf("legacy script must not change DNS-over-TLS:\n%s", script)
	}
	for _, want := range []string{
		`resolvectl dns "whoisthattun" "1.1.1.1"`,
		`resolvectl domain "whoisthattun" "~."`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
}

func TestBuildResolvectlScriptRejectsInvalid(t *testing.T) {
	for _, tc := range []struct{ tun, dns string }{
		{"", "198.18.0.53"},
		{"whoisthattun", ""},
		{"tun; rm -rf /", "198.18.0.53"},
		{"tun\nname", "198.18.0.53"},
		{"$(evil)", "198.18.0.53"},
		{"whoisthattun", "198.18.0.53; evil"},
		{"whoisthattun", "not-an-ip"},
	} {
		if script := buildResolvectlScript(tc.tun, tc.dns, true); script != "" {
			t.Errorf("buildResolvectlScript(%q, %q) = %q, want empty", tc.tun, tc.dns, script)
		}
	}
}
