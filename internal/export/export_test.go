package export_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"maps"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/controller"
	"github.com/imaustink/unifi-operator/internal/export"
	"github.com/imaustink/unifi-operator/internal/unifi"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

// realistic seeds objects shaped like a UniFi Network 9-11 controller's.
func realistic(s *fake.Server) {
	s.Mutate("networkconf", "net-default", func(o map[string]any) {
		maps.Copy(o, map[string]any{"enabled": true, "networkgroup": "LAN", "vlan_enabled": false,
			"dhcpd_enabled": true, "dhcpd_start": "192.168.1.6", "dhcpd_stop": "192.168.1.254",
			"dhcpd_dns_enabled": false, "internet_access_enabled": true, "igmp_snooping": false, "domain_name": ""})
	})
	s.Seed("networkconf", map[string]any{"_id": "net-iot", "name": "IoT", "purpose": "corporate", "enabled": true,
		"networkgroup": "LAN", "vlan_enabled": true, "vlan": "20", "ip_subnet": "192.168.20.1/24",
		"dhcpd_enabled": true, "dhcpd_start": "192.168.20.10", "dhcpd_stop": "192.168.20.200",
		"dhcpd_leasetime": float64(86400), "dhcpd_dns_enabled": true, "dhcpd_dns_1": "1.1.1.1", "dhcpd_dns_2": "9.9.9.9",
		"dhcpd_dns_3": "", "dhcpd_dns_4": "", "internet_access_enabled": false, "igmp_snooping": true,
		"domain_name": "iot.lan"})
	s.Seed("networkconf", map[string]any{"_id": "net-wan", "name": "Internet 1", "purpose": "wan"})
	s.Seed("networkconf", map[string]any{"_id": "net-vpn", "name": "Teleport", "purpose": "remote-user-vpn"})

	s.Seed("wlanconf", map[string]any{"name": "Home", "enabled": true, "security": "wpapsk", "wpa_mode": "wpa2",
		"wpa_enc": "ccmp", "wpa3_support": true, "wpa3_transition": true, "pmf_mode": "optional",
		"x_passphrase": "home-passphrase", "networkconf_id": "net-default", "wlan_band": "both", "hide_ssid": false,
		"is_guest": false, "l2_isolation": false, "ap_group_ids": []any{"apgroup-default"}})
	s.Seed("wlanconf", map[string]any{"name": "Things", "enabled": true, "security": "wpapsk", "wpa_mode": "wpa2",
		"wpa_enc": "ccmp", "wpa3_support": false, "wpa3_transition": false, "pmf_mode": "disabled",
		"x_passphrase": "things-passphrase", "networkconf_id": "net-iot", "wlan_band": "2g", "hide_ssid": true,
		"is_guest": false, "l2_isolation": true, "ap_group_ids": []any{"apgroup-default"}})
	s.Seed("wlanconf", map[string]any{"name": "Corp", "security": "wpaeap", "networkconf_id": "net-default"})

	s.Seed("portforward", map[string]any{"name": "HTTPS", "enabled": true, "proto": "tcp", "dst_port": "443",
		"fwd": "192.168.1.50", "fwd_port": "443", "src": "any", "pfwd_interface": "wan", "log": false})
	s.Seed("portforward", map[string]any{"name": "Plex (remote)", "enabled": false, "proto": "tcp_udp",
		"dst_port": "32400", "fwd": "192.168.1.60", "fwd_port": "32401", "src": "203.0.113.0/24",
		"pfwd_interface": "both", "log": true})
	s.Seed("portforward", map[string]any{"name": "Odd", "proto": "tcp", "dst_port": "22", "fwd": "192.168.1.2",
		"pfwd_interface": "wan3"})
	// Clients, shaped like a real UDM's rest/user: stale network ids, repeated
	// hostnames, notes, and plenty of unreserved clients.
	s.Seed("user", map[string]any{"_id": "c-kube0", "mac": "D8:3A:DD:D9:C9:0A", "name": "kube0", "hostname": "kube0",
		"use_fixedip": true, "fixed_ip": "192.168.1.59", "network_id": "5ed7f1c9dadce4025f39ca13", "note": "Pi 5",
		"noted": true, "local_dns_record_enabled": false, "local_dns_record": "", "last_seen": float64(1)})
	s.Seed("user", map[string]any{"_id": "c-mac1", "mac": "a2:85:3d:9e:09:00", "hostname": "Mac",
		"use_fixedip": true, "fixed_ip": "192.168.1.83", "local_dns_record_enabled": true, "local_dns_record": "laptop"})
	s.Seed("user", map[string]any{"_id": "c-mac2", "mac": "ba:12:7b:42:f8:cf", "hostname": "Mac",
		"use_fixedip": true, "fixed_ip": "192.168.1.44"})
	s.Seed("user", map[string]any{"_id": "c-phone", "mac": "11:22:33:44:55:66", "name": "Phone", "use_fixedip": false})
	s.Seed("user", map[string]any{"_id": "c-bad", "mac": "11:22:33:44:55:77", "name": "Bad", "use_fixedip": true,
		"fixed_ip": ""})
	// A device (mostly state), settings with secrets, and generic objects.
	s.Seed("device", map[string]any{"_id": "d-ap", "mac": "AA:BB:CC:00:00:01", "name": "Office AP", "model": "UAL6",
		"led_override": "off", "uptime": float64(123), "snmp_location": "office", "x_authkey": "devkey",
		"version": "6.6.77", "upgradable": true, "upgrade_to_firmware": "6.7.1",
		"radio_table": []any{map[string]any{"radio": "ng", "channel": float64(1), "ht": float64(20), "tx_power_mode": "auto",
			"min_rssi_enabled": true, "min_rssi": float64(-75), "nss": float64(2)}},
		"port_overrides": []any{map[string]any{"port_idx": float64(8), "tagged_vlan_mgmt": "block_all"}}})
	s.Seed("setting", map[string]any{"_id": "s-ntp", "key": "ntp", "ntp_server_1": "pool.ntp.org"})
	s.Seed("setting", map[string]any{"_id": "s-mgmt", "key": "mgmt", "auto_upgrade_hour": float64(3),
		"x_ssh_enabled": true, "x_ssh_password": "hunter2", "utm_token": "tok-0001"})
	// The RADIUS server's certificates are base64 PEM, the server one with its
	// private key: a name that doesn't look secret, a value that is.
	s.Seed("setting", map[string]any{"_id": "s-radius", "key": "radius", "auth_port": float64(1812),
		"ca_certificate": radiusCA, "server_certificate": radiusServerCert})
	s.Seed("radiusprofile", map[string]any{"_id": "r-def", "name": "Default", "attr_no_delete": true,
		"auth_servers": []any{map[string]any{"port": float64(1812), "x_secret": "shh"}}, "vlan_enabled": false})
	s.Seed("scheduletask", map[string]any{"_id": "t-1", "name": "speedtest", "action": "speedtest", "cron_expr": "0 7 * * *"})
}

