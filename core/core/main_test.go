package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	cmd "whoisthat-core/commands"
	"whoisthat-core/db"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/TCPServer"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func TestAcquireInstanceLock(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	ok, dir, err := acquireInstanceLock()
	if err != nil || !ok {
		t.Fatalf("first lock: ok=%v err=%v", ok, err)
	}
	if want := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "whoisthat"); dir != want {
		t.Fatalf("lock dir = %q, want %q", dir, want)
	}

	ok, dir, err = acquireInstanceLock()
	if err != nil {
		t.Fatalf("second lock returned an I/O error: %v", err)
	}
	if ok {
		t.Fatalf("second lock acquired in %q; expected (false, _, nil)", dir)
	}

	instanceLock.Close()
	instanceLock = nil

	ok, _, err = acquireInstanceLock()
	if err != nil || !ok {
		t.Fatalf("lock after release: ok=%v err=%v", ok, err)
	}
	instanceLock.Close()
	instanceLock = nil
}

func TestHandleArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		code int
		done bool
	}{
		{"no arguments starts the daemon", nil, 0, false},
		{"--version", []string{"--version"}, 0, true},
		{"-v", []string{"-v"}, 0, true},
		{"version", []string{"version"}, 0, true},
		{"--help", []string{"--help"}, 0, true},
		{"-h", []string{"-h"}, 0, true},
		{"unknown argument", []string{"--foo"}, 2, true},
		{"only the first argument counts", []string{"--foo", "--help"}, 2, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, done := handleArgs(tc.args)
			if code != tc.code || done != tc.done {
				t.Fatalf("handleArgs(%q) = (%d, %v), want (%d, %v)", tc.args, code, done, tc.code, tc.done)
			}
		})
	}
}

func TestVersionLineFormat(t *testing.T) {
	// install.sh and release.yml parse this exact shape.
	pattern := regexp.MustCompile(`^whoisthat-core v\d+\.\d+\.\d+ \(protocol \d+\)\n$`)
	if !pattern.MatchString(versionLine()) {
		t.Fatalf("versionLine() = %q does not match %s", versionLine(), pattern)
	}
}

// ConnectIfIdle's connected-skip branch is covered in commands; here the
// connector seam reports that existing session so bootAutoconnect's handling
// of skipped=true can be observed without starting Xray or sleeping 5s.
func TestBootAutoconnectSkipsExistingConnectionBeforeTun(t *testing.T) {
	oldSleep, oldConnect, oldCanTun := bootAutoconnectSleep, bootAutoconnectConnect, bootAutoconnectCanTun
	t.Cleanup(func() {
		bootAutoconnectSleep, bootAutoconnectConnect, bootAutoconnectCanTun = oldSleep, oldConnect, oldCanTun
	})

	sleeps := 0
	bootAutoconnectSleep = func(time.Duration) { sleeps++ }
	connects := 0
	bootAutoconnectConnect = func(_ *cmd.Cmd, data structs.ConnectData, _ *proxy.ProxyManager, _ *tunmode.TunModeManager) (bool, error) {
		connects++
		if data.Profile.Id != 7 || data.Profile.GroupId != 3 {
			t.Fatalf("boot connect target = %+v, want gid=3 pid=7", data.Profile)
		}
		return true, nil
	}
	canTunCalls := 0
	bootAutoconnectCanTun = func() bool {
		canTunCalls++
		return false
	}

	cfg := appconfig.AppConfig{
		AutoconnectEnabled:   true,
		AutoconnectProfileId: 7,
		AutoconnectGroupId:   3,
		AutoconnectMode:      "tun",
	}
	bootAutoconnectWithConfig(cfg, nil, &proxy.ProxyManager{}, nil, &TCPServer.Server{})

	if connects != 1 {
		t.Fatalf("connect calls = %d, want 1 (no retries)", connects)
	}
	if sleeps != 1 {
		t.Fatalf("sleep calls = %d, want 1 (only the startup delay)", sleeps)
	}
	if canTunCalls != 0 {
		t.Fatalf("CanTun calls = %d, want 0 (skipped branch must return before TUN)", canTunCalls)
	}
}

func TestBootAutoconnectTunRetriesLogFinalErrorOnce(t *testing.T) {
	oldSleep, oldConnect, oldCanTun, oldEnable := bootAutoconnectSleep, bootAutoconnectConnect, bootAutoconnectCanTun, bootAutoconnectEnableTun
	t.Cleanup(func() {
		bootAutoconnectSleep, bootAutoconnectConnect, bootAutoconnectCanTun, bootAutoconnectEnableTun = oldSleep, oldConnect, oldCanTun, oldEnable
	})

	oldWriter, oldFlags := log.Writer(), log.Flags()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	logger.SetLevel("debug")
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		logger.SetLevel("")
	})

	sleeps := 0
	bootAutoconnectSleep = func(time.Duration) { sleeps++ }
	bootAutoconnectConnect = func(*cmd.Cmd, structs.ConnectData, *proxy.ProxyManager, *tunmode.TunModeManager) (bool, error) {
		return false, nil
	}
	bootAutoconnectCanTun = func() bool { return true }
	tunErr := errors.New("tun start boom")
	attempts := 0
	bootAutoconnectEnableTun = func(*cmd.Cmd, structs.Profile, *proxy.ProxyManager, *tunmode.TunModeManager) error {
		attempts++
		return tunErr
	}

	database := &db.DB{Path: t.TempDir()}
	database.Initialize()
	group, err := database.AddGroup("boot", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}
	profile, err := database.AddProfile(structs.DBAddProfileData{
		GroupId: group.Id, Name: "p", Protocol: "vless", Address: "example.com",
	})
	if err != nil {
		t.Fatalf("AddProfile: %v", err)
	}
	cfg := appconfig.AppConfig{
		AutoconnectEnabled:   true,
		AutoconnectProfileId: profile.Id,
		AutoconnectGroupId:   group.Id,
		AutoconnectMode:      "tun",
	}
	bootAutoconnectWithConfig(cfg, database, &proxy.ProxyManager{}, &tunmode.TunModeManager{}, &TCPServer.Server{})

	if attempts != 5 {
		t.Fatalf("TUN attempts = %d, want 5", attempts)
	}
	if sleeps != 6 {
		t.Fatalf("sleeps = %d, want 6 (startup delay + 5 TUN retries)", sleeps)
	}
	logs := buf.String()
	if strings.Count(logs, "[WARN] boot-autoconnect: all 5 tun attempts failed") != 1 {
		t.Fatalf("want exactly one final TUN WARN, got %q", logs)
	}
	if !strings.Contains(logs, "tun start boom") {
		t.Fatalf("final WARN missing last error, got %q", logs)
	}
	if strings.Contains(logs, "[WARN] boot-autoconnect: tun attempt") {
		t.Fatalf("per-attempt TUN failures must not log WARN, got %q", logs)
	}
	if strings.Count(logs, "boot-autoconnect: tun attempt") != 5 {
		t.Fatalf("want 5 debug TUN attempt lines, got %q", logs)
	}
}
