package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wirelessnetworks,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wirelessnetworks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wirelessnetworks/finalizers,verbs=update
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=networks,verbs=get;list;watch

// WirelessNetworkKind maps WirelessNetwork to the UniFi "wlanconf" collection.
type WirelessNetworkKind struct{}

// NewWirelessNetworkReconciler returns the WirelessNetwork reconciler.
func NewWirelessNetworkReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.WirelessNetwork] {
	return &ManagedReconciler[*unifiv1alpha1.WirelessNetwork]{Client: c, Kind: WirelessNetworkKind{}}
}

func (WirelessNetworkKind) Name() string       { return "wirelessnetwork" }
func (WirelessNetworkKind) Collection() string { return "wlanconf" }
func (WirelessNetworkKind) New() *unifiv1alpha1.WirelessNetwork {
	return &unifiv1alpha1.WirelessNetwork{}
}
func (WirelessNetworkKind) NewList() client.ObjectList { return &unifiv1alpha1.WirelessNetworkList{} }
func (WirelessNetworkKind) Watches() map[string]client.Object {
	return map[string]client.Object{"Secret": &corev1.Secret{}, "Network": &unifiv1alpha1.Network{}}
}

func (WirelessNetworkKind) Dependencies(w *unifiv1alpha1.WirelessNetwork) []Dependency {
	var deps []Dependency
	if w.Spec.PassphraseSecretRef != nil {
		deps = append(deps, Dependency{Kind: "Secret", Name: w.Spec.PassphraseSecretRef.Name})
	}
	if w.Spec.NetworkRef != nil {
		deps = append(deps, Dependency{Kind: "Network", Name: w.Spec.NetworkRef.Name})
	}
	return deps
}

func (WirelessNetworkKind) Desired(ctx context.Context, kube client.Client, uc *unifi.Client, w *unifiv1alpha1.WirelessNetwork) (*Desired, error) {
	s := w.Spec
	d := &Desired{
		Fields: unifi.Object{
			"name":         or(s.Name, w.Name),
			"enabled":      defaultTrue(s.Enabled),
			"hide_ssid":    s.Hidden,
			"is_guest":     s.Guest,
			"l2_isolation": s.ClientIsolation,
			"wlan_band":    or(s.Band, "both"),
		},
		Secrets:    unifi.Object{},
		CreateOnly: unifi.Object{},
	}

	switch security := or(s.Security, "wpapsk"); security {
	case "open":
		d.Fields["security"] = "open"
	case "wpapsk":
		d.Fields["security"] = "wpapsk"
		d.Fields["wpa_enc"] = "ccmp"
		d.Fields["wpa_mode"] = "wpa2"
		switch mode := or(s.WPAMode, "wpa2"); mode {
		case "wpa2":
			d.Fields["wpa3_support"], d.Fields["wpa3_transition"], d.Fields["pmf_mode"] = false, false, "disabled"
		case "wpa3":
			d.Fields["wpa3_support"], d.Fields["wpa3_transition"], d.Fields["pmf_mode"] = true, false, "required"
		case "wpa2-wpa3":
			d.Fields["wpa3_support"], d.Fields["wpa3_transition"], d.Fields["pmf_mode"] = true, true, "optional"
		default:
			return nil, invalidSpec("unknown wpaMode %q", mode)
		}
		if s.PassphraseSecretRef == nil {
			// Adopting an existing network: leave its passphrase as set in UniFi.
			d.CreateError = invalidSpec("passphraseSecretRef is required to create a wpapsk WiFi network " +
				"(it may be omitted only to adopt an existing one, whose passphrase is then left unmanaged)")
		} else {
			pass, err := readSecret(ctx, kube, w.Namespace, *s.PassphraseSecretRef)
			if err != nil {
				return nil, dependencyNotReady("%s", err)
			}
			if n := len(pass); n < 8 || n > 63 {
				return nil, invalidSpec("passphrase must be 8-63 characters, got %d", n)
			}
			d.Secrets["x_passphrase"] = pass
		}
	default:
		return nil, invalidSpec("unknown security %q", security)
	}

	// Network binding.
	switch {
	case s.NetworkRef != nil:
		var n unifiv1alpha1.Network
		if err := kube.Get(ctx, types.NamespacedName{Namespace: w.Namespace, Name: s.NetworkRef.Name}, &n); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, dependencyNotReady("Network %q not found", s.NetworkRef.Name)
			}
			return nil, err
		}
		if n.Status.ID == "" {
			return nil, dependencyNotReady("Network %q has not been synced yet", s.NetworkRef.Name)
		}
		d.Fields["networkconf_id"] = n.Status.ID
	case s.NetworkName != "":
		nets, err := uc.FindByName(ctx, "networkconf", s.NetworkName)
		if err != nil {
			return nil, err
		}
		if len(nets) != 1 {
			return nil, dependencyNotReady("expected exactly one UniFi network named %q, found %d", s.NetworkName, len(nets))
		}
		d.Fields["networkconf_id"] = nets[0].ID()
	default:
		id, err := findDefault(ctx, uc, "networkconf", "LAN", "Default")
		if err != nil {
			return nil, err
		}
		if id != "" {
			d.CreateOnly["networkconf_id"] = id
		}
	}

	// AP groups: explicit list is owned; otherwise default to "All APs" on creation.
	if len(s.APGroupIDs) > 0 {
		d.Fields["ap_group_ids"] = s.APGroupIDs
	} else {
		groups, err := uc.APGroups(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing AP groups: %w", err)
		}
		for _, g := range groups {
			if b, _ := g["attr_no_delete"].(bool); b {
				d.CreateOnly["ap_group_ids"] = []string{g.ID()}
				break
			}
		}
	}

	// User (bandwidth) group: required by older controllers on creation.
	if id, err := findDefault(ctx, uc, "usergroup", "Default", "Default"); err != nil {
		return nil, err
	} else if id != "" {
		d.CreateOnly["usergroup_id"] = id
	}
	return d, nil
}

// findDefault returns the id of the built-in object in a collection, matched by
// attr_hidden_id first and then by name.
func findDefault(ctx context.Context, uc *unifi.Client, collection, hiddenID, name string) (string, error) {
	objs, err := uc.List(ctx, collection)
	if err != nil {
		return "", err
	}
	for _, o := range objs {
		if h, _ := o["attr_hidden_id"].(string); h == hiddenID {
			return o.ID(), nil
		}
	}
	for _, o := range objs {
		if o.Name() == name {
			return o.ID(), nil
		}
	}
	return "", nil
}
