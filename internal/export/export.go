// Package export turns an existing UniFi configuration into unifi-operator
// resources, so a running network can be brought under GitOps by adoption.
//
// Every generated resource uses the object's exact UniFi name (so the operator
// adopts it instead of creating a duplicate), and is checked by running it
// back through the operator's own Desired() logic against the live object:
// any field Manage mode would change is reported. Objects the CRDs can't
// represent faithfully are skipped with a reason.
package export

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/controller"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// Options control the generated resources.
type Options struct {
	Namespace      string
	ControllerRef  string
	Mode           unifiv1alpha1.ManagementMode
	DeletionPolicy unifiv1alpha1.DeletionPolicy
}

// Skip is a UniFi object that was not exported.
type Skip struct {
	Collection, Name, Reason string
}

// Item is one exported resource with the result of its round-trip check.
type Item struct {
	Object  client.Object
	ID      string
	Pending []string
	// Secrets are fields left out (and so unmanaged) because they hold secrets.
	Secrets []string
	live    unifi.Object
}

// Result is everything Export found.
type Result struct {
	Networks     []Item
	WiFi         []Item
	PortForwards []Item
	NATRules     []Item
	Zones        []Item
	Policies     []Item
	Reservations []Item
	Devices      []Item
	Settings     []Item
	Objects      []Item
	Skipped      []Skip
}

var (
	portPattern = regexp.MustCompile(`^[0-9]+([-,][0-9]+)*$`)
	subnetRe    = regexp.MustCompile(`^[0-9.]+/[0-9]{1,2}$`)
	ipRe        = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)
	macRe       = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	keyRe       = regexp.MustCompile(`^[a-z0-9_]+$`)
	dnsRecordRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	nonDNS      = regexp.MustCompile(`[^a-z0-9]+`)
)

func str(o unifi.Object, k string) string {
	switch v := o[k].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%d", int64(v))
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func boolean(o unifi.Object, k string) bool { b, _ := o[k].(bool); return b }

func ptr[T any](v T) *T { return &v }

// names hands out unique DNS-1123 names per kind.
type names map[string]bool

func (n names) take(display, fallback string) string {
	base := strings.Trim(nonDNS.ReplaceAllString(strings.ToLower(display), "-"), "-")
	if base == "" {
		base = fallback
	}
	if len(base) > 55 {
		base = strings.TrimRight(base[:55], "-")
	}
	name := base
	for i := 2; n[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	n[name] = true
	return name
}

func (o Options) managed() unifiv1alpha1.ManagedSpec {
	return unifiv1alpha1.ManagedSpec{
		ControllerRef:  unifiv1alpha1.LocalObjectReference{Name: o.ControllerRef},
		DeletionPolicy: o.DeletionPolicy,
		Mode:           o.Mode,
	}
}

func (o Options) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: o.Namespace}
}

// Export reads the site's whole configuration from uc: networks, WiFi
// networks, port forwards, DHCP reservations, devices, site settings, and the
// other REST collections (as UnifiObject). Objects a typed kind can't
// represent fall back to UnifiObject, so nothing is left out.
func Export(ctx context.Context, uc *unifi.Client, opts Options) (*Result, error) {
	res := &Result{}
	nets, err := uc.List(ctx, "networkconf")
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	wlans, err := uc.List(ctx, "wlanconf")
	if err != nil {
		return nil, fmt.Errorf("listing WiFi networks: %w", err)
	}
	pfwds, err := uc.List(ctx, "portforward")
	if err != nil {
		return nil, fmt.Errorf("listing port forwards: %w", err)
	}
	clients, err := uc.List(ctx, "user")
	if err != nil {
		return nil, fmt.Errorf("listing clients: %w", err)
	}
	for _, l := range [][]unifi.Object{nets, wlans, pfwds} {
		sort.Slice(l, func(i, j int) bool { return l[i].Name() < l[j].Name() })
	}
	sort.Slice(clients, func(i, j int) bool { return clientLabel(clients[i]) < clientLabel(clients[j]) })

	netNames, netByID := names{}, map[string]string{} // UniFi id -> k8s name
	objNames := names{}
	for _, o := range nets {
		n, _ := toNetwork(o, opts, netNames)
		if n == nil {
			res.addObject("networkconf", o, opts, objNames)
			continue
		}
		netByID[o.ID()] = n.Name
		res.Networks = append(res.Networks, Item{Object: n, ID: o.ID(), live: o})
	}
	netNameByID := map[string]string{}
	for _, o := range nets {
		netNameByID[o.ID()] = o.Name()
	}
	wifiNames := names{}
	for _, o := range wlans {
		w, _ := toWiFi(o, opts, wifiNames, netByID, netNameByID)
		if w == nil {
			res.addObject("wlanconf", o, opts, objNames)
			continue
		}
		res.WiFi = append(res.WiFi, Item{Object: w, ID: o.ID(), live: o})
	}
	pfNames := names{}
	for _, o := range pfwds {
		p, _ := toPortForward(o, opts, pfNames)
		if p == nil {
			res.addObject("portforward", o, opts, objNames)
			continue
		}
		res.PortForwards = append(res.PortForwards, Item{Object: p, ID: o.ID(), live: o})
	}
	res.exportNAT(ctx, uc, opts, netNameByID)
	res.exportFirewall(ctx, uc, opts, netNameByID)

	resvNames := names{}
	for _, o := range clients {
		if !boolean(o, "use_fixedip") {
			continue
		}
		d, reason := toReservation(o, opts, resvNames)
		if d == nil {
			res.Skipped = append(res.Skipped, Skip{"user", clientLabel(o), reason})
			continue
		}
		res.Reservations = append(res.Reservations, Item{Object: d, ID: o.ID(), live: o})
	}
	if err := res.exportRest(ctx, uc, opts, objNames); err != nil {
		return nil, err
	}

	if err := roundTrip(ctx, uc, res); err != nil {
		return nil, err
	}
	return res, nil
}

