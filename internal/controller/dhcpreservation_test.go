package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

func reservation(name, mac, ip string) *unifiv1alpha1.DHCPReservation {
	return &unifiv1alpha1.DHCPReservation{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.DHCPReservationSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			MAC:         mac,
			IP:          ip,
		},
	}
}

// An existing client is adopted by MAC (not by name), gets its reservation,
// keeps everything the resource doesn't set, and on deletion loses only the
// reservation: the client record stays.
func TestDHCPReservationAdoptByMACAndRelease(t *testing.T) {
	res := reservation("kube0", "d8:3a:dd:d9:c9:0a", "192.168.1.59")
	res.Spec.LocalDNSRecord = "kube0"
	e := newEnv(t, res)
	id := e.api.Seed("user", map[string]any{
		"mac": "D8:3A:DD:D9:C9:0A", "name": "UI name", "hostname": "kube0", "use_fixedip": false,
		"note": "Pi 5", "noted": true, "last_seen": float64(1),
	})
	e.api.Seed("user", map[string]any{"mac": "aa:aa:aa:aa:aa:aa", "name": "kube0"}) // same name, other device

	r := NewDHCPReservationReconciler(e.kube)
	e.reconcile(r, "kube0")
	e.get(res, "kube0")
	if res.Status.ID != id || !res.Status.Adopted {
		t.Fatalf("expected adoption of %s by MAC, got %+v", id, res.Status)
	}
	if c := ready(t, &res.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	if e.api.Count("POST", "group/user") != 0 || e.api.Count("POST", "user") != 0 {
		t.Fatal("adoption must not create")
	}
	var got map[string]any
	for _, o := range e.api.Objects("user") {
		if o["_id"] == id {
			got = o
		}
	}
	for k, v := range map[string]any{"use_fixedip": true, "fixed_ip": "192.168.1.59", "local_dns_record_enabled": true,
		"local_dns_record": "kube0", "name": "UI name", "note": "Pi 5"} {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	// steady state
	e.reconcile(r, "kube0")
	if n := e.api.Count("PUT", "user"); n != 1 {
		t.Fatalf("expected exactly the adoption update, got %d", n)
	}

	// delete with policy Delete: reservation released, client kept
	if err := e.kube.Delete(e.ctx, res); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "kube0")
	if n := len(e.api.Objects("user")); n != 2 {
		t.Fatalf("client records must never be deleted, have %d", n)
	}
	for _, o := range e.api.Objects("user") {
		if o["_id"] == id && (o["use_fixedip"] != false || o["local_dns_record_enabled"] != false || o["fixed_ip"] != "192.168.1.59") {
			t.Fatalf("expected reservation released (fields otherwise kept), got %v", o)
		}
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "kube0"}, res); err == nil {
		t.Fatal("expected CR to be gone after finalizer removal")
	}
}

// A device UniFi has never seen is created through group/user.
func TestDHCPReservationCreatesUnknownClient(t *testing.T) {
	res := reservation("printer", "aa:bb:cc:dd:ee:01", "192.168.1.60")
	res.Spec.Name = "Printer"
	e := newEnv(t, res)
	r := NewDHCPReservationReconciler(e.kube)
	e.reconcile(r, "printer")
	e.get(res, "printer")
	if c := ready(t, &res.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	objs := e.api.Objects("user")
	if len(objs) != 1 || objs[0]["_id"] != res.Status.ID || res.Status.Adopted {
		t.Fatalf("expected one created client bound to status.id, got %v / %+v", objs, res.Status)
	}
	if objs[0]["mac"] != "aa:bb:cc:dd:ee:01" || objs[0]["fixed_ip"] != "192.168.1.60" || objs[0]["name"] != "Printer" {
		t.Fatalf("unexpected client %v", objs[0])
	}
	if e.api.Count("POST", "group/user") != 1 {
		t.Fatal("expected creation through group/user")
	}
}

// Observe mode reports a missing reservation without writing.
func TestDHCPReservationObserve(t *testing.T) {
	res := reservation("db1", "dc:a6:32:38:34:1b", "192.168.1.129")
	res.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, res)
	e.api.Seed("user", map[string]any{"mac": "dc:a6:32:38:34:1b", "use_fixedip": true, "fixed_ip": "192.168.1.130"})
	r := NewDHCPReservationReconciler(e.kube)
	e.reconcile(r, "db1")
	e.get(res, "db1")
	c := ready(t, &res.Status)
	if c.Reason != unifiv1alpha1.ReasonDriftDetected || len(res.Status.PendingChanges) != 1 || res.Status.PendingChanges[0] != "fixed_ip" {
		t.Fatalf("expected drift on fixed_ip, got %s %v", c.Reason, res.Status.PendingChanges)
	}
	if e.api.Count("PUT", "user") != 0 {
		t.Fatal("Observe mode must not write")
	}
}