func TestExportRoundTripsThroughObserveMode(t *testing.T) {
	ctx := context.Background()
	api := fake.NewServer("k")
	defer api.Close()
	api.HideSecrets = true
	realistic(api)
	uc, _ := unifi.New(unifi.Config{BaseURL: api.URL, APIKey: "k"})

	res, err := export.Export(ctx, uc, export.Options{Namespace: "unifi", ControllerRef: "home",
		Mode: unifiv1alpha1.ModeObserve, DeletionPolicy: unifiv1alpha1.DeletionPolicyOrphan})
	if err != nil {
		t.Fatal(err)
	}
	// WAN, VPN, WPA-Enterprise WiFi and the odd port forward fall back to UnifiObject
	// (plus the RADIUS profile, schedule and the fake's built-in Default user group).
	if len(res.Networks) != 2 || len(res.WiFi) != 2 || len(res.PortForwards) != 2 || len(res.Reservations) != 3 ||
		len(res.Devices) != 1 || len(res.Settings) != 3 || len(res.Objects) != 7 || len(res.Skipped) != 1 {
		t.Fatalf("counts: nets=%d wifi=%d pf=%d resv=%d dev=%d set=%d obj=%d skipped=%v", len(res.Networks), len(res.WiFi),
			len(res.PortForwards), len(res.Reservations), len(res.Devices), len(res.Settings), len(res.Objects), res.Skipped)
	}
	all := append(append(append(append([]export.Item{}, res.Networks...), res.WiFi...), res.PortForwards...), res.Reservations...)
	all = append(append(append(all, res.Devices...), res.Settings...), res.Objects...)
	for _, it := range all {
		if len(it.Pending) != 0 {
			t.Errorf("%s does not round-trip: %v", it.Object.GetName(), it.Pending)
		}
	}
	out, err := res.YAML([]string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	checkYAML(t, string(out))
	// Firmware is left unmanaged: the export never pins a version.
	if bytes.Contains(out, []byte("firmware:")) {
		t.Error("export must not write spec.firmware")
	}

	checkFiles(t, res, len(all))

	// Apply the YAML to a cluster and run the real reconcilers in Observe mode.
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = unifiv1alpha1.AddToScheme(scheme)
	objs := []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "unifi", Name: "k"}, Data: map[string][]byte{"k": []byte("k")}},
		&unifiv1alpha1.UnifiController{ObjectMeta: metav1.ObjectMeta{Namespace: "unifi", Name: "home"},
			Spec: unifiv1alpha1.UnifiControllerSpec{URL: api.URL, APIKeySecretRef: &unifiv1alpha1.SecretKeySelector{Name: "k", Key: "k"}}},
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for {
		var u unstructured.Unstructured
		if err := dec.Decode(&u.Object); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if len(u.Object) == 0 {
			continue
		}
		typed, err := scheme.New(u.GroupVersionKind())
		if err != nil {
			t.Fatal(err)
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, typed); err != nil {
			t.Fatal(err)
		}
		objs = append(objs, typed.(client.Object))
	}
	kube := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(&unifiv1alpha1.Network{}, &unifiv1alpha1.WirelessNetwork{}, &unifiv1alpha1.PortForward{},
			&unifiv1alpha1.DHCPReservation{}, &unifiv1alpha1.Device{}, &unifiv1alpha1.SiteSetting{},
			&unifiv1alpha1.UnifiObject{}).Build()

	type rec interface {
		Reconcile(context.Context, ctrl.Request) (ctrl.Result, error)
	}
	run := func(r rec, items []export.Item, get func() unifiv1alpha1.Managed) {
		for _, it := range items {
			if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "unifi", Name: it.Object.GetName()}}); err != nil {
				t.Fatal(err)
			}
			obj := get()
			if err := kube.Get(ctx, types.NamespacedName{Namespace: "unifi", Name: it.Object.GetName()}, obj); err != nil {
				t.Fatal(err)
			}
			c := meta.FindStatusCondition(obj.GetManagedStatus().Conditions, unifiv1alpha1.ConditionReady)
			if c == nil || c.Reason != unifiv1alpha1.ReasonInSync || obj.GetManagedStatus().ID != it.ID {
				t.Errorf("%s: expected InSync bound to %s, got %+v", it.Object.GetName(), it.ID, c)
			}
		}
	}
	run(controller.NewNetworkReconciler(kube), res.Networks, func() unifiv1alpha1.Managed { return &unifiv1alpha1.Network{} })
	run(controller.NewWirelessNetworkReconciler(kube), res.WiFi, func() unifiv1alpha1.Managed { return &unifiv1alpha1.WirelessNetwork{} })
	run(controller.NewPortForwardReconciler(kube), res.PortForwards, func() unifiv1alpha1.Managed { return &unifiv1alpha1.PortForward{} })
	run(controller.NewDHCPReservationReconciler(kube), res.Reservations, func() unifiv1alpha1.Managed { return &unifiv1alpha1.DHCPReservation{} })
	if strings.Contains(string(out), "network_id") || strings.Contains(string(out), "networkName") {
		t.Error("reservations must leave the (often stale) network unmanaged")
	}
	run(controller.NewDeviceReconciler(kube), res.Devices, func() unifiv1alpha1.Managed { return &unifiv1alpha1.Device{} })
	run(controller.NewSiteSettingReconciler(kube), res.Settings, func() unifiv1alpha1.Managed { return &unifiv1alpha1.SiteSetting{} })
	run(controller.NewUnifiObjectReconciler(kube), res.Objects, func() unifiv1alpha1.Managed { return &unifiv1alpha1.UnifiObject{} })
	for _, c := range []string{"networkconf", "wlanconf", "portforward", "user", "group/user", "device", "setting/mgmt",
		"setting/ntp", "setting/radius", "radiusprofile", "scheduletask"} {
		if n := api.Count("POST", c) + api.Count("PUT", c) + api.Count("DELETE", c); n != 0 {
			t.Errorf("%s: %d writes during export/observe", c, n)
		}
	}
}

