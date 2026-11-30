package controller

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

const zoneStore = "v2/firewall/zone"

func firewallZone(name string, networks ...string) *unifiv1alpha1.FirewallZone {
	return &unifiv1alpha1.FirewallZone{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.FirewallZoneSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Networks:    networks,
		},
	}
}

// zoneByID returns a zone stored in the fake API.
func (e *env) zoneByID(id string) map[string]any {
	e.t.Helper()
	for _, z := range e.api.Objects(zoneStore) {
		if z["_id"] == id {
			return z
		}
	}
	e.t.Fatalf("no zone %s", id)
	return nil
}

func networkIDs(z map[string]any) []string {
	l, _ := z["network_ids"].([]any)
	out := make([]string, 0, len(l))
	for _, v := range l {
		out = append(out, v.(string))
	}
	slices.Sort(out)
	return out
}

func TestFirewallZoneLifecycle(t *testing.T) {
	e := newEnv(t, firewallZone("iot", "IoT", "Default"))
	e.api.Seed("networkconf", map[string]any{"_id": "net-iot", "name": "IoT", "purpose": "corporate"})
	r := NewFirewallZoneReconciler(e.kube)

	// create: the networks are resolved by name, and Default leaves Internal
	e.reconcile(r, "iot")
	var z unifiv1alpha1.FirewallZone
	e.get(&z, "iot")
	if c := ready(t, &z.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	if z.Status.Adopted {
		t.Fatal("a new zone is not adopted")
	}
	zone := e.zoneByID(z.Status.ID)
	if zone["name"] != "iot" || !slices.Equal(networkIDs(zone), []string{"net-default", "net-iot"}) {
		t.Fatalf("zone = %v", zone)
	}
	if ids := networkIDs(e.zoneByID("zone-internal")); len(ids) != 0 {
		t.Fatalf("Internal should have lost Default, has %v", ids)
	}

	// steady state, and the order of network_ids doesn't matter
	e.api.Mutate(zoneStore, z.Status.ID, func(o map[string]any) {
		o["network_ids"] = []any{"net-iot", "net-default"}
	})
	e.reconcile(r, "iot")
	e.api.Mutate(zoneStore, z.Status.ID, func(o map[string]any) {
		o["network_ids"] = []any{"net-default", "net-iot"}
	})
	e.reconcile(r, "iot")
	if c := e.api.Count("PUT", zoneStore); c != 0 {
		t.Fatalf("expected no updates when in sync, got %d", c)
	}

	// drift is reverted
	e.api.Mutate(zoneStore, z.Status.ID, func(o map[string]any) { o["network_ids"] = []any{"net-iot"} })
	e.reconcile(r, "iot")
	if ids := networkIDs(e.zoneByID(z.Status.ID)); !slices.Equal(ids, []string{"net-default", "net-iot"}) {
		e.get(&z, "iot")
		t.Fatalf("drift not corrected: %v (%+v)", ids, z.Status.Conditions)
	}
	if c := e.api.Count("PUT", zoneStore); c != 1 {
		t.Fatalf("expected exactly one update, got %d", c)
	}

	// a spec change is written
	e.get(&z, "iot")
	z.Spec.Networks = []string{"IoT"}
	if err := e.kube.Update(e.ctx, &z); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "iot")
	if ids := networkIDs(e.zoneByID(z.Status.ID)); !slices.Equal(ids, []string{"net-iot"}) {
		t.Fatalf("spec change not written: %v", ids)
	}

	// delete the resource: the zone is removed and the finalizer released
	e.get(&z, "iot")
	if err := e.kube.Delete(e.ctx, &z); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "iot")
	if len(e.api.Objects(zoneStore)) != 6 {
		t.Fatalf("expected only the built-in zones left, got %v", e.api.Objects(zoneStore))
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "iot"}, &z); err == nil {
		t.Fatal("expected the resource to be gone after finalizer removal")
	}
}

