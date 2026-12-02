package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

func home() unifiv1alpha1.ManagedSpec {
	return unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}}
}

func raw(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }

func object(e *env, collection, id string) map[string]any {
	for _, o := range e.api.Objects(collection) {
		if o["_id"] == id {
			return o
		}
	}
	e.t.Fatalf("%s/%s not found", collection, id)
	return nil
}

// spec.fields are owned like typed fields; they can't shadow typed fields.
func TestExtraFields(t *testing.T) {
	pf := portForward("https")
	pf.Spec.Fields = raw(`{"destination_ip":"203.0.113.9","log":true}`)
	e := newEnv(t, pf)
	r := NewPortForwardReconciler(e.kube)
	e.reconcile(r, "https")
	e.get(pf, "https")
	if c := ready(t, &pf.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec {
		t.Fatalf("fields shadowing typed field log must be rejected, got %s", c.Reason)
	}

	pf.Spec.Fields = raw(`{"destination_ip":"203.0.113.9"}`)
	if err := e.kube.Update(e.ctx, pf); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "https")
	e.get(pf, "https")
	if got := object(e, "portforward", pf.Status.ID)["destination_ip"]; got != "203.0.113.9" {
		t.Fatalf("extra field not written: %v", got)
	}
	e.api.Mutate("portforward", pf.Status.ID, func(o map[string]any) { o["destination_ip"] = "0.0.0.0" })
	e.reconcile(r, "https")
	if got := object(e, "portforward", pf.Status.ID)["destination_ip"]; got != "203.0.113.9" {
		t.Fatalf("drift on extra field not reverted: %v", got)
	}
}

// A device is matched by MAC, gets only the radios/ports it lists merged in,
// is updated with a partial PUT, and is never created or deleted.
func TestDevice(t *testing.T) {
	width := int32(40)
	dev := &unifiv1alpha1.Device{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "office-ap"},
		Spec: unifiv1alpha1.DeviceSpec{
			ManagedSpec: home(), MAC: "aa:bb:cc:00:00:01", Name: "Office AP", LEDOverride: "off",
			Radios:        []unifiv1alpha1.DeviceRadio{{Radio: "na", Channel: "36", Width: &width}},
			PortOverrides: []runtime.RawExtension{{Raw: []byte(`{"port_idx":8,"tagged_vlan_mgmt":"block_all"}`)}},
		},
	}
	e := newEnv(t, dev)
	id := e.api.Seed("device", map[string]any{"mac": "aa:bb:cc:00:00:01", "name": "U6 Lite", "led_override": "default",
		"uptime": float64(100),
		"radio_table": []any{
			map[string]any{"radio": "ng", "channel": float64(6), "ht": float64(20)},
			map[string]any{"radio": "na", "channel": float64(44), "ht": float64(80), "min_rssi_enabled": false},
		},
		"port_overrides": []any{map[string]any{"port_idx": float64(1), "name": "Uplink"}}})
	r := NewDeviceReconciler(e.kube)
	e.reconcile(r, "office-ap")
	e.get(dev, "office-ap")
	if c := ready(t, &dev.Status.ManagedStatus); c.Status != metav1.ConditionTrue || dev.Status.ID != id {
		t.Fatalf("not ready/bound: %s %+v", c.Message, dev.Status)
	}
	o := object(e, "device", id)
	radios := o["radio_table"].([]any)
	na := radios[1].(map[string]any)
	if o["name"] != "Office AP" || o["led_override"] != "off" || len(radios) != 2 ||
		radios[0].(map[string]any)["channel"] != float64(6) || na["ht"] != float64(40) || na["min_rssi_enabled"] != false {
		t.Fatalf("device not merged correctly: %v", o)
	}
	if ports := o["port_overrides"].([]any); len(ports) != 2 {
		t.Fatalf("port override not added: %v", ports)
	}
	if o["uptime"] != float64(100) || e.api.Count("PUT", "device") != 1 {
		t.Fatalf("expected one partial PUT that leaves read-only fields alone")
	}
	e.reconcile(r, "office-ap")
	if e.api.Count("PUT", "device") != 1 {
		t.Fatal("in-sync device must not be written")
	}

	// unknown device: not created
	ghost := &unifiv1alpha1.Device{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "ghost"},
		Spec: unifiv1alpha1.DeviceSpec{ManagedSpec: home(), MAC: "aa:bb:cc:00:00:02", Name: "Ghost"}}
	if err := e.kube.Create(e.ctx, ghost); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "ghost")
	e.get(ghost, "ghost")
	if c := ready(t, &ghost.Status.ManagedStatus); c.Reason != unifiv1alpha1.ReasonInvalidSpec || len(e.api.Objects("device")) != 1 {
		t.Fatalf("unknown device must not be created, got %s", c.Reason)
	}

	// delete (policy Delete): the device stays
	if err := e.kube.Delete(e.ctx, dev); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "office-ap")
	if len(e.api.Objects("device")) != 1 {
		t.Fatal("devices must never be deleted")
	}
}

