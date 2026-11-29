package controller

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=natrules,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=natrules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=natrules/finalizers,verbs=update

// NATRuleKind maps NATRule to the v2 "nat" collection. Rules are named by
// their description.
type NATRuleKind struct{}

// NewNATRuleReconciler returns the NATRule reconciler.
func NewNATRuleReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.NATRule] {
	return &ManagedReconciler[*unifiv1alpha1.NATRule]{Client: c, Kind: NATRuleKind{}}
}

func (NATRuleKind) Name() string                                     { return "natrule" }
func (NATRuleKind) Collection() string                               { return "nat" }
func (NATRuleKind) New() *unifiv1alpha1.NATRule                      { return &unifiv1alpha1.NATRule{} }
func (NATRuleKind) NewList() client.ObjectList                       { return &unifiv1alpha1.NATRuleList{} }
func (NATRuleKind) Watches() map[string]client.Object                { return nil }
func (NATRuleKind) Dependencies(*unifiv1alpha1.NATRule) []Dependency { return nil }

// Store: NAT rules live in the v2 API.
func (NATRuleKind) Store(uc *unifi.Client, _ *unifiv1alpha1.NATRule) unifi.Store { return uc.V2("nat") }

// Identity: a NAT rule's name is its description.
func (NATRuleKind) Identity(d *Desired) (string, string) {
	v, _ := d.Fields["description"].(string)
	return "description", v
}

func (NATRuleKind) Desired(ctx context.Context, _ client.Client, uc *unifi.Client, n *unifiv1alpha1.NATRule) (*Desired, error) {
	s := n.Spec
	d := &Desired{
		Fields: unifi.Object{
			"description": or(s.Name, n.Name),
			"enabled":     defaultTrue(s.Enabled),
			"type":        or(s.Type, "MASQUERADE"),
			"ip_version":  or(s.IPVersion, "IPV4"),
			"protocol":    or(s.Protocol, "all"),
			"exclude":     s.Exclude,
			"logging":     s.Logging,
		},
		// What the UI sets on a new rule.
		CreateOnly: unifi.Object{
			"setting_preference":       "manual",
			"pppoe_use_base_interface": false,
		},
		// UniFi adds keys of its own to the filters (firewall_group_ids,
		// address_matching_type); keep them on update.
		MergeObjects: []string{"source_filter", "destination_filter"},
	}
	if f := natFilter(s.Source); f != nil {
		d.Fields["source_filter"] = f
	}
	if f := natFilter(s.Destination); f != nil {
		d.Fields["destination_filter"] = f
	}
	if s.OutInterface != "" {
		nets, err := uc.FindByName(ctx, "networkconf", s.OutInterface)
		if err != nil {
			return nil, err
		}
		switch len(nets) {
		case 0:
			return nil, dependencyNotReady("no UniFi network named %q for outInterface", s.OutInterface)
		case 1:
			d.Fields["out_interface"] = nets[0].ID()
		default:
			return nil, invalidSpec("%d UniFi networks are named %q; outInterface must be unique", len(nets), s.OutInterface)
		}
	}
	return d, nil
}

// natFilter is the API's form of a source or destination match. Only the keys
// that are set are written, so a filter's other keys stay as UniFi has them.
func natFilter(f *unifiv1alpha1.NATFilter) unifi.Object {
	if f == nil {
		return nil
	}
	o := unifi.Object{
		"filter_type":    "ADDRESS_AND_PORT",
		"invert_address": f.InvertAddress,
		"invert_port":    f.InvertPort,
	}
	if f.Address != "" {
		o["address"] = f.Address
	}
	if f.Port != "" {
		o["port"] = f.Port
	}
	return o
}
