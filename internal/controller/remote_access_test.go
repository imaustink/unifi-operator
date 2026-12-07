package controller

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/equality"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

// status.site.remoteAccess: the VPN servers and Teleport that are on, each
// with the clients of v2 clients/active in its subnet (Teleport's also by
// type), from the same once-per-interval read.
func TestObserveRemoteAccess(t *testing.T) {
	e := newEnv(t)
	e.api.SeedDemo()
	e.api.Seed("networkconf", map[string]any{"name": "WireGuard", "purpose": "remote-user-vpn", "enabled": true,
		"vpn_type": "wireguard-server", "ip_subnet": "192.168.5.1/24", "local_port": float64(51820)})
	e.api.Seed("networkconf", map[string]any{"name": "VPN Server", "purpose": "remote-user-vpn", "enabled": false,
		"vpn_type": "l2tp-server", "ip_subnet": "192.168.2.1/24"})
	e.api.Seed("setting", map[string]any{"key": "teleport", "enabled": true, "subnet_cidr": "192.168.3.1/24"})
	e.api.Seed(fake.ClientsActive, map[string]any{"type": "TELEPORT", "display_name": "UTR 90:41", "ip": "10.0.0.9",
		"uptime": float64(583), "rx_bytes": float64(55), "tx_bytes": float64(264)})
	e.api.Seed(fake.ClientsActive, map[string]any{"type": "VPN", "name": "mac-mac", "ip": "192.168.5.10", "uptime": float64(60)})
	e.api.Seed(fake.ClientsActive, map[string]any{"type": "WIRED", "hostname": "nas", "ip": "192.168.1.50"})
	e.reconcile(&UnifiControllerReconciler{Client: e.kube}, "home")
	var uc unifiv1alpha1.UnifiController
	e.get(&uc, "home")
	got := uc.Status.Site.RemoteAccess
	want := []unifiv1alpha1.RemoteAccessServer{
		{Type: "teleport", Name: "Teleport", Subnet: "192.168.3.1/24", Clients: []unifiv1alpha1.RemoteAccessClient{
			{Name: "UTR 90:41", IP: "10.0.0.9", Uptime: 583, RxBytes: 55, TxBytes: 264}}},
		{Type: "wireguard", Name: "WireGuard", Subnet: "192.168.5.1/24", Port: 51820, Clients: []unifiv1alpha1.RemoteAccessClient{
			{Name: "mac-mac", IP: "192.168.5.10", Uptime: 60}}},
	}
	if !equality.Semantic.DeepEqual(got, want) {
		t.Fatalf("remoteAccess = %+v\nwant %+v", got, want)
	}
	if n := e.api.Count("GET", "v2/clients/active"); n != 1 {
		t.Fatalf("v2 clients/active read %d times, want once", n)
	}
}

// No VPN server or Teleport on: no remoteAccess.
func TestObserveRemoteAccessNone(t *testing.T) {
	e, _ := observed(t)
	var uc unifiv1alpha1.UnifiController
	e.get(&uc, "home")
	if uc.Status.Site == nil || uc.Status.Site.RemoteAccess != nil {
		t.Fatalf("site = %+v", uc.Status.Site)
	}
}
