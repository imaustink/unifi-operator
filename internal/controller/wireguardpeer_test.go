package controller

import (
	"encoding/base64"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

const wgNet = "net-wg"

var wgPeers = fake.WireGuardPeers(wgNet)

// wgKey is a well-formed WireGuard key made of c.
func wgKey(c byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(c), 32)))
}

// seedWGServer adds a WireGuard server network to the fake.
func seedWGServer(e *env) {
	e.api.Seed("networkconf", map[string]any{"_id": wgNet, "name": "WireGuard", "purpose": "remote-user-vpn",
		"vpn_type": "wireguard-server", "ip_subnet": "192.168.3.1/24", "local_port": float64(51820)})
}

// wgServerObject is a synced UnifiObject declaring the server.
func wgServerObject() *unifiv1alpha1.UnifiObject {
	return &unifiv1alpha1.UnifiObject{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wireguard"},
		Spec:       unifiv1alpha1.UnifiObjectSpec{ManagedSpec: home(), Collection: "networkconf", Name: "WireGuard"},
		Status:     unifiv1alpha1.ManagedStatus{ID: wgNet},
	}
}

func wgPeer(name string) *unifiv1alpha1.WireGuardPeer {
	return &unifiv1alpha1.WireGuardPeer{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.WireGuardPeerSpec{
			ManagedSpec: home(),
			ServerRef:   &unifiv1alpha1.LocalObjectReference{Name: "wireguard"},
			InterfaceIP: "192.168.3.2",
			PublicKey:   wgKey('p'),
			AllowedIPs:  []string{"10.10.0.0/24"},
		},
	}
}

func wgPSKSecret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wg-psk"},
		Data: map[string][]byte{"laptop": []byte(wgKey('s') + "\n")}}
}

func TestWireGuardPeerLifecycle(t *testing.T) {
	p := wgPeer("laptop")
	p.Spec.PresharedKeySecretRef = &unifiv1alpha1.SecretKeySelector{Name: "wg-psk", Key: "laptop"}
	e := newEnv(t, wgServerObject(), wgPSKSecret(), p)
	seedWGServer(e)
	r := NewWireGuardPeerReconciler(e.kube)

	// create, through the batch endpoint
	e.reconcile(r, "laptop")
	e.get(p, "laptop")
	if c := ready(t, &p.Status.ManagedStatus); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	objs := e.api.Objects(wgPeers)
	if len(objs) != 1 || objs[0]["_id"] != p.Status.ID {
		t.Fatalf("expected one peer bound to status.id, got %v", objs)
	}
	if c := e.api.Count("POST", wgPeers+"/batch"); c != 1 {
		t.Fatalf("expected one batch create, got %d", c)
	}
	want := map[string]any{"name": "laptop", "interface_ip": "192.168.3.2", "public_key": wgKey('p'),
		"network_id": wgNet, "preshared_key": wgKey('s')}
	for k, v := range want {
		if objs[0][k] != v {
			t.Errorf("%s = %v, want %v", k, objs[0][k], v)
		}
	}
	if a, _ := objs[0]["allowed_ips"].([]any); len(a) != 1 || a[0] != "10.10.0.0/24" {
		t.Errorf("allowed_ips = %v", objs[0]["allowed_ips"])
	}

	// steady state: no writes
	e.reconcile(r, "laptop")
	if c := e.api.Count("PUT", wgPeers+"/batch"); c != 0 {
		t.Fatalf("expected no updates when in sync, got %d", c)
	}

	// drift is reverted with one whole-peer PUT
	e.api.Mutate(wgPeers, p.Status.ID, func(o map[string]any) { o["allowed_ips"] = []any{} })
	e.reconcile(r, "laptop")
	if c := e.api.Count("PUT", wgPeers+"/batch"); c != 1 {
		t.Fatalf("expected exactly one update, got %d", c)
	}
	got := e.api.Objects(wgPeers)[0]
	if a, _ := got["allowed_ips"].([]any); len(a) != 1 || got["preshared_key"] != wgKey('s') {
		t.Fatalf("drift not corrected or pre-shared key lost: %v", got)
	}

	// a rotated pre-shared key is written
	s := wgPSKSecret()
	s.Data["laptop"] = []byte(wgKey('t'))
	if err := e.kube.Update(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "laptop")
	if got := e.api.Objects(wgPeers)[0]; got["preshared_key"] != wgKey('t') {
		t.Fatalf("pre-shared key not rotated: %v", got["preshared_key"])
	}

	// delete the resource: the peer is removed through batch_delete
	if err := e.kube.Delete(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "laptop")
	if len(e.api.Objects(wgPeers)) != 0 || e.api.Count("POST", wgPeers+"/batch_delete") != 1 {
		t.Fatal("expected the peer to be deleted through batch_delete")
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "laptop"}, p); err == nil {
		t.Fatal("expected the resource to be gone after finalizer removal")
	}
}

