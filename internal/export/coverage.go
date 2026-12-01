package export

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/controller"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// Collections exported as UnifiObject in addition to the typed kinds. Empty
// ones produce nothing; ones the controller doesn't serve are skipped.
var genericCollections = []string{
	"account", "scheduletask", "usergroup", "radiusprofile", "wlangroup", "firewallgroup",
	"firewallrule", "routing", "dhcpoption", "portconf", "dynamicdns", "hotspotop", //nolint:misspell // UniFi's name
}

// meta are bookkeeping fields: identity, site and internal ids.
var meta = []string{"_id", "site_id", "external_id", "attr_hidden_id", "attr_no_delete", "legacy_id", "short_id"}

// secretName matches field names that hold passwords, keys and tokens.
var secretName = regexp.MustCompile(`^x_|psk|preshared|password|passwd|secret|token|private|_key$`)

// holdsSecret reports whether a field is, or contains at any depth, a secret:
// a non-empty string under a secret-looking name, or a string holding a
// private key whatever its name. Flags like x_ssh_enabled or
// sae_psk_vlan_required are settings, not secrets.
func holdsSecret(k string, v any) bool {
	if str, ok := v.(string); ok {
		return str != "" && (secretName.MatchString(k) || holdsPrivateKey(str))
	}
	switch t := v.(type) {
	case map[string]any:
		for kk, vv := range t {
			if holdsSecret(kk, vv) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if holdsSecret("", e) {
				return true
			}
		}
	}
	return false
}

// holdsPrivateKey reports whether s holds a PEM private key, as text or
// base64-encoded. UniFi keeps some under names that look like certificates:
// the radius setting's server_certificate is the certificate and its RSA key,
// base64-encoded.
func holdsPrivateKey(s string) bool {
	const marker = "PRIVATE KEY-----"
	if strings.Contains(s, marker) {
		return true
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(strings.TrimSpace(s)); err == nil {
			return strings.Contains(string(b), marker)
		}
	}
	return false
}

// portable drops bookkeeping fields and every field holding a secret from a
// live object. A field with a secret nested inside (e.g. RADIUS servers with
// their shared secrets) is dropped whole: managing it without the secret
// would overwrite the secret. Dropped secret fields stay as they are in UniFi;
// top-level ones can be managed with secretFields.
func portable(o unifi.Object, drop ...string) (unifi.Object, []string) {
	out := unifi.Object{}
	var secrets []string
	for k, v := range o {
		switch {
		case slices.Contains(meta, k) || slices.Contains(drop, k):
		case holdsSecret(k, v):
			if !isEmpty(v) {
				secrets = append(secrets, k)
			}
		default:
			out[k] = v
		}
	}
	sort.Strings(secrets)
	return out, secrets
}

func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

// unowned is every portable field of live that d doesn't own.
func unowned(live unifi.Object, d *controller.Desired) unifi.Object {
	out, _ := portable(live)
	for _, m := range []unifi.Object{d.Fields, d.Secrets, d.CreateOnly} {
		for k := range m {
			delete(out, k)
		}
	}
	return out
}

// deviceConfigFields are the configuration fields of a device beyond the
// typed spec; everything else a device reports is state or capabilities.
var deviceConfigFields = []string{
	"afc_enabled", "atf_enabled", "config_network", "dot1x_portctrl_enabled", "ethernet_overrides",
	"flowctrl_enabled", "jumboframe_enabled", "lcm_brightness", "lcm_night_mode_begins",
	"lcm_night_mode_enabled", "lcm_night_mode_ends", "lcm_orientation_override", "lcm_tracker_enabled",
	"led_override_color", "led_override_color_brightness", "link_aggregation_groups", "mesh_sta_vap_enabled",
	"mgmt_network_id", "outdoor_mode_override", "outlet_enabled", "outlet_overrides", "power_source_ctrl_enabled",
	"snmp_contact", "snmp_location", "stp_priority", "stp_version", "wlangroup_id_na", "wlangroup_id_ng",
}

func deviceConfig(live unifi.Object, d *controller.Desired) unifi.Object {
	out := unifi.Object{}
	for _, k := range deviceConfigFields {
		if v, ok := live[k]; ok {
			if _, owned := d.Fields[k]; !owned {
				out[k] = v
			}
		}
	}
	return out
}

func setFields(m unifiv1alpha1.Managed, f unifi.Object) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	m.GetManagedSpec().Fields = &runtime.RawExtension{Raw: raw}
	return nil
}

// addObject exports o as a UnifiObject of collection.
func (r *Result) addObject(collection string, o unifi.Object, opts Options, used names) {
	name := o.Name()
	if name == "" {
		r.Skipped = append(r.Skipped, Skip{collection, o.ID(), "no name to adopt it by"})
		return
	}
	u := &unifiv1alpha1.UnifiObject{
		ObjectMeta: opts.meta(used.take(collection+"-"+name, collection)),
		Spec:       unifiv1alpha1.UnifiObjectSpec{ManagedSpec: opts.managed(), Collection: collection, Name: name},
	}
	f, secrets := portable(o, "name")
	if len(f) > 0 {
		_ = setFields(u, f)
	}
	u.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("UnifiObject"))
	r.Objects = append(r.Objects, Item{Object: u, ID: o.ID(), live: o, Secrets: secrets})
}

