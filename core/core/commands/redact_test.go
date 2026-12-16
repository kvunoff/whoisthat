package cmd

import (
	"strings"
	"testing"
)

func TestRedactSubscriptionURL(t *testing.T) {
	cases := map[string]string{
		"https://example.com/sub/secret-token?x=1": "https://example.com/...",
		"https://example.com/sub#token":            "https://example.com/...",
		"https://example.com/sub%2Fsecret?token=x": "https://example.com/...",
		"https://example.com/%2E%2E%2E?token=x":    "https://example.com/...",
		"https://user:pass@example.com/sub":        "https://example.com/...",
		"https://example.com:8443/sub":             "https://example.com:8443/...",
		"https://example.com":                      "https://example.com",
		"https://example.com/":                     "https://example.com/",
		"https://example.com/%zz?token=secret":     "<invalid subscription URL>",
		"https:token":                              "<invalid subscription URL>",
		"https:///path":                            "<invalid subscription URL>",
		"vless://uuid@host:443?type=ws":            "<invalid subscription URL>",
		"":                                         "<invalid subscription URL>",
	}
	for in, want := range cases {
		if got := redactSubscriptionURL(in); got != want {
			t.Errorf("redactSubscriptionURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactSubscriptionURLRawPath(t *testing.T) {
	// %2E%2E%2E decodes to the same "/..." as the redactor output, so a stale
	// RawPath would be selected by EscapedPath unless it is cleared.
	got := redactSubscriptionURL("https://example.com/%2E%2E%2E?token=x")
	if got != "https://example.com/..." {
		t.Fatalf("redactSubscriptionURL encoded path = %q, want origin only", got)
	}
	for _, leak := range []string{"secret", "token", "%2E"} {
		if strings.Contains(got, leak) {
			t.Errorf("redacted URL %q leaked %q", got, leak)
		}
	}
}
