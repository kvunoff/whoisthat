package tunmode

import (
	"fmt"
	"net"
)

// ---------------------------------------------------------------------------
// systemd-resolved (resolvectl)
// ---------------------------------------------------------------------------

// buildResolvectlScript points systemd-resolved at the DNS sink for the TUN
// link. For the Happ sink (disableDoT) it also disables DNS-over-TLS for the
// link only: the sink serves plain port 53, so a global DNSOverTLS=yes would
// otherwise make resolved attempt TLS to the sink and resolution would time
// out. Legacy profiles keep their per-link DNS-over-TLS setting because their
// sink is the configured resolver, not the Happ sink. The global setting is
// left untouched; revert clears the per-link values on hijack reapply, and
// removing the link on stop drops them.
// Returns "" for an invalid interface name or DNS address — both values end
// up in a root shell script, so they are re-validated here like in the
// kill-switch builders. Pure function so tests can assert the script.
func buildResolvectlScript(tunName string, dnsIp string, disableDoT bool) string {
	if !validTunNameRe.MatchString(tunName) {
		return ""
	}
	ip := net.ParseIP(dnsIp)
	if ip == nil {
		return ""
	}
	dot := ""
	if disableDoT {
		dot = fmt.Sprintf("resolvectl dnsovertls %q no 2>/dev/null || true\n", tunName)
	}
	return fmt.Sprintf(`
%[3]sresolvectl dns %[1]q %[2]q 2>/dev/null || true
resolvectl domain %[1]q "~." 2>/dev/null || true
`, tunName, ip.String(), dot)
}

func setupResolvectlDns(tunName string, dnsIp string, disableDoT bool) error {
	if tunName == "" || dnsIp == "" {
		return nil
	}
	script := buildResolvectlScript(tunName, dnsIp, disableDoT)
	if script == "" {
		return nil
	}
	_, err := runScriptWithSh(script)
	return err
}

func revertResolvectlDns(tunName string) error {
	if !validTunNameRe.MatchString(tunName) {
		return nil
	}
	script := fmt.Sprintf(`
resolvectl revert %q 2>/dev/null || true
`, tunName)
	_, err := runScriptWithSh(script)
	return err
}
