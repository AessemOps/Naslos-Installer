// Package config holds the installer inputs and their validation.
//
// The engine gathers these from the wizard (or CLI flags), validates them
// before doing anything to the node, and derives the values the chart and the
// machine-config template need.
package config

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// Input is the set of user-provided install inputs.
type Input struct {
	NodeIP        string   `json:"nodeIp"`
	Domain        string   `json:"domain"`
	Name          string   `json:"name,omitempty"` // advertised SMB/mDNS name; defaults to the domain's first label
	AdminUser     string   `json:"adminUser"`
	AdminPassword string   `json:"-"`
	AddResolver   bool     `json:"addResolver"`
	StaticCIDR    string   `json:"staticCidr,omitempty"`
	Gateway       string   `json:"gateway,omitempty"`
	DNSServers    []string `json:"dnsServers,omitempty"`
	NTPServers    []string `json:"ntpServers,omitempty"`
}

var (
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	uidRE   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]{0,31}$`)
	nameRE  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,14}$`)
)

// Validate checks every input before the engine touches the node.
func (in Input) Validate() error {
	ip := net.ParseIP(in.NodeIP)
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("node IP %q is not a valid IPv4 address", in.NodeIP)
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() ||
		ip.Equal(net.IPv4bcast) {
		return fmt.Errorf("node IP %q is not a unicast host address", in.NodeIP)
	}
	if in.Domain == "" {
		return errors.New("domain is required")
	}
	if strings.ContainsAny(in.Domain, " \t/:") {
		return fmt.Errorf("domain %q must be a bare hostname", in.Domain)
	}
	for _, label := range strings.Split(strings.ToLower(in.Domain), ".") {
		if !labelRE.MatchString(label) {
			return fmt.Errorf("domain %q has an invalid label %q", in.Domain, label)
		}
	}
	if !uidRE.MatchString(in.AdminUser) {
		return fmt.Errorf("admin user %q must start with a letter and contain only letters, digits, . _ -", in.AdminUser)
	}
	// The password is only needed when the admin step is pending (a resume
	// after that step must not demand a throwaway value). The engine checks
	// presence at that point; a non-empty value is still policy-checked here.
	if in.AdminPassword != "" {
		if err := ValidatePassword(in.AdminPassword); err != nil {
			return err
		}
	}
	name := in.ShortName()
	if name == "" || !nameRE.MatchString(name) {
		return fmt.Errorf("advertised name %q is not a valid NetBIOS name (max 15, letters/digits/-)", name)
	}
	if in.StaticCIDR != "" {
		cidrIP, ipNet, err := net.ParseCIDR(in.StaticCIDR)
		if err != nil || cidrIP.To4() == nil {
			return fmt.Errorf("static CIDR %q is not a valid IPv4 CIDR (e.g. 192.0.2.10/24)", in.StaticCIDR)
		}
		ones, bits := ipNet.Mask.Size()
		if bits != 32 || ones >= 31 {
			return fmt.Errorf("static CIDR %q prefix /%d must be /30 or shorter", in.StaticCIDR, ones)
		}
		netIP := ipNet.IP.To4()
		bcast := make(net.IP, 4)
		for i := range 4 {
			bcast[i] = netIP[i] | ^ipNet.Mask[i]
		}
		if cidrIP.Equal(netIP) || cidrIP.Equal(bcast) {
			return fmt.Errorf("static CIDR %q host address cannot be the network or broadcast address", in.StaticCIDR)
		}
		if !cidrIP.Equal(ip) {
			return fmt.Errorf("static CIDR %q host address must match node IP %s", in.StaticCIDR, in.NodeIP)
		}
		if in.Gateway == "" {
			return errors.New("gateway is required when static CIDR is set")
		}
		gw := net.ParseIP(in.Gateway)
		if gw == nil || gw.To4() == nil {
			return fmt.Errorf("gateway %q is not a valid IPv4 address", in.Gateway)
		}
		if gw.IsUnspecified() || gw.IsLoopback() || gw.IsMulticast() || gw.Equal(net.IPv4bcast) {
			return fmt.Errorf("gateway %q is not a usable unicast host address", in.Gateway)
		}
		if !ipNet.Contains(gw) {
			return fmt.Errorf("gateway %s is outside static subnet %s", in.Gateway, ipNet.String())
		}
		if gw.Equal(ip) {
			return fmt.Errorf("gateway %s cannot equal node IP %s", in.Gateway, in.NodeIP)
		}
		if gw.Equal(netIP) || gw.Equal(bcast) {
			return fmt.Errorf("gateway %s cannot be the subnet network or broadcast address", in.Gateway)
		}
	} else if in.Gateway != "" {
		return errors.New("static CIDR is required when gateway is set")
	}
	for _, dns := range in.DNSServers {
		dnsIP := net.ParseIP(strings.TrimSpace(dns))
		if dnsIP == nil || dnsIP.IsUnspecified() || dnsIP.IsLoopback() ||
			dnsIP.IsLinkLocalUnicast() || dnsIP.IsMulticast() ||
			dnsIP.IsLinkLocalMulticast() || dnsIP.IsInterfaceLocalMulticast() ||
			dnsIP.Equal(net.IPv4bcast) {
			return fmt.Errorf("DNS server %q is not a valid unicast IP address", dns)
		}
	}
	for _, ntp := range in.NTPServers {
		trimmed := strings.TrimSpace(ntp)
		if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
			return fmt.Errorf("NTP server %q is invalid", ntp)
		}
	}
	return nil
}

// ValidatePassword enforces Authelia's password policy.
func ValidatePassword(pw string) error {
	if len(pw) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	if len(pw) > 72 {
		return errors.New("password must be at most 72 characters")
	}
	var upper, lower, digit bool
	for _, r := range pw {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	if !upper || !lower || !digit {
		return errors.New("password must contain an uppercase letter, a lowercase letter and a digit")
	}
	return nil
}

// ShortName is the advertised name: the explicit Name, else the domain's first
// label (so `naslos.local` -> `naslos`). It is what feeds SMB_DISCOVERY_NAME and
// SMB_NETBIOS_NAME, and it must equal the Samba NetBIOS name (FR-SHR-08/10).
func (in Input) ShortName() string {
	if in.Name != "" {
		return in.Name
	}
	first := strings.SplitN(strings.ToLower(in.Domain), ".", 2)[0]
	if len(first) > 15 {
		first = first[:15]
	}
	return first
}

// NormalizedDomain returns the domain lowercased.
func (in Input) NormalizedDomain() string { return strings.ToLower(in.Domain) }

// Subnet24 returns the node's network CIDR: the explicit StaticCIDR's network
// when static networking is configured, otherwise the node IP's /24.
func (in Input) Subnet24() (string, error) {
	if in.StaticCIDR != "" {
		_, ipNet, err := net.ParseCIDR(in.StaticCIDR)
		if err != nil {
			return "", fmt.Errorf("static CIDR %q is invalid: %w", in.StaticCIDR, err)
		}
		return ipNet.String(), nil
	}
	ip := net.ParseIP(in.NodeIP)
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("node IP %q is not valid IPv4", in.NodeIP)
	}
	v4 := ip.To4()
	return fmt.Sprintf("%d.%d.%d.0/24", v4[0], v4[1], v4[2]), nil
}

// AutheliaURL is the first-login URL shown to the user.
func (in Input) AutheliaURL() string {
	return "https://" + in.NormalizedDomain() + "/authelia"
}
