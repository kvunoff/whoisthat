package utils

import (
	"context"
	"fmt"
	"net"
	"sort"
	"time"
	"whoisthat-core/lib/logger"

	"github.com/miekg/dns"
)

type ResolvedIPs struct {
	IPv4 []string
	IPv6 []string
}

func ResolveDomain(domain string, dnsServers []string) (*ResolvedIPs, error) {
	if ip := net.ParseIP(domain); ip != nil {
		result := &ResolvedIPs{}
		if ip.To4() != nil {
			result.IPv4 = []string{domain}
		} else {
			result.IPv6 = []string{domain}
		}
		return result, nil
	}

	result := &ResolvedIPs{}
	ipSet4 := make(map[string]bool)
	ipSet6 := make(map[string]bool)

	// A single unreachable resolver (e.g. an IPv6 server on a v4-only host) is
	// routine; a successful fallback below is debug-level. Callers report an
	// error if the system resolver fails too.
	for _, server := range dnsServers {
		addr := dnsServerAddr(server)
		v4, err := queryDNSServer(domain, addr, dns.TypeA)
		if err != nil {
			logger.Debugf("A query to %s failed: %v", server, err)
		} else {
			for _, ip := range v4 {
				ipSet4[ip] = true
			}
		}

		v6, err := queryDNSServer(domain, addr, dns.TypeAAAA)
		if err != nil {
			logger.Debugf("AAAA query to %s failed: %v", server, err)
		} else {
			for _, ip := range v6 {
				ipSet6[ip] = true
			}
		}
	}

	for ip := range ipSet4 {
		result.IPv4 = append(result.IPv4, ip)
	}
	for ip := range ipSet6 {
		result.IPv6 = append(result.IPv6, ip)
	}
	sort.Strings(result.IPv4)
	sort.Strings(result.IPv6)

	if len(result.IPv4) == 0 && len(result.IPv6) == 0 {
		logger.Debug("No IPs found via DNS servers, falling back to system resolver")
		systemIPs, err := ResolveDomainSystem(domain)
		if err != nil {
			return nil, fmt.Errorf("DNS servers and system resolver both failed: %w", err)
		}
		return systemIPs, nil
	}

	return result, nil
}

// strictResolveTimeout bounds a ResolveDomainNoFallback call. Tests override it.
var strictResolveTimeout = 5 * time.Second

// ResolveDomainNoFallback resolves domain using only dnsServers within the
// strict budget, never falling back to the system resolver.
func ResolveDomainNoFallback(ctx context.Context, domain string, dnsServers []string) (*ResolvedIPs, error) {
	if ip := net.ParseIP(domain); ip != nil {
		result := &ResolvedIPs{}
		if ip.To4() != nil {
			result.IPv4 = []string{domain}
		} else {
			result.IPv6 = []string{domain}
		}
		return result, nil
	}
	if len(dnsServers) == 0 {
		return nil, fmt.Errorf("no configured DNS servers for strict resolution")
	}

	ctx, cancel := context.WithTimeout(ctx, strictResolveTimeout)
	defer cancel()

	type queryResult struct {
		recordType uint16
		ips        []string
	}
	queriesPerServer := 2 // A and AAAA
	total := len(dnsServers) * queriesPerServer
	results := make(chan queryResult, total) // buffered so no goroutine blocks after early return

	for _, server := range dnsServers {
		addr := dnsServerAddr(server)
		for _, rt := range []uint16{dns.TypeA, dns.TypeAAAA} {
			go func(addr string, recordType uint16) {
				ips, err := queryDNSServerContext(ctx, domain, addr, recordType)
				if err != nil {
					logger.Debugf("strict DNS query to %s failed: %v", addr, err)
					results <- queryResult{recordType: recordType}
					return
				}
				results <- queryResult{recordType: recordType, ips: ips}
			}(addr, rt)
		}
	}

	ipSet4 := make(map[string]bool)
	ipSet6 := make(map[string]bool)
	received := 0
collect:
	for received < total {
		select {
		case r := <-results:
			received++
			for _, ip := range r.ips {
				if r.recordType == dns.TypeA {
					ipSet4[ip] = true
				} else {
					ipSet6[ip] = true
				}
			}
		case <-ctx.Done():
			break collect
		}
	}

	result := &ResolvedIPs{}
	for ip := range ipSet4 {
		result.IPv4 = append(result.IPv4, ip)
	}
	for ip := range ipSet6 {
		result.IPv6 = append(result.IPv6, ip)
	}
	sort.Strings(result.IPv4)
	sort.Strings(result.IPv6)

	if len(result.IPv4) == 0 && len(result.IPv6) == 0 {
		return nil, fmt.Errorf("no IPs resolved via configured DNS servers")
	}
	return result, nil
}

