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

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallpolicies,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=firewallpolicies/finalizers,verbs=update

// PolicyCollection is the v2 collection of firewall policies.
const PolicyCollection = "firewall-policies"

// matchSpecific is a policy matcher's "match these" (as opposed to ANY).
const matchSpecific = "SPECIFIC"

// PolicyReadOnly are keys of a firewall policy that are state, not settings.
// They are never owned, and left out of updates.
var PolicyReadOnly = []string{"hits", "last_hit"}

// FirewallPolicyKind maps FirewallPolicy to the v2 "firewall-policies" collection.
type FirewallPolicyKind struct{}

// NewFirewallPolicyReconciler returns the FirewallPolicy reconciler.
func NewFirewallPolicyReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.FirewallPolicy] {
	return &ManagedReconciler[*unifiv1alpha1.FirewallPolicy]{Client: c, Kind: FirewallPolicyKind{}}
}

func (FirewallPolicyKind) Name() string                                            { return "firewallpolicy" }
func (FirewallPolicyKind) Collection() string                                      { return PolicyCollection }
func (FirewallPolicyKind) New() *unifiv1alpha1.FirewallPolicy                      { return &unifiv1alpha1.FirewallPolicy{} }
func (FirewallPolicyKind) NewList() client.ObjectList                              { return &unifiv1alpha1.FirewallPolicyList{} }
func (FirewallPolicyKind) Watches() map[string]client.Object                       { return nil }
func (FirewallPolicyKind) Dependencies(*unifiv1alpha1.FirewallPolicy) []Dependency { return nil }

// Store: policies live in the v2 API.
func (FirewallPolicyKind) Store(uc *unifi.Client, _ *unifiv1alpha1.FirewallPolicy) unifi.Store {
	return uc.V2(PolicyCollection, PolicyReadOnly...)
}

// Protected: UniFi's predefined policies are never written.
func (FirewallPolicyKind) Protected(current unifi.Object) string {
	if b, _ := current["predefined"].(bool); b {
		return "is a predefined policy"
	}
	return ""
}

func (FirewallPolicyKind) Desired(ctx context.Context, _ client.Client, uc *unifi.Client, p *unifiv1alpha1.FirewallPolicy) (*Desired, error) {
	s := p.Spec
	stateType := or(s.ConnectionStateType, "ALL")
	states := make([]any, 0, len(s.ConnectionStates))
	for _, st := range s.ConnectionStates {
		states = append(states, string(st))
	}
	switch {
	case stateType == "CUSTOM" && len(states) == 0:
		return nil, invalidSpec("connectionStateType CUSTOM needs connectionStates")
	case stateType != "CUSTOM" && len(states) > 0:
		return nil, invalidSpec("connectionStates need connectionStateType: CUSTOM")
	}

	zones, err := uc.V2(ZoneCollection).List(ctx)
	if err != nil {
		return nil, err
	}
	src, err := policyEndpoint(zones, s.Source, "source")
	if err != nil {
		return nil, err
	}
	dst, err := policyEndpoint(zones, s.Destination, "destination")
	if err != nil {
		return nil, err
	}

	d := &Desired{
		Fields: unifi.Object{
			"name":                  or(s.Name, p.Name),
			"enabled":               defaultTrue(s.Enabled),
			"action":                s.Action,
			"protocol":              or(s.Protocol, "all"),
			"ip_version":            or(s.IPVersion, "BOTH"),
			"logging":               s.Logging,
			"connection_state_type": stateType,
			"connection_states":     states,
			"source":                src,
			"destination":           dst,
		},
		// What the UI sets on a new policy; changeable in the UI (or through
		// spec.fields) without the operator fighting it.
		CreateOnly: unifi.Object{
			"schedule":                map[string]any{"mode": "ALWAYS"},
			"icmp_typename":           "ANY",
			"icmp_v6_typename":        "ANY",
			"match_ip_sec":            false,
			"match_opposite_protocol": false,
		},
		// UniFi adds keys of its own to the matchers (match_mac, ...); keep them.
		MergeObjects: []string{"source", "destination"},
	}
	switch {
	case s.CreateAllowRespond != nil:
		d.Fields["create_allow_respond"] = *s.CreateAllowRespond
	case s.Action == "ALLOW":
		d.Fields["create_allow_respond"] = true
	}
	if s.Index != nil {
		d.Fields["index"] = *s.Index
	}
	return d, nil
}

// policyEndpoint is the API's form of a policy's source or destination.
func policyEndpoint(zones []unifi.Object, e unifiv1alpha1.FirewallPolicyEndpoint, field string) (unifi.Object, error) {
	zone, err := uniqueByName(zones, e.Zone, "firewall zone", field+".zone")
	if err != nil {
		return nil, err
	}
	o := unifi.Object{
		"zone_id":              zone,
		"matching_target":      "ANY",
		"port_matching_type":   "ANY",
		"match_opposite_ports": e.InvertPorts,
	}
	if len(e.IPs) > 0 {
		ips := make([]any, 0, len(e.IPs))
		for _, ip := range e.IPs {
			ips = append(ips, ip)
		}
		o["matching_target"] = "IP"
		o["matching_target_type"] = matchSpecific
		o["ips"] = ips
		o["match_opposite_ips"] = e.InvertIPs
	} else if e.InvertIPs {
		return nil, invalidSpec("%s.invertIPs needs %s.ips", field, field)
	}
	if e.Port != "" {
		o["port_matching_type"] = matchSpecific
		o["port"] = e.Port
	} else if e.InvertPorts {
		return nil, invalidSpec("%s.invertPorts needs %s.port", field, field)
	}
	return o, nil
}
