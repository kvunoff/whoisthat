package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/utils"
)

// prepareSubscriptionTestConfig gives the request real headers: LoadConfig
// generates the HWID that the cross-host assertions rely on.
func prepareSubscriptionTestConfig(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	appconfig.LoadConfig()
	appconfig.SetUserAgent("test-agent/1.0")
	cfg := appconfig.GetConfig()
	if !cfg.HwidEnabled || cfg.Hwid == "" {
		t.Fatalf("test config: hwid enabled=%v empty=%v", cfg.HwidEnabled, cfg.Hwid == "")
	}
}

func swapSubClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	old := subClient
	client := newSubClient()
	client.Transport = transport
	subClient = client
	t.Cleanup(func() { subClient = old })
}

func TestSubscriptionCheckRedirectPolicy(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")

	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		return u
	}
	initial := func(raw string) []*http.Request {
		h := http.Header{}
		h.Set("User-Agent", "ua")
		return []*http.Request{{URL: parse(raw), Header: h}}
	}

	t.Run("limit", func(t *testing.T) {
		via := make([]*http.Request, 10)
		for i := range via {
			via[i] = &http.Request{URL: parse("https://example.com/")}
		}
		err := subscriptionCheckRedirect(&http.Request{URL: parse("https://example.com/next"), Header: http.Header{}}, via)
		if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("http remote", func(t *testing.T) {
		err := subscriptionCheckRedirect(&http.Request{URL: parse("http://example.com/next"), Header: http.Header{}}, initial("https://example.com/start"))
		if !errors.Is(err, utils.ErrInsecureSubscriptionURL) {
			t.Fatalf("error = %v, want ErrInsecureSubscriptionURL", err)
		}
	})

	t.Run("http loopback", func(t *testing.T) {
		err := subscriptionCheckRedirect(&http.Request{URL: parse("http://127.0.0.1/next"), Header: http.Header{}}, initial("https://example.com/start"))
		if !errors.Is(err, utils.ErrLoopbackSubscriptionURL) {
			t.Fatalf("error = %v, want ErrLoopbackSubscriptionURL", err)
		}
	})

	t.Run("same host keeps hwid", func(t *testing.T) {
		req := &http.Request{URL: parse("https://example.com/next"), Header: http.Header{}}
		req.Header.Set("X-Hwid", "hwid")
		req.Header.Set("Referer", "ref")
		req.Header.Set("If-None-Match", "etag")
		if err := subscriptionCheckRedirect(req, initial("https://example.com/start")); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("X-Hwid"); got != "hwid" {
			t.Fatalf("x-hwid = %q", got)
		}
		if got := req.Header.Get("Referer"); got != "" {
			t.Fatalf("referer leaked: %q", got)
		}
		if got := req.Header.Get("If-None-Match"); got != "etag" {
			t.Fatalf("conditional header lost: %q", got)
		}
	})

	t.Run("cross host drops identifying headers", func(t *testing.T) {
		req := &http.Request{URL: parse("https://other.example.com/next"), Header: http.Header{}}
		req.Header.Set("X-Hwid", "hwid")
		req.Header.Set("X-Device-Os", "linux")
		req.Header.Set("If-None-Match", "etag")
		req.Header.Set("Referer", "ref")
		if err := subscriptionCheckRedirect(req, initial("https://example.com/start")); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{"X-Hwid", "X-Device-Os", "If-None-Match", "Referer"} {
			if got := req.Header.Get(h); got != "" {
				t.Fatalf("%s leaked: %q", h, got)
			}
		}
		if got := req.Header.Get("User-Agent"); got != "ua" {
			t.Fatalf("user-agent = %q, want ua", got)
		}
	})

	t.Run("cross host empty user agent clears credentials", func(t *testing.T) {
		req := &http.Request{URL: parse("https://other.example.com/next"), Header: http.Header{}}
		req.Header.Set("X-Hwid", "hwid")
		req.Header.Set("Cookie", "session=secret")
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("If-None-Match", "etag")
		req.Header.Set("Referer", "ref")
		via := initial("https://example.com/start")
		via[0].Header.Set("User-Agent", "")
		if err := subscriptionCheckRedirect(req, via); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{"X-Hwid", "Cookie", "Authorization", "If-None-Match", "Referer"} {
			if got := req.Header.Get(h); got != "" {
				t.Fatalf("%s leaked: %q", h, got)
			}
		}
		// An empty UA is expected to survive as an empty value (or no value),
		// never as a non-empty header.
		for _, v := range req.Header.Values("User-Agent") {
			if v != "" {
				t.Fatalf("user-agent = %q, want empty", v)
			}
		}
	})

	t.Run("nil header cross host", func(t *testing.T) {
		req := &http.Request{URL: parse("https://other.example.com/next")}
		if err := subscriptionCheckRedirect(req, initial("https://example.com/start")); err != nil {
			t.Fatal(err)
		}
		if req.Header == nil || req.Header.Get("User-Agent") != "ua" {
			t.Fatalf("header = %#v", req.Header)
		}
	})

	t.Run("empty via", func(t *testing.T) {
		req := &http.Request{URL: parse("https://example.com/next"), Header: http.Header{}}
		req.Header.Set("Referer", "ref")
		if err := subscriptionCheckRedirect(req, nil); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("Referer"); got != "" {
			t.Fatalf("referer leaked: %q", got)
		}
	})
}

func TestSubscriptionRedirectRejectsHTTP(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	prepareSubscriptionTestConfig(t)

	var hits atomic.Int32
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("127.0.0.2 is not available: %v", err)
	}
	target.Listener = ln
	target.Start()
	t.Cleanup(target.Close)

	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+ln.Addr().String()+"/final", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	swapSubClient(t, redirector.Client().Transport)

	_, err = doSubscriptionRequest(context.Background(), "https://example.com/sub", "", "")
	if !errors.Is(err, utils.ErrLoopbackSubscriptionURL) {
		t.Fatalf("error = %v, want ErrLoopbackSubscriptionURL", err)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("http target received %d requests", got)
	}
}