// A custom zone made in the UI is adopted by name, without creating another.
func TestFirewallZoneAdoptByName(t *testing.T) {
	z := firewallZone("cameras", "Default")
	e := newEnv(t, z)
	id := e.api.Seed(zoneStore, map[string]any{"name": "cameras", "default_zone": false, "attr_no_edit": false,
		"cloud_template": nil, "network_ids": []any{"net-default"}, "zone_key": nil})
	r := NewFirewallZoneReconciler(e.kube)
	e.reconcile(r, "cameras")
	e.get(z, "cameras")
	if z.Status.ID != id || !z.Status.Adopted {
		t.Fatalf("expected to adopt %s, got %+v", id, z.Status)
	}
	if e.api.Count("POST", zoneStore)+e.api.Count("PUT", zoneStore) != 0 {
		t.Fatal("an adopted zone in sync needs no writes")
	}
}

func TestFirewallZoneObservePending(t *testing.T) {
	z := firewallZone("cameras", "Default")
	z.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, z)
	e.api.Seed(zoneStore, map[string]any{"name": "cameras", "default_zone": false, "network_ids": []any{}})
	r := NewFirewallZoneReconciler(e.kube)
	e.reconcile(r, "cameras")
	e.get(z, "cameras")
	c := ready(t, &z.Status)
	if c.Reason != unifiv1alpha1.ReasonDriftDetected || !slices.Equal(z.Status.PendingChanges, []string{"network_ids"}) {
		t.Fatalf("expected DriftDetected on network_ids, got %s %v: %s", c.Reason, z.Status.PendingChanges, c.Message)
	}
	if e.api.Count("PUT", zoneStore) != 0 {
		t.Fatal("Observe must not write")
	}
}

// A built-in zone can be observed, but never written or deleted.
func TestFirewallZoneBuiltIn(t *testing.T) {
	z := firewallZone("internal", "Default")
	z.Spec.Name = "Internal"
	z.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, z)
	r := NewFirewallZoneReconciler(e.kube)
	e.reconcile(r, "internal")
	e.get(z, "internal")
	if c := ready(t, &z.Status); c.Reason != unifiv1alpha1.ReasonInSync || z.Status.ID != "zone-internal" {
		t.Fatalf("expected to observe Internal in sync, got %s: %s", c.Reason, c.Message)
	}

	// Manage mode with a different spec: refused, nothing written
	z.Spec.Mode = unifiv1alpha1.ModeManage
	z.Spec.Networks = nil
	if err := e.kube.Update(e.ctx, z); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "internal")
	e.get(z, "internal")
	if c := ready(t, &z.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec {
		t.Fatalf("expected InvalidSpec, got %s: %s", c.Reason, c.Message)
	}

	// deleting the resource in Manage mode leaves the zone in place
	if err := e.kube.Delete(e.ctx, z); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "internal")
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "internal"}, z); err == nil {
		t.Fatal("expected the finalizer to be released")
	}
	if n := e.api.Count("PUT", zoneStore) + e.api.Count("DELETE", zoneStore) + e.api.Count("POST", zoneStore); n != 0 {
		t.Fatalf("a built-in zone must never be written, saw %d writes", n)
	}
	if ids := networkIDs(e.zoneByID("zone-internal")); !slices.Equal(ids, []string{"net-default"}) {
		t.Fatalf("Internal changed: %v", ids)
	}
}

func TestFirewallZoneNetworkErrors(t *testing.T) {
	e := newEnv(t, firewallZone("missing", "Nope"), firewallZone("dup", "Twin"))
	e.api.Seed("networkconf", map[string]any{"name": "Twin", "purpose": "corporate"})
	e.api.Seed("networkconf", map[string]any{"name": "Twin", "purpose": "corporate"})
	r := NewFirewallZoneReconciler(e.kube)
	for name, want := range map[string]string{
		"missing": unifiv1alpha1.ReasonDependencyNotReady,
		"dup":     unifiv1alpha1.ReasonInvalidSpec,
	} {
		e.reconcile(r, name)
		var z unifiv1alpha1.FirewallZone
		e.get(&z, name)
		if c := ready(t, &z.Status); c.Reason != want {
			t.Errorf("%s: expected %s, got %s: %s", name, want, c.Reason, c.Message)
		}
	}
	if e.api.Count("POST", zoneStore) != 0 {
		t.Fatal("nothing should be created with unresolved networks")
	}
}
