package export

import (
	"context"
	"fmt"
	"slices"
	"sort"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/controller"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// zoneState are keys of a zone that UniFi sets itself.
var zoneState = []string{"default_zone", "zone_key", "attr_no_edit", "cloud_template"}

// policyState are keys of a policy that are state or bookkeeping. index is
// left out too: UniFi renumbers policies when they are reordered in the UI,
// so exported policies leave the order to UniFi (set spec.index to own it).
var policyState = append([]string{"predefined", "origin_id", "report_flow_supported", "index"},
	controller.PolicyReadOnly...)

// exportFirewall exports the site's own firewall zones and policies (v2 API,
// zone-based firewall). UniFi's built-in zones and predefined policies are
// left out. Controllers without the zone-based firewall are noted and skipped.
func (r *Result) exportFirewall(ctx context.Context, uc *unifi.Client, opts Options, netNameByID map[string]string) {
	zones, err := uc.V2(controller.ZoneCollection).List(ctx)
	if err != nil {
		r.Skipped = append(r.Skipped, Skip{"v2/" + controller.ZoneCollection, "*",
			fmt.Sprintf("firewall zones not listed (no zone-based firewall?): %v", err)})
		return
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i].Name() < zones[j].Name() })
	zoneNameByID, zoneCount := map[string]string{}, map[string]int{}
	for _, z := range zones {
		zoneNameByID[z.ID()] = z.Name()
		zoneCount[z.Name()]++
	}
	used := names{}
	for _, o := range zones {
		if boolean(o, "default_zone") {
			continue // Internal, External, Gateway, ...
		}
		z, reason := toFirewallZone(o, opts, used, netNameByID, zoneCount)
		if z == nil {
			r.Skipped = append(r.Skipped, Skip{"v2/" + controller.ZoneCollection, o.Name(), reason})
			continue
		}
		r.Zones = append(r.Zones, Item{Object: z, ID: o.ID(), live: o})
	}

	policies, err := uc.V2(controller.PolicyCollection).List(ctx)
	if err != nil {
		r.Skipped = append(r.Skipped, Skip{"v2/" + controller.PolicyCollection, "*",
			fmt.Sprintf("firewall policies not listed: %v", err)})
		return
	}
	sort.Slice(policies, func(i, j int) bool { return policies[i].Name() < policies[j].Name() })
	policyCount := map[string]int{}
	for _, p := range policies {
		policyCount[p.Name()]++
	}
	used = names{}
	for _, o := range policies {
		if boolean(o, "predefined") {
			continue // UniFi's own policies
		}
		p, reason := toFirewallPolicy(o, opts, used, zoneNameByID, zoneCount, policyCount)
		if p == nil {
			r.Skipped = append(r.Skipped, Skip{"v2/" + controller.PolicyCollection, o.Name(), reason})
			continue
		}
		r.Policies = append(r.Policies, Item{Object: p, ID: o.ID(), live: o})
	}
}

func toFirewallZone(o unifi.Object, opts Options, used names, netNameByID map[string]string,
	zoneCount map[string]int) (*unifiv1alpha1.FirewallZone, string) {
	name := o.Name()
	if name == "" {
		return nil, "no name (zones are adopted by name)"
	}
	if n := zoneCount[name]; n > 1 {
		return nil, fmt.Sprintf("%d zones are named %q (zones are adopted by name)", n, name)
	}
	spec := unifiv1alpha1.FirewallZoneSpec{ManagedSpec: opts.managed(), Name: name}
	ids, _ := o["network_ids"].([]any)
	for _, v := range ids {
		id, _ := v.(string)
		net, ok := netNameByID[id]
		if !ok {
			return nil, fmt.Sprintf("network %q is not a network of this site", id)
		}
		spec.Networks = append(spec.Networks, net)
	}
	sort.Strings(spec.Networks)
	z := &unifiv1alpha1.FirewallZone{ObjectMeta: opts.meta(used.take(name, "zone")), Spec: spec}
	z.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("FirewallZone"))
	return z, ""
}

