package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CredentialsSecretRef selects a Secret holding a local admin's username and password.
type CredentialsSecretRef struct {
	// name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// usernameKey is the key holding the username.
	// +kubebuilder:default=username
	// +optional
	UsernameKey string `json:"usernameKey,omitempty"`
	// passwordKey is the key holding the password.
	// +kubebuilder:default=password
	// +optional
	PasswordKey string `json:"passwordKey,omitempty"`
}

// UnifiControllerSpec describes how to reach a UniFi Network application.
// +kubebuilder:validation:XValidation:rule="has(self.apiKeySecretRef) != has(self.credentialsSecretRef)",message="set exactly one of apiKeySecretRef and credentialsSecretRef"
type UnifiControllerSpec struct {
	// url of the console, e.g. https://192.168.1.1
	// +kubebuilder:validation:Pattern=`^https?://`
	// +required
	URL string `json:"url"`

	// site is the UniFi site name as it appears in the URL ("default" for single-site setups).
	// +kubebuilder:default=default
	// +optional
	Site string `json:"site,omitempty"`

	// credentialsSecretRef selects a Secret with the username and password of a
	// local admin (UniFi OS > Admins & Users, "Restrict to local access only").
	// Session login works on every controller version. Recommended.
	// +optional
	CredentialsSecretRef *CredentialsSecretRef `json:"credentialsSecretRef,omitempty"`

	// apiKeySecretRef selects the Secret key holding an API key
	// (UniFi OS > Settings > Control Plane > Integrations). Not every firmware
	// accepts API keys on the API this operator uses; if the controller answers
	// 401, use credentialsSecretRef.
	// +optional
	APIKeySecretRef *SecretKeySelector `json:"apiKeySecretRef,omitempty"`

	// apiStyle selects the URL layout. UnifiOS for consoles (UDM, UCG, UDR, UX, Cloud Key),
	// Standalone for a self-hosted Network application.
	// +kubebuilder:validation:Enum=UnifiOS;Standalone
	// +kubebuilder:default=UnifiOS
	// +optional
	APIStyle string `json:"apiStyle,omitempty"`

	// insecureSkipVerify disables TLS verification (consoles ship self-signed certificates).
	// +optional
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`

	// syncInterval is how often managed resources are re-checked for drift.
	// +kubebuilder:default="10m"
	// +optional
	SyncInterval *metav1.Duration `json:"syncInterval,omitempty"`
}

// UnifiControllerStatus is the observed state of a UnifiController.
type UnifiControllerStatus struct {
	// version of the UniFi Network application.
	// +optional
	Version string `json:"version,omitempty"`

	// observedGeneration is the generation last checked.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the connection.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=unifi
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`
// +kubebuilder:printcolumn:name="Site",type=string,JSONPath=`.spec.site`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.version`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// UnifiController is a connection to one site of a UniFi Network application.
type UnifiController struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec UnifiControllerSpec `json:"spec"`

	// +optional
	Status UnifiControllerStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// UnifiControllerList contains a list of UnifiController
type UnifiControllerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []UnifiController `json:"items"`
}

func init() {
	SchemeBuilder.Register(&UnifiController{}, &UnifiControllerList{})
}
