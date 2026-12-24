package geo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyGeoIP(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}
	geoPath := filepath.Join(home, ".config", "whoisthat", "geo", "geoip.dat")
	if !validFile(geoPath, 1) {
		t.Skip("geoip.dat not found at ~/.config/whoisthat/geo/geoip.dat")
	}
	if _, err := resolveXrayBin(); err != nil {
		t.Skipf("no verified xray runtime available: %v", err)
	}

	if err := verifyGeoIP(geoPath); err != nil {
		t.Errorf("verifyGeoIP(%q) = %v, want nil", geoPath, err)
	}
}

func TestGeoTagsSidecar(t *testing.T) {
	dir := t.TempDir()
	if _, _, ok := readGeoTags(dir); ok {
		t.Fatal("missing sidecar must not read as ok")
	}
	writeGeoTags(dir, "202601010000", "20260102000000")
	ip, site, ok := readGeoTags(dir)
	if !ok || ip != "202601010000" || site != "20260102000000" {
		t.Fatalf("round trip = %q %q ok=%v", ip, site, ok)
	}
	// A valid file matching the recorded pin is fresh without downloading.
	dest := filepath.Join(dir, "geosite.dat")
	if err := os.WriteFile(dest, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	usable, fresh := ensureOneAsset(dest, "geosite.dat", 1, []string{"http://127.0.0.1:1/none"}, false)
	if !usable || !fresh {
		t.Fatalf("non-stale valid file: usable=%v fresh=%v, want true/true", usable, fresh)
	}
}