func toNetwork(o unifi.Object, opts Options, used names) (*unifiv1alpha1.Network, string) {
	purpose := str(o, "purpose")
	if !slices.Contains([]string{"corporate", "guest", "vlan-only"}, purpose) {
		return nil, fmt.Sprintf("purpose %q is not supported (corporate, guest, vlan-only)", purpose)
	}
	if e, ok := o["enabled"].(bool); ok && !e {
		return nil, "disabled (Network has no enabled field yet)"
	}
	spec := unifiv1alpha1.NetworkSpec{ManagedSpec: opts.managed(), Name: o.Name(), Purpose: purpose}
	if boolean(o, "vlan_enabled") {
		var v int32
		if _, err := fmt.Sscan(str(o, "vlan"), &v); err != nil || v < 2 || v > 4009 {
			return nil, fmt.Sprintf("VLAN %q is outside 2-4009", str(o, "vlan"))
		}
		spec.VLAN = &v
	} else if purpose == "vlan-only" {
		return nil, "vlan-only network without a VLAN id"
	}
	if g := str(o, "networkgroup"); g != "" && g != "LAN" {
		spec.NetworkGroup = g
	}
	spec.IGMPSnooping = boolean(o, "igmp_snooping")
	if v, ok := o["internet_access_enabled"].(bool); ok {
		spec.InternetAccess = ptr(v)
	}
	if purpose != "vlan-only" {
		spec.Subnet = str(o, "ip_subnet")
		if !subnetRe.MatchString(spec.Subnet) {
			return nil, fmt.Sprintf("subnet %q is not an IPv4 gateway/prefix", spec.Subnet)
		}
		spec.DomainName = str(o, "domain_name")
		dhcp := &unifiv1alpha1.NetworkDHCP{}
		if !boolean(o, "dhcpd_enabled") {
			dhcp.Enabled = ptr(false)
		} else {
			dhcp.Start, dhcp.Stop = str(o, "dhcpd_start"), str(o, "dhcpd_stop")
			if lt := str(o, "dhcpd_leasetime"); lt != "" {
				var v int32
				if _, err := fmt.Sscan(lt, &v); err == nil && v >= 60 {
					dhcp.LeaseTime = &v
				}
			}
			if boolean(o, "dhcpd_dns_enabled") {
				for i := 1; i <= 4; i++ {
					if d := str(o, fmt.Sprintf("dhcpd_dns_%d", i)); d != "" {
						dhcp.DNSServers = append(dhcp.DNSServers, d)
					}
				}
			}
		}
		spec.DHCP = dhcp
	}
	n := &unifiv1alpha1.Network{ObjectMeta: opts.meta(used.take(o.Name(), "network")), Spec: spec}
	n.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("Network"))
	return n, ""
}

