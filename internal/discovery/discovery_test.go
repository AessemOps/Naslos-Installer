package discovery

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestCandidateIPsExpandsSlash24(t *testing.T) {
	ips := CandidateIPs([]string{"192.0.2"})
	if len(ips) != 254 {
		t.Fatalf("expected 254 host IPs, got %d", len(ips))
	}
	if ips[0] != "192.0.2.1" || ips[len(ips)-1] != "192.0.2.254" {
		t.Fatalf("unexpected range: %s .. %s", ips[0], ips[len(ips)-1])
	}
}

func TestIsPrivateOrCGNAT(t *testing.T) {
	for _, ip := range []string{"10.0.0.1", "172.16.5.2", "192.168.1.10", "100.64.0.1", "100.127.255.254"} {
		if !isPrivateOrCGNAT(net.ParseIP(ip).To4()) {
			t.Errorf("expected %s to be private/CGNAT", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "100.63.0.1", "100.128.0.1"} {
		if isPrivateOrCGNAT(net.ParseIP(ip).To4()) {
			t.Errorf("expected %s to be rejected as public", ip)
		}
	}
}

func TestScanReturnsContextErrorOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Scan(ctx, []string{"192.0.2.1", "192.0.2.2"}, 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected context error from cancelled Scan")
	}
}
