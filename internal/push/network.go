package push

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var errEndpoint = errors.New("unsupported push endpoint")

type ipResolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Providers are a deliberately bounded trust boundary. Operator-configured
// webhook and ntfy URLs have a separate policy and may use private addresses.
func supportedHost(host string) bool {
	host = strings.ToLower(host)
	return host == "fcm.googleapis.com" || host == "updates.push.services.mozilla.com" ||
		strings.HasSuffix(host, ".push.services.mozilla.com") || strings.HasSuffix(host, ".push.apple.com") ||
		strings.HasSuffix(host, ".notify.windows.com")
}

func endpointURL(raw string) (*url.URL, error) {
	if len(raw) > 4096 {
		return nil, errEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Hostname() == "" ||
		(u.Port() != "" && u.Port() != "443") || !supportedHost(u.Hostname()) || strings.ContainsAny(raw, "\r\n\x00") {
		return nil, errEndpoint
	}
	return u, nil
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.Zone() != "" {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func resolveProvider(ctx context.Context, resolver ipResolver, host string) ([]netip.Addr, error) {
	if !supportedHost(host) {
		return nil, errEndpoint
	}
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, errors.New("push provider DNS unavailable")
	}
	if len(addresses) == 0 {
		return nil, errors.New("push provider DNS unavailable")
	}
	for _, ip := range addresses {
		if !publicIP(ip) {
			return nil, errEndpoint
		}
	}
	return addresses, nil
}

func validateEndpoint(ctx context.Context, resolver ipResolver, raw string) error {
	u, err := endpointURL(raw)
	if err != nil {
		return err
	}
	_, err = resolveProvider(ctx, resolver, u.Hostname())
	return err
}

func providerHTTPClient(resolver ipResolver) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConns: 16, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxResponseHeaderBytes: 16 << 10,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil || port != "443" {
				return nil, errEndpoint
			}
			addresses, err := resolveProvider(ctx, resolver, host)
			if err != nil {
				return nil, err
			}
			// Dial the validated address itself: never perform a second DNS lookup
			// between validation and connection. TLS still verifies the original host.
			for _, ip := range addresses {
				connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return connection, nil
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("push provider connection unavailable")
		},
	}
	return &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
