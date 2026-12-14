package netutil

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	ErrBlockedWebhookTarget = errors.New("webhook target is blocked by SSRF policy")
	ErrTooManyRedirects     = errors.New("stopped after 5 redirects")
)

var (
	_, cidrCGNAT, _       = net.ParseCIDR("100.64.0.0/10")
	_, cidrULA, _         = net.ParseCIDR("fc00::/7")
	_, cidrBenchmark, _   = net.ParseCIDR("198.18.0.0/15")
	_, cidrIETFProto, _   = net.ParseCIDR("192.0.0.0/24")
	_, cidrTestNet1, _    = net.ParseCIDR("192.0.2.0/24")
	_, cidrTestNet2, _    = net.ParseCIDR("198.51.100.0/24")
	_, cidrTestNet3, _    = net.ParseCIDR("203.0.113.0/24")
	_, cidrReservedV4, _  = net.ParseCIDR("240.0.0.0/4")
	_, cidrDocV6, _       = net.ParseCIDR("2001:db8::/32")
	_, cidrDiscardV6, _   = net.ParseCIDR("100::/64")
	_, cidrLinkLocalV4, _ = net.ParseCIDR("169.254.0.0/16")
	_, cidrLinkLocalV6, _ = net.ParseCIDR("fe80::/10")
)

// IsBlockedIP returns true if ip belongs to loopback, RFC1918 private, link-local / cloud metadata,
// CGNAT (100.64.0.0/10), IPv6 ULA (fc00::/7), multicast, unspecified, or reserved ranges.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	if ip.Equal(net.IPv4bcast) {
		return true
	}
	for _, block := range []*net.IPNet{
		cidrCGNAT,
		cidrULA,
		cidrBenchmark,
		cidrIETFProto,
		cidrTestNet1,
		cidrTestNet2,
		cidrTestNet3,
		cidrReservedV4,
		cidrDocV6,
		cidrDiscardV6,
		cidrLinkLocalV4,
		cidrLinkLocalV6,
	} {
		if block != nil && block.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateWebhookURL checks URL scheme, host syntax, forbidden suffixes, and literal IPs.
// When requireHTTPS is true, only https:// URLs are permitted.
func ValidateWebhookURL(rawURL string, requireHTTPS bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("%w: invalid URL", ErrBlockedWebhookTarget)
	}
	scheme := strings.ToLower(u.Scheme)
	if requireHTTPS {
		if scheme != "https" {
			return fmt.Errorf("%w: scheme must be https", ErrBlockedWebhookTarget)
		}
	} else if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: scheme must be http or https", ErrBlockedWebhookTarget)
	}
	if u.Host == "" {
		return fmt.Errorf("%w: missing host", ErrBlockedWebhookTarget)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" ||
		host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".svc") ||
		strings.HasSuffix(host, ".svc.cluster.local") {
		return fmt.Errorf("%w: forbidden host %q", ErrBlockedWebhookTarget, host)
	}
	if ip := net.ParseIP(host); ip != nil && IsBlockedIP(ip) {
		return fmt.Errorf("%w: blocked IP %s", ErrBlockedWebhookTarget, ip.String())
	}
	return nil
}

// LookupFunc resolves hostnames to IP addresses (injectable for tests).
type LookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// NewSSRFSafeTransport returns an *http.Transport whose DialContext resolves DNS, rejects any
// private/loopback/link-local/metadata/CGNAT/ULA IPs, and dials the verified IP directly to
// eliminate DNS rebinding TOCTOU races.
func NewSSRFSafeTransport(lookup LookupFunc) *http.Transport {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy: nil, // Never bypass SSRF validation via HTTP_PROXY
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrBlockedWebhookTarget, err)
			}
			cleanHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
			if cleanHost == "localhost" ||
				strings.HasSuffix(cleanHost, ".localhost") ||
				strings.HasSuffix(cleanHost, ".local") ||
				strings.HasSuffix(cleanHost, ".internal") ||
				strings.HasSuffix(cleanHost, ".svc.cluster.local") {
				return nil, fmt.Errorf("%w: forbidden host %q", ErrBlockedWebhookTarget, cleanHost)
			}

			var candidateIPs []net.IP
			if parsedIP := net.ParseIP(cleanHost); parsedIP != nil {
				if IsBlockedIP(parsedIP) {
					return nil, fmt.Errorf("%w: blocked IP %s", ErrBlockedWebhookTarget, parsedIP.String())
				}
				candidateIPs = []net.IP{parsedIP}
			} else {
				addrs, lookupErr := lookup(ctx, cleanHost)
				if lookupErr != nil {
					return nil, lookupErr
				}
				if len(addrs) == 0 {
					return nil, fmt.Errorf("%w: no DNS records for %q", ErrBlockedWebhookTarget, cleanHost)
				}
				// Reject if ANY resolved IP is blocked to prevent mixed public/private DNS bypasses.
				for _, a := range addrs {
					if IsBlockedIP(a.IP) {
						return nil, fmt.Errorf("%w: host %q resolved to blocked IP %s", ErrBlockedWebhookTarget, cleanHost, a.IP.String())
					}
					candidateIPs = append(candidateIPs, a.IP)
				}
			}

			var lastErr error
			for _, ip := range candidateIPs {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr == nil {
				lastErr = ErrBlockedWebhookTarget
			}
			return nil, lastErr
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewSSRFSafeClient builds an HTTP client that blocks SSRF on initial requests, DNS resolution,
// and all HTTP redirects.
func NewSSRFSafeClient(timeout time.Duration) *http.Client {
	return NewSSRFSafeClientWithLookup(timeout, nil, false)
}

// NewSSRFSafeClientWithLookup builds an SSRF-safe HTTP client with an optional custom DNS lookup
// and optional HTTPS-only enforcement.
func NewSSRFSafeClientWithLookup(timeout time.Duration, lookup LookupFunc, requireHTTPS bool) *http.Client {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewSSRFSafeTransport(lookup),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return ErrTooManyRedirects
			}
			if err := ValidateWebhookURL(req.URL.String(), requireHTTPS); err != nil {
				return err
			}
			return nil
		},
	}
}