func toWiFi(o unifi.Object, opts Options, used names, netByID, netNameByID map[string]string) (
	*unifiv1alpha1.WirelessNetwork, string) {
	security := str(o, "security")
	if security != "wpapsk" && security != "open" {
		return nil, fmt.Sprintf("security %q is not supported (wpapsk, open)", security)
	}
	if len(o.Name()) > 32 {
		return nil, "SSID longer than 32 characters"
	}
	spec := unifiv1alpha1.WirelessNetworkSpec{
		ManagedSpec: opts.managed(), Name: o.Name(), Security: security,
		Hidden: boolean(o, "hide_ssid"), Guest: boolean(o, "is_guest"), ClientIsolation: boolean(o, "l2_isolation"),
	}
	if e, ok := o["enabled"].(bool); ok && !e {
		spec.Enabled = ptr(false)
	}
	if security == "wpapsk" {
		switch {
		case boolean(o, "wpa3_support") && boolean(o, "wpa3_transition"):
			spec.WPAMode = "wpa2-wpa3"
		case boolean(o, "wpa3_support"):
			spec.WPAMode = "wpa3"
		default:
			spec.WPAMode = "wpa2"
		}
	}
	if b := str(o, "wlan_band"); slices.Contains([]string{"both", "2g", "5g"}, b) {
		spec.Band = b
	}
	if id := str(o, "networkconf_id"); id != "" {
		if k8s, ok := netByID[id]; ok {
			spec.NetworkRef = &unifiv1alpha1.LocalObjectReference{Name: k8s}
		} else if n := netNameByID[id]; n != "" {
			spec.NetworkName = n
		}
	}
	w := &unifiv1alpha1.WirelessNetwork{ObjectMeta: opts.meta(used.take(o.Name(), "wifi")), Spec: spec}
	w.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("WirelessNetwork"))
	return w, ""
}

func toPortForward(o unifi.Object, opts Options, used names) (*unifiv1alpha1.PortForward, string) {
	proto := str(o, "proto")
	if !slices.Contains([]string{"tcp", "udp", "tcp_udp"}, proto) {
		return nil, fmt.Sprintf("protocol %q is not supported (tcp, udp, tcp_udp)", proto)
	}
	wan, fwdPort := str(o, "dst_port"), str(o, "fwd_port")
	if !portPattern.MatchString(wan) {
		return nil, fmt.Sprintf("WAN port %q is not a port, range or list", wan)
	}
	if fwdPort != "" && !portPattern.MatchString(fwdPort) {
		return nil, fmt.Sprintf("forward port %q is not a port, range or list", fwdPort)
	}
	iface := str(o, "pfwd_interface")
	if iface == "" {
		iface = "wan"
	}
	if !slices.Contains([]string{"wan", "wan2", "both"}, iface) {
		return nil, fmt.Sprintf("WAN interface %q is not supported (wan, wan2, both)", iface)
	}
	spec := unifiv1alpha1.PortForwardSpec{
		ManagedSpec: opts.managed(), Name: o.Name(), Protocol: proto,
		WANPort: wan, ForwardIP: str(o, "fwd"), Log: boolean(o, "log"),
	}
	if spec.ForwardIP == "" {
		return nil, "no forward IP"
	}
	if fwdPort != "" && fwdPort != wan {
		spec.ForwardPort = fwdPort
	}
	if src := str(o, "src"); src != "" && src != "any" {
		spec.Source = src
	}
	if iface != "wan" {
		spec.WANInterface = iface
	}
	if e, ok := o["enabled"].(bool); ok && !e {
		spec.Enabled = ptr(false)
	}
	p := &unifiv1alpha1.PortForward{ObjectMeta: opts.meta(used.take(o.Name(), "portforward")), Spec: spec}
	p.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("PortForward"))
	return p, ""
}

// exportNAT exports the site's own NAT rules (v2 API). Controllers without
// the v2 NAT endpoint (older or standalone ones) are noted and skipped.
func (r *Result) exportNAT(ctx context.Context, uc *unifi.Client, opts Options, netNameByID map[string]string) {
	rules, err := uc.V2("nat").List(ctx)
	if err != nil {
		r.Skipped = append(r.Skipped, Skip{"v2/nat", "*", fmt.Sprintf("NAT rules not listed: %v", err)})
		return
	}
	desc := func(o unifi.Object) string { return str(o, "description") }
	sort.Slice(rules, func(i, j int) bool { return desc(rules[i]) < desc(rules[j]) })
	used := names{}
	for _, o := range rules {
		if boolean(o, "is_predefined") {
			continue // the UniFi system's own rules
		}
		n, reason := toNATRule(o, opts, used, netNameByID)
		if n == nil {
			r.Skipped = append(r.Skipped, Skip{"v2/nat", desc(o), reason})
			continue
		}
		r.NATRules = append(r.NATRules, Item{Object: n, ID: o.ID(), live: o})
	}
}

