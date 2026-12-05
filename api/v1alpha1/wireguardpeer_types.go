/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WireGuardPeerSpec defines a peer ("client" in the UI) of a WireGuard VPN
// server (Settings > VPN > VPN Server > WireGuard). Peers live in the v2 API
// under their server (/v2/api/site/<site>/wireguard/<networkId>/users).
//
// The server itself is a network (purpose remote-user-vpn, vpn_type
// wireguard-server): declare it with a UnifiObject of collection networkconf
// and point serverRef at it, or name an existing one with serverName.
// +kubebuilder:validation:XValidation:rule="has(self.serverRef) != has(self.serverName)",message="set exactly one of serverRef and serverName"
type WireGuardPeerSpec struct {
	ManagedSpec `json:",inline"`

	// serverRef names a UnifiObject (collection networkconf, in the same
	// namespace) that declares the WireGuard server network. The peer waits
	// until that object is synced.
	// +optional
	ServerRef *LocalObjectReference `json:"serverRef,omitempty"`

	// serverName is the UniFi name of an existing WireGuard server network,
	// for a server not declared in Kubernetes.
	// +kubebuilder:validation:MinLength=1
	// +optional
	ServerName string `json:"serverName,omitempty"`

	// name of the peer in UniFi. Defaults to metadata.name. Used to adopt an
	// existing peer of the same server.
	// +optional
	Name string `json:"name,omitempty"`

	// interfaceIP is the peer's tunnel address (no prefix length), inside the
	// server's subnet, e.g. "192.168.3.2".
	// +kubebuilder:validation:Format=ipv4
	// +required
	InterfaceIP string `json:"interfaceIP"`

	// interfaceIPv6 is the peer's IPv6 tunnel address, when the server has an
	// IPv6 subnet. Unset leaves it as UniFi has it.
	// +kubebuilder:validation:Format=ipv6
	// +optional
	InterfaceIPv6 string `json:"interfaceIPv6,omitempty"`

	// publicKey is the peer's WireGuard public key (44 characters of base64,
	// as printed by "wg pubkey"). The peer keeps its private key.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$`
	// +required
	PublicKey string `json:"publicKey"`

	// allowedIPs are extra networks (CIDRs) routed to this peer, for a peer
	// that is itself a router. Leave empty for a single device.
	// +kubebuilder:validation:items:Format=cidr
	// +listType=set
	// +optional
	AllowedIPs []string `json:"allowedIPs,omitempty"`

	// presharedKeySecretRef selects the Secret key holding the peer's
	// pre-shared key (44 characters of base64, as made by "wg genpsk"). Unset
	// leaves the pre-shared key as UniFi has it (none, or one set in the UI).
	// +optional
	PresharedKeySecretRef *SecretKeySelector `json:"presharedKeySecretRef,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=uwg
// +kubebuilder:printcolumn:name="Server",type=string,JSONPath=`.spec.serverRef.name`
// +kubebuilder:printcolumn:name="Address",type=string,JSONPath=`.spec.interfaceIP`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WireGuardPeer is a peer of a UniFi WireGuard VPN server.
type WireGuardPeer struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec WireGuardPeerSpec `json:"spec"`

	// +optional
	Status WireGuardPeerStatus `json:"status,omitzero"`
}

// WireGuardPeerStatus is the usual status plus the server the peer lives on.
type WireGuardPeerStatus struct {
	ManagedStatus `json:",inline"`

	// serverID is the UniFi id of the WireGuard server network the peer was
	// last synced to. Deleting the peer uses it, so the peer is removed even
	// when the server's UnifiObject is gone (deleted with deletionPolicy
	// Orphan) or serverRef has changed.
	// +optional
	ServerID string `json:"serverID,omitempty"`
}

func (p *WireGuardPeer) GetManagedSpec() *ManagedSpec     { return &p.Spec.ManagedSpec }
func (p *WireGuardPeer) GetManagedStatus() *ManagedStatus { return &p.Status.ManagedStatus }

// +kubebuilder:object:root=true

// WireGuardPeerList contains a list of WireGuardPeer
type WireGuardPeerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []WireGuardPeer `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WireGuardPeer{}, &WireGuardPeerList{})
}
