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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// NATFilter matches traffic by address and/or port (a NAT rule's source or
// destination). Leave it out to match any.
type NATFilter struct {
	// address is an IP address or CIDR, e.g. "192.168.1.0/24".
	// +optional
	Address string `json:"address,omitempty"`

	// port is a port, range ("8000-8010") or list ("80,443").
	// +kubebuilder:validation:Pattern=`^[0-9]+([-,][0-9]+)*$`
	// +optional
	Port string `json:"port,omitempty"`

	// invertAddress matches everything except address ("Match Opposite").
	// +optional
	InvertAddress bool `json:"invertAddress,omitempty"`

	// invertPort matches every port except port.
	// +optional
	InvertPort bool `json:"invertPort,omitempty"`
}

// NATRuleSpec defines a NAT rule (Settings > Routing > NAT, or Policy Engine >
// NAT on Network 9+). These live in the v2 API (/v2/api/site/<site>/nat).
//
// The typed fields cover masquerade and simple source/destination matches.
// Translated addresses for Src./Dest. NAT and anything else go in fields,
// using the API's own names (export an existing rule to see them).
type NATRuleSpec struct {
	ManagedSpec `json:",inline"`

	// name of the rule in UniFi (its description). Defaults to metadata.name.
	// Used to adopt an existing rule.
	// +optional
	Name string `json:"name,omitempty"`

	// enabled toggles the rule.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// type of translation.
	// +kubebuilder:validation:Enum=MASQUERADE;SNAT;DNAT
	// +kubebuilder:default=MASQUERADE
	// +optional
	Type string `json:"type,omitempty"`

	// outInterface is the name of the UniFi network (LAN, VLAN or WAN, e.g.
	// "Default" or "Internet 1") whose interface the traffic leaves through.
	// For a masquerade, the network the translated traffic is sent out on.
	// +optional
	OutInterface string `json:"outInterface,omitempty"`

	// ipVersion of the rule.
	// +kubebuilder:validation:Enum=IPV4;IPV6
	// +kubebuilder:default=IPV4
	// +optional
	IPVersion string `json:"ipVersion,omitempty"`

	// protocol to match.
	// +kubebuilder:validation:Enum=all;tcp;udp;tcp_udp
	// +kubebuilder:default=all
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// source matches the traffic's source. Unset matches any.
	// +optional
	Source *NATFilter `json:"source,omitempty"`

	// destination matches the traffic's destination. Unset matches any.
	// +optional
	Destination *NATFilter `json:"destination,omitempty"`

	// exclude makes this an exception: matching traffic is not translated.
	// +optional
	Exclude bool `json:"exclude,omitempty"`

	// logging sends matching traffic to syslog.
	// +optional
	Logging bool `json:"logging,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=unat
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Out",type=string,JSONPath=`.spec.outInterface`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.source.address`
// +kubebuilder:printcolumn:name="Destination",type=string,JSONPath=`.spec.destination.address`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// NATRule is a UniFi NAT rule (masquerade, source or destination NAT).
type NATRule struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec NATRuleSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (n *NATRule) GetManagedSpec() *ManagedSpec     { return &n.Spec.ManagedSpec }
func (n *NATRule) GetManagedStatus() *ManagedStatus { return &n.Status }

// +kubebuilder:object:root=true

// NATRuleList contains a list of NATRule
type NATRuleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []NATRule `json:"items"`
}

func init() {
	SchemeBuilder.Register(&NATRule{}, &NATRuleList{})
}