func queryDNSServerContext(ctx context.Context, domain, addr string, recordType uint16) ([]string, error) {
	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(domain), recordType)
	msg.RecursionDesired = true
	msg.SetEdns0(4096, false) // Disable DNS cookies

	udpClient := &dns.Client{Net: "udp"}
	resp, _, err := udpClient.ExchangeContext(ctx, msg, addr)
	if err != nil {
		return nil, err
	}

	if resp.Truncated {
		tcpClient := &dns.Client{Net: "tcp"}
		resp, _, err = tcpClient.ExchangeContext(ctx, msg, addr)
		if err != nil {
			return nil, err
		}
	}

	var ips []string
	for _, answer := range resp.Answer {
		switch recordType {
		case dns.TypeA:
			if a, ok := answer.(*dns.A); ok {
				ips = append(ips, a.A.String())
			}
		case dns.TypeAAAA:
			if a, ok := answer.(*dns.AAAA); ok {
				ips = append(ips, a.AAAA.String())
			}
		}
	}
	return ips, nil
}

func ResolveDomainIpv4(domain string, dnsServers []string) ([]string, error) {
	r, err := ResolveDomain(domain, dnsServers)
	if err != nil {
		return nil, err
	}
	if len(r.IPv4) == 0 {
		return nil, fmt.Errorf("no A records found for %s", domain)
	}
	return r.IPv4, nil
}

// dnsServerAddr joins a configured resolver IP with the DNS port. IPv6
// literals must be bracketed, which plain string concatenation does not do.
// Explicit host:port entries are passed through unchanged.
func dnsServerAddr(server string) string {
	if _, _, err := net.SplitHostPort(server); err == nil {
		return server
	}
	return net.JoinHostPort(server, "53")
}

func queryDNSServer(domain, server string, recordType uint16) ([]string, error) {
	var ips []string

	udpClient := &dns.Client{
		Net:     "udp",
		Timeout: 5 * time.Second,
	}

	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(domain), recordType)
	msg.RecursionDesired = true
	msg.SetEdns0(4096, false) // Disable DNS cookies

	resp, _, err := udpClient.Exchange(msg, server)
	if err != nil {
		return nil, fmt.Errorf("UDP query failed: %w", err)
	}

	if resp.Truncated {
		tcpClient := &dns.Client{
			Net:     "tcp",
			Timeout: 10 * time.Second,
		}
		resp, _, err = tcpClient.Exchange(msg, server)
		if err != nil {
			return nil, fmt.Errorf("TCP retry failed: %w", err)
		}
	}

	for _, answer := range resp.Answer {
		switch recordType {
		case dns.TypeA:
			if a, ok := answer.(*dns.A); ok {
				ips = append(ips, a.A.String())
			}
		case dns.TypeAAAA:
			if a, ok := answer.(*dns.AAAA); ok {
				ips = append(ips, a.AAAA.String())
			}
		}
	}

	return ips, nil
}

func ResolveDomainSystem(domain string) (*ResolvedIPs, error) {
	ips, err := net.LookupIP(domain)
	if err != nil {
		return nil, err
	}

	result := &ResolvedIPs{}
	for _, ip := range ips {
		if ip.To4() != nil {
			result.IPv4 = append(result.IPv4, ip.String())
		} else if ip.To16() != nil {
			result.IPv6 = append(result.IPv6, ip.String())
		}
	}

	if len(result.IPv4) == 0 && len(result.IPv6) == 0 {
		return result, fmt.Errorf("no IPs found for domain: %s", domain)
	}

	return result, nil
}
