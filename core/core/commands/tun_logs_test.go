package cmd

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"whoisthat-core/lib/logger"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func captureCmdLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	logger.SetLevel("warn")
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		logger.SetLevel("")
	})
	return &buf
}

func TestEnableTunManualFailureLogsWarn(t *testing.T) {
	buf := captureCmdLogs(t)
	cmd, pm, _ := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()
	stubProxyStatus(t, structs.ProxyStatus{
		Connection: "connected",
		Profile:    structs.Profile{Id: 1, GroupId: 2},
	})
	oldHasNetAdmin := hasNetAdmin
	hasNetAdmin = func() bool { return false }
	t.Cleanup(func() { hasNetAdmin = oldHasNetAdmin })

	err := cmd.EnableTun(structs.EnableTunData{}, pm, tm)
	if err == nil || !strings.Contains(err.Error(), "TUN unavailable") {
		t.Fatalf("EnableTun error = %v, want TUN unavailable", err)
	}
	if !strings.Contains(buf.String(), "[WARN] tun: failed to enable: TUN unavailable") {
		t.Fatalf("expected manual TUN failure WARN, got %q", buf.String())
	}
}

func TestEnableTunAlreadyEnabledDoesNotLogWarn(t *testing.T) {
	buf := captureCmdLogs(t)
	cmd, pm, _ := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()
	tm.IsEnabled = true
	stubProxyStatus(t, structs.ProxyStatus{
		Connection: "connected",
		Profile:    structs.Profile{Id: 1, GroupId: 2},
	})

	err := cmd.EnableTun(structs.EnableTunData{}, pm, tm)
	if err == nil || !strings.Contains(err.Error(), "already enabled") {
		t.Fatalf("EnableTun error = %v, want already enabled", err)
	}
	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("already-enabled UI hint must not log WARN, got %q", buf.String())
	}
}

func TestEnableTunForProfileFailureDoesNotLogWarn(t *testing.T) {
	buf := captureCmdLogs(t)
	cmd, pm, _ := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()
	profile := structs.Profile{Id: 1, GroupId: 2}
	stubProxyStatus(t, structs.ProxyStatus{
		Connection: "connected",
		Profile:    profile,
	})
	oldHasNetAdmin := hasNetAdmin
	hasNetAdmin = func() bool { return false }
	t.Cleanup(func() { hasNetAdmin = oldHasNetAdmin })

	err := cmd.EnableTunForProfile(profile, pm, tm)
	if err == nil || !strings.Contains(err.Error(), "TUN unavailable") {
		t.Fatalf("EnableTunForProfile error = %v, want TUN unavailable", err)
	}
	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("autoconnect TUN attempt must not log WARN, got %q", buf.String())
	}
}
