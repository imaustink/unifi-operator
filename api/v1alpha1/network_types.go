package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// NetworkDHCP configures the DHCP server of a network.
type NetworkDHCP struct {
	// enabled turns on the DHCP server.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// start of the DHCP range.
	// +optional
	Start string `json:"start,omitempty"`

	// stop (end) of the DHCP range.
	// +optional
	Stop string `json:"stop,omitempty"`

	// leaseTime in seconds.
	// +kubebuilder:validation:Minimum=60
	// +optional
	LeaseTime *int32 `json:"leaseTime,omitempty"`

	// dnsServers handed out to clients (up to 4). Empty uses the gateway.
	// +kubebuilder:validation:MaxItems=4
	// +optional
	DNSServers []string `json:"dnsServers,omitempty"`
}

// NetworkSpec defines a LAN / VLAN (Settings > Networks).
// +kubebuilder:validation:XValidation:rule="self.purpose == 'vlan-only' || has(self.subnet)",message="subnet is required unless purpose is vlan-only"
// +kubebuilder:validation:XValidation:rule="self.purpose != 'vlan-only' || has(self.vlan)",message="vlan is required when purpose is vlan-only"
type NetworkSpec struct {
	ManagedSpec `json:",inline"`

	// name of the network in UniFi. Defaults to metadata.name. Used to adopt existing networks.
	// +optional
	Name string `json:"name,omitempty"`

	// purpose of the network.
	// +kubebuilder:validation:Enum=corporate;guest;vlan-only
	// +kubebuilder:default=corporate
	// +optional
	Purpose string `json:"purpose,omitempty"`

	// vlan id. Omit for an untagged network.
	// +kubebuilder:validation:Minimum=2
	// +kubebuilder:validation:Maximum=4009
	// +optional
	VLAN *int32 `json:"vlan,omitempty"`

	// subnet is the gateway address and prefix, e.g. 192.168.20.1/24.
	// +kubebuilder:validation:Pattern=`^[0-9.]+/[0-9]{1,2}$`
	// +optional
	Subnet string `json:"subnet,omitempty"`

	// dhcp server settings.
	// +optional
	DHCP *NetworkDHCP `json:"dhcp,omitempty"`

	// domainName handed to DHCP clients.
	// +optional
	DomainName string `json:"domainName,omitempty"`

	// networkGroup is the interface group (LAN, LAN2, ...).
	// +kubebuilder:default=LAN
	// +optional
	NetworkGroup string `json:"networkGroup,omitempty"`

	// igmpSnooping enables IGMP snooping.
	// +optional
	IGMPSnooping bool `json:"igmpSnooping,omitempty"`

	// internetAccess allows clients on this network to reach the internet.
	// Unset leaves the setting as it is in UniFi (unmanaged).
	// +optional
	InternetAccess *bool `json:"internetAccess,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=unet
// +kubebuilder:printcolumn:name="Purpose",type=string,JSONPath=`.spec.purpose`
// +kubebuilder:printcolumn:name="VLAN",type=integer,JSONPath=`.spec.vlan`
// +kubebuilder:printcolumn:name="Subnet",type=string,JSONPath=`.spec.subnet`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Network is a UniFi network (LAN / VLAN).
type Network struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec NetworkSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (n *Network) GetManagedSpec() *ManagedSpec     { return &n.Spec.ManagedSpec }
func (n *Network) GetManagedStatus() *ManagedStatus { return &n.Status }

// +kubebuilder:object:root=true

// NetworkList contains a list of Network
type NetworkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Network `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Network{}, &NetworkList{})
}
