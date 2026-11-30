/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallzones,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallzones/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallzones/finalizers,verbs=update

// ZoneCollection is the v2 collection of firewall zones.
const ZoneCollection = "firewall/zone"

// FirewallZoneKind maps FirewallZone to the v2 "firewall/zone" collection.
type FirewallZoneKind struct{}

// NewFirewallZoneReconciler returns the FirewallZone reconciler.
func NewFirewallZoneReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.FirewallZone] {
	return &ManagedReconciler[*unifiv1alpha1.FirewallZone]{Client: c, Kind: FirewallZoneKind{}}
}

func (FirewallZoneKind) Name() string                                          { return "firewallzone" }
func (FirewallZoneKind) Collection() string                                    { return ZoneCollection }
func (FirewallZoneKind) New() *unifiv1alpha1.FirewallZone                      { return &unifiv1alpha1.FirewallZone{} }
func (FirewallZoneKind) NewList() client.ObjectList                            { return &unifiv1alpha1.FirewallZoneList{} }
func (FirewallZoneKind) Watches() map[string]client.Object                     { return nil }
func (FirewallZoneKind) Dependencies(*unifiv1alpha1.FirewallZone) []Dependency { return nil }

// ZoneReadOnly are keys of a zone that UniFi reports but refuses on update:
// a PUT with any of them is a 400 ("Unrecognized field"), checked on a UDM
// Pro, Network 9. A zone PUT takes only _id, name and network_ids.
var ZoneReadOnly = []string{"attr_no_edit", "cloud_template", "default_zone", "external_id", "zone_key"}

// Store: zones live in the v2 API.
func (FirewallZoneKind) Store(uc *unifi.Client, _ *unifiv1alpha1.FirewallZone) unifi.Store {
	return uc.V2(ZoneCollection, ZoneReadOnly...)
}

// Protected: UniFi's own zones (Internal, External, Gateway, ...) are never written.
func (FirewallZoneKind) Protected(current unifi.Object) string {
	if b, _ := current["default_zone"].(bool); b {
		return "is a built-in zone"
	}
	return ""
}

func (FirewallZoneKind) Desired(ctx context.Context, _ client.Client, uc *unifi.Client, z *unifiv1alpha1.FirewallZone) (*Desired, error) {
	ids := []any{}
	if len(z.Spec.Networks) > 0 {
		nets, err := uc.List(ctx, "networkconf")
		if err != nil {
			return nil, err
		}
		for _, name := range z.Spec.Networks {
			id, err := uniqueByName(nets, name, "network", "networks")
			if err != nil {
				return nil, err
			}
			if !slices.Contains(ids, any(id)) {
				ids = append(ids, id)
			}
		}
	}
	// network_ids is a set: Diff compares lists regardless of order.
	return &Desired{Fields: unifi.Object{
		"name":        or(z.Spec.Name, z.Name),
		"network_ids": ids,
	}}, nil
}

// uniqueByName returns the id of the one object in objs named name: a missing
// one is DependencyNotReady (it may be created later), duplicates InvalidSpec.
// what names the kind of object and field the spec field, for messages.
func uniqueByName(objs []unifi.Object, name, what, field string) (string, error) {
	var ids []string
	for _, o := range objs {
		if o.Name() == name {
			ids = append(ids, o.ID())
		}
	}
	switch len(ids) {
	case 0:
		return "", dependencyNotReady("no UniFi %s named %q for %s", what, name, field)
	case 1:
		return ids[0], nil
	default:
		return "", invalidSpec("%d UniFi %ss are named %q; %s must be unique", len(ids), what, name, field)
	}
}
