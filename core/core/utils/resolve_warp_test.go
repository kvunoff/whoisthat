package utils

import (
	"context"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestDNSServerAddrWithExplicitPort(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:5353":   "127.0.0.1:5353",
		"[::1]:5353":       "[::1]:5353",
		"dns.example:5300": "dns.example:5300",
	}
	for in, want := range cases {
		if got := dnsServerAddr(in); got != want {
			t.Errorf("dnsServerAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveNoFallbackLiteralIPWithoutDNS(t *testing.T) {
	got, err := ResolveDomainNoFallback(context.Background(), "1.2.3.4", nil)
	if err != nil || !reflect.DeepEqual(got.IPv4, []string{"1.2.3.4"}) || len(got.IPv6) != 0 {
		t.Fatalf("literal IPv4 = %+v, %v", got, err)
	}
	got, err = ResolveDomainNoFallback(context.Background(), "2001:db8::1", []string{})
	if err != nil || !reflect.DeepEqual(got.IPv6, []string{"2001:db8::1"}) || len(got.IPv4) != 0 {
		t.Fatalf("literal IPv6 = %+v, %v", got, err)
	}
}

func TestResolveNoFallbackEmptyServersFastError(t *testing.T) {
	start := time.Now()
	_, err := ResolveDomainNoFallback(context.Background(), "localhost", nil)
	if err == nil {
		t.Fatal("expected error for empty dnsServers")
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("empty dnsServers took too long: %v", time.Since(start))
	}
}

func TestResolveNoFallbackDefaultBudgetValue(t *testing.T) {
	if strictResolveTimeout != 5*time.Second {
		t.Fatalf("strictResolveTimeout default = %v, want 5s", strictResolveTimeout)
	}
}

func TestResolveNoFallbackBlackholeBudget(t *testing.T) {
	bhAddr := startBlackholeUDP(t)
	old := strictResolveTimeout
	strictResolveTimeout = 150 * time.Millisecond
	t.Cleanup(func() { strictResolveTimeout = old })

	start := time.Now()
	got, err := ResolveDomainNoFallback(context.Background(), "warp.example.test", []string{bhAddr})
	elapsed := time.Since(start)
	if err == nil || got != nil {
		t.Fatalf("expected error from blackhole DNS, got %+v err=%v", got, err)
	}
	if elapsed > time.Second {
		t.Fatalf("blackhole resolution took %v, want well under 1s", elapsed)
	}

	// A shorter caller deadline must also be respected.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := ResolveDomainNoFallback(ctx, "warp.example.test", []string{bhAddr}); err == nil {
		t.Fatal("expected error on caller deadline")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("caller deadline not respected: %v", time.Since(start))
	}
}

func TestResolveNoFallbackMixedBlackholeAndWorking(t *testing.T) {
	bhAddr := startBlackholeUDP(t)
	dnsAddr := startLocalUDPDNS(t, "127.0.0.1:0", dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.RecursionAvailable = true
		switch r.Question[0].Qtype {
		case dns.TypeA:
			m.Answer = append(m.Answer,
				&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.11")},
				&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.10")},
			)
		case dns.TypeAAAA:
			m.Answer = append(m.Answer,
				&dns.AAAA{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60}, AAAA: net.ParseIP("2001:db8::10")},
			)
		}
		_ = w.WriteMsg(m)
	}))

	old := strictResolveTimeout
	strictResolveTimeout = 600 * time.Millisecond
	t.Cleanup(func() { strictResolveTimeout = old })

	start := time.Now()
	got, err := ResolveDomainNoFallback(context.Background(), "warp.example.test", []string{bhAddr, dnsAddr})
	if err != nil {
		t.Fatalf("expected working server to succeed despite blackhole: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("resolution exceeded budget: %v", time.Since(start))
	}
	if !reflect.DeepEqual(got.IPv4, []string{"192.0.2.10", "192.0.2.11"}) || !reflect.DeepEqual(got.IPv6, []string{"2001:db8::10"}) {
		t.Fatalf("unexpected IPs: %+v", got)
	}

	// Duplicate servers are deduplicated in output.
	got, err = ResolveDomainNoFallback(context.Background(), "warp.example.test", []string{dnsAddr, dnsAddr})
	if err != nil || !reflect.DeepEqual(got.IPv4, []string{"192.0.2.10", "192.0.2.11"}) {
		t.Fatalf("dedup check failed: %+v %v", got, err)
	}
}

func TestResolveNoFallbackNeverUsesSystemResolver(t *testing.T) {
	bhAddr := startBlackholeUDP(t)
	old := strictResolveTimeout
	strictResolveTimeout = 150 * time.Millisecond
	t.Cleanup(func() { strictResolveTimeout = old })

	// localhost always resolves via the system resolver (/etc/hosts); strict must not use it.
	got, err := ResolveDomainNoFallback(context.Background(), "localhost", []string{bhAddr})
	if err == nil || got != nil {
		t.Fatalf("system resolver fallback leaked: %+v err=%v", got, err)
	}
}

func TestResolveNoFallbackTCPRetryOnTruncated(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		pc.Close()
		t.Fatalf("listen TCP on same port %s: %v", addr, err)
	}

	udpHandler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Truncated = true // force TCP retry
		_ = w.WriteMsg(m)
	})
	tcpHandler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if r.Question[0].Qtype == dns.TypeA {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("198.51.100.7"),
			})
		}
		_ = w.WriteMsg(m)
	})

	udpSrv := &dns.Server{PacketConn: pc, Handler: udpHandler}
	tcpSrv := &dns.Server{Listener: ln, Net: "tcp", Handler: tcpHandler}
	go func() { _ = udpSrv.ActivateAndServe() }()
	go func() { _ = tcpSrv.ActivateAndServe() }()
	t.Cleanup(func() {
		_ = udpSrv.Shutdown()
		_ = tcpSrv.Shutdown()
	})

	got, err := ResolveDomainNoFallback(context.Background(), "trunc.example.test", []string{addr})
	if err != nil {
		t.Fatalf("truncated retry failed: %v", err)
	}
	if !reflect.DeepEqual(got.IPv4, []string{"198.51.100.7"}) {
		t.Fatalf("IPv4 = %v, want [198.51.100.7]", got.IPv4)
	}
}

func startBlackholeUDP(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = pc.Close()
		<-done
	})
	return pc.LocalAddr().String()
}

func startLocalUDPDNS(t *testing.T, listenAddr string, handler dns.Handler) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", listenAddr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: handler}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}