func TestExportReportsFieldsThatWouldChange(t *testing.T) {
	api := fake.NewServer("k")
	defer api.Close()
	// Seen on a UDM Pro running Network 11: a VLAN network without
	// internet_access_enabled. It must round-trip without being added.
	api.Seed("networkconf", map[string]any{"_id": "net-lab", "name": "HomeLab", "purpose": "corporate",
		"enabled": true, "networkgroup": "LAN", "vlan_enabled": true, "vlan": float64(2),
		"ip_subnet": "192.168.4.1/24", "dhcpd_enabled": true, "dhcpd_start": "192.168.4.6",
		"dhcpd_stop": "192.168.4.254", "dhcpd_dns_enabled": false})
	// pmf_mode "optional" with plain WPA2 is something the CRD can't express:
	// Manage mode would set it to "disabled", and the export must say so.
	api.Seed("wlanconf", map[string]any{"name": "Legacy", "enabled": true, "security": "wpapsk", "wpa_mode": "wpa2",
		"wpa_enc": "ccmp", "wpa3_support": false, "wpa3_transition": false, "pmf_mode": "optional",
		"networkconf_id": "net-default", "wlan_band": "both", "ap_group_ids": []any{"apgroup-default"}})
	uc, _ := unifi.New(unifi.Config{BaseURL: api.URL, APIKey: "k"})
	res, err := export.Export(context.Background(), uc, export.Options{Namespace: "u", ControllerRef: "home",
		Mode: unifiv1alpha1.ModeObserve, DeletionPolicy: unifiv1alpha1.DeletionPolicyOrphan})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range res.Networks {
		// (The fake's built-in "Default" is a bare fixture; only HomeLab is realistic here.)
		if n.ID == "net-lab" && len(n.Pending) != 0 {
			t.Errorf("HomeLab should round-trip without internet_access_enabled, would change %v", n.Pending)
		}
	}
	if len(res.WiFi) != 1 || strings.Join(res.WiFi[0].Pending, ",") != "pmf_mode" {
		t.Fatalf("expected pmf_mode to be reported, got %+v", res.WiFi)
	}
	if s := strings.Join(res.Summary(), "\n"); !strings.Contains(s, "WirelessNetwork/legacy: pmf_mode") {
		t.Fatalf("summary should list it:\n%s", s)
	}
}

