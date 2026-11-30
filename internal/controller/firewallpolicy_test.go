package controller

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

const (
	policyStore  = "v2/firewall-policies"
	lanSubnet    = "192.168.1.0/24"
	actionBlock  = "BLOCK"
	statesCustom = "CUSTOM"
)

func firewallPolicy(name string) *unifiv1alpha1.FirewallPolicy {
	return &unifiv1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.FirewallPolicySpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Action:      "ALLOW",
			Protocol:    "tcp_udp",
			Source:      unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Internal", IPs: []string{lanSubnet}},
			Destination: unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Gateway", Port: "53"},
		},
	}
}

// policyByID returns a policy stored in the fake API.
func (e *env) policyByID(id string) map[string]any {
	e.t.Helper()
	for _, p := range e.api.Objects(policyStore) {
		if p["_id"] == id {
			return p
		}
	}
	e.t.Fatalf("no policy %s", id)
	return nil
}

// A predefined policy as Network 9 returns it.
func predefinedPolicy() map[string]any {
	return map[string]any{
		"action": "ALLOW", "connection_state_type": "ALL", "connection_states": []any{}, "create_allow_respond": true,
		"destination": map[string]any{"match_opposite_ports": false, "matching_target": "ANY",
			"port_matching_type": "ANY", "zone_id": "zone-internal"},
		"enabled": true, "hits": float64(68909184), "icmp_typename": "ANY", "icmp_v6_typename": "ANY",
		"index": float64(2147483647), "ip_version": "BOTH", "last_hit": float64(1796048573757), "logging": false,
		"match_ip_sec": false, "match_opposite_protocol": false, "name": "Allow All Traffic", "origin_id": "o1",
		"predefined": true, "protocol": "all", "report_flow": true, "report_flow_supported": true,
		"schedule": map[string]any{"mode": "ALWAYS"},
		"source": map[string]any{"match_opposite_ports": false, "matching_target": "ANY",
			"port_matching_type": "ANY", "zone_id": "zone-internal"},
	}
}

