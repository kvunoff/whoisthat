package mainproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/geo"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/xrayjson"
	"whoisthat-core/lib/xraymgr"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

const (
	// xrayPreflightTimeout bounds `xray run -test`. Geo/DNS-heavy configs need
	// more than the previous 2s, but a hung validation must not block connect.
	xrayPreflightTimeout = 5 * time.Second
	// xrayPreflightMaxOutput caps the error text surfaced in the TUI.
	xrayPreflightMaxOutput = 600
)

// buildPreflightConfig renders the config that `xray run -test` should inspect.
//
// The TUN inbound is deliberately omitted: the test validates routing/DNS
// syntax without opening /dev/net/tun or contending with a live core. Every
// other injection (stats, routing) mirrors what the real config will contain.
var buildPreflightConfig = func(
	profile structs.Profile,
	socksPort, httpPort, apiPort int,
	selection structs.RoutingSelection,
	withRouting bool,
	tunActive bool,
	rawConfig json.RawMessage,
	warpProf *structs.WarpProfile,
	probePort int,
) ([]byte, error) {
	var cfg []byte
	var err error

	if len(rawConfig) > 0 {
		prepared, prepErr := xrayjson.Prepare(rawConfig, xrayjson.Options{
			SocksPort:          socksPort,
			HttpPort:           httpPort,
			TunMTU:             appconfig.GetConfig().TunMTU,
			APIPort:            apiPort,
			DNSServers:         appconfig.GetConfig().DnsServers,
			BootstrapHosts:     selection.BootstrapHosts,
			UserRules:          selection.Config.Rules,
			UserDomainStrategy: selection.Config.DomainStrategy,
			AntiDPI:            appconfig.GetConfig().AntiDPI,
			GlobalGeoExt:       geo.EnsureGlobalCopies(selection.GeoDir),
		})
		if prepErr != nil {
			return nil, fmt.Errorf("failed to prepare provider config: %w", prepErr)
		}
		cfg, err = injectStatsConfig(prepared.Config, apiPort)
		if err != nil {
			return nil, fmt.Errorf("failed to inject stats config: %w", err)
		}
		if warpProf != nil {
			carrierTag := ""
			if len(prepared.ProxyTags) == 1 {
				carrierTag = prepared.ProxyTags[0]
			}
			cfg, err = xrayjson.ApplyWarp(cfg, *warpProf, carrierTag)
			if err != nil {
				return nil, fmt.Errorf("warp preflight config: %w", err)
			}
			cfg, err = xrayjson.ApplyWarpProbe(cfg, probePort)
			if err != nil {
				return nil, fmt.Errorf("warp preflight probe config: %w", err)
			}
		}
		return cfg, nil
	}

	// Preflight deliberately omits the TUN inbound, so no MTU is needed here.
	cfg, err = lib.ParseUriWithTun(profile.Uri, socksPort, httpPort, "", 0)
	if err != nil {
		return nil, fmt.Errorf("failed to parse profile uri: %w", err)
	}

	cfg, err = injectStatsConfig(cfg, apiPort)
	if err != nil {
		return nil, fmt.Errorf("failed to inject stats config: %w", err)
	}

	if withRouting {
		cfg, err = injectRoutingConfig(cfg, selection, tunActive)
		if err != nil {
			return nil, fmt.Errorf("failed to inject routing config: %w", err)
		}
	}
	if warpProf != nil {
		cfg, err = xrayjson.ApplyWarp(cfg, *warpProf, "proxy")
		if err != nil {
			return nil, fmt.Errorf("warp preflight config: %w", err)
		}
		cfg, err = xrayjson.ApplyWarpProbe(cfg, probePort)
		if err != nil {
			return nil, fmt.Errorf("warp preflight probe config: %w", err)
		}
	}

	return cfg, nil
}

// xrayTestBinary resolves the verified managed xray binary used for
// validation. Returns "" when no binary is available yet (e.g. the managed
// runtime is still downloading); PATH/relative system binaries are never used.
func xrayTestBinary() string {
	if bin, err := xraymgr.GetManager().GetXrayBin(); err == nil && bin != "" {
		return bin
	}
	if bin, err := xraymgr.VerifiedManagedBinaryPath(); err == nil {
		return bin
	}
	return ""
}

// validateXrayConfig runs `xray run -test` against cfg and returns a compact,
// user-facing error when the config is rejected. Missing binary is not an
// error: validation is best-effort and must not block a connect on systems
// that have not downloaded the runtime yet.
var validateXrayConfig = func(cfg []byte, assetDir string) error {
	bin := xrayTestBinary()
	if bin == "" {
		logger.Warn("preflight: xray binary not available, skipping config validation")
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), xrayPreflightTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "run", "-test")
	// Config validation never opens TUN; run without ambient network caps.
	ad := strings.TrimSpace(assetDir)
	if ad == "" {
		ad = geo.AssetDir()
	}
	if ad != "" {
		cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+ad)
	}
	cmd.Stdin = bytes.NewReader(cfg)

	out, err := utils.CombinedOutputWithoutAmbientCaps(cmd)
	if err == nil {
		return nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("xray config test timed out after %s", xrayPreflightTimeout)
	}
	return fmt.Errorf("xray config test failed: %s", summarizeXrayTestOutput(out))
}

// summarizeXrayTestOutput keeps the actionable tail of xray's stderr and
// collapses it into a single line suitable for the TUI footer.
func summarizeXrayTestOutput(out []byte) string {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "(no output)"
	}

	lines := strings.Split(s, "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	s = strings.Join(lines, " | ")

	if len(s) > xrayPreflightMaxOutput {
		s = "…" + s[len(s)-xrayPreflightMaxOutput:]
	}
	return s
}
