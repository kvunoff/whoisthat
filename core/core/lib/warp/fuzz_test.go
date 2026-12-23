package warp

import (
	"os"
	"strings"
	"testing"
	"whoisthat-core/structs"
)

func FuzzParseWarpConfig(f *testing.F) {
	fixture, err := os.ReadFile("testdata/wgcf-warp.conf")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(string(fixture))
	f.Add(minimalConfig())
	f.Add("")
	f.Add("[Interface]\nPrivateKey = bad\n[Peer]\n")
	f.Add(strings.Repeat("a", 100))

	secrets := []string{testPrivB64, testPrivRawB64, testPrivHex, testPeerB64, testPeerHex, testPSKB64}

	f.Fuzz(func(t *testing.T, input string) {
		p, err := ParseWarpConfig(input)
		if err != nil {
			msg := err.Error()
			for _, secret := range secrets {
				if strings.Contains(msg, secret) {
					t.Fatalf("error leaks seed key %q: %s", secret, msg)
				}
			}
			return
		}
		if p.MTU != 1280 {
			t.Fatalf("parsed MTU = %d, want 1280", p.MTU)
		}
		var copy structs.WarpProfile = p
		if err := ValidateWarpProfile(&copy); err != nil {
			t.Fatalf("ParseWarpConfig succeeded but ValidateWarpProfile failed: %v", err)
		}
	})
}
