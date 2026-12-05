package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

const (
	ns        = "network"
	forwardIP = "192.168.1.50"
)

type env struct {
	t    *testing.T
	ctx  context.Context
	kube client.Client
	api  *fake.Server
}

func newEnv(t *testing.T, objs ...client.Object) *env {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := unifiv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	api := fake.NewServer("test-key")
	t.Cleanup(api.Close)

	objs = append([]client.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "unifi-api"},
			Data:       map[string][]byte{"api-key": []byte("test-key\n")},
		},
		&unifiv1alpha1.UnifiController{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "home"},
			Spec: unifiv1alpha1.UnifiControllerSpec{
				URL:             api.URL,
				Site:            "default",
				APIKeySecretRef: &unifiv1alpha1.SecretKeySelector{Name: "unifi-api", Key: "api-key"},
				APIStyle:        "UnifiOS",
				SyncInterval:    &metav1.Duration{Duration: 7 * time.Minute},
			},
		},
	}, objs...)
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&unifiv1alpha1.UnifiController{}, &unifiv1alpha1.PortForward{},
			&unifiv1alpha1.Network{}, &unifiv1alpha1.WirelessNetwork{}, &unifiv1alpha1.DHCPReservation{},
			&unifiv1alpha1.Device{}, &unifiv1alpha1.SiteSetting{}, &unifiv1alpha1.UnifiObject{},
			&unifiv1alpha1.NATRule{}, &unifiv1alpha1.FirewallZone{}, &unifiv1alpha1.FirewallPolicy{},
			&unifiv1alpha1.WireGuardPeer{}).
		Build()
	return &env{t: t, ctx: context.Background(), kube: kube, api: api}
}

func (e *env) reconcile(r interface {
	Reconcile(context.Context, ctrl.Request) (ctrl.Result, error)
}, name string) ctrl.Result {
	e.t.Helper()
	res, err := r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}})
	if err != nil {
		e.t.Fatalf("reconcile %s: %v", name, err)
	}
	return res
}

func (e *env) get(obj client.Object, name string) {
	e.t.Helper()
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: name}, obj); err != nil {
		e.t.Fatal(err)
	}
}

func ready(t *testing.T, status *unifiv1alpha1.ManagedStatus) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(status.Conditions, unifiv1alpha1.ConditionReady)
	if c == nil {
		t.Fatal("no Ready condition")
	}
	return c
}

func portForward(name string) *unifiv1alpha1.PortForward {
	return &unifiv1alpha1.PortForward{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: unifiv1alpha1.PortForwardSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Protocol:    "tcp",
			WANPort:     "443",
			ForwardIP:   forwardIP,
			ForwardPort: "8443",
		},
	}
}

func TestUnifiControllerHealth(t *testing.T) {
	e := newEnv(t)
	r := &UnifiControllerReconciler{Client: e.kube}
	e.reconcile(r, "home")
	var uc unifiv1alpha1.UnifiController
	e.get(&uc, "home")
	if !meta.IsStatusConditionTrue(uc.Status.Conditions, unifiv1alpha1.ConditionReady) || uc.Status.Version != "9.5.21" {
		t.Fatalf("expected ready with version, got %+v", uc.Status)
	}

	e.api.APIKey = "rotated"
	if res := e.reconcile(r, "home"); res.RequeueAfter != retryLong {
		t.Fatalf("expected short requeue on failure, got %v", res.RequeueAfter)
	}
	e.get(&uc, "home")
	if meta.IsStatusConditionTrue(uc.Status.Conditions, unifiv1alpha1.ConditionReady) {
		t.Fatal("expected not ready with a bad API key")
	}
}

