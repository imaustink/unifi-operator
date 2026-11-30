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

// FirewallZoneSpec defines a zone of the zone-based firewall (Settings >
// Security > Firewall > Zones on Network 9+). Zones live in the v2 API
// (/v2/api/site/<site>/firewall/zone).
//
// UniFi's built-in zones (Internal, External, Gateway, Vpn, Hotspot, Dmz) can
// be adopted in Observe mode, but never created, changed or deleted by the
// operator: in Manage mode a built-in zone is reported as InvalidSpec.
type FirewallZoneSpec struct {
	ManagedSpec `json:",inline"`

	// name of the zone in UniFi. Defaults to metadata.name. Used to adopt an
	// existing zone.
	// +optional
	Name string `json:"name,omitempty"`

	// networks are the names of the UniFi networks (e.g. "Default", "IoT") in
	// the zone. A network is in one zone at a time: adding it here moves it out
	// of the zone it was in (UniFi does that itself). Order doesn't matter.
	// An empty list makes the zone hold no networks.
	// +listType=set
	// +optional
	Networks []string `json:"networks,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=uzone
// +kubebuilder:printcolumn:name="Zone",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Networks",type=string,JSONPath=`.spec.networks`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// FirewallZone is a zone of UniFi's zone-based firewall: a named set of networks.
type FirewallZone struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec FirewallZoneSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (z *FirewallZone) GetManagedSpec() *ManagedSpec     { return &z.Spec.ManagedSpec }
func (z *FirewallZone) GetManagedStatus() *ManagedStatus { return &z.Status }

// +kubebuilder:object:root=true

// FirewallZoneList contains a list of FirewallZone
type FirewallZoneList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []FirewallZone `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FirewallZone{}, &FirewallZoneList{})
}