// A site setting is matched by key; only the fields it sets are owned, and
// secretFields come from Secrets.
func TestSiteSetting(t *testing.T) {
	set := &unifiv1alpha1.SiteSetting{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "mgmt"},
		Spec:       unifiv1alpha1.SiteSettingSpec{ManagedSpec: home(), Key: "mgmt"},
	}
	set.Spec.Fields = raw(`{"auto_upgrade_hour":4,"x_ssh_enabled":true}`)
	set.Spec.SecretFields = map[string]unifiv1alpha1.SecretKeySelector{"x_ssh_password": {Name: "mgmt", Key: "ssh"}}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "mgmt"}, Data: map[string][]byte{"ssh": []byte("hunter22")}}
	e := newEnv(t, set, sec)
	id := e.api.Seed("setting", map[string]any{"key": "mgmt", "auto_upgrade_hour": float64(3), "led_enabled": true})
	e.api.Seed("setting", map[string]any{"key": "ntp", "ntp_server_1": "pool.ntp.org"})
	r := NewSiteSettingReconciler(e.kube)
	e.reconcile(r, "mgmt")
	e.get(set, "mgmt")
	if c := ready(t, &set.Status); c.Status != metav1.ConditionTrue || set.Status.ID != id {
		t.Fatalf("not ready/bound: %s", c.Message)
	}
	o := object(e, "setting", id)
	if o["auto_upgrade_hour"] != float64(4) || o["x_ssh_password"] != "hunter22" || o["led_enabled"] != true || o["key"] != "mgmt" {
		t.Fatalf("setting not converged: %v", o)
	}
	e.reconcile(r, "mgmt")
	if n := e.api.Count("PUT", "setting/mgmt"); n != 1 {
		t.Fatalf("expected one update, got %d", n)
	}
	if err := e.kube.Delete(e.ctx, set); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "mgmt")
	if len(e.api.Objects("setting")) != 2 {
		t.Fatal("settings must never be deleted")
	}
}

// UnifiObject manages any REST collection by name, with secretFields.
func TestUnifiObject(t *testing.T) {
	vpn := &unifiv1alpha1.UnifiObject{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "vpn-alice"},
		Spec:       unifiv1alpha1.UnifiObjectSpec{ManagedSpec: home(), Collection: "account", Name: "alice"},
	}
	vpn.Spec.Fields = raw(`{"tunnel_type":3,"tunnel_medium_type":1}`)
	vpn.Spec.SecretFields = map[string]unifiv1alpha1.SecretKeySelector{"x_password": {Name: "vpn", Key: "alice"}}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "vpn"}, Data: map[string][]byte{"alice": []byte("s3cret")}}
	e := newEnv(t, vpn, sec)
	r := NewUnifiObjectReconciler(e.kube)
	e.reconcile(r, "vpn-alice")
	e.get(vpn, "vpn-alice")
	o := object(e, "account", vpn.Status.ID)
	if o["name"] != "alice" || o["x_password"] != "s3cret" || o["tunnel_type"] != float64(3) {
		t.Fatalf("account not created: %v", o)
	}
	// rotating the Secret rewrites the password
	sec.Data["alice"] = []byte("n3w")
	if err := e.kube.Update(e.ctx, sec); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "vpn-alice")
	if got := object(e, "account", vpn.Status.ID)["x_password"]; got != "n3w" {
		t.Fatalf("secret rotation not applied: %v", got)
	}
	if err := e.kube.Delete(e.ctx, vpn); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "vpn-alice")
	if len(e.api.Objects("account")) != 0 {
		t.Fatal("deletionPolicy Delete must delete the object")
	}
	var gone unifiv1alpha1.UnifiObject
	if err := e.kube.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "vpn-alice"}, &gone); err == nil {
		t.Fatal("finalizer not released")
	}
}
