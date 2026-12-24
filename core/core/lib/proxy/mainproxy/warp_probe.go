package mainproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	goproxy "golang.org/x/net/proxy"
)

// Probe budgets are package vars so tests can shrink them. A Connect attempt
// shares one hard deadline across all candidates; the reload budget is smaller
// so a reload triggered by a CLI command with the default 10s reply timeout
// still fits alongside preflight.
var (
	warpProbeConnectBudget       = 5 * time.Second
	warpProbeConnectCandidateCap = 2500 * time.Millisecond
	warpProbeReloadBudget        = 3 * time.Second
	warpProbeReloadCandidateCap  = 2 * time.Second
	maxWarpProbeCandidates       = 6
)

const (
	warpProbeReadyPoll        = 50 * time.Millisecond
	warpProbeReadyDialTimeout = 150 * time.Millisecond
	warpProbeBodyLimit        = 4 << 10
)

// Test seams; production uses the Cloudflare trace URL and system CA roots.
var (
	warpProbeURL     = "https://1.1.1.1/cdn-cgi/trace"
	warpProbeRootCAs *x509.CertPool // nil means the system root store
)

var (
	errWarpProbeListenerNotReady = errors.New("warp probe listener did not become ready")
	errWarpProbeCoreNotRunning   = errors.New("warp probe core is not running")
	errWarpProbeTimeout          = errors.New("warp probe timed out")
)

// warpProbeFunc is a test seam; production uses probeWarpHandshake.
var warpProbeFunc = probeWarpHandshake

// probeWarpHandshake waits for the loopback probe inbound to bind, then sends
// one HTTPS request through it and requires the response trace to report
// warp=on. XrayCore.Start is asynchronous, so readiness polling is required.
func probeWarpHandshake(core coreProc, probePort int, deadline time.Time) error {
	if probePort < 1 || probePort > 65535 {
		return errors.New("warp probe port is invalid")
	}
	if deadline.IsZero() || !time.Now().Before(deadline) {
		return errWarpProbeTimeout
	}
	if err := waitWarpProbeReady(core, probePort, deadline); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return errWarpProbeTimeout
	}

	socksAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(probePort))
	dialer, err := goproxy.SOCKS5("tcp", socksAddr, nil, warpProbeDeadlineDialer{deadline: deadline})
	if err != nil {
		return errors.New("warp probe request failed")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	remaining := time.Until(deadline)
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if cd, ok := dialer.(goproxy.ContextDialer); ok {
				return cd.DialContext(ctx, network, addr)
			}
			return dialer.Dial(network, addr)
		},
		TLSClientConfig:       &tls.Config{RootCAs: warpProbeRootCAs},
		TLSHandshakeTimeout:   remaining,
		ResponseHeaderTimeout: remaining,
		DisableKeepAlives:     true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: remaining}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, warpProbeURL, nil)
	if err != nil {
		return errors.New("warp probe request failed")
	}
	resp, err := client.Do(req)
	if err != nil {
		return classifyWarpProbeError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("warp probe HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, warpProbeBodyLimit+1))
	if err != nil {
		return classifyWarpProbeError(ctx, err)
	}
	if len(body) > warpProbeBodyLimit {
		return errors.New("warp probe response is too large")
	}
	if !warpTraceReportsOn(body) {
		return errors.New("warp probe trace did not report warp=on")
	}
	return nil
}

// warpProbeDeadlineDialer connects to the loopback SOCKS listener within the
// shared deadline and pins the resulting connection deadline so the SOCKS
// handshake, TLS and body reads cannot outlive it.
type warpProbeDeadlineDialer struct {
	deadline time.Time
}

func (d warpProbeDeadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithDeadline(ctx, d.deadline)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(d.deadline); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (d warpProbeDeadlineDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func waitWarpProbeReady(core coreProc, probePort int, deadline time.Time) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(probePort))
	for {
		if err := checkWarpProbeCore(core); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errWarpProbeListenerNotReady
		}
		timeout := warpProbeReadyDialTimeout
		if remaining < timeout {
			timeout = remaining
		}
		conn, err := (&net.Dialer{Timeout: timeout}).Dial("tcp", addr)
		if err == nil {
			conn.Close()
			return nil
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			return errWarpProbeListenerNotReady
		}
		sleep := warpProbeReadyPoll
		if remaining < sleep {
			sleep = remaining
		}
		timer := time.NewTimer(sleep)
		if core != nil && core.ExitedCh() != nil {
			select {
			case <-core.ExitedCh():
				timer.Stop()
				return errWarpProbeCoreNotRunning
			case <-timer.C:
			}
		} else {
			<-timer.C
		}
	}
}

func checkWarpProbeCore(core coreProc) error {
	if core == nil {
		return errWarpProbeCoreNotRunning
	}
	if exited := core.ExitedCh(); exited != nil {
		select {
		case <-exited:
			return errWarpProbeCoreNotRunning
		default:
		}
	}
	if !core.IsRunning() {
		return errWarpProbeCoreNotRunning
	}
	return nil
}

func classifyWarpProbeError(ctx context.Context, err error) error {
	var netErr net.Error
	if (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) {
		return errWarpProbeTimeout
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "x509"), strings.Contains(low, "certificate"):
		return errors.New("warp probe TLS verify failed")
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"):
		return errWarpProbeTimeout
	default:
		return errors.New("warp probe request failed")
	}
}

func warpTraceReportsOn(body []byte) bool {
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "warp=on" {
			return true
		}
	}
	return false
}
