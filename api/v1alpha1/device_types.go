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

	// firmware is the firmware the device should run. Unset leaves firmware
	// unmanaged. The operator only ever installs an upgrade the controller
	// offers: it never downgrades.
	// +optional
	Firmware *DeviceFirmware `json:"firmware,omitempty"`
}

// DeviceFirmware is the firmware a device should run.
type DeviceFirmware struct {
	// version the device should run, e.g. "7.2.123.16565", or "latest" for
	// whatever upgrade the controller offers. When the device runs another
	// version and the controller offers exactly this one (any one, for
	// latest), the operator installs it, once per version: if that fails,
	// change the spec to try again. A version that isn't offered (older, or
	// not yet available) is reported on the Firmware condition.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^(latest|[0-9A-Za-z][0-9A-Za-z.+-]*)$`
	// +required
	Version string `json:"version"`
}

// FirmwareLatest is spec.firmware.version for "whatever upgrade is offered".
const FirmwareLatest = "latest"

// The Firmware condition of a Device with spec.firmware, and its reasons.
const (
	ConditionFirmware = "Firmware"
	// ReasonUpToDate: the device runs the wanted version (for latest: no upgrade is offered).
	ReasonUpToDate = "UpToDate"
	// ReasonUpgrading: an upgrade to the wanted version was sent, or the device is upgrading.
	ReasonUpgrading = "Upgrading"
	// ReasonUpgradePending: Observe mode; Manage mode would upgrade.
	ReasonUpgradePending = "UpgradePending"
	// ReasonNotOffered: the controller doesn't offer the wanted version.
	ReasonNotOffered = "NotOffered"
	// ReasonUpgradeFailed: the upgrade was sent (or refused) but the device
	// doesn't run the version; a new attempt needs a spec change.
	ReasonUpgradeFailed = "UpgradeFailed"
	// ReasonDeviceNotFound: the device isn't on the controller.
	ReasonDeviceNotFound = "DeviceNotFound"
)

// Device states reported in status.observed.state, from UniFi's numeric state.
const (
	DeviceStateConnected       = "Connected"
	DeviceStateDisconnected    = "Disconnected"
	DeviceStateUpgrading       = "Upgrading"
	DeviceStateProvisioning    = "Provisioning"
	DeviceStateAdopting        = "Adopting"
	DeviceStateHeartbeatMissed = "Heartbeat missed"
	DeviceStateUnknown         = "Unknown"
)

// Results of a device action, in status.actions[].result.
const (
	ActionSucceeded = "Succeeded"
	ActionFailed    = "Failed"
)

// PortPoE is the PoE state of a PoE-capable port.
type PortPoE struct {
	// capable is always true: ports without PoE have no poe.
	Capable bool `json:"capable"`

	// mode is UniFi's poe_mode: auto, off, pasv24, passthrough.
	// +optional
	Mode string `json:"mode,omitempty"`

	// powerW is the power drawn, in watts, as UniFi reports it (e.g. "3.42").
	// +optional
	PowerW string `json:"powerW,omitempty"`
}

// PortClient is a wired client UniFi last saw on a switch or gateway port.
type PortClient struct {
	MAC string `json:"mac"`
	// +optional
	IP string `json:"ip,omitempty"`
	// name is the client's alias in UniFi, or else its hostname.
	// +optional
	Name string `json:"name,omitempty"`
}

// DevicePort is one port of a switch or gateway (UniFi's port_table).
type DevicePort struct {
	Idx int32 `json:"idx"`
	// +optional
	Name string `json:"name,omitempty"`
	Up   bool   `json:"up"`
	// speed in Mbps (0 when down).
	// +optional
	Speed int32 `json:"speed,omitempty"`
	// poe is set on PoE-capable ports only.
	// +optional
	PoE *PortPoE `json:"poe,omitempty"`
	// clients are the wired clients UniFi last saw on this port.
	// +optional
	Clients []PortClient `json:"clients,omitempty"`
}

// WirelessClient is a client associated with an access point.
type WirelessClient struct {
	MAC string `json:"mac"`
	// +optional
	IP string `json:"ip,omitempty"`
	// name is the client's alias in UniFi, or else its hostname.
	// +optional
	Name string `json:"name,omitempty"`
	// +optional
	ESSID string `json:"essid,omitempty"`
	// signal in dBm.
	// +optional
	Signal int32 `json:"signal,omitempty"`
	// +optional
	RxBytes int64 `json:"rxBytes,omitempty"`
	// +optional
	TxBytes int64 `json:"txBytes,omitempty"`
}

// DeviceObserved is the live state of a device, read from the controller
// every observeInterval of its UnifiController. It is never compared with the spec.
type DeviceObserved struct {
	// state: Connected, Disconnected, Upgrading, Provisioning, Adopting,
	// Heartbeat missed or Unknown.
	State string `json:"state"`
	// model is UniFi's model code, e.g. U7PG2.
	// +optional
	Model string `json:"model,omitempty"`
	// type is UniFi's device type: uap, usw, ugw, udm, uxg, ...
	// +optional
	Type string `json:"type,omitempty"`
	// version is the firmware version.
	// +optional
	Version string `json:"version,omitempty"`
	// upgradable is true when UniFi offers a firmware upgrade.
	Upgradable bool `json:"upgradable"`
	// upgradeTo is the firmware an upgrade would install.
	// +optional
	UpgradeTo string `json:"upgradeTo,omitempty"`
	// +optional
	IP string `json:"ip,omitempty"`
	// uptime in seconds.
	// +optional
	Uptime int64 `json:"uptime,omitempty"`
	// ports of a switch or gateway, by idx.
	// +optional
	Ports []DevicePort `json:"ports,omitempty"`
	// clients associated with an access point.
	// +optional
	Clients []WirelessClient `json:"clients,omitempty"`
	// observedAt is when this was read.
	ObservedAt metav1.Time `json:"observedAt"`
}

// DeviceAction is the outcome of the latest request of one action.
type DeviceAction struct {
	// name of the action: restart, upgrade, power-cycle-port.<idx>, or
	// firmware (an upgrade made for spec.firmware).
	Name string `json:"name"`
	// request is the annotation value (token) that was acted on; for
	// firmware, the version upgraded to.
	Request string `json:"request"`
	// result: Succeeded or Failed.
	Result string `json:"result"`
	// +optional
	Message string `json:"message,omitempty"`
	// time the action was taken.
	Time metav1.Time `json:"time"`
}

// DeviceStatus is the observed state of a Device.
type DeviceStatus struct {
	ManagedStatus `json:",inline"`

	// observed is the device's live state, refreshed every observeInterval
	// of its UnifiController. Unset while the device isn't on the controller.
	// +optional
	Observed *DeviceObserved `json:"observed,omitempty"`

	// actions records the latest request of each action (the
	// unifi.imaustink.github.io/restart, /upgrade and /power-cycle-port.<idx>
	// annotations, and firmware for upgrades made for spec.firmware).
	// +listType=map
	// +listMapKey=name
	// +optional
	Actions []DeviceAction `json:"actions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=udev
// +kubebuilder:printcolumn:name="MAC",type=string,JSONPath=`.spec.mac`
// +kubebuilder:printcolumn:name="Name",type=string,JSONPath=`.spec.name`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.observed.state`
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
	Status DeviceStatus `json:"status,omitzero"`
}

func (d *Device) GetManagedSpec() *ManagedSpec     { return &d.Spec.ManagedSpec }
func (d *Device) GetManagedStatus() *ManagedStatus { return &d.Status.ManagedStatus }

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
