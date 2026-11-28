package controller

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=unifiobjects,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=unifiobjects/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=unifiobjects/finalizers,verbs=update

// UnifiObjectKind maps UnifiObject to any REST collection, by name, with raw fields.
type UnifiObjectKind struct{}

// NewUnifiObjectReconciler returns the UnifiObject reconciler.
func NewUnifiObjectReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.UnifiObject] {
	return &ManagedReconciler[*unifiv1alpha1.UnifiObject]{Client: c, Kind: UnifiObjectKind{}}
}

func (UnifiObjectKind) Name() string                                         { return "unifiobject" }
func (UnifiObjectKind) Collection() string                                   { return "" }
func (UnifiObjectKind) New() *unifiv1alpha1.UnifiObject                      { return &unifiv1alpha1.UnifiObject{} }
func (UnifiObjectKind) NewList() client.ObjectList                           { return &unifiv1alpha1.UnifiObjectList{} }
func (UnifiObjectKind) Watches() map[string]client.Object                    { return nil }
func (UnifiObjectKind) Dependencies(*unifiv1alpha1.UnifiObject) []Dependency { return nil }

// Store is the resource's collection.
func (UnifiObjectKind) Store(uc *unifi.Client, o *unifiv1alpha1.UnifiObject) unifi.Store {
	return uc.REST(o.Spec.Collection)
}

func (UnifiObjectKind) Desired(_ context.Context, _ client.Client, _ *unifi.Client, o *unifiv1alpha1.UnifiObject) (*Desired, error) {
	return &Desired{Fields: unifi.Object{"name": or(o.Spec.Name, o.Name)}}, nil
}
