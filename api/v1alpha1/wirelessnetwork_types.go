package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WirelessNetworkSpec defines a WiFi network / SSID (Settings > WiFi).
// +kubebuilder:validation:XValidation:rule="!(has(self.networkRef) && has(self.networkName))",message="set at most one of networkRef and networkName"
type WirelessNetworkSpec struct {
	ManagedSpec `json:",inline"`

	// name is the SSID. Defaults to metadata.name. Used to adopt existing WiFi networks.
	// +kubebuilder:validation:MaxLength=32
	// +optional
	Name string `json:"name,omitempty"`

	// enabled toggles broadcasting.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// security mode.
	// +kubebuilder:validation:Enum=open;wpapsk
	// +kubebuilder:default=wpapsk
	// +optional
	Security string `json:"security,omitempty"`

	// wpaMode selects the WPA generation for wpapsk.
	// +kubebuilder:validation:Enum=wpa2;wpa3;wpa2-wpa3
	// +kubebuilder:default=wpa2
	// +optional
	WPAMode string `json:"wpaMode,omitempty"`

	// passphraseSecretRef selects the Secret key holding the WiFi password (8-63 characters).
	// Required to create a wpapsk network. When adopting an existing one it may be
	// omitted, and the passphrase set in UniFi is then left unmanaged.
	// +optional
	PassphraseSecretRef *SecretKeySelector `json:"passphraseSecretRef,omitempty"`

	// networkRef binds clients to a Network resource in the same namespace.
	// +optional
	NetworkRef *LocalObjectReference `json:"networkRef,omitempty"`

	// networkName binds clients to an existing UniFi network by name (e.g. "Default").
	// When neither networkRef nor networkName is set, the controller's default network is used.
	// +optional
	NetworkName string `json:"networkName,omitempty"`

	// band to broadcast on.
	// +kubebuilder:validation:Enum=both;"2g";"5g"
	// +kubebuilder:default=both
	// +optional
	Band string `json:"band,omitempty"`

	// hidden stops broadcasting the SSID.
	// +optional
	Hidden bool `json:"hidden,omitempty"`

	// guest applies guest policies to clients.
	// +optional
	Guest bool `json:"guest,omitempty"`

	// clientIsolation prevents clients on this SSID from reaching each other.
	// +optional
	ClientIsolation bool `json:"clientIsolation,omitempty"`

	// apGroupIDs limits which AP groups broadcast the SSID. Defaults to all APs on creation.
	// +optional
	APGroupIDs []string `json:"apGroupIDs,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=wifi
// +kubebuilder:printcolumn:name="SSID",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Security",type=string,JSONPath=`.spec.security`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WirelessNetwork is a UniFi WiFi network (SSID).
type WirelessNetwork struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec WirelessNetworkSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (w *WirelessNetwork) GetManagedSpec() *ManagedSpec     { return &w.Spec.ManagedSpec }
func (w *WirelessNetwork) GetManagedStatus() *ManagedStatus { return &w.Status }

// +kubebuilder:object:root=true

// WirelessNetworkList contains a list of WirelessNetwork
type WirelessNetworkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []WirelessNetwork `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WirelessNetwork{}, &WirelessNetworkList{})
}
