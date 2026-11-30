package export_test

import (
	"context"
	"strings"
	"testing"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/export"
	"github.com/imaustink/unifi-operator/internal/unifi"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func TestExportFirewall(t *testing.T) {
	api := fake.NewServer("k")
	defer api.Close()
	api.Seed("networkconf", map[string]any{"_id": "net-iot", "name": "IoT", "purpose": "corporate",
		"ip_subnet": "192.168.20.1/24"})
	// As Network 9 returns a custom zone and policies made in the UI.
	zone := api.Seed("v2/firewall/zone", map[string]any{"name": "IoT Zone", "default_zone": false,
		"attr_no_edit": false, "cloud_template": nil, "external_id": "e1", "network_ids": []any{"net-iot"}})
	api.Seed("v2/firewall-policies", map[string]any{
		"action": "BLOCK", "connection_state_type": "ALL", "connection_states": []any{}, "create_allow_respond": false,
		"destination": map[string]any{"ips": []any{"192.168.1.0/24"}, "match_mac": false, "match_opposite_ips": false,
			"match_opposite_ports": false, "matching_target": "IP", "matching_target_type": "SPECIFIC",
			"port_matching_type": "ANY", "zone_id": "zone-internal"},
		"enabled": true, "hits": float64(5), "icmp_typename": "ANY", "icmp_v6_typename": "ANY",
		"index": float64(10000), "ip_version": "BOTH", "last_hit": float64(1796048573757), "logging": true,
		"match_ip_sec": false, "match_opposite_protocol": false, "name": "iot-to-lan", "origin_id": "o2",
		"predefined": false, "protocol": "all", "report_flow": true, "report_flow_supported": true,
		"schedule": map[string]any{"mode": "ALWAYS"},
		"source": map[string]any{"match_opposite_ports": false, "matching_target": "ANY",
			"port": "5353", "port_matching_type": "SPECIFIC", "zone_id": zone},
	})
	api.Seed("v2/firewall-policies", map[string]any{"name": "Allow All Traffic", "predefined": true, "action": "ALLOW",
		"source": map[string]any{"zone_id": "zone-internal"}, "destination": map[string]any{"zone_id": "zone-internal"}})
	api.Seed("v2/firewall-policies", map[string]any{"name": "by-network", "action": "ALLOW",
		"source":      map[string]any{"zone_id": "zone-internal", "matching_target": "NETWORK"},
		"destination": map[string]any{"zone_id": "zone-external"}})
	uc, _ := unifi.New(unifi.Config{BaseURL: api.URL, APIKey: "k"})

	res, err := export.Export(context.Background(), uc, export.Options{Namespace: "u", ControllerRef: "home",
		Mode: unifiv1alpha1.ModeObserve, DeletionPolicy: unifiv1alpha1.DeletionPolicyOrphan})
	if err != nil {
		t.Fatal(err)
	}
	checkExportedZone(t, res)
	checkExportedPolicy(t, res)
	files, err := res.Files([]string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"036-firewall-zones.yaml", "037-firewall-policies.yaml"} {
		if _, ok := files[f]; !ok {
			t.Fatalf("no %s", f)
		}
	}
	if b := string(files["037-firewall-policies.yaml"]); !strings.Contains(b, "zone: IoT Zone") || strings.Contains(b, zone) {
		t.Fatalf("policies should name zones, not ids:\n%s", b)
	}
}

// checkExportedZone: the custom zone, with network names; no built-in zones.
func checkExportedZone(t *testing.T, res *export.Result) {
	t.Helper()
	if len(res.Zones) != 1 {
		t.Fatalf("zones: %d (built-in ones must be left out), skipped %v", len(res.Zones), res.Skipped)
	}
	z := res.Zones[0].Object.(*unifiv1alpha1.FirewallZone)
	if z.Name != "iot-zone" || z.Spec.Name != "IoT Zone" || len(z.Spec.Networks) != 1 || z.Spec.Networks[0] != "IoT" {
		t.Fatalf("exported zone: %+v", z.Spec)
	}
	if z.Spec.Fields != nil {
		t.Errorf("zone state leaked into fields: %s", z.Spec.Fields.Raw)
	}
	if p := res.Zones[0].Pending; len(p) != 0 {
		t.Fatalf("zone does not round-trip: %v", p)
	}
}

// checkExportedPolicy: the custom policy, with zone names; predefined ones
// left out silently, unsupported ones skipped with a reason.
func checkExportedPolicy(t *testing.T, res *export.Result) {
	t.Helper()
	if len(res.Policies) != 1 {
		t.Fatalf("policies: %d, skipped %v", len(res.Policies), res.Skipped)
	}
	p := res.Policies[0].Object.(*unifiv1alpha1.FirewallPolicy)
	s := p.Spec
	if p.Name != "iot-to-lan" || s.Action != "BLOCK" || !s.Logging || s.CreateAllowRespond == nil || *s.CreateAllowRespond ||
		s.Source.Zone != "IoT Zone" || s.Source.Port != "5353" || len(s.Source.IPs) != 0 ||
		s.Destination.Zone != "Internal" || len(s.Destination.IPs) != 1 || s.Destination.IPs[0] != "192.168.1.0/24" ||
		s.Index != nil {
		t.Fatalf("exported policy: %+v", s)
	}
	if p.Spec.Fields != nil {
		for _, k := range []string{"hits", "last_hit", "predefined", "origin_id", "index", "report_flow_supported"} {
			if strings.Contains(string(p.Spec.Fields.Raw), `"`+k+`"`) {
				t.Errorf("%s leaked into fields: %s", k, p.Spec.Fields.Raw)
			}
		}
	}
	if pending := res.Policies[0].Pending; len(pending) != 0 {
		t.Fatalf("policy does not round-trip: %v", pending)
	}
	var skippedByNetwork bool
	for _, sk := range res.Skipped {
		if sk.Name == "Allow All Traffic" {
			t.Error("predefined policies must not be exported or reported")
		}
		skippedByNetwork = skippedByNetwork || sk.Name == "by-network"
	}
	if !skippedByNetwork {
		t.Errorf("a policy matching by network should be skipped: %v", res.Skipped)
	}
}
