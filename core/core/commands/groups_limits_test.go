package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"whoisthat-core/structs"
)

func TestReadLimitedBody(t *testing.T) {
	body := strings.Repeat("a", 10)
	got, err := readLimitedBody(strings.NewReader(body), 10)
	if err != nil {
		t.Fatalf("exact limit: %v", err)
	}
	if string(got) != body {
		t.Fatalf("body = %q, want %q", got, body)
	}
	if _, err := readLimitedBody(strings.NewReader(body+"b"), 10); err == nil {
		t.Fatal("over-limit body was accepted")
	}
}

func TestFetchSubscriptionFallsBackFromJSONErrorObject(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/json") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":"not a subscription"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("vless://uuid@example.com:443#main"))
	}))
	defer ts.Close()

	fetched, err := fetchSubscription(structs.Group{SubscriptionUrl: ts.URL})
	if err != nil {
		t.Fatalf("fetchSubscription: %v", err)
	}
	if fetched.JSONProfiles != nil {
		t.Fatal("JSON error object was accepted as a JSON subscription")
	}
	if !strings.Contains(fetched.Body, "vless://") {
		t.Fatalf("main URL body not used: %q", fetched.Body)
	}
}

func TestFetchSubscriptionUsesJSONProfilesOnce(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"remarks":"one","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443}]}}]}]`))
	}))
	defer ts.Close()

	fetched, err := fetchSubscription(structs.Group{SubscriptionUrl: ts.URL})
	if err != nil {
		t.Fatalf("fetchSubscription: %v", err)
	}
	if len(fetched.JSONProfiles) != 1 {
		t.Fatalf("JSONProfiles = %d, want 1", len(fetched.JSONProfiles))
	}
}
