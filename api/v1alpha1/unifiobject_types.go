package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// UnifiObjectSpec manages any object of a classic REST collection
// (rest/<collection>) by name, with its fields given raw in spec.fields and
// spec.secretFields. Use it for objects without a dedicated kind: WAN and VPN
// networks (networkconf), VPN and RADIUS accounts (account), schedules
// (scheduletask), user groups (usergroup), RADIUS profiles (radiusprofile),
// firewall groups, static routes (routing), ...
type UnifiObjectSpec struct {
	ManagedSpec `json:",inline"`

	// collection is the REST collection, e.g. "networkconf" or "account".
	// Clients (user), devices and settings have their own kinds.
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]+$`
	// +kubebuilder:validation:XValidation:rule="!(self in ['user', 'device', 'setting'])",message="use DHCPReservation, Device or SiteSetting for user, device and setting"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="collection is immutable"
	// +required
	Collection string `json:"collection"`

	// name of the object in UniFi, used to adopt an existing one. Defaults to metadata.name.
	// +optional
	Name string `json:"name,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=uobj
// +kubebuilder:printcolumn:name="Collection",type=string,JSONPath=`.spec.collection`
// +kubebuilder:printcolumn:name="Name",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// UnifiObject is a raw object of a UniFi REST collection.
type UnifiObject struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec UnifiObjectSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (u *UnifiObject) GetManagedSpec() *ManagedSpec     { return &u.Spec.ManagedSpec }
func (u *UnifiObject) GetManagedStatus() *ManagedStatus { return &u.Status }

// +kubebuilder:object:root=true

// UnifiObjectList contains a list of UnifiObject
type UnifiObjectList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []UnifiObject `json:"items"`
}

func init() {
	SchemeBuilder.Register(&UnifiObject{}, &UnifiObjectList{})
}
