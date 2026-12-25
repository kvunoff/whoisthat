package traffic

import (
	"context"
	"sync"
	"time"

	"whoisthat-core/structs"
)

const sampleInterval = time.Second
const readTimeout = 500 * time.Millisecond

// Meter samples one Source, keeps monotone session totals and publishes a
// TrafficSample every tick (including idle and degraded ticks).
type Meter struct {
	source  Source
	session string
	out     chan structs.TrafficSample
	store   func(structs.TrafficSample)

	mu      sync.Mutex
	cancel  chan struct{}
	done    chan struct{}
	running bool

	// Owned by the loop goroutine (and by Stop after done is closed).
	prev    Counters
	prevAt  time.Time
	cum     structs.TrafficSample
	started bool

	// TimestampMs is derived from the first sample's wall time plus the
	// monotonic elapsed time, so a wall-clock step cannot move samples backwards.
	clockBase     time.Time
	clockBaseMs   int64
	lastTimestamp int64

	// Bypass counters advance only when the firewall read succeeds. Keeping
	// this baseline separate prevents a failed/partial read from replacing it
	// with zeros and double-counting the next successful sample.
	bypassUp      int64
	bypassDown    int64
	bypassAt      time.Time
	bypassStarted bool
}

// New builds a meter. store receives every snapshot for synchronous reads
// (application-state); out carries the broadcast frames.
func New(source Source, session string, out chan structs.TrafficSample, store func(structs.TrafficSample)) *Meter {
	return &Meter{source: source, session: session, out: out, store: store}
}

func (m *Meter) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return
	}
	m.cancel = make(chan struct{})
	m.done = make(chan struct{})
	m.running = true
	go m.loop(m.cancel, m.done)
}

// Stop ends the loop and publishes one final frame with connected=false.
func (m *Meter) Stop() {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return
	}
	cancel, done := m.cancel, m.done
	m.running = false
	m.mu.Unlock()
	close(cancel)
	<-done
	m.emit(false)
	if closer, ok := m.source.(interface{ Close() }); ok {
		closer.Close()
	}
}

func (m *Meter) loop(cancel <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	m.emit(true)
	for {
		select {
		case <-cancel:
			return
		case <-ticker.C:
			m.emit(true)
		}
	}
}

// step returns the delta since the previous counter and reports a rollback.
// A rollback resyncs the baseline instead of producing a negative delta.
func step(now, prev int64) (int64, bool) {
	if now < prev {
		return 0, true
	}
	return now - prev, false
}

func (m *Meter) emit(connected bool) {
	m.emitAt(time.Now(), connected)
}

// emitAt is the testable core of emit: now is injected so rates and intervals
// can be asserted without sleeping.
func (m *Meter) emitAt(now time.Time, connected bool) {
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	counters, err := m.source.Read(ctx)
	cancel()

	elapsedMs := int64(0)
	if m.started {
		elapsedMs = now.Sub(m.prevAt).Milliseconds()
	}
	if elapsedMs < 0 {
		elapsedMs = 0
	}

	source := "xray"
	firewallOK := false
	if err != nil {
		// Keep the previous values: no movement, no negative deltas.
		counters = m.prev
		source = "unavailable"
	} else {
		firewallOK = counters.FirewallOK
		if !counters.XrayOK {
			source = "unavailable"
		} else if !firewallOK {
			source = "partial"
		}
	}

	dProxyUp, r1 := step(counters.ProxyUp, m.prev.ProxyUp)
	dProxyDown, r2 := step(counters.ProxyDown, m.prev.ProxyDown)
	dDirectUp, r3 := step(counters.DirectUp, m.prev.DirectUp)
	dDirectDown, r4 := step(counters.DirectDown, m.prev.DirectDown)

	// Bypass is a separate counter class with its own baseline and time, so a
	// skipped firewall poll neither invents a rollback nor resets the window.
	var dBypassUp, dBypassDown, bypassElapsedMs int64
	if firewallOK {
		if m.bypassStarted {
			var r5, r6 bool
			dBypassUp, r5 = step(counters.BypassUp, m.bypassUp)
			dBypassDown, r6 = step(counters.BypassDown, m.bypassDown)
			if r5 || r6 {
				source = "resync"
			}
			bypassElapsedMs = now.Sub(m.bypassAt).Milliseconds()
			if bypassElapsedMs < 0 {
				bypassElapsedMs = 0
			}
		} else {
			// First successful firewall read: keep the current semantics of a
			// first sample from zero, with no rate yet.
			dBypassUp = counters.BypassUp
			dBypassDown = counters.BypassDown
		}
		m.bypassUp = counters.BypassUp
		m.bypassDown = counters.BypassDown
		m.bypassAt = now
		m.bypassStarted = true
	}

	if r1 || r2 || r3 || r4 {
		source = "resync"
	}

	m.cum.ProxyUp += dProxyUp
	m.cum.ProxyDown += dProxyDown
	m.cum.DirectUp += dDirectUp
	m.cum.DirectDown += dDirectDown
	m.cum.BypassUp += dBypassUp
	m.cum.BypassDown += dBypassDown

	rate := func(delta, elapsed int64) int64 {
		if elapsed <= 0 {
			return 0
		}
		return delta * 1000 / elapsed
	}

	if !m.started {
		m.clockBase = now
		m.clockBaseMs = now.UnixMilli()
	}
	timestampMs := m.clockBaseMs + now.Sub(m.clockBase).Milliseconds()
	if timestampMs <= m.lastTimestamp {
		timestampMs = m.lastTimestamp + 1
	}
	m.lastTimestamp = timestampMs

	sample := structs.TrafficSample{
		SessionID:      m.session,
		TimestampMs:    timestampMs,
		IntervalMs:     elapsedMs,
		Connected:      connected,
		Source:         source,
		ProxyUp:        m.cum.ProxyUp,
		ProxyDown:      m.cum.ProxyDown,
		DirectUp:       m.cum.DirectUp,
		DirectDown:     m.cum.DirectDown,
		BypassUp:       m.cum.BypassUp,
		BypassDown:     m.cum.BypassDown,
		ProxyRateUp:    rate(dProxyUp, elapsedMs),
		ProxyRateDown:  rate(dProxyDown, elapsedMs),
		DirectRateUp:   rate(dDirectUp, elapsedMs),
		DirectRateDown: rate(dDirectDown, elapsedMs),
		BypassRateUp:   rate(dBypassUp, bypassElapsedMs),
		BypassRateDown: rate(dBypassDown, bypassElapsedMs),
	}

	m.prev = counters
	m.prevAt = now
	m.started = true
	m.publish(sample)
}

// publish keeps the last snapshot and replaces a stale queued frame rather
// than blocking the sampler or accumulating outdated samples.
func (m *Meter) publish(sample structs.TrafficSample) {
	if m.store != nil {
		m.store(sample)
	}
	select {
	case m.out <- sample:
		return
	default:
	}
	select {
	case <-m.out:
	default:
	}
	select {
	case m.out <- sample:
	default:
	}
}