func TestFirewallPolicyLifecycle(t *testing.T) {
	e := newEnv(t, firewallPolicy("lan-dns"))
	r := NewFirewallPolicyReconciler(e.kube)

	// create
	e.reconcile(r, "lan-dns")
	var p unifiv1alpha1.FirewallPolicy
	e.get(&p, "lan-dns")
	if c := ready(t, &p.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	got := e.policyByID(p.Status.ID)
	want := map[string]any{"name": "lan-dns", "action": "ALLOW", "protocol": "tcp_udp", "ip_version": "BOTH",
		"enabled": true, "logging": false, "connection_state_type": "ALL", "create_allow_respond": true,
		"icmp_typename": "ANY"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if s, _ := got["schedule"].(map[string]any); s["mode"] != "ALWAYS" {
		t.Errorf("schedule = %v", got["schedule"])
	}
	src := natFilterField(got, "source")
	if src["zone_id"] != "zone-internal" || src["matching_target"] != "IP" || src["matching_target_type"] != matchSpecific ||
		src["port_matching_type"] != "ANY" || src["match_opposite_ips"] != false {
		t.Errorf("source = %v", src)
	}
	if ips, _ := src["ips"].([]any); len(ips) != 1 || ips[0] != lanSubnet {
		t.Errorf("source.ips = %v", src["ips"])
	}
	dst := natFilterField(got, "destination")
	if dst["zone_id"] != "zone-gateway" || dst["matching_target"] != "ANY" || dst["port_matching_type"] != matchSpecific ||
		dst["port"] != "53" {
		t.Errorf("destination = %v", dst)
	}
	if _, set := got["index"]; set {
		t.Error("index is left to UniFi unless set")
	}

	// steady state: no writes, though UniFi added keys and the hit counters move
	e.api.Mutate(policyStore, p.Status.ID, func(o map[string]any) {
		o["hits"], o["last_hit"] = float64(42), float64(1796048573757)
	})
	e.reconcile(r, "lan-dns")
	if c := e.api.Count("PUT", policyStore); c != 0 {
		t.Fatalf("expected no updates when in sync, got %d", c)
	}

	// drift is reverted; UniFi's own matcher keys survive, counters aren't written back
	e.api.Mutate(policyStore, p.Status.ID, func(o map[string]any) {
		o["enabled"] = false
		natFilterField(o, "destination")["port"] = "5353"
	})
	e.reconcile(r, "lan-dns")
	got = e.policyByID(p.Status.ID)
	if got["enabled"] != true || natFilterField(got, "destination")["port"] != "53" {
		t.Fatalf("drift not corrected: %v", got)
	}
	if natFilterField(got, "source")["match_mac"] != false {
		t.Fatalf("UniFi's own matcher keys lost: %v", got["source"])
	}
	if got["hits"] != float64(0) {
		t.Fatalf("hits was sent in the update: %v", got["hits"])
	}
	if c := e.api.Count("PUT", policyStore); c != 1 {
		t.Fatalf("expected exactly one update, got %d", c)
	}

	// a spec change (index, action) is written
	e.get(&p, "lan-dns")
	p.Spec.Action = actionBlock
	p.Spec.Index = ptrTo(int64(10000))
	if err := e.kube.Update(e.ctx, &p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "lan-dns")
	got = e.policyByID(p.Status.ID)
	if got["action"] != actionBlock || got["index"] != float64(10000) {
		t.Fatalf("spec change not written: action %v index %v", got["action"], got["index"])
	}

	// delete the resource: the policy is removed and the finalizer released
	e.get(&p, "lan-dns")
	if err := e.kube.Delete(e.ctx, &p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "lan-dns")
	if len(e.api.Objects(policyStore)) != 0 {
		t.Fatal("expected the policy to be deleted")
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "lan-dns"}, &p); err == nil {
		t.Fatal("expected the resource to be gone after finalizer removal")
	}
}

func ptrTo[T any](v T) *T { return &v }

// A policy made in the UI, as Network 9 returns it: adopted by name in
// Observe mode, in sync, and a spec change shows up as pendingChanges.
func TestFirewallPolicyObserveExisting(t *testing.T) {
	p := firewallPolicy("mdns")
	p.Spec.Mode = unifiv1alpha1.ModeObserve
	p.Spec.Protocol = "udp"
	p.Spec.Source = unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Internal"}
	p.Spec.Destination = unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Gateway",
		IPs: []string{"ff02::fb", "224.0.0.251"}, Port: "5353"}
	e := newEnv(t, p)
	id := e.api.Seed(policyStore, map[string]any{
		"action": "ALLOW", "connection_state_type": "ALL", "connection_states": []any{}, "create_allow_respond": true,
		"destination": map[string]any{"ips": []any{"224.0.0.251", "ff02::fb"}, "match_opposite_ips": false,
			"match_opposite_ports": false, "matching_target": "IP", "matching_target_type": matchSpecific,
			"port": "5353", "port_matching_type": matchSpecific, "zone_id": "zone-gateway"},
		"enabled": true, "hits": float64(12), "icmp_typename": "ANY", "icmp_v6_typename": "ANY",
		"index": float64(10000), "ip_version": "BOTH", "logging": false, "match_ip_sec": false,
		"match_opposite_protocol": false, "name": "mdns", "predefined": false, "protocol": "udp",
		"report_flow": true, "report_flow_supported": true, "schedule": map[string]any{"mode": "ALWAYS"},
		"source": map[string]any{"match_opposite_ports": false, "matching_target": "ANY",
			"port_matching_type": "ANY", "zone_id": "zone-internal"},
	})
	r := NewFirewallPolicyReconciler(e.kube)
	e.reconcile(r, "mdns")
	e.get(p, "mdns")
	if p.Status.ID != id || !p.Status.Adopted {
		t.Fatalf("expected to bind to %s, got %+v", id, p.Status)
	}
	if c := ready(t, &p.Status); c.Reason != unifiv1alpha1.ReasonInSync {
		t.Fatalf("expected InSync, got %s: %s (pending %v)", c.Reason, c.Message, p.Status.PendingChanges)
	}

	p.Spec.Action = "REJECT"
	p.Spec.Logging = true
	if err := e.kube.Update(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "mdns")
	e.get(p, "mdns")
	if c := ready(t, &p.Status); c.Reason != unifiv1alpha1.ReasonDriftDetected ||
		!slices.Equal(p.Status.PendingChanges, []string{"action", "logging"}) {
		t.Fatalf("expected DriftDetected on action and logging, got %s %v", c.Reason, p.Status.PendingChanges)
	}
	if e.api.Count("POST", policyStore)+e.api.Count("PUT", policyStore) != 0 {
		t.Fatal("Observe must not write")
	}
}

