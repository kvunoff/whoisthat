package cmd

import (
	"errors"
	"strings"
	"unicode"

	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/lib/warp"
	"whoisthat-core/structs"
)

var errWarpNotConfigured = errors.New("warp profile is not configured")

func (cmd *Cmd) SetWarp(data structs.SetWarpData, proxy_manager *mainproxy.ProxyManager, tun_manager *tunmode.TunModeManager) {
	fail := func(msg string) {
		msg = safeWarpMessage(msg)
		logger.Warnf("set-warp failed: %s", msg)
		if !cmd.replyWarn("set-warp-failed", msg) && cmd.Broadcast != nil {
			cmd.warn("set-warp-failed", msg)
		}
	}
	// broadcastState runs before a failure reply so the request-scoped terminal
	// frame is the last frame carrying this request id.
	broadcastState := func() {
		if proxy_manager != nil && tun_manager != nil {
			cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
		}
	}
	succeed := func(action string) {
		state := structs.WarpState{}
		if proxy_manager != nil {
			state = proxy_manager.GetWarpState()
		}
		// Log only scalar state metadata; never the profile or wireguard_config.
		logf := logger.Debugf
		if action == "import" || action == "clear" {
			logf = logger.Infof
		}
		logf("warp: %s (enabled=%v, configured=%v, active=%v, pending=%v)",
			action, state.Enabled, state.Configured, state.Active, state.Pending)
		if !cmd.reply("warp-updated", structs.WarpUpdated{State: state}) {
			logger.Warn("set-warp: no request-scoped reply channel for warp-updated")
		}
		if proxy_manager != nil && tun_manager != nil {
			cmd.GetApplicationState(structs.GetApplicationStateData{}, proxy_manager, tun_manager)
		}
	}

	if cmd.DB == nil {
		fail("warp database is unavailable")
		return
	}
	if data.Clear && (data.Enabled != nil || data.WireGuardConfig != "") {
		fail("clear cannot be combined with enabled or wireguard_config")
		return
	}

	var parsedProf structs.WarpProfile
	hasNewProfile := data.WireGuardConfig != ""
	if hasNewProfile {
		prof, err := warp.ParseWarpConfig(data.WireGuardConfig)
		if err != nil {
			fail(err.Error())
			return
		}
		parsedProf = prof
	}

	if data.Clear {
		// Delete directly without LoadWarp so a corrupted or undecryptable
		// warp.json can always be reset (even while the DB is read-only).
		if err := cmd.DB.DeleteWarp(); err != nil {
			broadcastState()
			fail(err.Error())
			return
		}
		succeed("clear")
		return
	}

	err := cmd.DB.UpdateWarp(func(rec *structs.WarpRecord) (bool, error) {
		hasProfile := rec.Profile.PrivateKey != ""
		if hasNewProfile {
			rec.Profile = parsedProf
			hasProfile = true
		}
		if data.Enabled != nil {
			rec.Enabled = *data.Enabled
		}
		if !hasProfile {
			if data.Enabled != nil && *data.Enabled {
				return false, errWarpNotConfigured
			}
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		if !errors.Is(err, errWarpNotConfigured) {
			broadcastState()
		}
		fail(err.Error())
		return
	}

	action := "update"
	switch {
	case hasNewProfile:
		action = "import"
	case data.Enabled != nil:
		action = "toggle"
	}
	succeed(action)
}

func safeWarpMessage(msg string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, msg)
	return strings.TrimSpace(s)
}
