package netutil

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.1.1",
		"169.254.169.254", // cloud metadata
		"100.64.0.1",      // CGNAT
		"100.127.255.254", // CGNAT upper bound
		"fc00::1",         // IPv6 ULA
		"fd12:3456::1",    // IPv6 ULA
		"fe80::1",         // IPv6 link-local
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if !IsBlockedIP(ip) {
			t.Errorf("expected IP %s to be blocked", raw)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if IsBlockedIP(ip) {
			t.Errorf("expected public IP %s to be allowed", raw)
		}
	}
}

func TestSSRFSafeClient_BlocksLoopbackAndDNSRebinding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSSRFSafeClient(2 * time.Second)
	if _, err := client.Get(srv.URL); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected ErrBlockedWebhookTarget against loopback server %s, got %v", srv.URL, err)
	}

	// Simulate DNS lookup returning metadata IP 169.254.169.254 for a seemingly public domain
	rebindClient := NewSSRFSafeClientWithLookup(2*time.Second, func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}, false)
	if _, err := rebindClient.Get("https://hooks.example.com/webhook"); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected ErrBlockedWebhookTarget for DNS resolving to metadata IP, got %v", err)
	}

	// Simulate DNS returning CGNAT 100.64.1.2 alongside a public IP -> must reject all
	mixedClient := NewSSRFSafeClientWithLookup(2*time.Second, func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("93.184.216.34")},
			{IP: net.ParseIP("100.64.1.2")},
		}, nil
	}, false)
	if _, err := mixedClient.Get("https://hooks.example.com/webhook"); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected ErrBlockedWebhookTarget for mixed public+CGNAT DNS answer, got %v", err)
	}
}

func TestSSRFSafeClient_BlocksRedirectToInternalTarget(t *testing.T) {
	client := NewSSRFSafeClient(2 * time.Second)
	req, _ := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err := client.CheckRedirect(req, []*http.Request{req}); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected CheckRedirect to block metadata URL, got %v", err)
	}

	reqLocal, _ := http.NewRequest(http.MethodGet, "https://backend.backend.svc.cluster.local/v1/internal", nil)
	if err := client.CheckRedirect(reqLocal, []*http.Request{reqLocal}); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected CheckRedirect to block cluster-local URL, got %v", err)
	}
}
