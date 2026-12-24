package mainproxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

func startProbeSocks5(t *testing.T, backendAddr string, hangAfterReply bool) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleProbeSocksConn(conn, backendAddr, hangAfterReply)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func handleProbeSocksConn(conn net.Conn, backendAddr string, hangAfterReply bool) {
	defer conn.Close()
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil || header[0] != 5 {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil || req[0] != 5 {
		return
	}
	switch req[3] {
	case 1:
		if _, err := io.ReadFull(conn, make([]byte, 4)); err != nil {
			return
		}
	case 3:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return
		}
		if _, err := io.ReadFull(conn, make([]byte, int(length[0]))); err != nil {
			return
		}
	case 4:
		if _, err := io.ReadFull(conn, make([]byte, 16)); err != nil {
			return
		}
	default:
		return
	}
	if _, err := io.ReadFull(conn, make([]byte, 2)); err != nil {
		return
	}
	if req[1] != 1 {
		_, _ = conn.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	if hangAfterReply {
		if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	upstream, err := net.Dial("tcp", backendAddr)
	if err != nil {
		_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(upstream, conn)
		upstream.Close()
	}()
	_, _ = io.Copy(conn, upstream)
}

func newProbeTestCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pool
}

func setupProbeHTTPTest(t *testing.T, handler http.HandlerFunc) (int, *warpFakeCore) {
	t.Helper()
	cert, pool := newProbeTestCert(t)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	port := startProbeSocks5(t, srv.Listener.Addr().String(), false)
	oldURL, oldRoots := warpProbeURL, warpProbeRootCAs
	warpProbeURL = srv.URL + "/cdn-cgi/trace"
	warpProbeRootCAs = pool
	t.Cleanup(func() {
		warpProbeURL, warpProbeRootCAs = oldURL, oldRoots
	})
	fc := newWarpFakeCore()
	fc.running = true
	return port, fc
}

func TestWarpProbeHandshakeHTTPResponses(t *testing.T) {
	t.Run("success with warp=on over real SOCKS5 and TLS", func(t *testing.T) {
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ip=203.0.113.99\nwarp=on\nloc=AT\n"))
		})
		if err := probeWarpHandshake(fc, port, time.Now().Add(2*time.Second)); err != nil {
			t.Fatalf("probeWarpHandshake: %v", err)
		}
	})

	t.Run("non-2xx status rejected", func(t *testing.T) {
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		err := probeWarpHandshake(fc, port, time.Now().Add(2*time.Second))
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("probe err = %v, want HTTP 403", err)
		}
	})

	t.Run("trace without warp=on rejected", func(t *testing.T) {
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ip=203.0.113.99\nwarp=off\n"))
		})
		err := probeWarpHandshake(fc, port, time.Now().Add(2*time.Second))
		if err == nil || !strings.Contains(err.Error(), "did not report warp=on") {
			t.Fatalf("probe err = %v, want missing warp=on", err)
		}
	})

	t.Run("oversized body rejected", func(t *testing.T) {
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("a", warpProbeBodyLimit+100)))
		})
		err := probeWarpHandshake(fc, port, time.Now().Add(2*time.Second))
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("probe err = %v, want oversized body rejection", err)
		}
	})

	t.Run("untrusted TLS certificate fails closed", func(t *testing.T) {
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("warp=on\n"))
		})
		warpProbeRootCAs = x509.NewCertPool()
		err := probeWarpHandshake(fc, port, time.Now().Add(2*time.Second))
		if err == nil || !strings.Contains(err.Error(), "TLS verify failed") {
			t.Fatalf("probe err = %v, want TLS verify failure", err)
		}
	})

	t.Run("hung body read honors deadline", func(t *testing.T) {
		block := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(block) }) }
		port, fc := setupProbeHTTPTest(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-block
		})
		t.Cleanup(unblock)
		start := time.Now()
		err := probeWarpHandshake(fc, port, start.Add(180*time.Millisecond))
		elapsed := time.Since(start)
		unblock()
		if err == nil || !errors.Is(err, errWarpProbeTimeout) {
			t.Fatalf("probe err = %v, want timeout", err)
		}
		if elapsed < 120*time.Millisecond || elapsed > 900*time.Millisecond {
			t.Fatalf("probe elapsed = %v, want bounded by ~180ms deadline", elapsed)
		}
	})

	t.Run("hung TLS handshake honors deadline", func(t *testing.T) {
		raw, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		go func() {
			for {
				conn, err := raw.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					_, _ = io.Copy(io.Discard, c)
				}(conn)
			}
		}()
		port := startProbeSocks5(t, raw.Addr().String(), false)
		oldURL, oldRoots := warpProbeURL, warpProbeRootCAs
		warpProbeURL = "https://127.0.0.1:443/cdn-cgi/trace"
		warpProbeRootCAs = nil
		t.Cleanup(func() { warpProbeURL, warpProbeRootCAs = oldURL, oldRoots })
		fc := newWarpFakeCore()
		fc.running = true
		start := time.Now()
		err = probeWarpHandshake(fc, port, start.Add(180*time.Millisecond))
		elapsed := time.Since(start)
		if err == nil || !errors.Is(err, errWarpProbeTimeout) {
			t.Fatalf("probe err = %v, want timeout during TLS handshake", err)
		}
		if elapsed < 120*time.Millisecond || elapsed > 900*time.Millisecond {
			t.Fatalf("probe elapsed = %v, want bounded by ~180ms deadline", elapsed)
		}
	})
}
