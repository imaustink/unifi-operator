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

// FirewallPolicyEndpoint is a firewall policy's source or destination: a zone,
// optionally narrowed to addresses and/or a port.
type FirewallPolicyEndpoint struct {
	// zone is the name of the firewall zone, e.g. "Internal", "External",
	// "Gateway", or a FirewallZone's name.
	// +kubebuilder:validation:MinLength=1
	// +required
	Zone string `json:"zone"`

	// ips narrows the match to these IP addresses, CIDRs or ranges
	// ("192.168.1.10-192.168.1.20"). Unset matches any address in the zone.
	// +optional
	IPs []string `json:"ips,omitempty"`

	// port is a port, range ("8000-8010") or list ("80,443"). Unset matches
	// any port.
	// +kubebuilder:validation:Pattern=`^[0-9]+([-,][0-9]+)*$`
	// +optional
	Port string `json:"port,omitempty"`

	// invertIPs matches every address except ips ("Match Opposite"). Needs ips.
	// +optional
	InvertIPs bool `json:"invertIPs,omitempty"`

	// invertPorts matches every port except port. Needs port.
	// +optional
	InvertPorts bool `json:"invertPorts,omitempty"`
}

// FirewallPolicySpec defines a policy of the zone-based firewall (Settings >
// Security > Firewall on Network 9+). Policies live in the v2 API
// (/v2/api/site/<site>/firewall-policies).
//
// The typed fields cover zone, address and port matches. Anything else (e.g.
// a schedule, ICMP types) goes in fields, using the API's own names (export an
// existing policy to see them). UniFi's predefined policies are never written
// or deleted: they can only be observed, and in Manage mode one is reported
// as InvalidSpec.
type FirewallPolicySpec struct {
	ManagedSpec `json:",inline"`

	// name of the policy in UniFi. Defaults to metadata.name. Used to adopt
	// an existing policy.
	// +optional
	Name string `json:"name,omitempty"`

	// enabled toggles the policy.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// action taken on matching traffic.
	// +kubebuilder:validation:Enum=ALLOW;BLOCK;REJECT
	// +required
	Action string `json:"action"`

	// protocol to match.
	// +kubebuilder:validation:Enum=all;tcp;udp;tcp_udp;icmp;icmpv6
	// +kubebuilder:default=all
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// ipVersion the policy applies to.
	// +kubebuilder:validation:Enum=BOTH;IPV4;IPV6
	// +kubebuilder:default=BOTH
	// +optional
	IPVersion string `json:"ipVersion,omitempty"`

	// connectionStateType selects the connection states matched: ALL,
	// RESPOND_ONLY (return traffic only), or CUSTOM (connectionStates).
	// +kubebuilder:validation:Enum=ALL;RESPOND_ONLY;CUSTOM
	// +kubebuilder:default=ALL
	// +optional
	ConnectionStateType string `json:"connectionStateType,omitempty"`

	// connectionStates matched when connectionStateType is CUSTOM (and only then).
	// +listType=set
	// +optional
	ConnectionStates []FirewallConnectionState `json:"connectionStates,omitempty"`

	// createAllowRespond also allows the return traffic of allowed
	// connections ("Auto Allow Return Traffic"). Defaults to true for ALLOW,
	// like the UI; for BLOCK and REJECT it is left as UniFi has it unless set.
	// +optional
	CreateAllowRespond *bool `json:"createAllowRespond,omitempty"`

	// source matches where the traffic comes from.
	// +required
	Source FirewallPolicyEndpoint `json:"source"`

	// destination matches where the traffic goes.
	// +required
	Destination FirewallPolicyEndpoint `json:"destination"`

	// index orders the policy among the policies of its zone pair: lower is
	// evaluated first (UniFi's predefined catch-alls use 2147483647). Unset
	// leaves the order to UniFi. UniFi may assign its own index on creation;
	// a set index is then written by the update that follows.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Index *int64 `json:"index,omitempty"`

	// logging sends matching traffic to syslog.
	// +optional
	Logging bool `json:"logging,omitempty"`
}

// FirewallConnectionState is a connection tracking state.
// +kubebuilder:validation:Enum=NEW;ESTABLISHED;RELATED;INVALID
type FirewallConnectionState string

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ufw
// +kubebuilder:printcolumn:name="Action",type=string,JSONPath=`.spec.action`
// +kubebuilder:printcolumn:name="From",type=string,JSONPath=`.spec.source.zone`
// +kubebuilder:printcolumn:name="To",type=string,JSONPath=`.spec.destination.zone`
// +kubebuilder:printcolumn:name="Protocol",type=string,JSONPath=`.spec.protocol`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// FirewallPolicy is a policy of UniFi's zone-based firewall: allow, block or
// reject traffic from one zone to another.
type FirewallPolicy struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec FirewallPolicySpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (p *FirewallPolicy) GetManagedSpec() *ManagedSpec     { return &p.Spec.ManagedSpec }
func (p *FirewallPolicy) GetManagedStatus() *ManagedStatus { return &p.Status }

// +kubebuilder:object:root=true

// FirewallPolicyList contains a list of FirewallPolicy
type FirewallPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []FirewallPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FirewallPolicy{}, &FirewallPolicyList{})
}