func TestPortForwardLifecycle(t *testing.T) {
	e := newEnv(t, portForward("https"))
	r := NewPortForwardReconciler(e.kube)

	// create
	if res := e.reconcile(r, "https"); res.RequeueAfter != 7*time.Minute {
		t.Fatalf("expected requeue at syncInterval, got %v", res.RequeueAfter)
	}
	var pf unifiv1alpha1.PortForward
	e.get(&pf, "https")
	if c := ready(t, &pf.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %s", c.Message)
	}
	objs := e.api.Objects("portforward")
	if len(objs) != 1 || objs[0]["_id"] != pf.Status.ID {
		t.Fatalf("expected one port forward bound to status.id, got %v", objs)
	}
	want := map[string]any{"name": "https", "proto": "tcp", "dst_port": "443", "fwd": forwardIP,
		"fwd_port": "8443", "src": "any", "pfwd_interface": "wan", "enabled": true}
	for k, v := range want {
		if objs[0][k] != v {
			t.Errorf("%s = %v, want %v", k, objs[0][k], v)
		}
	}
	if pf.Status.Adopted {
		t.Error("created object must not be marked adopted")
	}

	// steady state: no writes
	e.reconcile(r, "https")
	if n := e.api.Count("PUT", "portforward"); n != 0 {
		t.Fatalf("expected no updates when in sync, got %d", n)
	}

	// drift made in the UI is reverted, unmanaged fields survive
	e.api.Mutate("portforward", pf.Status.ID, func(o map[string]any) {
		o["fwd"] = "192.168.1.99"
		o["dst_port"] = float64(443) // some versions return numbers
		o["destination_ip"] = "any"  // field the operator doesn't model
	})
	e.reconcile(r, "https")
	got := e.api.Objects("portforward")[0]
	if got["fwd"] != forwardIP || got["destination_ip"] != "any" {
		t.Fatalf("drift not corrected or unmanaged field lost: %v", got)
	}
	if n := e.api.Count("PUT", "portforward"); n != 1 {
		t.Fatalf("expected exactly one update, got %d", n)
	}

	// deleted out-of-band: recreated
	if err := deleteRaw(e, "portforward", pf.Status.ID); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "https")
	e.get(&pf, "https")
	if len(e.api.Objects("portforward")) != 1 || e.api.Objects("portforward")[0]["_id"] != pf.Status.ID {
		t.Fatal("expected object to be recreated and rebound")
	}

	// delete CR: UniFi object removed, finalizer released
	if err := e.kube.Delete(e.ctx, &pf); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "https")
	if len(e.api.Objects("portforward")) != 0 {
		t.Fatal("expected UniFi object to be deleted")
	}
	if err := e.kube.Get(e.ctx, types.NamespacedName{Namespace: ns, Name: "https"}, &pf); err == nil {
		t.Fatal("expected CR to be gone after finalizer removal")
	}
}

func deleteRaw(e *env, collection, id string) error {
	conn, err := Connect(e.ctx, e.kube, ns, "home")
	if err != nil {
		return err
	}
	return conn.Client.Delete(e.ctx, collection, id)
}

func TestPortForwardAdoptAndOrphan(t *testing.T) {
	pf := portForward("plex")
	pf.Spec.DeletionPolicy = unifiv1alpha1.DeletionPolicyOrphan
	e := newEnv(t, pf)
	id := e.api.Seed("portforward", map[string]any{"name": "plex", "fwd": "10.0.0.1", "dst_port": "443", "custom": "keep"})

	r := NewPortForwardReconciler(e.kube)
	e.reconcile(r, "plex")
	e.get(pf, "plex")
	if pf.Status.ID != id || !pf.Status.Adopted {
		t.Fatalf("expected adoption of %s, got %+v", id, pf.Status)
	}
	if e.api.Count("POST", "portforward") != 0 {
		t.Fatal("adoption must not create")
	}
	obj := e.api.Objects("portforward")[0]
	if obj["fwd"] != forwardIP || obj["custom"] != "keep" {
		t.Fatalf("adopted object not converged: %v", obj)
	}

	if err := e.kube.Delete(e.ctx, pf); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "plex")
	if len(e.api.Objects("portforward")) != 1 {
		t.Fatal("Orphan policy must keep the UniFi object")
	}
}

func TestAmbiguousName(t *testing.T) {
	e := newEnv(t, portForward("dup"))
	e.api.Seed("portforward", map[string]any{"name": "dup"})
	e.api.Seed("portforward", map[string]any{"name": "dup"})
	r := NewPortForwardReconciler(e.kube)
	e.reconcile(r, "dup")
	var pf unifiv1alpha1.PortForward
	e.get(&pf, "dup")
	if c := ready(t, &pf.Status); c.Reason != unifiv1alpha1.ReasonAmbiguous {
		t.Fatalf("expected AmbiguousMatch, got %s: %s", c.Reason, c.Message)
	}
}

func TestMissingController(t *testing.T) {
	pf := portForward("x")
	pf.Spec.ControllerRef.Name = "nope"
	e := newEnv(t, pf)
	r := NewPortForwardReconciler(e.kube)
	e.reconcile(r, "x")
	e.get(pf, "x")
	if c := ready(t, &pf.Status); c.Reason != unifiv1alpha1.ReasonControllerNotReady {
		t.Fatalf("expected ControllerNotReady, got %s", c.Reason)
	}
}