func toFirewallPolicy(o unifi.Object, opts Options, used names, zoneNameByID map[string]string,
	zoneCount, policyCount map[string]int) (*unifiv1alpha1.FirewallPolicy, string) {
	name := o.Name()
	if name == "" {
		return nil, "no name (policies are adopted by name)"
	}
	if n := policyCount[name]; n > 1 {
		return nil, fmt.Sprintf("%d policies are named %q (policies are adopted by name)", n, name)
	}
	oneOf := func(field, def string, allowed ...string) (string, string) {
		v := str(o, field)
		if v == "" {
			v = def
		}
		if !slices.Contains(allowed, v) {
			return "", fmt.Sprintf("%s %q is not supported (%v)", field, v, allowed)
		}
		return v, ""
	}
	spec := unifiv1alpha1.FirewallPolicySpec{ManagedSpec: opts.managed(), Name: name, Logging: boolean(o, "logging")}
	var reason string
	for _, f := range []struct {
		dst        *string
		field, def string
		allowed    []string
	}{
		{&spec.Action, "action", "", []string{"ALLOW", "BLOCK", "REJECT"}},
		{&spec.Protocol, "protocol", "all", []string{"all", "tcp", "udp", "tcp_udp", "icmp", "icmpv6"}},
		{&spec.IPVersion, "ip_version", "BOTH", []string{"BOTH", "IPV4", "IPV6"}},
		{&spec.ConnectionStateType, "connection_state_type", "ALL", []string{"ALL", "RESPOND_ONLY", "CUSTOM"}},
	} {
		if *f.dst, reason = oneOf(f.field, f.def, f.allowed...); reason != "" {
			return nil, reason
		}
	}
	states, _ := o["connection_states"].([]any)
	for _, v := range states {
		s, _ := v.(string)
		if !slices.Contains([]string{"NEW", "ESTABLISHED", "RELATED", "INVALID"}, s) {
			return nil, fmt.Sprintf("connection state %q is not supported", s)
		}
		if spec.ConnectionStateType == "CUSTOM" {
			spec.ConnectionStates = append(spec.ConnectionStates, unifiv1alpha1.FirewallConnectionState(s))
		}
	}
	if spec.ConnectionStateType == "CUSTOM" && len(spec.ConnectionStates) == 0 {
		return nil, "connection_state_type CUSTOM without connection_states"
	}
	for _, f := range []struct {
		field string
		dst   *unifiv1alpha1.FirewallPolicyEndpoint
	}{{"source", &spec.Source}, {"destination", &spec.Destination}} {
		m, _ := o[f.field].(map[string]any)
		e, reason := toPolicyEndpoint(m, f.field, zoneNameByID, zoneCount)
		if reason != "" {
			return nil, reason
		}
		*f.dst = e
	}
	if e, ok := o["enabled"].(bool); ok && !e {
		spec.Enabled = ptr(false)
	}
	// create_allow_respond defaults to true for ALLOW; for other actions it
	// is only owned when set, so say it explicitly.
	if car, ok := o["create_allow_respond"].(bool); ok && (spec.Action != "ALLOW" || !car) {
		spec.CreateAllowRespond = ptr(car)
	}
	p := &unifiv1alpha1.FirewallPolicy{ObjectMeta: opts.meta(used.take(name, "policy")), Spec: spec}
	p.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("FirewallPolicy"))
	return p, ""
}

func toPolicyEndpoint(m map[string]any, field string, zoneNameByID map[string]string,
	zoneCount map[string]int) (unifiv1alpha1.FirewallPolicyEndpoint, string) {
	var e unifiv1alpha1.FirewallPolicyEndpoint
	if m == nil {
		return e, field + " is missing"
	}
	zone, ok := zoneNameByID[str(m, "zone_id")]
	if !ok {
		return e, fmt.Sprintf("%s zone %q is not a zone of this site", field, str(m, "zone_id"))
	}
	if zoneCount[zone] > 1 {
		return e, fmt.Sprintf("%s zone %q is not unique", field, zone)
	}
	e.Zone = zone
	switch t := str(m, "matching_target"); t {
	case "ANY", "":
	case "IP":
		if tt := str(m, "matching_target_type"); tt != "SPECIFIC" {
			return e, fmt.Sprintf("%s matches IP %q (firewall groups?), which the typed spec doesn't cover", field, tt)
		}
		ips, _ := m["ips"].([]any)
		for _, v := range ips {
			s, _ := v.(string)
			e.IPs = append(e.IPs, s)
		}
		if len(e.IPs) == 0 {
			return e, field + " matches IP without ips"
		}
		e.InvertIPs = boolean(m, "match_opposite_ips")
	default:
		return e, fmt.Sprintf("%s matching target %q is not supported (ANY, IP)", field, t)
	}
	switch t := str(m, "port_matching_type"); t {
	case "ANY", "":
	case "SPECIFIC":
		e.Port = str(m, "port")
		if !portPattern.MatchString(e.Port) {
			return e, fmt.Sprintf("%s port %q is not a port, range or list", field, e.Port)
		}
		e.InvertPorts = boolean(m, "match_opposite_ports")
	default:
		return e, fmt.Sprintf("%s port matching %q is not supported (ANY, SPECIFIC)", field, t)
	}
	return e, ""
}

// unownedExcept is unowned without the given state keys.
func unownedExcept(state []string) func(unifi.Object, *controller.Desired) unifi.Object {
	return func(live unifi.Object, d *controller.Desired) unifi.Object {
		out := unowned(live, d)
		for _, k := range state {
			delete(out, k)
		}
		return out
	}
}
