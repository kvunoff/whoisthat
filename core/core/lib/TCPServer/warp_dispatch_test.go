package TCPServer

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	cmd "whoisthat-core/commands"
	"whoisthat-core/db"
	"whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func TestDispatchSetWarp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WHOISTHAT_TEST_MODE", "1")

	d := &db.DB{Path: t.TempDir()}
	d.Initialize()
	pm := &mainproxy.ProxyManager{DB: d}
	tm := &tunmode.TunModeManager{}
	s := &Server{DB: d, proxy_manager: pm, tun_manager: tm}

	var replies []string
	broadcasts := 0
	handler := cmd.Cmd{
		DB:        d,
		RequestID: "req-warp",
		Broadcast: func([]byte) { broadcasts++ },
		Reply:     func(msg string, obj any) { replies = append(replies, msg) },
	}

	ini := "[Interface]\nPrivateKey = " + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) +
		"\nAddress = 172.16.0.2/32, 2606:4700:110:8000::2/128\nMTU = 1280\n[Peer]\nPublicKey = " +
		base64.StdEncoding.EncodeToString([]byte("abcdef0123456789abcdef0123456789")) +
		"\nEndpoint = 162.159.192.1:2408\nAllowedIPs = 0.0.0.0/0, ::/0\n"
	body, _ := json.Marshal(map[string]any{"wireguard_config": ini, "enabled": true})

	if !s.dispatch(handler, structs.TCPMessage{Msg: "set-warp", Data: body}) {
		t.Fatal("dispatch returned false for valid set-warp body")
	}
	if len(replies) != 1 || replies[0] != "warp-updated" {
		t.Fatalf("replies = %v, want [warp-updated]", replies)
	}
	if broadcasts == 0 {
		t.Fatal("set-warp dispatch produced no application-state broadcast")
	}

	for _, bad := range []string{`{bad`, `{"enabled":"yes"}`} {
		replies = nil
		if s.dispatch(handler, structs.TCPMessage{Msg: "set-warp", Data: json.RawMessage(bad)}) {
			t.Fatalf("dispatch returned true for invalid body %s", bad)
		}
		if len(replies) != 0 {
			t.Fatalf("invalid body produced replies %v", replies)
		}
	}

}
