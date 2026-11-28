package controller

import (
	"context"
	"fmt"
	"net/netip"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=networks,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=networks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=networks/finalizers,verbs=update

// NetworkKind maps Network to the UniFi "networkconf" collection.
type NetworkKind struct{}

// NewNetworkReconciler returns the Network reconciler.
func NewNetworkReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.Network] {
	return &ManagedReconciler[*unifiv1alpha1.Network]{Client: c, Kind: NetworkKind{}}
}

func (NetworkKind) Name() string                                     { return "network" }
func (NetworkKind) Collection() string                               { return "networkconf" }
func (NetworkKind) New() *unifiv1alpha1.Network                      { return &unifiv1alpha1.Network{} }
func (NetworkKind) NewList() client.ObjectList                       { return &unifiv1alpha1.NetworkList{} }
func (NetworkKind) Watches() map[string]client.Object                { return nil }
func (NetworkKind) Dependencies(*unifiv1alpha1.Network) []Dependency { return nil }

func (NetworkKind) Desired(_ context.Context, _ client.Client, _ *unifi.Client, n *unifiv1alpha1.Network) (*Desired, error) {
	s := n.Spec
	purpose := or(s.Purpose, "corporate")
	f := unifi.Object{
		"name":          or(s.Name, n.Name),
		"purpose":       purpose,
		"enabled":       true,
		"networkgroup":  or(s.NetworkGroup, "LAN"),
		"igmp_snooping": s.IGMPSnooping,
		"vlan_enabled":  s.VLAN != nil,
	}
	if s.VLAN != nil {
		f["vlan"] = *s.VLAN
	}
	// Only managed when set: some networks (e.g. on Network 11) don't carry it.
	if s.InternetAccess != nil {
		f["internet_access_enabled"] = *s.InternetAccess
	}
	if purpose == "vlan-only" {
		if s.VLAN == nil {
			return nil, invalidSpec("vlan is required when purpose is vlan-only")
		}
		return &Desired{Fields: f}, nil
	}

	prefix, err := netip.ParsePrefix(s.Subnet)
	if err != nil || !prefix.Addr().Is4() {
		return nil, invalidSpec("subnet %q must be an IPv4 gateway/prefix such as 192.168.20.1/24", s.Subnet)
	}
	f["ip_subnet"] = s.Subnet
	f["domain_name"] = s.DomainName

	dhcp := s.DHCP
	if dhcp == nil {
		dhcp = &unifiv1alpha1.NetworkDHCP{}
	}
	enabled := defaultTrue(dhcp.Enabled)
	f["dhcpd_enabled"] = enabled
	if enabled {
		start, stop, err := dhcpRange(prefix, dhcp.Start, dhcp.Stop)
		if err != nil {
			return nil, invalidSpec("%s", err)
		}
		f["dhcpd_start"], f["dhcpd_stop"] = start, stop
		if dhcp.LeaseTime != nil {
			f["dhcpd_leasetime"] = *dhcp.LeaseTime
		}
		f["dhcpd_dns_enabled"] = len(dhcp.DNSServers) > 0
		for i := range 4 {
			v := ""
			if i < len(dhcp.DNSServers) {
				v = dhcp.DNSServers[i]
			}
			f[fmt.Sprintf("dhcpd_dns_%d", i+1)] = v
		}
	}
	return &Desired{Fields: f}, nil
}

// dhcpRange validates an explicit range or derives UniFi's default
// (gateway+5 .. broadcast-1) from the subnet.
func dhcpRange(p netip.Prefix, start, stop string) (string, string, error) {
	network := p.Masked()
	if p.Bits() > 29 {
		return "", "", fmt.Errorf("subnet %s is too small for DHCP", p)
	}
	in := func(name, v string) (netip.Addr, error) {
		a, err := netip.ParseAddr(v)
		if err != nil || !network.Contains(a) {
			return a, fmt.Errorf("dhcp.%s %q is not inside %s", name, v, network)
		}
		return a, nil
	}
	var s, e netip.Addr
	var err error
	if start != "" {
		if s, err = in("start", start); err != nil {
			return "", "", err
		}
	} else {
		s = p.Addr()
		for range 5 {
			s = s.Next()
		}
		if !network.Contains(s) {
			s = network.Addr().Next().Next()
		}
	}
	if stop != "" {
		if e, err = in("stop", stop); err != nil {
			return "", "", err
		}
	} else {
		// last usable host = broadcast - 1
		b := network.Addr().As4()
		host := uint32(1)<<(32-p.Bits()) - 1
		v := (uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])) | host
		v--
		e = netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
	}
	if e.Less(s) {
		return "", "", fmt.Errorf("dhcp range %s-%s is empty", s, e)
	}
	return s.String(), e.String(), nil
}
