package cmd

import (
	"testing"

	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/structs"
)

func TestSetProxyPortsRepliesAndValidates(t *testing.T) {
	var replies []string
	cmd := &Cmd{Reply: func(msg string, _ any) { replies = append(replies, msg) }}

	cmd.SetProxyPorts(structs.SetProxyPortsData{SocksPort: 1080, HttpPort: 8080}, nil, nil)
	if len(replies) != 1 || replies[0] != "proxy-ports-updated" {
		t.Fatalf("replies = %v, want proxy-ports-updated", replies)
	}
	cfg := appconfig.GetConfig()
	if cfg.SocksPort != 1080 || cfg.HttpPort != 8080 {
		t.Errorf("ports = %d/%d, want 1080/8080", cfg.SocksPort, cfg.HttpPort)
	}

	replies = nil
	cmd.SetProxyPorts(structs.SetProxyPortsData{SocksPort: 1080, HttpPort: 1080}, nil, nil)
	if len(replies) != 1 || replies[0] != "warn" {
		t.Fatalf("invalid ports replies = %v, want warn", replies)
	}
	cfg = appconfig.GetConfig()
	if cfg.SocksPort != 1080 || cfg.HttpPort != 8080 {
		t.Errorf("invalid call mutated ports: %d/%d", cfg.SocksPort, cfg.HttpPort)
	}

	// Leave the in-memory config at defaults; tests do not persist (loaded=false
	// in appconfig test mode only, so restore explicitly).
	_ = appconfig.SetProxyPorts(3090, 3091)
}

func TestSetMemorySettingsReplies(t *testing.T) {
	var replies []string
	cmd := &Cmd{Reply: func(msg string, _ any) { replies = append(replies, msg) }}

	cmd.SetMemorySettings(structs.SetMemorySettingsData{Config: structs.MemorySettings{DisableTransparentHugePages: true}}, nil, nil)
	if len(replies) != 1 || replies[0] != "memory-settings-updated" {
		t.Fatalf("replies = %v, want memory-settings-updated", replies)
	}
	if !appconfig.GetConfig().DisableTransparentHugePages {
		t.Fatal("DisableTransparentHugePages was not updated")
	}
	cmd.SetMemorySettings(structs.SetMemorySettingsData{Config: structs.MemorySettings{DisableTransparentHugePages: false}}, nil, nil)
	if appconfig.GetConfig().DisableTransparentHugePages {
		t.Fatal("DisableTransparentHugePages was not reset")
	}
}
