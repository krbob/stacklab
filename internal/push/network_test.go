package push

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"testing"
)

func TestProviderEndpointRejectsUntrustedHostsAndSyntax(t *testing.T) {
	for _, raw := range []string{
		"http://web.push.apple.com/x", "https://web.push.apple.com.evil.example/x", "https://push.apple.com/x",
		"https://web.push.apple.com@127.0.0.1/x", "https://user:pass@web.push.apple.com/x", "https://web.push.apple.com:444/x",
		"https://127.0.0.1/x", "https://[::1]/x", "https://web.push.apple.com/x#fragment", "https://web.push.apple.com./x",
	} {
		if _, err := endpointURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"https://web.push.apple.com/x", "https://fcm.googleapis.com/fcm/send/x", "https://updates.push.services.mozilla.com/wpush/v2/x", "https://db5.notify.windows.com/x"} {
		if _, err := endpointURL(raw); err != nil {
			t.Errorf("rejected %q: %v", raw, err)
		}
	}
}

func TestProviderDNSRejectsNonPublicAndMixedAddresses(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "192.0.2.1", "198.18.0.1", "224.0.0.1", "0.0.0.0", "::1", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2001:db8::1"} {
		t.Run(raw, func(t *testing.T) {
			resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(raw)}, nil
			})
			if err := validateEndpoint(context.Background(), resolver, "https://web.push.apple.com/x"); !errors.Is(err, errEndpoint) {
				t.Fatalf("accepted nonpublic %s: %v", raw, err)
			}
		})
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !publicIP(netip.MustParseAddr(raw)) {
			t.Errorf("rejected public %s", raw)
		}
	}
}

func TestProviderTransportRechecksDNSAtDialAndRefusesRedirects(t *testing.T) {
	lookups := 0
	resolver := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		lookups++
		if lookups == 1 {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	})
	if err := validateEndpoint(context.Background(), resolver, "https://web.push.apple.com/x"); err != nil {
		t.Fatal(err)
	}
	client := providerHTTPClient(resolver)
	transport := client.Transport.(*http.Transport)
	if _, err := transport.DialContext(context.Background(), "tcp", "web.push.apple.com:443"); !errors.Is(err, errEndpoint) {
		t.Fatalf("DNS rebinding allowed: %v", err)
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect allowed")
	}
	if transport.Proxy != nil {
		t.Fatal("environment proxy bypasses validated dial")
	}
}