func TestNetworkAndWiFi(t *testing.T) {
	vlan := int32(20)
	network := &unifiv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "iot"},
		Spec: unifiv1alpha1.NetworkSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			VLAN:        &vlan,
			Subnet:      "192.168.20.1/24",
			DHCP:        &unifiv1alpha1.NetworkDHCP{DNSServers: []string{"1.1.1.1"}},
		},
	}
	wifi := &unifiv1alpha1.WirelessNetwork{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "iot-wifi"},
		Spec: unifiv1alpha1.WirelessNetworkSpec{
			ManagedSpec:         unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Name:                "Things",
			WPAMode:             "wpa2-wpa3",
			PassphraseSecretRef: &unifiv1alpha1.SecretKeySelector{Name: "wifi", Key: "passphrase"},
			NetworkRef:          &unifiv1alpha1.LocalObjectReference{Name: "iot"},
			Band:                "2g",
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "wifi"},
		Data:       map[string][]byte{"passphrase": []byte("correct horse")},
	}
	e := newEnv(t, network, wifi, secret)
	e.api.HideSecrets = true
	nr, wr := NewNetworkReconciler(e.kube), NewWirelessNetworkReconciler(e.kube)

	// WiFi waits for its network
	if res := e.reconcile(wr, "iot-wifi"); res.RequeueAfter != retryShort {
		t.Fatalf("expected retry while dependency is pending, got %v", res.RequeueAfter)
	}
	e.get(wifi, "iot-wifi")
	if c := ready(t, &wifi.Status); c.Reason != unifiv1alpha1.ReasonDependencyNotReady {
		t.Fatalf("expected DependencyNotReady, got %s", c.Reason)
	}

	e.reconcile(nr, "iot")
	e.get(network, "iot")
	var net map[string]any
	for _, o := range e.api.Objects("networkconf") {
		if o["_id"] == network.Status.ID {
			net = o
		}
	}
	if net == nil || net["vlan"] != float64(20) || net["dhcpd_start"] != "192.168.20.6" ||
		net["dhcpd_stop"] != "192.168.20.254" || net["dhcpd_dns_1"] != "1.1.1.1" {
		t.Fatalf("unexpected network: %v", net)
	}

	e.reconcile(wr, "iot-wifi")
	e.get(wifi, "iot-wifi")
	if c := ready(t, &wifi.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("wifi not ready: %s", c.Message)
	}
	wlans := e.api.Objects("wlanconf")
	if len(wlans) != 1 {
		t.Fatalf("expected one WLAN, got %d", len(wlans))
	}
	w := wlans[0]
	if w["name"] != "Things" || w["networkconf_id"] != network.Status.ID || w["x_passphrase"] != "correct horse" ||
		w["wpa3_transition"] != true || w["usergroup_id"] != "usergroup-default" || w["wlan_band"] != "2g" {
		t.Fatalf("unexpected WLAN: %v", w)
	}
	if ids, _ := w["ap_group_ids"].([]any); len(ids) != 1 || ids[0] != "apgroup-default" {
		t.Fatalf("expected default AP group, got %v", w["ap_group_ids"])
	}

	// steady state with secrets hidden by the API: hash prevents needless writes
	e.reconcile(wr, "iot-wifi")
	if n := e.api.Count("PUT", "wlanconf"); n != 0 {
		t.Fatalf("expected no updates in steady state, got %d", n)
	}

	// passphrase rotation is pushed
	secret.Data["passphrase"] = []byte("battery staple")
	if err := e.kube.Update(e.ctx, secret); err != nil {
		t.Fatal(err)
	}
	e.reconcile(wr, "iot-wifi")
	if got := e.api.Objects("wlanconf")[0]["x_passphrase"]; got != "battery staple" {
		t.Fatalf("passphrase not rotated: %v", got)
	}

	// create-only defaults are not enforced: moving the SSID to other APs in the UI sticks
	e.api.Mutate("wlanconf", wifi.Status.ID, func(o map[string]any) { o["ap_group_ids"] = []any{"apgroup-upstairs"} })
	puts := e.api.Count("PUT", "wlanconf")
	e.reconcile(wr, "iot-wifi")
	if e.api.Count("PUT", "wlanconf") != puts {
		t.Fatal("operator fought a create-only field")
	}
}

