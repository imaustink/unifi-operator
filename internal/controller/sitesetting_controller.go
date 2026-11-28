package controller

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=sitesettings,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=sitesettings/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=sitesettings/finalizers,verbs=update

// SiteSettingKind maps SiteSetting to rest/setting/<key>. Settings always
// exist: they are never created or deleted.
type SiteSettingKind struct{}

// NewSiteSettingReconciler returns the SiteSetting reconciler.
func NewSiteSettingReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.SiteSetting] {
	return &ManagedReconciler[*unifiv1alpha1.SiteSetting]{Client: c, Kind: SiteSettingKind{}}
}

func (SiteSettingKind) Name() string                                         { return "sitesetting" }
func (SiteSettingKind) Collection() string                                   { return "setting" }
func (SiteSettingKind) New() *unifiv1alpha1.SiteSetting                      { return &unifiv1alpha1.SiteSetting{} }
func (SiteSettingKind) NewList() client.ObjectList                           { return &unifiv1alpha1.SiteSettingList{} }
func (SiteSettingKind) Watches() map[string]client.Object                    { return nil }
func (SiteSettingKind) Dependencies(*unifiv1alpha1.SiteSetting) []Dependency { return nil }

// Store is the setting's own endpoint.
func (SiteSettingKind) Store(uc *unifi.Client, s *unifiv1alpha1.SiteSetting) unifi.Store {
	return uc.Settings(s.Spec.Key)
}

// Identity matches the setting by key.
func (SiteSettingKind) Identity(d *Desired) (string, string) {
	key, _ := d.CreateOnly["key"].(string)
	return "key", key
}

// Release leaves the setting as it is.
func (SiteSettingKind) Release(*unifiv1alpha1.SiteSetting) unifi.Object { return nil }

func (SiteSettingKind) Desired(_ context.Context, _ client.Client, _ *unifi.Client, s *unifiv1alpha1.SiteSetting) (*Desired, error) {
	return &Desired{
		Fields:      unifi.Object{},
		CreateOnly:  unifi.Object{"key": s.Spec.Key},
		CreateError: invalidSpec("site setting %q doesn't exist on this controller", s.Spec.Key),
	}, nil
}
