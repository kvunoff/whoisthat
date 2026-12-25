package TCPServer

import (
	"encoding/json"
	"testing"

	cmd "whoisthat-core/commands"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/structs"
)

func TestDispatchCoreSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	appconfig.LoadConfig()
	t.Cleanup(func() {
		_ = appconfig.SetProxyPorts(3090, 3091)
		_ = appconfig.SetMemorySettings(structs.MemorySettings{})
	})

	s := &Server{}
	var replies []string
	handler := cmd.Cmd{
		RequestID: "req-core",
		Broadcast: func([]byte) {},
		Reply:     func(msg string, _ any) { replies = append(replies, msg) },
	}

	body, _ := json.Marshal(map[string]any{"socks_port": 1080, "http_port": 8080})
	if !s.dispatch(handler, structs.TCPMessage{Msg: "set-proxy-ports", Data: body}) {
		t.Fatal("dispatch returned false for valid set-proxy-ports body")
	}
	if len(replies) != 1 || replies[0] != "proxy-ports-updated" {
		t.Fatalf("replies = %v, want [proxy-ports-updated]", replies)
	}
	cfg := appconfig.GetConfig()
	if cfg.SocksPort != 1080 || cfg.HttpPort != 8080 {
		t.Errorf("ports = %d/%d, want 1080/8080", cfg.SocksPort, cfg.HttpPort)
	}

	replies = nil
	body, _ = json.Marshal(map[string]any{"config": map[string]any{"disable_transparent_huge_pages": true}})
	if !s.dispatch(handler, structs.TCPMessage{Msg: "set-memory-settings", Data: body}) {
		t.Fatal("dispatch returned false for valid set-memory-settings body")
	}
	if len(replies) != 1 || replies[0] != "memory-settings-updated" {
		t.Fatalf("replies = %v, want [memory-settings-updated]", replies)
	}
	if !appconfig.GetConfig().DisableTransparentHugePages {
		t.Fatal("disable-transparent-huge-pages was not applied")
	}

	for _, tc := range []struct{ msg, body string }{
		{"set-proxy-ports", `{bad`},
		{"set-proxy-ports", `{"socks_port":"yes"}`},
		{"set-memory-settings", `{bad`},
	} {
		replies = nil
		if s.dispatch(handler, structs.TCPMessage{Msg: tc.msg, Data: json.RawMessage(tc.body)}) {
			t.Fatalf("%s returned true for invalid body %s", tc.msg, tc.body)
		}
		if len(replies) != 0 {
			t.Fatalf("%s invalid body produced replies %v", tc.msg, replies)
		}
	}
}