// A peer made in the UI with a pre-shared key, adopted by a resource that
// doesn't manage the key: updates keep it (the PUT replaces the whole peer).
func TestWireGuardPeerKeepsUnmanagedPresharedKey(t *testing.T) {
	p := wgPeer("phone")
	p.Spec.ServerRef, p.Spec.ServerName = nil, "WireGuard"
	e := newEnv(t, p)
	seedWGServer(e)
	id := e.api.Seed(wgPeers, map[string]any{"name": "phone", "network_id": wgNet, "interface_ip": "192.168.3.9",
		"public_key": wgKey('p'), "allowed_ips": []any{"10.10.0.0/24"}, "preshared_key": wgKey('u')})
	r := NewWireGuardPeerReconciler(e.kube)
	e.reconcile(r, "phone")
	e.get(p, "phone")
	if p.Status.ID != id || !p.Status.Adopted {
		t.Fatalf("expected to adopt %s, got %+v", id, p.Status)
	}
	got := object(e, wgPeers, id)
	if got["interface_ip"] != "192.168.3.2" || got["preshared_key"] != wgKey('u') {
		t.Fatalf("expected interface_ip updated and the UI's pre-shared key kept, got %v", got)
	}
}

// Observe adopts by name and reports drift without writing.
func TestWireGuardPeerObserve(t *testing.T) {
	p := wgPeer("tablet")
	p.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, wgServerObject(), p)
	seedWGServer(e)
	id := e.api.Seed(wgPeers, map[string]any{"name": "tablet", "network_id": wgNet, "interface_ip": "192.168.3.2",
		"public_key": wgKey('p'), "allowed_ips": []any{}})
	r := NewWireGuardPeerReconciler(e.kube)
	e.reconcile(r, "tablet")
	e.get(p, "tablet")
	c := ready(t, &p.Status.ManagedStatus)
	if p.Status.ID != id || c.Reason != unifiv1alpha1.ReasonDriftDetected ||
		len(p.Status.PendingChanges) != 1 || p.Status.PendingChanges[0] != "allowed_ips" {
		t.Fatalf("expected DriftDetected on allowed_ips, got %s %v (%s)", c.Reason, p.Status.PendingChanges, c.Message)
	}
	if e.api.Count("POST", wgPeers+"/batch")+e.api.Count("PUT", wgPeers+"/batch") != 0 {
		t.Fatal("Observe must not write")
	}
}

func TestWireGuardPeerInvalid(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*unifiv1alpha1.WireGuardPeer, *unifiv1alpha1.UnifiObject)
		reason string
	}{
		{"server not synced", func(_ *unifiv1alpha1.WireGuardPeer, o *unifiv1alpha1.UnifiObject) { o.Status.ID = "" },
			unifiv1alpha1.ReasonDependencyNotReady},
		{"server missing", func(p *unifiv1alpha1.WireGuardPeer, _ *unifiv1alpha1.UnifiObject) {
			p.Spec.ServerRef.Name = "nope"
		}, unifiv1alpha1.ReasonDependencyNotReady},
		{"server not wireguard", func(p *unifiv1alpha1.WireGuardPeer, _ *unifiv1alpha1.UnifiObject) {
			p.Spec.ServerRef, p.Spec.ServerName = nil, "Default"
		}, unifiv1alpha1.ReasonInvalidSpec},
		{"wrong collection", func(_ *unifiv1alpha1.WireGuardPeer, o *unifiv1alpha1.UnifiObject) {
			o.Spec.Collection = "wlanconf"
		}, unifiv1alpha1.ReasonInvalidSpec},
		{"outside subnet", func(p *unifiv1alpha1.WireGuardPeer, _ *unifiv1alpha1.UnifiObject) {
			p.Spec.InterfaceIP = "192.168.4.2"
		}, unifiv1alpha1.ReasonInvalidSpec},
		{"server address", func(p *unifiv1alpha1.WireGuardPeer, _ *unifiv1alpha1.UnifiObject) {
			p.Spec.InterfaceIP = "192.168.3.1"
		}, unifiv1alpha1.ReasonInvalidSpec},
		{"bad pre-shared key", func(p *unifiv1alpha1.WireGuardPeer, _ *unifiv1alpha1.UnifiObject) {
			p.Spec.PresharedKeySecretRef = &unifiv1alpha1.SecretKeySelector{Name: "bad-psk", Key: "k"}
		}, unifiv1alpha1.ReasonInvalidSpec},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, o := wgPeer("x"), wgServerObject()
			tc.mutate(p, o)
			bad := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad-psk"},
				Data: map[string][]byte{"k": []byte("not-a-key")}}
			e := newEnv(t, o, bad, p)
			seedWGServer(e)
			e.reconcile(NewWireGuardPeerReconciler(e.kube), "x")
			e.get(p, "x")
			if c := ready(t, &p.Status.ManagedStatus); c.Reason != tc.reason {
				t.Fatalf("expected %s, got %s: %s", tc.reason, c.Reason, c.Message)
			}
			if len(e.api.Objects(wgPeers)) != 0 {
				t.Fatal("nothing should be created")
			}
		})
	}
}

