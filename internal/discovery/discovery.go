// Package discovery scans local IPv4 subnets for Talos maintenance-mode nodes
// listening on port 50000 and returns their TLS certificate SHA-256
// fingerprints.
package discovery

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/AessemOps/Naslos-Installer/internal/talosclient"
)

// Node is a discovered Talos maintenance-mode endpoint on the local LAN.
type Node struct {
	IP          string `json:"ip"`
	Fingerprint string `json:"fingerprint"`
}

func isPrivateOrCGNAT(v4 net.IP) bool {
	if v4.IsPrivate() {
		return true
	}
	// RFC 6598 Shared Address Space (100.64.0.0/10, e.g. Tailscale/CGNAT).
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

// LocalSubnets24 returns unique /24 prefixes (e.g. "192.168.1") for active
// private/CGNAT IPv4 interfaces on the host (excluding loopback, link-local,
// and globally routable public subnets).
func LocalSubnets24() ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	var prefixes []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || !isPrivateOrCGNAT(v4) {
				continue
			}
			prefix := fmt.Sprintf("%d.%d.%d", v4[0], v4[1], v4[2])
			if _, dup := seen[prefix]; !dup {
				seen[prefix] = struct{}{}
				prefixes = append(prefixes, prefix)
			}
		}
	}
	sort.Strings(prefixes)
	return prefixes, nil
}

// CandidateIPs expands /24 prefixes into host IPv4 addresses (.1..254).
func CandidateIPs(prefixes []string) []string {
	out := make([]string, 0, len(prefixes)*254)
	for _, p := range prefixes {
		for host := 1; host <= 254; host++ {
			out = append(out, fmt.Sprintf("%s.%d", p, host))
		}
	}
	return out
}

// Scan probes all candidateIPs on TCP :50000 with bounded concurrency and
// returns every node that presents a TLS certificate. If ctx is cancelled or
// exceeds its deadline before all candidates are probed, Scan returns any
// nodes discovered so far along with ctx.Err().
func Scan(ctx context.Context, candidateIPs []string, perHostTimeout time.Duration) ([]Node, error) {
	if perHostTimeout <= 0 {
		perHostTimeout = 750 * time.Millisecond
	}
	const workers = 32
	jobs := make(chan string, workers)
	var (
		mu    sync.Mutex
		found []Node
		wg    sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ip := range jobs {
				if ctx.Err() != nil {
					return
				}
				probeCtx, cancel := context.WithTimeout(ctx, perHostTimeout)
				fp, err := talosclient.ProbeMaintenanceFingerprint(probeCtx, ip)
				cancel()
				if err == nil && fp != "" {
					mu.Lock()
					found = append(found, Node{IP: ip, Fingerprint: fp})
					mu.Unlock()
				}
			}
		}()
	}
dispatch:
	for _, ip := range candidateIPs {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- ip:
		}
	}
	close(jobs)
	wg.Wait()
	sort.Slice(found, func(i, j int) bool { return found[i].IP < found[j].IP })
	if err := ctx.Err(); err != nil {
		return found, err
	}
	return found, nil
}
