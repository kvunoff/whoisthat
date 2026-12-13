package utils

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// Subscription transport errors are static: url.Parse errors contain the raw
// subscription URL, which is a credential.
var (
	ErrInvalidSubscriptionURL  = errors.New("invalid subscription URL")
	ErrInsecureSubscriptionURL = errors.New("subscription URL must use https")
	ErrLoopbackSubscriptionURL = errors.New("loopback subscription URLs are not allowed; use an https URL on a non-loopback host")
)

// ValidateSubscriptionURL is the single policy for subscription endpoints.
// HTTPS is required on every public host. Plain HTTP and every loopback host
// are test-only and must point at an IP literal, so httptest servers can be
// reached without weakening the production path.
func ValidateSubscriptionURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return ErrInvalidSubscriptionURL
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrInvalidSubscriptionURL
	}

	loopback := isLoopbackHost(u.Hostname())
	if loopback && !TestMode() {
		return ErrLoopbackSubscriptionURL
	}
	if u.Scheme == "https" {
		return nil
	}
	if TestMode() && isIPLoopback(u.Hostname()) {
		return nil
	}
	return ErrInsecureSubscriptionURL
}

func IsSubscriptionURLError(err error) bool {
	return errors.Is(err, ErrInvalidSubscriptionURL) ||
		errors.Is(err, ErrInsecureSubscriptionURL) ||
		errors.Is(err, ErrLoopbackSubscriptionURL)
}

func isLoopbackHost(host string) bool {
	return isIPLoopback(host) || strings.EqualFold(strings.TrimSuffix(host, "."), "localhost")
}

// isIPLoopback deliberately does not resolve names: test servers bind an IP.
func isIPLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// SubscriptionHost returns the display fallback for a subscription: its host
// without scheme, path or credentials. Empty when the URL has no host.
func SubscriptionHost(subscriptionURL string) string {
	u, err := url.Parse(subscriptionURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