// syncedPeer creates the server and a peer bound to it, and returns the peer.
func syncedPeer(t *testing.T) (*env, *ManagedReconciler[*unifiv1alpha1.WireGuardPeer], *unifiv1alpha1.WireGuardPeer) {
	t.Helper()
	p := wgPeer("laptop")
	e := newEnv(t, wgServerObject(), p)
	seedWGServer(e)
	r := NewWireGuardPeerReconciler(e.kube)
	e.reconcile(r, "laptop")
	e.get(p, "laptop")
	if p.Status.ID == "" || p.Status.ServerID != wgNet {
		t.Fatalf("expected a peer on %s, status %+v", wgNet, p.Status)
	}
	return e, r, p
}

func deletePeer(t *testing.T, e *env, r *ManagedReconciler[*unifiv1alpha1.WireGuardPeer], p *unifiv1alpha1.WireGuardPeer) {
	t.Helper()
	if err := e.kube.Delete(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "laptop")
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "laptop"}, p); err == nil {
		t.Fatal("expected the resource to be gone after finalizer removal")
	}
}

// The server's UnifiObject is deleted with deletionPolicy Orphan, so the
// network stays on the controller: deleting the peer still removes it there,
// through status.serverID.
func TestWireGuardPeerServerObjectGone(t *testing.T) {
	e, r, p := syncedPeer(t)
	var o unifiv1alpha1.UnifiObject
	e.get(&o, "wireguard")
	if err := e.kube.Delete(e.ctx, &o); err != nil {
		t.Fatal(err)
	}
	deletePeer(t, e, r, p)
	if objs := e.api.Objects(wgPeers); len(objs) != 0 {
		t.Fatalf("expected the peer deleted from the controller, got %v", objs)
	}
}

// serverRef changed after the peer was made: the delete goes to the server
// the peer is on, not the new one.
func TestWireGuardPeerServerRefChanged(t *testing.T) {
	e, r, p := syncedPeer(t)
	e.api.Seed("networkconf", map[string]any{"_id": "net-wg2", "name": "WireGuard 2", "purpose": "remote-user-vpn",
		"vpn_type": "wireguard-server", "ip_subnet": "192.168.3.1/24"})
	other := wgServerObject()
	other.Name, other.Spec.Name, other.Status.ID = "wireguard-2", "WireGuard 2", "net-wg2"
	other.ResourceVersion = ""
	if err := e.kube.Create(e.ctx, other); err != nil {
		t.Fatal(err)
	}
	p.Spec.ServerRef.Name = "wireguard-2"
	if err := e.kube.Update(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	deletePeer(t, e, r, p)
	if objs := e.api.Objects(wgPeers); len(objs) != 0 {
		t.Fatalf("expected the peer deleted from its original server, got %v", objs)
	}
}

// The server network itself is gone from the controller, peers and all:
// deleting the peer releases the finalizer.
func TestWireGuardPeerServerGone(t *testing.T) {
	e, r, p := syncedPeer(t)
	var o unifiv1alpha1.UnifiObject
	e.get(&o, "wireguard")
	if err := e.kube.Delete(e.ctx, &o); err != nil {
		t.Fatal(err)
	}
	e.api.Remove("networkconf", wgNet)
	deletePeer(t, e, r, p)
}
