package controller

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=dhcpreservations,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=dhcpreservations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=dhcpreservations/finalizers,verbs=update
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=networks,verbs=get;list;watch

// DHCPReservationKind maps DHCPReservation to UniFi client records (collection
// "user"). Records are matched by MAC, created through group/user, and on
// deletion only lose their reservation: forgetting the client is left to UniFi.
type DHCPReservationKind struct{}

// NewDHCPReservationReconciler returns the DHCPReservation reconciler.
func NewDHCPReservationReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.DHCPReservation] {
	return &ManagedReconciler[*unifiv1alpha1.DHCPReservation]{Client: c, Kind: DHCPReservationKind{}}
}

func (DHCPReservationKind) Name() string       { return "dhcpreservation" }
func (DHCPReservationKind) Collection() string { return "user" }
func (DHCPReservationKind) New() *unifiv1alpha1.DHCPReservation {
	return &unifiv1alpha1.DHCPReservation{}
}
func (DHCPReservationKind) NewList() client.ObjectList { return &unifiv1alpha1.DHCPReservationList{} }
func (DHCPReservationKind) Watches() map[string]client.Object {
	return map[string]client.Object{"Network": &unifiv1alpha1.Network{}}
}

func (DHCPReservationKind) Dependencies(d *unifiv1alpha1.DHCPReservation) []Dependency {
	if d.Spec.NetworkRef != nil {
		return []Dependency{{Kind: "Network", Name: d.Spec.NetworkRef.Name}}
	}
	return nil
}

// Identity matches client records by MAC address.
func (DHCPReservationKind) Identity(d *Desired) (string, string) {
	mac, _ := d.CreateOnly["mac"].(string)
	return "mac", mac
}

// Create adds a client record for a device UniFi has not seen yet.
func (DHCPReservationKind) Create(ctx context.Context, uc *unifi.Client, obj unifi.Object) (unifi.Object, error) {
	return uc.CreateClientRecord(ctx, obj)
}

// Release drops the reservation (and the local DNS record, if this resource
// managed it) but keeps the client record and its history.
func (DHCPReservationKind) Release(d *unifiv1alpha1.DHCPReservation) unifi.Object {
	o := unifi.Object{"use_fixedip": false}
	if d.Spec.LocalDNSRecord != "" {
		o["local_dns_record_enabled"] = false
	}
	return o
}

func (DHCPReservationKind) Desired(ctx context.Context, kube client.Client, uc *unifi.Client, r *unifiv1alpha1.DHCPReservation) (*Desired, error) {
	s := r.Spec
	d := &Desired{
		Fields: unifi.Object{"use_fixedip": true, "fixed_ip": s.IP},
		// The MAC is the match key (compared case-insensitively), never rewritten.
		CreateOnly: unifi.Object{"mac": s.MAC},
	}
	if s.Name != "" {
		d.Fields["name"] = s.Name
	}
	if s.Note != "" {
		d.Fields["note"], d.Fields["noted"] = s.Note, true
	}
	if s.LocalDNSRecord != "" {
		d.Fields["local_dns_record_enabled"], d.Fields["local_dns_record"] = true, s.LocalDNSRecord
	}
	switch {
	case s.NetworkRef != nil:
		var n unifiv1alpha1.Network
		if err := kube.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: s.NetworkRef.Name}, &n); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, dependencyNotReady("Network %q not found", s.NetworkRef.Name)
			}
			return nil, err
		}
		if n.Status.ID == "" {
			return nil, dependencyNotReady("Network %q has not been synced yet", s.NetworkRef.Name)
		}
		d.Fields["network_id"] = n.Status.ID
	case s.NetworkName != "":
		nets, err := uc.FindByName(ctx, "networkconf", s.NetworkName)
		if err != nil {
			return nil, err
		}
		if len(nets) != 1 {
			return nil, dependencyNotReady("expected exactly one UniFi network named %q, found %d", s.NetworkName, len(nets))
		}
		d.Fields["network_id"] = nets[0].ID()
	}
	return d, nil
}
