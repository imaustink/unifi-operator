package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// DeviceRadio configures one radio of an access point. Unset fields are unmanaged.
type DeviceRadio struct {
	// radio band: ng (2.4 GHz), na (5 GHz), 6e (6 GHz).
	// +kubebuilder:validation:Enum=ng;na;"6e"
	// +required
	Radio string `json:"radio"`

	// channel number, or "auto".
	// +kubebuilder:validation:Pattern=`^(auto|[0-9]+)$`
	// +optional
	Channel string `json:"channel,omitempty"`

	// width is the channel width in MHz (UniFi's "ht").
	// +kubebuilder:validation:Enum=20;40;80;160;240;320
	// +optional
	Width *int32 `json:"width,omitempty"`

	// txPowerMode: auto, high, medium, low or custom.
	// +kubebuilder:validation:Enum=auto;high;medium;low;custom
	// +optional
	TxPowerMode string `json:"txPowerMode,omitempty"`

	// txPower in dBm, used with txPowerMode custom.
	// +optional
	TxPower *int32 `json:"txPower,omitempty"`

	// minRSSI turns on minimum RSSI and sets it (dBm, e.g. -80): clients
	// below it are disconnected. Unset leaves the setting unmanaged.
	// +kubebuilder:validation:Maximum=-1
	// +kubebuilder:validation:Minimum=-100
	// +optional
	MinRSSI *int32 `json:"minRSSI,omitempty"`
}

// DeviceSpec configures an adopted UniFi device (AP, switch, gateway), matched by MAC.
//
// Devices can't be created or deleted from Kubernetes: adopt them in UniFi
// first. Deleting the resource only stops managing the device.
type DeviceSpec struct {
	ManagedSpec `json:",inline"`

	// mac address of the device, lowercase and colon-separated.
	// +kubebuilder:validation:Pattern=`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="mac is immutable"
	// +required
	MAC string `json:"mac"`

	// name of the device in UniFi. Unset leaves it unmanaged.
	// +optional
	Name string `json:"name,omitempty"`

	// ledOverride: default (follow the site setting), on or off. Unset leaves it unmanaged.
	// +kubebuilder:validation:Enum=default;on;off
	// +optional
	LEDOverride string `json:"ledOverride,omitempty"`

	// radios configures access point radios, matched by band. Radios not listed
	// (and fields not set) are left as they are.
	// +listType=map
	// +listMapKey=radio
	// +optional
	Radios []DeviceRadio `json:"radios,omitempty"`

	// portOverrides are raw UniFi port_overrides entries for switch and gateway
	// ports, matched by port_idx (required in each entry). Ports not listed are
	// left as they are; fields not set in an entry are kept.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	PortOverrides []runtime.RawExtension `json:"portOverrides,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=udev
// +kubebuilder:printcolumn:name="MAC",type=string,JSONPath=`.spec.mac`
// +kubebuilder:printcolumn:name="Name",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Device is the configuration of an adopted UniFi device.
type Device struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec DeviceSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (d *Device) GetManagedSpec() *ManagedSpec     { return &d.Spec.ManagedSpec }
func (d *Device) GetManagedStatus() *ManagedStatus { return &d.Status }

// +kubebuilder:object:root=true

// DeviceList contains a list of Device
type DeviceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Device `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Device{}, &DeviceList{})
}
