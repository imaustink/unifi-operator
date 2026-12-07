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

	// observeInterval is how often the live state of the site (status.site)
	// and of its Devices (status.observed) is read: one stat/device, stat/sta
	// and stat/health per interval, whatever the number of Devices. It is
	// separate from syncInterval, which only paces drift correction. "0s"
	// turns observation off and clears what was observed.
	// +kubebuilder:default="1m"
	// +optional
	ObserveInterval *metav1.Duration `json:"observeInterval,omitempty"`
}

// ConditionObserved reports whether the last read of the live state
// (observeInterval) worked. It is absent while observation is off.
const ConditionObserved = "Observed"

// WANState is the internet connection of a site (UniFi's stat/health
// subsystems wan and www).
type WANState struct {
	// up is true when UniFi reports the WAN (or, without one, the internet) ok.
	Up bool `json:"up"`
	// ip is the WAN address.
	// +optional
	IP string `json:"ip,omitempty"`
	// isp name, when UniFi knows it.
	// +optional
	ISP string `json:"isp,omitempty"`
	// latencyMs to the internet.
	// +optional
	LatencyMs int32 `json:"latencyMs,omitempty"`
	// downloadBps is the current download rate, in bytes per second.
	// +optional
	DownloadBps int64 `json:"downloadBps,omitempty"`
	// uploadBps is the current upload rate, in bytes per second.
	// +optional
	UploadBps int64 `json:"uploadBps,omitempty"`
	// uptime of the internet connection, in seconds.
	// +optional
	Uptime int64 `json:"uptime,omitempty"`
	// availability is the WAN uptime percentage UniFi reports, e.g. "99.98".
	// +optional
	Availability string `json:"availability,omitempty"`
}

// ClientCounts counts the clients connected to a site.
type ClientCounts struct {
	Wired    int32 `json:"wired"`
	Wireless int32 `json:"wireless"`
}

// RemoteAccessServer is one way into a site from away.
type RemoteAccessServer struct {
	// type is wireguard, openvpn or l2tp for a remote-user VPN server (its
	// vpn_type without "-server"), or teleport.
	Type string `json:"type"`
	// name of the server's network in UniFi; "Teleport" for Teleport.
	Name string `json:"name"`
	// subnet the server gives its clients addresses in, e.g. 192.168.5.1/24.
	// +optional
	Subnet string `json:"subnet,omitempty"`
	// port the server listens on, when it has one of its own.
	// +optional
	Port int32 `json:"port,omitempty"`
	// clients connected through it now.
	// +optional
	Clients []RemoteAccessClient `json:"clients,omitempty"`
}

// RemoteAccessClient is a client connected through a RemoteAccessServer.
type RemoteAccessClient struct {
	// name UniFi shows for the client.
	// +optional
	Name string `json:"name,omitempty"`
	// ip is the client's address in the server's subnet.
	// +optional
	IP string `json:"ip,omitempty"`
	// uptime is how long it has been connected, in seconds.
	// +optional
	Uptime int64 `json:"uptime,omitempty"`
	// rxBytes and txBytes it has received and sent, as UniFi counts them.
	// +optional
	RxBytes int64 `json:"rxBytes,omitempty"`
	// +optional
	TxBytes int64 `json:"txBytes,omitempty"`
}

// SiteState is the live state of a site, refreshed every observeInterval.
type SiteState struct {
	// wan is unset when no gateway reports one.
	// +optional
	WAN *WANState `json:"wan,omitempty"`
	// clients connected now.
	Clients ClientCounts `json:"clients"`
	// remoteAccess lists the ways into the site from away that are turned on:
	// remote-user VPN servers (WireGuard, OpenVPN, L2TP) and UniFi Teleport,
	// each with the clients connected through it now. Unset when the
	// controller doesn't say (its client list, v2 clients/active, couldn't be
	// read).
	// +optional
	RemoteAccess []RemoteAccessServer `json:"remoteAccess,omitempty"`
	// observedAt is when this was read.
	ObservedAt metav1.Time `json:"observedAt"`
}

// UnifiControllerStatus is the observed state of a UnifiController.
type UnifiControllerStatus struct {
	// version of the UniFi Network application.
	// +optional
	Version string `json:"version,omitempty"`

	// site is the live state of the site, refreshed every observeInterval.
	// +optional
	Site *SiteState `json:"site,omitempty"`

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
