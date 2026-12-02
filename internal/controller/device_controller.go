package controller

import (
	"context"
	"encoding/json"
	"strconv"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=devices,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=devices/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=devices/finalizers,verbs=update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// DeviceKind maps Device to adopted UniFi devices, matched by MAC. Devices are
// never created or deleted by the operator. Devices also take action
// requests by annotation (see Act); their live state is written by the
// UnifiController reconciler.
type DeviceKind struct {
	acted *actedTokens
}

// NewDeviceReconciler returns the Device reconciler. Set Recorder to emit
// an Event for each action.
func NewDeviceReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.Device] {
	return &ManagedReconciler[*unifiv1alpha1.Device]{Client: c, Kind: DeviceKind{acted: &actedTokens{}}}
}

func (DeviceKind) Name() string                                    { return "device" }
func (DeviceKind) Collection() string                              { return "device" }
func (DeviceKind) New() *unifiv1alpha1.Device                      { return &unifiv1alpha1.Device{} }
func (DeviceKind) NewList() client.ObjectList                      { return &unifiv1alpha1.DeviceList{} }
func (DeviceKind) Watches() map[string]client.Object               { return nil }
func (DeviceKind) Dependencies(*unifiv1alpha1.Device) []Dependency { return nil }

// Store is the adopted devices.
func (DeviceKind) Store(uc *unifi.Client, _ *unifiv1alpha1.Device) unifi.Store { return uc.Devices() }

// Identity matches devices by MAC address.
func (DeviceKind) Identity(d *Desired) (string, string) {
	mac, _ := d.CreateOnly["mac"].(string)
	return "mac", mac
}

// Release leaves the device as it is.
func (DeviceKind) Release(*unifiv1alpha1.Device) unifi.Object { return nil }

func (DeviceKind) Desired(_ context.Context, _ client.Client, _ *unifi.Client, dev *unifiv1alpha1.Device) (*Desired, error) {
	s := dev.Spec
	d := &Desired{
		Fields:      unifi.Object{},
		CreateOnly:  unifi.Object{"mac": s.MAC},
		ListKeys:    unifi.ListKeys{"radio_table": "radio", "port_overrides": "port_idx"},
		CreateError: invalidSpec("devices can't be created from Kubernetes: adopt the device in UniFi first"),
	}
	if s.Name != "" {
		d.Fields["name"] = s.Name
	}
	if s.LEDOverride != "" {
		d.Fields["led_override"] = s.LEDOverride
	}
	if len(s.Radios) > 0 {
		radios := make([]any, 0, len(s.Radios))
		for _, r := range s.Radios {
			e := map[string]any{"radio": r.Radio}
			if r.Channel != "" {
				e["channel"] = r.Channel
				if n, err := strconv.Atoi(r.Channel); err == nil {
					e["channel"] = n
				}
			}
			if r.Width != nil {
				e["ht"] = *r.Width
			}
			if r.TxPowerMode != "" {
				e["tx_power_mode"] = r.TxPowerMode
			}
			if r.TxPower != nil {
				e["tx_power"] = *r.TxPower
			}
			if r.MinRSSI != nil {
				e["min_rssi_enabled"], e["min_rssi"] = true, *r.MinRSSI
			}
			radios = append(radios, e)
		}
		d.Fields["radio_table"] = radios
	}
	if len(s.PortOverrides) > 0 {
		ports := make([]any, 0, len(s.PortOverrides))
		for i, raw := range s.PortOverrides {
			var p map[string]any
			if err := json.Unmarshal(raw.Raw, &p); err != nil {
				return nil, invalidSpec("portOverrides[%d] must be an object: %v", i, err)
			}
			if _, ok := p["port_idx"]; !ok {
				return nil, invalidSpec("portOverrides[%d] needs port_idx", i)
			}
			ports = append(ports, p)
		}
		d.Fields["port_overrides"] = ports
	}
	return d, nil
}
