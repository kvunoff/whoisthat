package mainproxy

import (
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestWarpProbeHandshakeReadinessAndDeadline(t *testing.T) {
	t.Run("nil and stopped cores fail immediately", func(t *testing.T) {
		deadline := time.Now().Add(200 * time.Millisecond)
		if err := probeWarpHandshake(nil, 31082, deadline); !errors.Is(err, errWarpProbeCoreNotRunning) {
			t.Fatalf("nil core err = %v, want core not running", err)
		}
		fc := newWarpFakeCore()
		if err := probeWarpHandshake(fc, 31082, deadline); !errors.Is(err, errWarpProbeCoreNotRunning) {
			t.Fatalf("stopped core err = %v, want core not running", err)
		}
	})

	t.Run("core exit while waiting aborts promptly", func(t *testing.T) {
		port := freeLocalPort(t)
		fc := newWarpFakeCore()
		fc.running = true
		go func() {
			time.Sleep(40 * time.Millisecond)
			fc.exited <- errors.New("exited")
		}()
		start := time.Now()
		err := probeWarpHandshake(fc, port, time.Now().Add(time.Second))
		if !errors.Is(err, errWarpProbeCoreNotRunning) {
			t.Fatalf("err = %v, want core not running", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("early exit took %v, want prompt abort", elapsed)
		}
	})

	t.Run("listener never ready returns bounded error", func(t *testing.T) {
		port := freeLocalPort(t)
		fc := newWarpFakeCore()
		fc.running = true
		start := time.Now()
		err := probeWarpHandshake(fc, port, time.Now().Add(150*time.Millisecond))
		if !errors.Is(err, errWarpProbeListenerNotReady) {
			t.Fatalf("err = %v, want listener not ready", err)
		}
		if elapsed := time.Since(start); elapsed < 100*time.Millisecond || elapsed > 600*time.Millisecond {
			t.Fatalf("readiness timeout elapsed = %v, want ~150ms bounded", elapsed)
		}
	})

	t.Run("delayed listener and hung SOCKS handshake honor hard deadline", func(t *testing.T) {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freeLocalPort(t)))
		done := make(chan struct{})
		listenerCh := make(chan net.Listener, 1)
		go func() {
			time.Sleep(80 * time.Millisecond)
			lis, err := net.Listen("tcp", addr)
			if err != nil {
				listenerCh <- nil
				return
			}
			listenerCh <- lis
			for {
				conn, err := lis.Accept()
				if err != nil {
					return
				}
				// Intentionally never answer the SOCKS greeting: the probe must
				// still finish at the deadline via the connection deadline.
				go func(c net.Conn) {
					defer c.Close()
					<-done
				}(conn)
			}
		}()
		t.Cleanup(func() {
			close(done)
			select {
			case lis := <-listenerCh:
				if lis != nil {
					lis.Close()
				}
			default:
			}
		})

		fc := newWarpFakeCore()
		fc.running = true
		start := time.Now()
		err := probeWarpHandshake(fc, portFromAddr(t, addr), start.Add(400*time.Millisecond))
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("hung SOCKS server unexpectedly succeeded")
		}
		if elapsed < 70*time.Millisecond || elapsed > 900*time.Millisecond {
			t.Fatalf("probe elapsed = %v, want delayed readiness then deadline near 400ms", elapsed)
		}
		select {
		case lis := <-listenerCh:
			if lis == nil {
				t.Fatal("delayed listener failed to bind")
			}
			lis.Close()
		default:
			// Cleanup will close it once the delayed bind completes.
		}
	})
}

func TestWarpProbeHelpers(t *testing.T) {
	if !warpTraceReportsOn([]byte("ip=1.2.3.4\nwarp=on\nloc=AT\n")) {
		t.Fatal("warp=on line not recognized")
	}
	for _, body := range []string{"warp=off\n", "xwarp=on\n", "warp=on-extra\n", ""} {
		if warpTraceReportsOn([]byte(body)) {
			t.Fatalf("body %q must not report warp=on", body)
		}
	}

	if err := classifyWarpProbeError(nil, errors.New("read tcp: i/o timeout")); !errors.Is(err, errWarpProbeTimeout) {
		t.Fatalf("timeout classify = %v, want timeout", err)
	}
	if err := classifyWarpProbeError(nil, x509.UnknownAuthorityError{}); err == nil || err.Error() != "warp probe TLS verify failed" {
		t.Fatalf("x509 classify = %v", err)
	}
	if err := classifyWarpProbeError(nil, errors.New("EOF secret-private-key")); err == nil || err.Error() != "warp probe request failed" {
		t.Fatalf("generic classify = %v, want sanitized failure", err)
	}
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	lis.Close()
	return port
}

func portFromAddr(t *testing.T, addr string) int {
	t.Helper()
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return port
}