// exportRest exports devices, site settings and the generic collections.
func (r *Result) exportRest(ctx context.Context, uc *unifi.Client, opts Options, objNames names) error {
	devs, err := uc.Devices().List(ctx)
	if err != nil {
		return fmt.Errorf("listing devices: %w", err)
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].Name() < devs[j].Name() })
	devNames := names{}
	for _, o := range devs {
		if d := toDevice(o, opts, devNames); d != nil {
			r.Devices = append(r.Devices, Item{Object: d, ID: o.ID(), live: o})
		} else {
			r.Skipped = append(r.Skipped, Skip{"device", str(o, "mac"), "no MAC address"})
		}
	}

	settings, err := uc.AllSettings(ctx)
	if err != nil {
		return fmt.Errorf("listing settings: %w", err)
	}
	sort.Slice(settings, func(i, j int) bool { return str(settings[i], "key") < str(settings[j], "key") })
	setNames := names{}
	for _, o := range settings {
		key := str(o, "key")
		if !keyRe.MatchString(key) {
			r.Skipped = append(r.Skipped, Skip{"setting", key, "unexpected key"})
			continue
		}
		s := &unifiv1alpha1.SiteSetting{
			ObjectMeta: opts.meta(setNames.take(key, "setting")),
			Spec:       unifiv1alpha1.SiteSettingSpec{ManagedSpec: opts.managed(), Key: key},
		}
		f, secrets := portable(o, "key")
		if len(f) > 0 {
			_ = setFields(s, f)
		}
		s.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("SiteSetting"))
		r.Settings = append(r.Settings, Item{Object: s, ID: o.ID(), live: o, Secrets: secrets})
	}

	for _, c := range genericCollections {
		objs, err := uc.List(ctx, c)
		if err != nil {
			r.Skipped = append(r.Skipped, Skip{c, "*", fmt.Sprintf("could not list: %v", err)})
			continue
		}
		sort.Slice(objs, func(i, j int) bool { return objs[i].Name() < objs[j].Name() })
		for _, o := range objs {
			r.addObject(c, o, opts, objNames)
		}
	}
	return nil
}

var widths = []float64{20, 40, 80, 160, 240, 320}

func toDevice(o unifi.Object, opts Options, used names) *unifiv1alpha1.Device {
	mac := strings.ToLower(str(o, "mac"))
	if !macRe.MatchString(mac) {
		return nil
	}
	spec := unifiv1alpha1.DeviceSpec{ManagedSpec: opts.managed(), MAC: mac, Name: o.Name()}
	if led := str(o, "led_override"); slices.Contains([]string{"default", "on", "off"}, led) {
		spec.LEDOverride = led
	}
	radios, _ := o["radio_table"].([]any)
	for _, e := range radios {
		m, _ := e.(map[string]any)
		radio := str(m, "radio")
		if !slices.Contains([]string{"ng", "na", "6e"}, radio) {
			continue
		}
		dr := unifiv1alpha1.DeviceRadio{Radio: radio}
		if ch := str(m, "channel"); ch != "" {
			dr.Channel = ch
		}
		if ht, ok := m["ht"].(float64); ok && slices.Contains(widths, ht) {
			dr.Width = ptr(int32(ht))
		} else if s, ok := m["ht"].(string); ok {
			var v int32
			if _, err := fmt.Sscan(s, &v); err == nil && slices.Contains(widths, float64(v)) {
				dr.Width = &v
			}
		}
		if mode := str(m, "tx_power_mode"); slices.Contains([]string{"auto", "high", "medium", "low", "custom"}, mode) {
			dr.TxPowerMode = mode
			if tp, ok := m["tx_power"].(float64); ok && mode == "custom" {
				dr.TxPower = ptr(int32(tp))
			}
		}
		if boolean(m, "min_rssi_enabled") {
			if v, ok := m["min_rssi"].(float64); ok {
				dr.MinRSSI = ptr(int32(v))
			}
		}
		spec.Radios = append(spec.Radios, dr)
	}
	ports, _ := o["port_overrides"].([]any)
	for _, p := range ports {
		raw, err := json.Marshal(p)
		if err == nil {
			spec.PortOverrides = append(spec.PortOverrides, runtime.RawExtension{Raw: raw})
		}
	}
	label := o.Name()
	if label == "" {
		label = str(o, "model") + "-" + strings.ReplaceAll(mac[9:], ":", "")
	}
	d := &unifiv1alpha1.Device{ObjectMeta: opts.meta(used.take(label, "device")), Spec: spec}
	d.SetGroupVersionKind(unifiv1alpha1.GroupVersion.WithKind("Device"))
	return d
}

// ownedless filters out secret fields the typed spec manages itself (like a
// WiFi passphrase from passphraseSecretRef).
func ownedless(secrets []string, d *controller.Desired) []string {
	var out []string
	for _, k := range secrets {
		if _, ok := d.Secrets[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}
