package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

const natStore = "v2/nat"

func natRule(name string) *unifiv1alpha1.NATRule {
	return &unifiv1alpha1.NATRule{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.NATRuleSpec{
			ManagedSpec:  unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			OutInterface: "Default",
			Source:       &unifiv1alpha1.NATFilter{Address: "192.168.1.0/24"},
			Destination:  &unifiv1alpha1.NATFilter{Address: "192.168.0.0/24"},
		},
	}
}

// natFilterField returns a nested filter of a stored NAT rule.
func natFilterField(o map[string]any, f string) map[string]any {
	m, _ := o[f].(map[string]any)
	return m
}

func TestNATRuleLifecycle(t *testing.T) {
	e := newEnv(t, natRule("lan-to-cluster-vips"))
	r := NewNATRuleReconciler(e.kube)

	// create
	e.reconcile(r, "lan-to-cluster-vips")
	var n unifiv1alpha1.NATRule
	e.get(&n, "lan-to-cluster-vips")
	if c := ready(t, &n.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	objs := e.api.Objects(natStore)
	if len(objs) != 1 || objs[0]["_id"] != n.Status.ID {
		t.Fatalf("expected one NAT rule bound to status.id, got %v", objs)
	}
	want := map[string]any{"description": "lan-to-cluster-vips", "type": "MASQUERADE", "ip_version": "IPV4",
		"protocol": "all", "enabled": true, "exclude": false, "logging": false,
		"out_interface": "net-default", "setting_preference": "manual"}
	for k, v := range want {
		if objs[0][k] != v {
			t.Errorf("%s = %v, want %v", k, objs[0][k], v)
		}
	}
	if src := natFilterField(objs[0], "source_filter"); src["address"] != "192.168.1.0/24" ||
		src["filter_type"] != "ADDRESS_AND_PORT" {
		t.Errorf("source_filter = %v", src)
	}
	if dst := natFilterField(objs[0], "destination_filter"); dst["address"] != "192.168.0.0/24" {
		t.Errorf("destination_filter = %v", dst)
	}

	// steady state: no writes, even though the controller added keys to the filters
	e.reconcile(r, "lan-to-cluster-vips")
	if c := e.api.Count("PUT", natStore); c != 0 {
		t.Fatalf("expected no updates when in sync, got %d", c)
	}

	// drift inside a filter is reverted; the filter's other keys survive
	e.api.Mutate(natStore, n.Status.ID, func(o map[string]any) {
		src := natFilterField(o, "source_filter")
		src["address"] = "10.0.0.0/8"
		src["address_matching_type"] = "SPECIFIC"
	})
	e.reconcile(r, "lan-to-cluster-vips")
	src := natFilterField(e.api.Objects(natStore)[0], "source_filter")
	if src["address"] != "192.168.1.0/24" || src["address_matching_type"] != "SPECIFIC" || src["firewall_group_ids"] == nil {
		t.Fatalf("drift not corrected or the filter's own keys lost: %v", src)
	}
	if c := e.api.Count("PUT", natStore); c != 1 {
		t.Fatalf("expected exactly one update, got %d", c)
	}

	// delete the resource: the rule is removed and the finalizer released
	if err := e.kube.Delete(e.ctx, &n); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "lan-to-cluster-vips")
	if len(e.api.Objects(natStore)) != 0 {
		t.Fatal("expected the NAT rule to be deleted")
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "lan-to-cluster-vips"}, &n); err == nil {
		t.Fatal("expected the resource to be gone after finalizer removal")
	}
}

// A rule made in the UI, as Network 9 returns it, adopted in Observe mode:
// matched by description, nothing written, and in sync.
func TestNATRuleObserveExisting(t *testing.T) {
	n := natRule("lan-to-cluster-vips")
	n.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, n)
	id := e.api.Seed(natStore, map[string]any{
		"description": "lan-to-cluster-vips",
		"destination_filter": map[string]any{
			"address": "192.168.0.0/24", "address_matching_type": "SPECIFIC", "filter_type": "ADDRESS_AND_PORT",
			"firewall_group_ids": []any{}, "invert_address": false, "invert_port": false,
		},
		"enabled": true, "exclude": false, "ip_version": "IPV4", "is_predefined": false, "logging": false,
		"out_interface": "net-default", "pppoe_use_base_interface": false, "protocol": "all", "rule_index": float64(0),
		"setting_preference": "manual",
		"source_filter": map[string]any{
			"address": "192.168.1.0/24", "filter_type": "ADDRESS_AND_PORT",
			"firewall_group_ids": []any{}, "invert_address": false, "invert_port": false,
		},
		"type": "MASQUERADE",
	})
	r := NewNATRuleReconciler(e.kube)
	e.reconcile(r, "lan-to-cluster-vips")
	e.get(n, "lan-to-cluster-vips")
	if n.Status.ID != id || !n.Status.Adopted {
		t.Fatalf("expected to bind to %s, got %+v", id, n.Status)
	}
	if c := ready(t, &n.Status); c.Reason != unifiv1alpha1.ReasonInSync {
		t.Fatalf("expected InSync, got %s: %s (pending %v)", c.Reason, c.Message, n.Status.PendingChanges)
	}
	if e.api.Count("POST", natStore)+e.api.Count("PUT", natStore) != 0 {
		t.Fatal("Observe must not write")
	}
}

func TestNATRuleUnknownInterface(t *testing.T) {
	n := natRule("x")
	n.Spec.OutInterface = "Nope"
	e := newEnv(t, n)
	r := NewNATRuleReconciler(e.kube)
	e.reconcile(r, "x")
	e.get(n, "x")
	if c := ready(t, &n.Status); c.Reason != unifiv1alpha1.ReasonDependencyNotReady {
		t.Fatalf("expected DependencyNotReady, got %s: %s", c.Reason, c.Message)
	}
	if len(e.api.Objects(natStore)) != 0 {
		t.Fatal("nothing should be created without the interface")
	}
}
