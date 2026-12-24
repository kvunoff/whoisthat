package mainproxy

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	portpool "whoisthat-core/lib/PortPool"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

func captureMainproxyLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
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
	return &buf
}

func TestWarpCandidateLogsDoNotContainKeyMaterial(t *testing.T) {
	buf := captureMainproxyLogs(t)

	stubOfficialWarpDNS(t, "162.159.192.1")
	d := newWarpTestDB(t)
	rec := structs.WarpRecord{Enabled: true, Profile: warpTestProfile(t, officialWarpHost+":2408")}
	if err := d.SaveWarp(rec); err != nil {
		t.Fatal(err)
	}
	fc1, fc2 := newWarpFakeCore(), newWarpFakeCore()
	stubWarpSeams(t, nextCoreFactory([]coreProc{fc1, fc2}))
	probes := 0
	stubWarpProbe(t, func(coreProc, int, time.Time) error {
		probes++
		if probes == 1 {
			return errors.New("candidate blackholed")
		}
		return nil
	})

	p := newWarpPM(t, d, portpool.CreatePortPool(34800, 34820))
	profile := structs.Profile{
		Id: 1, GroupId: 1, Name: "vpn", Protocol: "vless",
		Address: "203.0.113.10", Uri: warpTestVPNURI,
	}
	if err := p.Connect(profile, "", false); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	logs := buf.String()
	if !strings.Contains(logs, "[DEBU] warp: candidate 1/") {
		t.Fatalf("missing DEBUG candidate failure log, got %q", logs)
	}
	if !strings.Contains(logs, "[INFO] warp: handshake probe verified via") {
		t.Fatalf("missing INFO verified endpoint log, got %q", logs)
	}
	for _, secret := range []string{rec.Profile.PrivateKey, rec.Profile.PeerPublicKey} {
		if strings.Contains(logs, secret) {
			t.Fatalf("WARP candidate log leaked key material: %s", logs)
		}
	}
}
