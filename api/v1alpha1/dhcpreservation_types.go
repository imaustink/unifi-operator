package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DHCPReservationSpec pins a client (by MAC) to a fixed IP
// (client > Settings > Fixed IP Address in UniFi).
//
// UniFi keeps reservations on its client records, so the resource is matched
// to the existing client by MAC address, not by name. Deleting the resource
// (with deletionPolicy Delete) removes the reservation and the fields this
// resource set; the client record itself is left alone.
type DHCPReservationSpec struct {
	ManagedSpec `json:",inline"`

	// mac address of the client, lowercase and colon-separated.
	// +kubebuilder:validation:Pattern=`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="mac is immutable"
	// +required
	MAC string `json:"mac"`

	// ip is the fixed address handed to the client.
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`
	// +required
	IP string `json:"ip"`

	// name is the client's alias in UniFi. Unset leaves it as it is in UniFi (unmanaged).
	// +optional
	Name string `json:"name,omitempty"`

	// note is the client's note in UniFi. Unset leaves it unmanaged.
	// +optional
	Note string `json:"note,omitempty"`

	// localDNSRecord publishes a local DNS record (hostname) for the client
	// on the gateway. Unset leaves the client's local DNS setting unmanaged.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`
	// +optional
	LocalDNSRecord string `json:"localDNSRecord,omitempty"`

	// networkRef binds the reservation to a Network resource. Unset, UniFi
	// picks the network whose subnet contains ip.
	// +optional
	NetworkRef *LocalObjectReference `json:"networkRef,omitempty"`

	// networkName binds the reservation to an unmanaged UniFi network by name.
	// Ignored when networkRef is set.
	// +optional
	NetworkName string `json:"networkName,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=resv
// +kubebuilder:printcolumn:name="MAC",type=string,JSONPath=`.spec.mac`
// +kubebuilder:printcolumn:name="IP",type=string,JSONPath=`.spec.ip`
// +kubebuilder:printcolumn:name="Name",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// DHCPReservation is a fixed IP for a UniFi client.
type DHCPReservation struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec DHCPReservationSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (d *DHCPReservation) GetManagedSpec() *ManagedSpec     { return &d.Spec.ManagedSpec }
func (d *DHCPReservation) GetManagedStatus() *ManagedStatus { return &d.Status }

// +kubebuilder:object:root=true

// DHCPReservationList contains a list of DHCPReservation
type DHCPReservationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []DHCPReservation `json:"items"`
}

func init() {
	SchemeBuilder.Register(&DHCPReservation{}, &DHCPReservationList{})
}