func toNATRule(o unifi.Object, opts Options, used names, netNameByID map[string]string) (*unifiv1alpha1.NATRule, string) {
	name := str(o, "description")
	if name == "" {
		return nil, "no description (rules are adopted by description)"
	}
	typ := str(o, "type")
	if !slices.Contains([]string{"MASQUERADE", "SNAT", "DNAT"}, typ) {
		return nil, fmt.Sprintf("type %q is not supported (MASQUERADE, SNAT, DNAT)", typ)
	}
	proto := str(o, "protocol")
	if proto == "" {
		proto = "all"
	}
	if !slices.Contains([]string{"all", "tcp", "udp", "tcp_udp"}, proto) {
		return nil, fmt.Sprintf("protocol %q is not supported (all, tcp, udp, tcp_udp)", proto)
	}
	spec := unifiv1alpha1.NATRuleSpec{
		ManagedSpec: opts.managed(), Name: name, Type: typ, Protocol: proto,
		IPVersion: str(o, "ip_version"), Exclude: boolean(o, "exclude"), Logging: boolean(o, "logging"),
	}
	if spec.IPVersion == "" {
		spec.IPVersion = "IPV4"
	}
	if id := str(o, "out_interface"); id != "" {
		net, ok := netNameByID[id]
		if !ok {
			return nil, fmt.Sprintf("out_interface %q is not a network of this site", id)
		}
		spec.OutInterface = net
	}
	for _, f := range []struct {
		field string
		dst   **unifiv1alpha1.NATFilter
	}{{"source_filter", &spec.Source}, {"destination_filter", &spec.Destination}} {
		m, _ := o[f.field].(map[string]any)
		if m == nil {
			continue
		}
		if ft := str(m, "filter_type"); ft != "ADDRESS_AND_PORT" {
			return nil, fmt.Sprintf("%s type %q is not supported (ADDRESS_AND_PORT)", f.field, ft)
		}
		if g, _ := m["firewall_group_ids"].([]any); len(g) > 0 {
			return nil, fmt.Sprintf("%s matches firewall groups, which the typed spec doesn't cover", f.field)
		}
		filter := &unifiv1alpha1.NATFilter{Address: str(m, "address"), Port: str(m, "port"),
			InvertAddress: boolean(m, "invert_address"), InvertPort: boolean(m, "invert_port")}
		if filter.Port != "" && !portPattern.MatchString(filter.Port) {
			return nil, fmt.Sprintf("%s port %q is not a port, range or list", f.field, filter.Port)
		}
		*f.dst = filter
	}
	if e, ok := o["enabled"].(bool); ok && !e {
		spec.Enabled = ptr(false)
	}
	n := &unifiv1alpha1.NATRule{ObjectMeta: opts.meta(used.take(name, "natrule")), Spec: spec}
	n.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("NATRule"))
	return n, ""
}

// natUnowned is unowned without the read-only marker for UniFi's own rules.
func natUnowned(live unifi.Object, d *controller.Desired) unifi.Object {
	out := unowned(live, d)
	delete(out, "is_predefined")
	return out
}

// clientLabel is how a client is shown in UniFi: its alias, else hostname, else MAC.
func clientLabel(o unifi.Object) string {
	for _, k := range []string{"name", "hostname", "mac"} {
		if v := str(o, k); v != "" {
			return v
		}
	}
	return o.ID()
}

func toReservation(o unifi.Object, opts Options, used names) (*unifiv1alpha1.DHCPReservation, string) {
	mac, ip := strings.ToLower(str(o, "mac")), str(o, "fixed_ip")
	if !macRe.MatchString(mac) {
		return nil, fmt.Sprintf("MAC %q is not a colon-separated MAC address", mac)
	}
	if !ipRe.MatchString(ip) {
		return nil, fmt.Sprintf("fixed IP %q is not an IPv4 address", ip)
	}
	// The network is left unmanaged: UniFi picks it from the IP, and records
	// often carry stale network ids from older controllers.
	spec := unifiv1alpha1.DHCPReservationSpec{ManagedSpec: opts.managed(), MAC: mac, IP: ip, Name: str(o, "name")}
	if boolean(o, "noted") {
		spec.Note = str(o, "note")
	}
	if rec := str(o, "local_dns_record"); boolean(o, "local_dns_record_enabled") && rec != "" {
		if !dnsRecordRe.MatchString(rec) {
			return nil, fmt.Sprintf("local DNS record %q is not a hostname", rec)
		}
		spec.LocalDNSRecord = rec
	}
	label := clientLabel(o)
	if label == str(o, "hostname") && spec.Name == "" {
		// Hostnames repeat ("Mac", "raspberry"); suffix the MAC's last bytes.
		label = label + "-" + strings.ReplaceAll(mac[9:], ":", "")
	}
	d := &unifiv1alpha1.DHCPReservation{ObjectMeta: opts.meta(used.take(label, "client")), Spec: spec}
	d.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("DHCPReservation"))
	return d, ""
}

