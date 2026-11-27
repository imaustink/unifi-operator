package controller

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=portforwards,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=portforwards/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=portforwards/finalizers,verbs=update

// PortForwardKind maps PortForward to the UniFi "portforward" collection.
type PortForwardKind struct{}

// NewPortForwardReconciler returns the PortForward reconciler.
func NewPortForwardReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.PortForward] {
	return &ManagedReconciler[*unifiv1alpha1.PortForward]{Client: c, Kind: PortForwardKind{}}
}

func (PortForwardKind) Name() string                                         { return "portforward" }
func (PortForwardKind) Collection() string                                   { return "portforward" }
func (PortForwardKind) New() *unifiv1alpha1.PortForward                      { return &unifiv1alpha1.PortForward{} }
func (PortForwardKind) NewList() client.ObjectList                           { return &unifiv1alpha1.PortForwardList{} }
func (PortForwardKind) Watches() map[string]client.Object                    { return nil }
func (PortForwardKind) Dependencies(*unifiv1alpha1.PortForward) []Dependency { return nil }

func (PortForwardKind) Desired(_ context.Context, _ client.Client, _ *unifi.Client, pf *unifiv1alpha1.PortForward) (*Desired, error) {
	s := pf.Spec
	fwdPort := or(s.ForwardPort, s.WANPort)
	return &Desired{Fields: unifi.Object{
		"name":           or(s.Name, pf.Name),
		"enabled":        defaultTrue(s.Enabled),
		"proto":          or(s.Protocol, "tcp_udp"),
		"dst_port":       s.WANPort,
		"fwd":            s.ForwardIP,
		"fwd_port":       fwdPort,
		"src":            or(s.Source, "any"),
		"pfwd_interface": or(s.WANInterface, "wan"),
		"log":            s.Log,
	}}, nil
}

func or(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// defaultTrue dereferences an optional boolean that defaults to true.
func defaultTrue(v *bool) bool { return v == nil || *v }
