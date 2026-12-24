package TCPServer

import "testing"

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
