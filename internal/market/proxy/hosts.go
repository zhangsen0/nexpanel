package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// hostPolicy enforces the SSRF, scheme and allowlist rules for every URL
// hop and provides the dialer used by the HTTP transport.
type hostPolicy struct {
	allowed     []string
	trusted     []string
	resolver    IPResolver
	dialTimeout time.Duration
}

func newHostPolicy(opts DownloaderOptions) *hostPolicy {
	r := opts.Resolver
	if r == nil {
		r = net.DefaultResolver
	}
	return &hostPolicy{
		allowed:     normalizePatterns(opts.AllowedHosts),
		trusted:     normalizePatterns(opts.TrustedHosts),
		resolver:    r,
		dialTimeout: 15 * time.Second,
	}
}

func normalizePatterns(in []string) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		p = strings.ToLower(strings.TrimSpace(p))
		p = strings.TrimSuffix(p, ".")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func matchHost(host string, patterns []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, p := range patterns {
		if p == host {
			return true
		}
		if strings.HasPrefix(p, "*.") {
			suffix := p[1:] // ".example.com"
			if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				return true
			}
		}
	}
	return false
}

// validate checks scheme, credentials, host allowlist and DNS/IP policy.
func (p *hostPolicy) validate(ctx context.Context, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errs.Invalid("invalid URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errs.New(errs.DownloadFailed, "only https URLs are allowed")
	}
	if u.Opaque != "" || u.Host == "" {
		return nil, errs.New(errs.DownloadFailed, "URL must be an absolute https URL")
	}
	if u.User != nil {
		return nil, errs.New(errs.DownloadFailed, "URL credentials are not allowed")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.ContainsRune(host, '%') || strings.ContainsAny(host, " \t\r\n") {
		return nil, errs.New(errs.DownloadFailed, "invalid URL host")
	}
	if port := u.Port(); port != "" {
		// Port 0 and non-numeric ports are rejected by url.Parse/Port above.
		if port == "0" {
			return nil, errs.New(errs.DownloadFailed, "invalid URL port")
		}
	}
	// Explicitly trusted hosts bypass the public-IP restriction and the
	// allowlist; HTTPS and credential rules still apply.
	if matchHost(host, p.trusted) {
		return u, nil
	}
	if len(p.allowed) > 0 && !matchHost(host, p.allowed) {
		return nil, errs.New(errs.DownloadFailed, fmt.Sprintf("host %q is not in the allowlist", host))
	}
	ips, err := p.resolve(ctx, host)
	if err != nil {
		return nil, errs.New(errs.DownloadFailed, fmt.Sprintf("cannot resolve host %q", host))
	}
	if len(ips) == 0 {
		return nil, errs.New(errs.DownloadFailed, fmt.Sprintf("host %q resolved to no addresses", host))
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return nil, errs.New(errs.DownloadFailed, fmt.Sprintf("host %q resolves to a disallowed address", host))
		}
	}
	return u, nil
}

func (p *hostPolicy) resolve(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := p.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			ips = append(ips, a.IP)
		}
	}
	return ips, nil
}

// dialContext resolves and validates addresses immediately before dialing,
// preventing DNS rebinding from bypassing ValidateURL. Trusted hosts may
// resolve to private addresses; everyone else must resolve exclusively to
// public addresses.
func (p *hostPolicy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := p.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for host %q", host)
	}
	trusted := matchHost(host, p.trusted)
	if !trusted {
		for _, ip := range ips {
			if !isPublicIP(ip) {
				return nil, fmt.Errorf("host %q resolves to a disallowed address", host)
			}
		}
	}
	d := &net.Dialer{Timeout: p.dialTimeout, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no dialable address")
	}
	return nil, lastErr
}

var (
	cgnat     = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	thisNet   = &net.IPNet{IP: net.IPv4(0, 0, 0, 0), Mask: net.CIDRMask(8, 32)}
	ietfProto = &net.IPNet{IP: net.IPv4(192, 0, 0, 0), Mask: net.CIDRMask(24, 32)}
	docNet1   = &net.IPNet{IP: net.IPv4(192, 0, 2, 0), Mask: net.CIDRMask(24, 32)}
	docNet2   = &net.IPNet{IP: net.IPv4(198, 51, 100, 0), Mask: net.CIDRMask(24, 32)}
	docNet3   = &net.IPNet{IP: net.IPv4(203, 0, 113, 0), Mask: net.CIDRMask(24, 32)}
	benchmark = &net.IPNet{IP: net.IPv4(198, 18, 0, 0), Mask: net.CIDRMask(15, 32)}
	futureNet = &net.IPNet{IP: net.IPv4(240, 0, 0, 0), Mask: net.CIDRMask(4, 32)}
	docNetV6  = &net.IPNet{IP: net.ParseIP("2001:db8::"), Mask: net.CIDRMask(32, 128)}
)

// isPublicIP reports whether ip is a globally routable unicast address that
// is not loopback, private, link-local, CGNAT, benchmarking, documentation,
// multicast, unspecified or otherwise reserved.
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if ip.To16() == nil {
		return false
	}
	if !ip.IsGlobalUnicast() {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		for _, n := range []*net.IPNet{cgnat, thisNet, ietfProto, docNet1, docNet2, docNet3, benchmark, futureNet} {
			if n.Contains(v4) {
				return false
			}
		}
		return true
	}
	// IPv6: reject documentation prefix, IPv4-compatible/mapped handled by
	// To4 above, and NAT64 well-known prefix is not accepted as public.
	if docNetV6.Contains(ip) {
		return false
	}
	return true
}