// roundTrip runs every exported resource through the operator's Desired()
// against the live object. Typed resources first get spec.fields filled with
// every field their typed spec doesn't own, so each resource describes its
// whole object; then it records what Manage mode would change.
func roundTrip(ctx context.Context, uc *unifi.Client, res *Result) error {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = unifiv1alpha1.AddToScheme(scheme)
	b := fakeclient.NewClientBuilder().WithScheme(scheme)
	for _, it := range res.Networks {
		n := it.Object.(*unifiv1alpha1.Network).DeepCopy()
		n.Status.ID = it.ID // so networkRef resolves like it will once synced
		b = b.WithObjects(n)
	}
	kube := b.Build()
	check := func(items []Item, extra func(live unifi.Object, d *controller.Desired) unifi.Object, report bool,
		desired func(client.Object) (*controller.Desired, error)) error {
		for i := range items {
			it := &items[i]
			d, err := desired(it.Object)
			if err != nil {
				return fmt.Errorf("%s: %w", it.Object.GetName(), err)
			}
			if extra != nil {
				if _, secrets := portable(it.live); report && len(it.Secrets) == 0 {
					it.Secrets = ownedless(secrets, d)
				}
				if f := extra(it.live, d); len(f) > 0 {
					if err := setFields(it.Object.(unifiv1alpha1.Managed), f); err != nil {
						return err
					}
					if d, err = desired(it.Object); err != nil {
						return fmt.Errorf("%s: %w", it.Object.GetName(), err)
					}
				}
			}
			it.Pending = controller.PendingChanges(it.live, d)
		}
		return nil
	}
	type kindDesired func(client.Object) (*controller.Desired, error)
	via := func(k any) kindDesired {
		return func(o client.Object) (*controller.Desired, error) {
			switch kind := k.(type) {
			case controller.NetworkKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.Network](kind), o.(*unifiv1alpha1.Network))
			case controller.WirelessNetworkKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.WirelessNetwork](kind), o.(*unifiv1alpha1.WirelessNetwork))
			case controller.PortForwardKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.PortForward](kind), o.(*unifiv1alpha1.PortForward))
			case controller.NATRuleKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.NATRule](kind), o.(*unifiv1alpha1.NATRule))
			case controller.FirewallZoneKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.FirewallZone](kind), o.(*unifiv1alpha1.FirewallZone))
			case controller.FirewallPolicyKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.FirewallPolicy](kind), o.(*unifiv1alpha1.FirewallPolicy))
			case controller.DHCPReservationKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.DHCPReservation](kind), o.(*unifiv1alpha1.DHCPReservation))
			case controller.DeviceKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.Device](kind), o.(*unifiv1alpha1.Device))
			case controller.SiteSettingKind:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.SiteSetting](kind), o.(*unifiv1alpha1.SiteSetting))
			default:
				return controller.DesiredFor(ctx, kube, uc, controller.Kind[*unifiv1alpha1.UnifiObject](controller.UnifiObjectKind{}), o.(*unifiv1alpha1.UnifiObject))
			}
		}
	}
	for _, step := range []struct {
		items []Item
		extra func(unifi.Object, *controller.Desired) unifi.Object
		kind  any
	}{
		{res.Networks, unowned, controller.NetworkKind{}},
		{res.WiFi, unowned, controller.WirelessNetworkKind{}},
		{res.PortForwards, unowned, controller.PortForwardKind{}},
		{res.NATRules, natUnowned, controller.NATRuleKind{}},
		{res.Zones, unownedExcept(zoneState), controller.FirewallZoneKind{}},
		{res.Policies, unownedExcept(policyState), controller.FirewallPolicyKind{}},
		{res.Reservations, nil, controller.DHCPReservationKind{}}, // client records are mostly volatile
		{res.Devices, deviceConfig, controller.DeviceKind{}},
		{res.Settings, nil, controller.SiteSettingKind{}},
		{res.Objects, nil, controller.UnifiObjectKind{}},
	} {
		// Devices export an allowlist of config fields, none of them secrets.
		_, isDevice := step.kind.(controller.DeviceKind)
		if err := check(step.items, step.extra, !isDevice, via(step.kind)); err != nil {
			return err
		}
	}
	return nil
}
