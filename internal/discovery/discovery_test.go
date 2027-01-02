package discovery

import "testing"

func TestCandidateIPsExpandsSlash24(t *testing.T) {
	ips := CandidateIPs([]string{"192.0.2"})
	if len(ips) != 254 {
		t.Fatalf("expected 254 host IPs, got %d", len(ips))
	}
	if ips[0] != "192.0.2.1" || ips[len(ips)-1] != "192.0.2.254" {
		t.Fatalf("unexpected range: %s .. %s", ips[0], ips[len(ips)-1])
	}
}
