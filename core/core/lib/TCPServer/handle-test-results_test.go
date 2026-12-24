package TCPServer

import (
	"fmt"
	"strings"
	"testing"

	"whoisthat-core/db"
	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/proxy/mainproxy"
	"whoisthat-core/structs"
)

func TestTestBatchCounts(t *testing.T) {
	counts := newTestBatchCounts()

	passed, failed, complete := counts.record(7, true, 1, 2)
	if complete || passed != 1 || failed != 0 {
		t.Fatalf("first result = passed:%d failed:%d complete:%v, want 1/0/false", passed, failed, complete)
	}
	passed, failed, complete = counts.record(7, false, 2, 2)
	if !complete || passed != 1 || failed != 1 {
		t.Fatalf("second result = passed:%d failed:%d complete:%v, want 1/1/true", passed, failed, complete)
	}

	// A new batch for the same group starts from zero.
	passed, failed, complete = counts.record(7, true, 1, 1)
	if !complete || passed != 1 || failed != 0 {
		t.Fatalf("new batch = passed:%d failed:%d complete:%v, want 1/0/true", passed, failed, complete)
	}

	// An interrupted batch leaves stale counters; the first result of the next
	// batch (tested == 1) must discard them.
	counts.record(9, true, 1, 3)
	passed, failed, complete = counts.record(9, false, 1, 2)
	if complete || passed != 0 || failed != 1 {
		t.Fatalf("restarted batch = passed:%d failed:%d complete:%v, want 0/1/false", passed, failed, complete)
	}

	// Concurrent groups keep separate counters.
	counts.record(1, true, 1, 2)
	passed, failed, complete = counts.record(2, false, 1, 1)
	if !complete || passed != 0 || failed != 1 {
		t.Fatalf("group 2 = passed:%d failed:%d complete:%v, want 0/1/true", passed, failed, complete)
	}
	passed, failed, complete = counts.record(1, true, 2, 2)
	if !complete || passed != 2 || failed != 0 {
		t.Fatalf("group 1 = passed:%d failed:%d complete:%v, want 2/0/true", passed, failed, complete)
	}
}

func TestHandleTestResultsLogsBatchSummaryAndSingle(t *testing.T) {
	buf := captureLogs(t)
	logger.SetLevel("debug")

	database := &db.DB{Path: t.TempDir()}
	database.Initialize()
	group, err := database.AddGroup("logtest", "")
	if err != nil {
		t.Fatalf("AddGroup: %v", err)
	}
	add := func(name string) structs.Profile {
		t.Helper()
		p, err := database.AddProfile(structs.DBAddProfileData{
			GroupId: group.Id, Name: name, Protocol: "vless", Address: "example.com",
		})
		if err != nil {
			t.Fatalf("AddProfile(%s): %v", name, err)
		}
		return p
	}
	batchOK := add("batch-ok")
	batchFail := add("batch-fail")
	single := add("single")

	pm := &mainproxy.ProxyManager{DB: database}
	pm.Init()
	s := &Server{DB: database, proxy_manager: pm, clients: make(map[string]*clientConn)}
	done := make(chan struct{})
	go func() {
		s.handleTestResults()
		close(done)
	}()

	pm.SeedTestProgress(group.Id, 2)
	batchOK.TestResult = 12
	pm.TestResultChannel <- mainproxy.TestResult{Success: true, Profile: batchOK}
	batchFail.TestResult = -1
	batchFail.LossPct = 100
	pm.TestResultChannel <- mainproxy.TestResult{
		Success: false, Profile: batchFail, SampleCount: 3, FailReason: "timeout",
	}
	single.TestResult = 5
	pm.TestResultChannel <- mainproxy.TestResult{Success: true, Profile: single}
	close(pm.TestResultChannel)
	<-done

	logs := buf.String()
	summary := fmt.Sprintf("[INFO] test group %d: 1/2 passed, 1 failed", group.Id)
	for _, want := range []string{
		"[DEBU] test batch-ok:",
		"[DEBU] test batch-fail: failed",
		summary,
		"[INFO] test single:",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("missing %q in logs: %s", want, logs)
		}
	}
	if strings.Contains(logs, "[INFO] test batch-ok:") || strings.Contains(logs, "[INFO] test batch-fail:") {
		t.Fatalf("batch details must stay at DEBUG, got: %s", logs)
	}
}
