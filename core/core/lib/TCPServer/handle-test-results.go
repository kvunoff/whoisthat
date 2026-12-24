package TCPServer

import (
	"fmt"
	"sync"
	"time"
	"whoisthat-core/lib"
	"whoisthat-core/lib/logger"
	"whoisthat-core/structs"
)

// warnThrottleWindow is the minimum interval between two test-failed warn
// broadcasts that share the same FailReason text. Without this, a batch of 50
// hysteria2 profiles with no hysteria binary installed would flood the TUI
// status bar with 50 identical warnings in under a second — the user sees a
// stroboscopic flicker instead of a single actionable message. Distinct reason
// texts still pass through immediately (e.g. one "binary not found" plus one
// "listener did not bind" inside the same 5s window).
const warnThrottleWindow = 5 * time.Second

type warnThrottle struct {
	mu     sync.Mutex
	lastAt map[string]time.Time
}

var testFailThrottle = &warnThrottle{lastAt: map[string]time.Time{}}

// allow returns true if `reason` was last emitted more than warnThrottleWindow
// ago (or never). On true it also records the current time. Threadsafe.
func (t *warnThrottle) allow(reason string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if last, ok := t.lastAt[reason]; ok && now.Sub(last) < warnThrottleWindow {
		return false
	}
	t.lastAt[reason] = now
	return true
}

// testBatchCounts tracks passed/failed results for an active group test batch.
// handleTestResults is the only caller, so no mutex is needed.
type testBatchCounts struct {
	passed map[int]int
	failed map[int]int
}

func newTestBatchCounts() *testBatchCounts {
	return &testBatchCounts{passed: map[int]int{}, failed: map[int]int{}}
}

// record adds one result and returns the totals when the batch is complete.
// tested == 1 starts a new batch for the group, discarding counters left by a
// cancelled or interrupted earlier batch.
func (c *testBatchCounts) record(groupID int, success bool, tested, total int) (passed, failed int, complete bool) {
	if tested <= 1 {
		delete(c.passed, groupID)
		delete(c.failed, groupID)
	}
	if success {
		c.passed[groupID]++
	} else {
		c.failed[groupID]++
	}
	passed, failed = c.passed[groupID], c.failed[groupID]
	if tested >= total {
		delete(c.passed, groupID)
		delete(c.failed, groupID)
		return passed, failed, true
	}
	return passed, failed, false
}

func (s *Server) handleTestResults() {
	batches := newTestBatchCounts()
	for result := range s.proxy_manager.TestResultChannel {
		err := s.DB.UpdateProfile(result.Profile)
		if err != nil {
			continue
		}

		// Progress tracking also tells us whether this result belongs to an
		// active batch (group test/auto-test) or is a one-off profile test.
		// Batch results are summarized once at completion; standalone results
		// keep their INFO line so a single failed test is not lost at warn.
		n, total, inBatch := s.proxy_manager.IncrementTestProgress(result.Profile.GroupId)
		logf := logger.Infof
		if inBatch {
			logf = logger.Debugf
		}
		if result.Success {
			logf("test %s: %dms (±%dms jitter, %d%% loss) (%s://%s)",
				result.Profile.Name, result.Profile.TestResult,
				result.Profile.JitterMs, result.Profile.LossPct,
				result.Profile.Protocol, result.Profile.Address)
		} else {
			reason := ""
			if result.FailReason != "" {
				reason = ": " + result.FailReason
			}
			logf("test %s: failed after %d sample(s), %d%% loss (%s://%s)%s",
				result.Profile.Name, result.SampleCount, result.Profile.LossPct,
				result.Profile.Protocol, result.Profile.Address, reason)
		}
		profile_updated := structs.ProfileUpdated{
			Profile: result.Profile,
		}
		s.Broadcast(lib.CreateJsonNotification("profile-updated", profile_updated))

		// Surface a test-failure diagnostic to the TUI as a warn broadcast
		// when the core knows why it failed. Throttle by reason text so a
		// 50-profile batch that fails for the same reason (e.g. missing
		// hysteria binary) emits at most one warn every 5s — not a wall of
		// 50 status-bar flashes.
		if !result.Success && result.FailReason != "" {
			content := fmt.Sprintf("%s: %s", result.Profile.Name, result.FailReason)
			if testFailThrottle.allow(result.FailReason) {
				s.Broadcast(lib.CreateJsonNotification("warn", structs.Warning{
					Key:     "test-failed",
					Content: content,
				}))
			} else {
				logger.Debugf("test %s: suppressing duplicate test-failed warn (reason: %s)",
					result.Profile.Name, result.FailReason)
			}
		}

		if inBatch {
			s.Broadcast(lib.CreateJsonNotification("test-progress", structs.TestProgress{
				GroupId: result.Profile.GroupId,
				Tested:  n,
				Total:   total,
			}))
			passed, failed, complete := batches.record(result.Profile.GroupId, result.Success, n, total)
			if complete && total > 0 {
				logger.Infof("test group %d: %d/%d passed, %d failed",
					result.Profile.GroupId, passed, total, failed)
			}
		}
	}
}