func TestSubscriptionRedirectAllowsHTTPLoopbackInTestMode(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	prepareSubscriptionTestConfig(t)

	var targetHits, redirectorHits atomic.Int32
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("127.0.0.2 is not available: %v", err)
	}
	origListener := target.Listener
	target.Listener = ln
	_ = origListener.Close()
	target.Start()
	t.Cleanup(target.Close)

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectorHits.Add(1)
		http.Redirect(w, r, "http://"+ln.Addr().String()+"/final", http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	// Build the client while TestMode is off; CheckRedirect must read the env
	// dynamically when the request is made, not at client construction.
	swapSubClient(t, redirector.Client().Transport)
	t.Setenv("WHOISTHAT_TEST_MODE", "1")

	resp, err := doSubscriptionRequest(context.Background(), redirector.URL+"/sub", "", "")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := redirectorHits.Load(); got != 1 {
		t.Fatalf("redirector hits = %d, want 1", got)
	}
	if got := targetHits.Load(); got != 1 {
		t.Fatalf("target hits = %d, want 1", got)
	}
	if got := resp.Request.URL.Hostname(); got != "127.0.0.2" {
		t.Fatalf("final host = %q, want 127.0.0.2", got)
	}
}

func TestSubscriptionRedirectDropsCrossHostHeaders(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	prepareSubscriptionTestConfig(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case "example.com":
			if got := r.Header.Get("x-hwid"); got == "" {
				t.Error("first hop missing x-hwid")
			}
			if got := r.Header.Get("x-device-os"); got == "" {
				t.Error("first hop missing x-device-os")
			}
			if got := r.Header.Get("If-None-Match"); got != "etag-1" {
				t.Errorf("first hop If-None-Match = %q", got)
			}
			http.Redirect(w, r, "https://other.example.com/final", http.StatusFound)
		case "other.example.com":
			for _, h := range []string{
				"x-hwid", "x-device-os", "x-ver-os", "x-device-model",
				"If-None-Match", "If-Modified-Since", "Referer",
			} {
				if got := r.Header.Get(h); got != "" {
					t.Errorf("cross-host leaked %s = %q", h, got)
				}
			}
			if got := r.Header.Get("User-Agent"); got != "test-agent/1.0" {
				t.Errorf("cross-host user-agent = %q", got)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		default:
			t.Errorf("unexpected host %q", r.Host)
		}
	}))
	t.Cleanup(server.Close)
	swapSubClient(t, server.Client().Transport)

	resp, err := doSubscriptionRequest(context.Background(), "https://example.com/sub", "etag-1", "date-1")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestSubscriptionRedirectEmptyUserAgentCrossHost(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	prepareSubscriptionTestConfig(t)
	appconfig.SetUserAgent("")
	t.Cleanup(func() { appconfig.SetUserAgent("test-agent/1.0") })

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "" {
			t.Errorf("%s User-Agent = %q, want empty", r.Host, got)
		}
		for _, v := range r.Header.Values("User-Agent") {
			if strings.Contains(v, "Go-http-client") {
				t.Errorf("%s leaked default User-Agent %q", r.Host, v)
			}
		}
		if got := r.Header.Get("Referer"); got != "" {
			t.Errorf("%s Referer leaked: %q", r.Host, got)
		}
		switch r.Host {
		case "example.com":
			if got := r.Header.Get("x-hwid"); got == "" {
				t.Error("first hop missing x-hwid")
			}
			if got := r.Header.Get("If-None-Match"); got != "etag-1" {
				t.Errorf("first hop If-None-Match = %q", got)
			}
			if got := r.Header.Get("If-Modified-Since"); got != "date-1" {
				t.Errorf("first hop If-Modified-Since = %q", got)
			}
			http.Redirect(w, r, "https://other.example.com/final", http.StatusFound)
		case "other.example.com":
			for _, h := range []string{
				"x-hwid", "x-device-os", "x-ver-os", "x-device-model",
				"If-None-Match", "If-Modified-Since", "Referer",
			} {
				if got := r.Header.Get(h); got != "" {
					t.Errorf("cross-host leaked %s = %q", h, got)
				}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		default:
			t.Errorf("unexpected host %q", r.Host)
		}
	}))
	t.Cleanup(server.Close)
	swapSubClient(t, server.Client().Transport)

	resp, err := doSubscriptionRequest(context.Background(), "https://example.com/sub", "etag-1", "date-1")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestSubscriptionRedirectSameHostKeepsHWID(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")
	prepareSubscriptionTestConfig(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub":
			if got := r.Header.Get("x-hwid"); got == "" {
				t.Error("first hop missing x-hwid")
			}
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			if got := r.Header.Get("x-hwid"); got == "" {
				t.Error("same-host redirect lost x-hwid")
			}
			if got := r.Header.Get("Referer"); got != "" {
				t.Errorf("same-host redirect leaked Referer: %q", got)
			}
			if got := r.Header.Get("User-Agent"); got != "test-agent/1.0" {
				t.Errorf("same-host user-agent = %q", got)
			}
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	swapSubClient(t, server.Client().Transport)

	resp, err := doSubscriptionRequest(context.Background(), "https://example.com/sub", "", "")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