func TestInvalidSpecs(t *testing.T) {
	short := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "short"}, Data: map[string][]byte{"p": []byte("short")}}
	wifi := &unifiv1alpha1.WirelessNetwork{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad"},
		Spec: unifiv1alpha1.WirelessNetworkSpec{
			ManagedSpec:         unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			PassphraseSecretRef: &unifiv1alpha1.SecretKeySelector{Name: "short", Key: "p"},
		},
	}
	network := &unifiv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "bad"},
		Spec: unifiv1alpha1.NetworkSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Subnet:      "192.168.30.1/24",
			DHCP:        &unifiv1alpha1.NetworkDHCP{Start: "10.0.0.10"},
		},
	}
	e := newEnv(t, short, wifi, network)

	if res := e.reconcile(NewWirelessNetworkReconciler(e.kube), "bad"); res.RequeueAfter != 0 {
		t.Fatal("invalid specs should wait for a spec change, not retry")
	}
	e.get(wifi, "bad")
	if c := ready(t, &wifi.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec {
		t.Fatalf("expected InvalidSpec, got %s", c.Reason)
	}
	e.reconcile(NewNetworkReconciler(e.kube), "bad")
	e.get(network, "bad")
	if c := ready(t, &network.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec {
		t.Fatalf("expected InvalidSpec, got %s: %s", c.Reason, c.Message)
	}
	if len(e.api.Objects("wlanconf")) != 0 {
		t.Fatal("nothing should be created for invalid specs")
	}
}

func TestCredentialsLogin(t *testing.T) {
	pf := portForward("ssh")
	pf.Spec.ControllerRef.Name = "home-login"
	creds := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "unifi-login"},
		Data:       map[string][]byte{"username": []byte("operator"), "password": []byte("hunter22")},
	}
	e := newEnv(t, pf, creds)
	e.api.APIKey = "" // this console only accepts session login
	e.api.Username, e.api.Password = "operator", "hunter22"
	uc := &unifiv1alpha1.UnifiController{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "home-login"},
		Spec: unifiv1alpha1.UnifiControllerSpec{
			URL:                  e.api.URL,
			CredentialsSecretRef: &unifiv1alpha1.CredentialsSecretRef{Name: "unifi-login"},
		},
	}
	if err := e.kube.Create(e.ctx, uc); err != nil {
		t.Fatal(err)
	}

	health := &UnifiControllerReconciler{Client: e.kube}
	r := NewPortForwardReconciler(e.kube)
	e.reconcile(health, "home-login")
	e.reconcile(r, "ssh")
	e.reconcile(r, "ssh")
	e.reconcile(health, "home-login")

	e.get(uc, "home-login")
	if !meta.IsStatusConditionTrue(uc.Status.Conditions, unifiv1alpha1.ConditionReady) {
		t.Fatalf("controller not ready: %+v", uc.Status.Conditions)
	}
	e.get(pf, "ssh")
	if c := ready(t, &pf.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("port forward not synced: %s", c.Message)
	}
	if n := e.api.Logins(); n != 1 {
		t.Fatalf("expected the session to be reused across reconciles, got %d logins", n)
	}

	// Rotating the password builds a new client and logs in again.
	e.api.Password = "rotated-pw"
	creds.Data["password"] = []byte("rotated-pw")
	if err := e.kube.Update(e.ctx, creds); err != nil {
		t.Fatal(err)
	}
	e.api.ExpireSessions()
	e.reconcile(r, "ssh")
	e.get(pf, "ssh")
	if c := ready(t, &pf.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready after rotation: %s", c.Message)
	}
	if n := e.api.Logins(); n != 2 {
		t.Fatalf("expected a fresh login after rotation, got %d", n)
	}
}

func writes(e *env, collection string) int {
	return e.api.Count("POST", collection) + e.api.Count("PUT", collection) + e.api.Count("DELETE", collection)
}

