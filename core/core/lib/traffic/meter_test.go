package traffic

import (
	"context"
	"errors"
	"testing"
	"time"

	"whoisthat-core/structs"
)

type fakeSource struct {
	c     Counters
	err   error
	calls int
}

func (f *fakeSource) Read(context.Context) (Counters, error) {
	f.calls++
	return f.c, f.err
}

func testMeter(src Source) (*Meter, chan structs.TrafficSample) {
	out := make(chan structs.TrafficSample, 8)
	return New(src, "1-1000", out, nil), out
}

func counters(up, down int64) Counters {
	return Counters{ProxyUp: up, ProxyDown: down, XrayOK: true, FirewallOK: true}
}

func TestStep(t *testing.T) {
	if d, rollback := step(150, 100); d != 50 || rollback {
		t.Fatalf("step(150,100) = (%d,%v), want (50,false)", d, rollback)
	}
	if d, rollback := step(50, 100); d != 0 || !rollback {
		t.Fatalf("step(50,100) = (%d,%v), want (0,true)", d, rollback)
	}
}

func TestMeterRatesAndTotals(t *testing.T) {
	src := &fakeSource{c: counters(0, 0)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)

	m.emitAt(base, true)
	<-out // first sample: baseline, all rates zero

	src.c = counters(1000, 2000)
	m.emitAt(base.Add(time.Second), true)
	s := <-out
	if s.ProxyUp != 1000 || s.ProxyDown != 2000 {
		t.Fatalf("cumulative = %+v, want 1000/2000", s)
	}
	if s.ProxyRateUp != 1000 || s.ProxyRateDown != 2000 || s.IntervalMs != 1000 {
		t.Fatalf("1s rates = %d/%d over %dms, want 1000/2000 over 1000ms",
			s.ProxyRateUp, s.ProxyRateDown, s.IntervalMs)
	}

	// 4000/6000 bytes over 2 seconds must be reported as 2000/3000 B/s.
	src.c = counters(5000, 8000)
	m.emitAt(base.Add(3*time.Second), true)
	s = <-out
	if s.ProxyUp != 5000 || s.ProxyDown != 8000 {
		t.Fatalf("cumulative = %+v, want 5000/8000", s)
	}
	if s.ProxyRateUp != 2000 || s.ProxyRateDown != 3000 || s.IntervalMs != 2000 {
		t.Fatalf("2s rates = %d/%d over %dms, want 2000/3000 over 2000ms",
			s.ProxyRateUp, s.ProxyRateDown, s.IntervalMs)
	}
}

func TestMeterRollbackResyncs(t *testing.T) {
	src := &fakeSource{c: counters(0, 0)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)
	m.emitAt(base, true)
	<-out
	src.c = counters(5000, 5000)
	m.emitAt(base.Add(time.Second), true)
	<-out

	// Xray restarted: cumulative counters reset to a small value.
	src.c = counters(100, 100)
	m.emitAt(base.Add(2*time.Second), true)
	s := <-out
	if s.Source != "resync" || s.ProxyRateUp != 0 || s.ProxyUp != 5000 {
		t.Fatalf("rollback sample = %+v, want resync with zero rate and preserved total", s)
	}

	// Next sample continues from the new baseline.
	src.c = counters(600, 600)
	m.emitAt(base.Add(3*time.Second), true)
	s = <-out
	if s.ProxyUp != 5500 || s.ProxyRateUp != 500 {
		t.Fatalf("post-resync = %+v, want cumulative 5500 and rate 500", s)
	}
}

func TestMeterErrorKeepsTotals(t *testing.T) {
	src := &fakeSource{c: counters(1000, 1000)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)
	m.emitAt(base, true)
	<-out
	m.emitAt(base.Add(time.Second), true)
	<-out

	src.err = errors.New("grpc down")
	m.emitAt(base.Add(2*time.Second), true)
	s := <-out
	if s.Source != "unavailable" || s.ProxyUp != 1000 || s.ProxyRateUp != 0 {
		t.Fatalf("error sample = %+v, want unavailable with preserved total", s)
	}
}

func bypassSnapshot(up, down int64, firewallOK bool) Counters {
	return Counters{
		BypassUp: up, BypassDown: down,
		XrayOK: true, FirewallOK: firewallOK,
	}
}

