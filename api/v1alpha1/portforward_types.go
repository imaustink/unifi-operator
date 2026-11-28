package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PortForwardSpec defines a WAN port forward (Settings > Routing > Port Forwarding).
type PortForwardSpec struct {
	ManagedSpec `json:",inline"`

	// name of the rule in UniFi. Defaults to metadata.name. Used to adopt existing rules.
	// +optional
	Name string `json:"name,omitempty"`

	// enabled toggles the rule.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// protocol to forward.
	// +kubebuilder:validation:Enum=tcp;udp;tcp_udp
	// +kubebuilder:default=tcp_udp
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// wanPort is the external port, range ("8000-8010") or list ("80,443").
	// +kubebuilder:validation:Pattern=`^[0-9]+([-,][0-9]+)*$`
	// +required
	WANPort string `json:"wanPort"`

	// forwardIP is the internal destination address.
	// +kubebuilder:validation:MinLength=1
	// +required
	ForwardIP string `json:"forwardIP"`

	// forwardPort is the internal port. Defaults to wanPort.
	// +kubebuilder:validation:Pattern=`^[0-9]+([-,][0-9]+)*$`
	// +optional
	ForwardPort string `json:"forwardPort,omitempty"`

	// source limits which remote addresses may connect: "any" or a CIDR.
	// +kubebuilder:default=any
	// +optional
	Source string `json:"source,omitempty"`

	// wanInterface selects the WAN the rule applies to.
	// +kubebuilder:validation:Enum=wan;wan2;both
	// +kubebuilder:default=wan
	// +optional
	WANInterface string `json:"wanInterface,omitempty"`

	// log enables logging of forwarded traffic.
	// +optional
	Log bool `json:"log,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=pfwd
// +kubebuilder:printcolumn:name="WAN Port",type=string,JSONPath=`.spec.wanPort`
// +kubebuilder:printcolumn:name="Forward",type=string,JSONPath=`.spec.forwardIP`
// +kubebuilder:printcolumn:name="Port",type=string,JSONPath=`.spec.forwardPort`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PortForward is a UniFi port forwarding rule.
type PortForward struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec PortForwardSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (p *PortForward) GetManagedSpec() *ManagedSpec     { return &p.Spec.ManagedSpec }
func (p *PortForward) GetManagedStatus() *ManagedStatus { return &p.Status }

// +kubebuilder:object:root=true

// PortForwardList contains a list of PortForward
type PortForwardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PortForward `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PortForward{}, &PortForwardList{})
}
