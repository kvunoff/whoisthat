package utils

import (
	"errors"
	"testing"
)

func TestValidateSubscriptionURL(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "")

	cases := []struct {
		name string
		raw  string
		want error
	}{
		{"https", "https://example.com/sub", nil},
		{"uppercase scheme", "HTTPS://example.com/sub", nil},
		{"http remote", "http://example.com/sub", ErrInsecureSubscriptionURL},
		{"http loopback", "http://127.0.0.1/sub", ErrLoopbackSubscriptionURL},
		{"https loopback", "https://127.0.0.1/sub", ErrLoopbackSubscriptionURL},
		{"localhost", "https://localhost/sub", ErrLoopbackSubscriptionURL},
		{"localhost trailing dot", "https://localhost./sub", ErrLoopbackSubscriptionURL},
		{"http localhost", "http://localhost/sub", ErrLoopbackSubscriptionURL},
		{"ipv6 loopback", "https://[::1]/sub", ErrLoopbackSubscriptionURL},
		{"ipv4 mapped loopback", "https://[::ffff:127.0.0.1]/sub", ErrLoopbackSubscriptionURL},
		{"unspecified", "http://0.0.0.0/sub", ErrInsecureSubscriptionURL},
		{"trailing dot ip", "http://127.0.0.1./sub", ErrInsecureSubscriptionURL},
		{"lookalike host", "http://127.0.0.1.evil.com/sub", ErrInsecureSubscriptionURL},
		{"empty host", "https:///sub", ErrInvalidSubscriptionURL},
		{"port only", "https://:443/sub", ErrInvalidSubscriptionURL},
		{"opaque", "https:token", ErrInvalidSubscriptionURL},
		{"other scheme", "vless://uuid@host:443", ErrInvalidSubscriptionURL},
		{"ftp loopback", "ftp://127.0.0.1/sub", ErrInvalidSubscriptionURL},
		{"empty", "", ErrInvalidSubscriptionURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSubscriptionURL(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateSubscriptionURL(%q) = %v, want %v", tc.raw, err, tc.want)
			}
		})
	}
}

func TestValidateSubscriptionURLTestMode(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")

	cases := []struct {
		name string
		raw  string
		want error
	}{
		{"http loopback", "http://127.0.0.1/sub", nil},
		{"http second loopback", "http://127.0.0.2/sub", nil},
		{"http ipv6 loopback", "http://[::1]/sub", nil},
		{"http mapped loopback", "http://[::ffff:127.0.0.1]/sub", nil},
		{"http localhost name", "http://localhost/sub", ErrInsecureSubscriptionURL},
		{"http remote", "http://example.com/sub", ErrInsecureSubscriptionURL},
		{"https loopback", "https://127.0.0.1/sub", nil},
		{"https localhost", "https://localhost/sub", nil},
		{"https remote", "https://example.com/sub", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSubscriptionURL(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("ValidateSubscriptionURL(%q) = %v, want %v", tc.raw, err, tc.want)
			}
		})
	}
}

func TestIsSubscriptionURLError(t *testing.T) {
	for _, err := range []error{
		ErrInvalidSubscriptionURL,
		ErrInsecureSubscriptionURL,
		ErrLoopbackSubscriptionURL,
	} {
		if !IsSubscriptionURLError(err) {
			t.Errorf("IsSubscriptionURLError(%v) = false", err)
		}
	}
	if IsSubscriptionURLError(errors.New("other")) {
		t.Error("IsSubscriptionURLError(other) = true")
	}
}
