package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	cmd "whoisthat-core/commands"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/TCPServer"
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
