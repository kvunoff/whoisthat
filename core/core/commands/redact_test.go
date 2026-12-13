package cmd

import "testing"

func TestRedactSubscriptionURL(t *testing.T) {
	cases := map[string]string{
		"https://example.com/sub/secret-token?x=1": "https://example.com/...",
		"https://example.com/sub#token":            "https://example.com/...",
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