func TestMeterBypassSurvivesPartialRead(t *testing.T) {
	src := &fakeSource{c: bypassSnapshot(100, 40, true)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)

	m.emitAt(base, true)
	s := <-out
	if s.BypassUp != 100 || s.BypassDown != 40 || s.BypassRateUp != 0 {
		t.Fatalf("first bypass sample = %+v, want 100/40 with zero rate", s)
	}

	// A failed firewall read must not replace the baseline with zeros.
	src.c = bypassSnapshot(0, 0, false)
	m.emitAt(base.Add(time.Second), true)
	s = <-out
	if s.Source != "partial" || s.BypassUp != 100 || s.BypassDown != 40 {
		t.Fatalf("partial sample = %+v, want partial with preserved totals", s)
	}
	if s.BypassRateUp != 0 || s.BypassRateDown != 0 {
		t.Fatalf("partial rates = %d/%d, want 0/0", s.BypassRateUp, s.BypassRateDown)
	}

	// Delta is measured from the last successful read, not from the failed tick.
	src.c = bypassSnapshot(160, 90, true)
	m.emitAt(base.Add(2*time.Second), true)
	s = <-out
	if s.Source != "xray" || s.BypassUp != 160 || s.BypassDown != 90 {
		t.Fatalf("recovered sample = %+v, want 160/90", s)
	}
	if s.IntervalMs != 1000 {
		t.Errorf("interval_ms = %d, want the 1s tick", s.IntervalMs)
	}
	if s.BypassRateUp != 30 || s.BypassRateDown != 25 {
		t.Errorf("recovered rates = %d/%d, want 30/25 over the 2s window", s.BypassRateUp, s.BypassRateDown)
	}

	// A real rollback still resyncs and preserves the accumulated total.
	src.c = bypassSnapshot(60, 10, true)
	m.emitAt(base.Add(3*time.Second), true)
	s = <-out
	if s.Source != "resync" || s.BypassUp != 160 || s.BypassRateUp != 0 {
		t.Fatalf("rollback sample = %+v, want resync with preserved total", s)
	}

	src.c = bypassSnapshot(110, 60, true)
	m.emitAt(base.Add(4*time.Second), true)
	s = <-out
	if s.BypassUp != 210 || s.BypassDown != 140 || s.BypassRateUp != 50 {
		t.Fatalf("post-resync sample = %+v, want 210/140 and rate 50", s)
	}
}

func TestMeterBypassFirstSuccessAfterFailure(t *testing.T) {
	src := &fakeSource{c: bypassSnapshot(0, 0, false)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)
	m.emitAt(base, true)
	<-out

	src.c = bypassSnapshot(80, 20, true)
	m.emitAt(base.Add(time.Second), true)
	s := <-out
	if s.BypassUp != 80 || s.BypassDown != 20 || s.BypassRateUp != 0 {
		t.Fatalf("first success = %+v, want totals from zero and zero rate", s)
	}
}

func TestMeterTimestampStaysMonotonic(t *testing.T) {
	src := &fakeSource{c: counters(0, 0)}
	m, out := testMeter(src)
	base := time.Unix(1000, 0)
	m.emitAt(base, true)
	first := <-out
	m.emitAt(base.Add(-time.Second), true)
	second := <-out
	if second.TimestampMs <= first.TimestampMs {
		t.Fatalf("timestamp did not strictly advance: first=%d second=%d", first.TimestampMs, second.TimestampMs)
	}
	m.emitAt(base.Add(time.Second), true)
	third := <-out
	if third.TimestampMs <= second.TimestampMs {
		t.Fatalf("timestamp did not strictly advance: second=%d third=%d", second.TimestampMs, third.TimestampMs)
	}
	m.emitAt(base, true) // same timestamp as the first sample must still advance
	fourth := <-out
	if fourth.TimestampMs <= third.TimestampMs {
		t.Fatalf("repeated timestamp did not advance: third=%d fourth=%d", third.TimestampMs, fourth.TimestampMs)
	}
}

func TestMeterStopEmitsDisconnected(t *testing.T) {
	src := &fakeSource{c: counters(0, 0)}
	m, out := testMeter(src)
	m.Start()
	<-out // initial frame
	m.Stop()
	s := <-out
	if s.Connected {
		t.Fatalf("final sample connected=%v, want false", s.Connected)
	}
	if src.calls < 2 {
		t.Fatalf("source read %d times, want at least 2", src.calls)
	}
}
