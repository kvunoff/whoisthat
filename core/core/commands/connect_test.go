package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	mainproxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
)

func stubProxyStatus(t *testing.T, status structs.ProxyStatus) {
	t.Helper()
	old := proxyStatus
	proxyStatus = func(*mainproxy.ProxyManager) structs.ProxyStatus { return status }
	t.Cleanup(func() { proxyStatus = old })
}

func assertNoBroadcast(t *testing.T, ch chan []byte) {
	t.Helper()
	select {
	case raw := <-ch:
		t.Fatalf("unexpected broadcast: %s", raw)
	default:
	}
}

func TestConnectIfIdleConnectedSkipsWithoutOperationResult(t *testing.T) {
	stubProxyStatus(t, structs.ProxyStatus{
		Connection: "connected",
		Profile:    structs.Profile{Id: 1, GroupId: 2},
	})
	cmd, pm, msgChan := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()
	var results []structs.OperationResult
	cmd.OperationReply = func(r structs.OperationResult) {
		results = append(results, r)
	}

	// Missing profile: if ConnectIfIdle attempted connectLocked it would fail
	// and emit a warning plus an operation-result.
	skipped, err := cmd.ConnectIfIdle(structs.ConnectData{
		Profile: structs.ProfileID{Id: 99, GroupId: 100},
	}, pm, tm)
	if !skipped || err != nil {
		t.Fatalf("ConnectIfIdle() = (%v, %v), want (true, nil)", skipped, err)
	}
	if len(results) != 0 {
		t.Fatalf("connected skip emitted operation-result: %+v", results)
	}
	assertNoBroadcast(t, msgChan)
}

func TestConnectIfIdleDisconnectedRunsConnect(t *testing.T) {
	buf := captureCmdLogs(t)
	cmd, pm, msgChan := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()
	var results []structs.OperationResult
	cmd.OperationReply = func(r structs.OperationResult) {
		results = append(results, r)
	}

	skipped, err := cmd.ConnectIfIdle(structs.ConnectData{
		Profile: structs.ProfileID{Id: 99, GroupId: 100},
	}, pm, tm)
	if skipped || err == nil {
		t.Fatalf("ConnectIfIdle() = (%v, %v), want (false, non-nil error)", skipped, err)
	}
	if len(results) != 1 {
		t.Fatalf("operation results = %d, want 1", len(results))
	}
	result := results[0]
	if result.Operation != "connect" || result.OK || result.Error == nil || result.Error.Key != "connect-failed" {
		t.Fatalf("operation result = %+v", result)
	}
	if result.ConnectionStatus.Connection != "disconnected" {
		t.Errorf("operation result connection = %q, want disconnected", result.ConnectionStatus.Connection)
	}

	raw := waitForMessage(t, msgChan, "warn", time.Second)
	var warning struct {
		Data structs.Warning `json:"data"`
	}
	if err := json.Unmarshal(raw, &warning); err != nil {
		t.Fatalf("unmarshal warn: %v", err)
	}
	if warning.Data.Key != "connect-failed" {
		t.Fatalf("warning key = %q, want connect-failed", warning.Data.Key)
	}
	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("ConnectIfIdle is the quiet boot path and must not log WARN, got %q", buf.String())
	}
}

func TestConnectManualFailureLogsWarn(t *testing.T) {
	buf := captureCmdLogs(t)
	cmd, pm, _ := newTestCmd(t)
	tm := &tunmode.TunModeManager{}
	tm.Init()

	err := cmd.Connect(structs.ConnectData{
		Profile: structs.ProfileID{Id: 99, GroupId: 100},
	}, pm, tm)
	if err == nil {
		t.Fatal("Connect with a missing profile should fail")
	}
	if !strings.Contains(buf.String(), "[WARN] connect: failed to get profile:") {
		t.Fatalf("manual Connect failure must log WARN, got %q", buf.String())
	}
}
