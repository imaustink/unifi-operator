package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SiteSettingSpec manages one site setting (rest/setting/<key>), such as ntp,
// country, mgmt, connectivity or teleport. The fields to own go in
// spec.fields (and spec.secretFields); everything else in the setting is
// left as it is.
//
// Settings always exist and can't be deleted: deleting the resource only
// stops managing the setting.
type SiteSettingSpec struct {
	ManagedSpec `json:",inline"`

	// key of the setting, e.g. "ntp".
	// +kubebuilder:validation:Pattern=`^[a-z0-9_]+$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="key is immutable"
	// +required
	Key string `json:"key"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=uset
// +kubebuilder:printcolumn:name="Key",type=string,JSONPath=`.spec.key`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// SiteSetting is one UniFi site setting.
type SiteSetting struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec SiteSettingSpec `json:"spec"`

	// +optional
	Status ManagedStatus `json:"status,omitzero"`
}

func (s *SiteSetting) GetManagedSpec() *ManagedSpec     { return &s.Spec.ManagedSpec }
func (s *SiteSetting) GetManagedStatus() *ManagedStatus { return &s.Status }

// +kubebuilder:object:root=true

// SiteSettingList contains a list of SiteSetting
type SiteSettingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []SiteSetting `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SiteSetting{}, &SiteSettingList{})
}