var (
	radiusCA = base64.StdEncoding.EncodeToString([]byte(
		"-----BEGIN CERTIFICATE-----\nca\n-----END CERTIFICATE-----\n"))
	radiusServerCert = base64.StdEncoding.EncodeToString([]byte(
		"-----BEGIN CERTIFICATE-----\nserver\n-----END CERTIFICATE-----\n" +
			"-----BEGIN RSA PRIVATE KEY-----\nkey\n-----END RSA PRIVATE KEY-----\n"))
)

// checkYAML checks the rendered export for expected content and leaked secrets.
func checkYAML(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{"name: wlanconf-corp", "name: networkconf-internet-1",
		"name: portforward-odd", "pfwd_interface: wan3", "name: plex-remote", "networkRef:", "name: Plex (remote)",
		"name: office-ap", "mac: aa:bb:cc:00:00:01", "minRSSI: -75", "tagged_vlan_mgmt: block_all", "snmp_location: office",
		"key: mgmt", "auto_upgrade_hour: 3", "name: radiusprofile-default", "cron_expr: 0 7 * * *",
		"SiteSetting/mgmt: utm_token", "UnifiObject/radiusprofile-default: auth_servers",
		"key: radius", "ca_certificate: " + radiusCA, "SiteSetting/radius: server_certificate",
		"mode: Observe", "deletionPolicy: Orphan", "name: mac-9e0900", "name: mac-42f8cf", "mac: d8:3a:dd:d9:c9:0a",
		"note: Pi 5", "localDNSRecord: laptop", `user "Bad": fixed IP ""`, "DHCP reservations: 3"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q", want)
		}
	}
	if strings.Contains(out, "passphrase") && !strings.Contains(out, "passphrases are not exported") {
		t.Error("passphrases must never be exported")
	}
	for _, secret := range []string{"hunter2", "shh", "tok-0001", "devkey", "uptime", radiusServerCert} {
		if strings.Contains(out, secret) {
			t.Errorf("export leaks %q", secret)
		}
	}
}