func TestFirewallPolicyZoneErrors(t *testing.T) {
	missing := firewallPolicy("missing")
	missing.Spec.Destination.Zone = "Nope"
	dup := firewallPolicy("dup")
	dup.Spec.Source.Zone = "Twin"
	custom := firewallPolicy("custom")
	custom.Spec.ConnectionStateType = statesCustom
	invert := firewallPolicy("invert")
	invert.Spec.Destination = unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Gateway", InvertIPs: true}
	e := newEnv(t, missing, dup, custom, invert)
	e.api.Seed(zoneStore, map[string]any{"name": "Twin", "default_zone": false})
	e.api.Seed(zoneStore, map[string]any{"name": "Twin", "default_zone": false})
	r := NewFirewallPolicyReconciler(e.kube)
	for name, want := range map[string]string{
		"missing": unifiv1alpha1.ReasonDependencyNotReady,
		"dup":     unifiv1alpha1.ReasonInvalidSpec,
		"custom":  unifiv1alpha1.ReasonInvalidSpec,
		"invert":  unifiv1alpha1.ReasonInvalidSpec,
	} {
		e.reconcile(r, name)
		var p unifiv1alpha1.FirewallPolicy
		e.get(&p, name)
		if c := ready(t, &p.Status); c.Reason != want {
			t.Errorf("%s: expected %s, got %s: %s", name, want, c.Reason, c.Message)
		}
	}
	if e.api.Count("POST", policyStore) != 0 {
		t.Fatal("nothing should be created from an unresolved spec")
	}
}

// A predefined policy is never modified or deleted, even in Manage mode.
func TestFirewallPolicyPredefinedNeverModified(t *testing.T) {
	p := firewallPolicy("allow-all")
	p.Spec.Name = "Allow All Traffic"
	p.Spec.Source = unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Internal"}
	p.Spec.Destination = unifiv1alpha1.FirewallPolicyEndpoint{Zone: "Internal"}
	p.Spec.Action = actionBlock // differs from the live policy
	e := newEnv(t, p)
	id := e.api.Seed(policyStore, predefinedPolicy())
	r := NewFirewallPolicyReconciler(e.kube)

	e.reconcile(r, "allow-all")
	e.get(p, "allow-all")
	if c := ready(t, &p.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec || p.Status.ID != id {
		t.Fatalf("expected InvalidSpec bound to %s, got %s (%s): %s", id, c.Reason, p.Status.ID, c.Message)
	}
	if err := e.kube.Delete(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "allow-all")
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "allow-all"}, p); err == nil {
		t.Fatal("expected the finalizer to be released")
	}
	if n := e.api.Count("PUT", policyStore) + e.api.Count("DELETE", policyStore) + e.api.Count("POST", policyStore); n != 0 {
		t.Fatalf("a predefined policy must never be written, saw %d writes", n)
	}
	if got := e.policyByID(id); got["action"] != "ALLOW" {
		t.Fatalf("predefined policy changed: %v", got)
	}
}