func TestObserveMode(t *testing.T) {
	pf := portForward("plex")
	pf.Spec.Mode = unifiv1alpha1.ModeObserve
	ghost := portForward("ghost")
	ghost.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, pf, ghost)
	id := e.api.Seed("portforward", map[string]any{"name": "plex", "fwd": "10.0.0.9", "dst_port": "443",
		"fwd_port": "8443", "proto": "tcp", "src": "any", "pfwd_interface": "wan", "enabled": true})
	r := NewPortForwardReconciler(e.kube)

	// Drift is reported, nothing is written.
	e.reconcile(r, "plex")
	e.get(pf, "plex")
	c := ready(t, &pf.Status)
	if c.Reason != unifiv1alpha1.ReasonDriftDetected || pf.Status.ID != id || !pf.Status.Adopted {
		t.Fatalf("expected drift on adopted object, got %s %q status=%+v", c.Reason, c.Message, pf.Status)
	}
	if len(pf.Status.PendingChanges) != 1 || pf.Status.PendingChanges[0] != "fwd" {
		t.Fatalf("pendingChanges = %v, want [fwd]", pf.Status.PendingChanges)
	}

	// Missing objects are reported, not created.
	e.reconcile(r, "ghost")
	e.get(ghost, "ghost")
	if c := ready(t, &ghost.Status); c.Reason != unifiv1alpha1.ReasonNotFound {
		t.Fatalf("expected NotFound, got %s", c.Reason)
	}
	if n := writes(e, "portforward"); n != 0 {
		t.Fatalf("Observe mode wrote to UniFi %d times", n)
	}

	// Once UniFi matches, it reports in sync.
	e.api.Mutate("portforward", id, func(o map[string]any) { o["fwd"] = forwardIP })
	e.reconcile(r, "plex")
	e.get(pf, "plex")
	if c := ready(t, &pf.Status); c.Reason != unifiv1alpha1.ReasonInSync || len(pf.Status.PendingChanges) != 0 {
		t.Fatalf("expected InSync, got %s %v", c.Reason, pf.Status.PendingChanges)
	}

	// Deleting an observed resource never deletes the UniFi object, even with deletionPolicy Delete.
	if err := e.kube.Delete(e.ctx, ghost); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "ghost")
	e.get(pf, "plex")
	if err := e.kube.Delete(e.ctx, pf); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "plex")
	if n := writes(e, "portforward"); n != 0 || len(e.api.Objects("portforward")) != 1 {
		t.Fatalf("deleting observed resources touched UniFi (writes=%d)", n)
	}
}

func TestObserveThenManage(t *testing.T) {
	pf := portForward("plex")
	pf.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, pf)
	id := e.api.Seed("portforward", map[string]any{"name": "plex", "fwd": "10.0.0.9", "dst_port": "443"})
	r := NewPortForwardReconciler(e.kube)
	e.reconcile(r, "plex")

	e.get(pf, "plex")
	pf.Spec.Mode = unifiv1alpha1.ModeManage
	if err := e.kube.Update(e.ctx, pf); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "plex")
	e.get(pf, "plex")
	obj := e.api.Objects("portforward")[0]
	if obj["_id"] != id || obj["fwd"] != forwardIP || len(pf.Status.PendingChanges) != 0 {
		t.Fatalf("Manage did not converge the observed object: %v status=%+v", obj, pf.Status)
	}
	if c := ready(t, &pf.Status); c.Reason != unifiv1alpha1.ReasonSynced {
		t.Fatalf("expected Synced, got %s", c.Reason)
	}
}

func TestWiFiAdoptWithoutPassphrase(t *testing.T) {
	adopt := &unifiv1alpha1.WirelessNetwork{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "home"},
		Spec: unifiv1alpha1.WirelessNetworkSpec{
			ManagedSpec: unifiv1alpha1.ManagedSpec{ControllerRef: unifiv1alpha1.LocalObjectReference{Name: "home"}},
			Name:        "Home",
			Hidden:      true,
		},
	}
	create := adopt.DeepCopy()
	create.Name, create.Spec.Name = "new", "Brand New"
	e := newEnv(t, adopt, create)
	e.api.Seed("wlanconf", map[string]any{"name": "Home", "security": "wpapsk", "x_passphrase": "keep-this-one",
		"networkconf_id": "net-default", "ap_group_ids": []any{"apgroup-default"}})
	r := NewWirelessNetworkReconciler(e.kube)

	e.reconcile(r, "home")
	e.get(adopt, "home")
	if c := ready(t, &adopt.Status); c.Status != metav1.ConditionTrue {
		t.Fatalf("adopt failed: %s", c.Message)
	}
	w := e.api.Objects("wlanconf")[0]
	if w["x_passphrase"] != "keep-this-one" || w["hide_ssid"] != true {
		t.Fatalf("passphrase must be untouched while owned fields converge: %v", w)
	}

	e.reconcile(r, "new")
	e.get(create, "new")
	if c := ready(t, &create.Status); c.Reason != unifiv1alpha1.ReasonInvalidSpec ||
		!strings.Contains(c.Message, "required to create") {
		t.Fatalf("expected InvalidSpec for creating without a passphrase, got %s: %s", c.Reason, c.Message)
	}
	if e.api.Count("POST", "wlanconf") != 0 {
		t.Fatal("must not create a WLAN without a passphrase")
	}
}