// checkFiles checks the --out-dir rendering: one file per kind, together
// holding every resource.
func checkFiles(t *testing.T, res *export.Result, want int) {
	t.Helper()
	files, err := res.Files([]string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	docs := 0
	for _, name := range []string{"010-networks.yaml", "020-wifi.yaml", "030-port-forwards.yaml",
		"040-dhcp-reservations.yaml", "050-devices.yaml", "060-site-settings.yaml", "070-objects.yaml"} {
		f, ok := files[name]
		if !ok || !strings.HasPrefix(string(f), "# test\n") {
			t.Fatalf("missing or headerless %s", name)
		}
		docs += strings.Count(string(f), "\n---\n")
	}
	if len(files) != 7 || docs != want {
		t.Fatalf("files=%d docs=%d, want 7 files and %d docs", len(files), docs, want)
	}
}

func TestExportNATRules(t *testing.T) {
	api := fake.NewServer("k")
	defer api.Close()
	// As Network 9 returns a masquerade made in the UI.
	api.Seed("v2/nat", map[string]any{
		"description": "lan-to-cluster-vips", "type": "MASQUERADE", "enabled": true, "exclude": false,
		"ip_version": "IPV4", "is_predefined": false, "logging": false, "out_interface": "net-default",
		"pppoe_use_base_interface": false, "protocol": "all", "rule_index": float64(0), "setting_preference": "manual",
		"source_filter": map[string]any{"address": "192.168.1.0/24", "filter_type": "ADDRESS_AND_PORT",
			"firewall_group_ids": []any{}, "invert_address": false, "invert_port": false},
		"destination_filter": map[string]any{"address": "192.168.0.0/24", "address_matching_type": "SPECIFIC",
			"filter_type": "ADDRESS_AND_PORT", "firewall_group_ids": []any{}, "invert_address": false, "invert_port": false},
	})
	api.Seed("v2/nat", map[string]any{"description": "system", "type": "MASQUERADE", "is_predefined": true})
	api.Seed("v2/nat", map[string]any{"description": "grouped", "type": "SNAT",
		"source_filter": map[string]any{"filter_type": "ADDRESS_AND_PORT", "firewall_group_ids": []any{"g1"}}})
	uc, _ := unifi.New(unifi.Config{BaseURL: api.URL, APIKey: "k"})

	res, err := export.Export(context.Background(), uc, export.Options{Namespace: "u", ControllerRef: "home",
		Mode: unifiv1alpha1.ModeObserve, DeletionPolicy: unifiv1alpha1.DeletionPolicyOrphan})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NATRules) != 1 {
		t.Fatalf("NAT rules: %d, skipped %v", len(res.NATRules), res.Skipped)
	}
	n := res.NATRules[0].Object.(*unifiv1alpha1.NATRule)
	if n.Name != "lan-to-cluster-vips" || n.Spec.OutInterface != "Default" || n.Spec.Type != "MASQUERADE" ||
		n.Spec.Source == nil || n.Spec.Source.Address != "192.168.1.0/24" ||
		n.Spec.Destination == nil || n.Spec.Destination.Address != "192.168.0.0/24" {
		t.Fatalf("exported spec: %+v", n.Spec)
	}
	if p := res.NATRules[0].Pending; len(p) != 0 {
		t.Fatalf("does not round-trip: %v", p)
	}
	var skippedGrouped bool
	for _, s := range res.Skipped {
		if s.Name == "system" {
			t.Error("predefined rules must not be exported or reported")
		}
		skippedGrouped = skippedGrouped || s.Name == "grouped"
	}
	if !skippedGrouped {
		t.Errorf("a rule using firewall groups should be skipped: %v", res.Skipped)
	}
	files, err := res.Files([]string{"test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["035-nat-rules.yaml"]; !ok {
		t.Fatal("no 035-nat-rules.yaml")
	}
}
