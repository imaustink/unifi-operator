package controller

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wireguardpeers,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wireguardpeers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=wireguardpeers/finalizers,verbs=update

// WireGuardPeerKind maps WireGuardPeer to the peers of a WireGuard server
// network, in the v2 API. It holds a Kubernetes client because the store
// needs the server's id, which comes from a UnifiObject.
type WireGuardPeerKind struct{ kube client.Client }

// NewWireGuardPeerReconciler returns the WireGuardPeer reconciler.
func NewWireGuardPeerReconciler(c client.Client) *ManagedReconciler[*unifiv1alpha1.WireGuardPeer] {
	return &ManagedReconciler[*unifiv1alpha1.WireGuardPeer]{Client: c, Kind: WireGuardPeerKind{kube: c}}
}

func (WireGuardPeerKind) Name() string                      { return "wireguardpeer" }
func (WireGuardPeerKind) Collection() string                { return "wireguard" }
func (WireGuardPeerKind) New() *unifiv1alpha1.WireGuardPeer { return &unifiv1alpha1.WireGuardPeer{} }
func (WireGuardPeerKind) NewList() client.ObjectList        { return &unifiv1alpha1.WireGuardPeerList{} }

func (WireGuardPeerKind) Watches() map[string]client.Object {
	return map[string]client.Object{"Secret": &corev1.Secret{}, "UnifiObject": &unifiv1alpha1.UnifiObject{}}
}

func (WireGuardPeerKind) Dependencies(p *unifiv1alpha1.WireGuardPeer) []Dependency {
	var deps []Dependency
	if p.Spec.PresharedKeySecretRef != nil {
		deps = append(deps, Dependency{Kind: "Secret", Name: p.Spec.PresharedKeySecretRef.Name})
	}
	if p.Spec.ServerRef != nil {
		deps = append(deps, Dependency{Kind: "UnifiObject", Name: p.Spec.ServerRef.Name})
	}
	return deps
}

// Store: the peers of the resource's server. A server that can't be found
// reads as not found, so a peer whose server is gone can still be deleted.
//
// While the peer is being deleted, the server is the one recorded in
// status.serverID at the last sync, not whatever serverRef or serverName
// resolve to now: the UnifiObject may have been deleted with deletionPolicy
// Orphan (the network stays on the controller), or serverRef changed.
func (k WireGuardPeerKind) Store(uc *unifi.Client, p *unifiv1alpha1.WireGuardPeer) unifi.Store {
	return uc.WireGuardPeers(func(ctx context.Context) (string, error) {
		if id := p.Status.ServerID; id != "" && !p.DeletionTimestamp.IsZero() {
			if _, err := uc.Get(ctx, "networkconf", id); err != nil {
				return "", err // ErrNotFound when the network is gone too
			}
			return id, nil
		}
		srv, err := k.server(ctx, uc, p)
		var se *SpecError
		if errors.As(err, &se) {
			return "", fmt.Errorf("%w: %v", unifi.ErrNotFound, err)
		}
		if err != nil {
			return "", err
		}
		p.Status.ServerID = srv.ID()
		return srv.ID(), nil
	})
}

// server returns the WireGuard server network the peer belongs to.
func (k WireGuardPeerKind) server(ctx context.Context, uc *unifi.Client, p *unifiv1alpha1.WireGuardPeer) (unifi.Object, error) {
	s := p.Spec
	var srv unifi.Object
	switch {
	case s.ServerRef != nil:
		var o unifiv1alpha1.UnifiObject
		if err := k.kube.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: s.ServerRef.Name}, &o); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, dependencyNotReady("UnifiObject %q not found", s.ServerRef.Name)
			}
			return nil, err
		}
		if o.Spec.Collection != "networkconf" {
			return nil, invalidSpec("serverRef: UnifiObject %q has collection %q, not networkconf", o.Name, o.Spec.Collection)
		}
		if o.Status.ID == "" {
			return nil, dependencyNotReady("UnifiObject %q has not been synced yet", o.Name)
		}
		var err error
		if srv, err = uc.Get(ctx, "networkconf", o.Status.ID); unifi.IsNotFound(err) {
			return nil, dependencyNotReady("UnifiObject %q: network %s not found on the controller", o.Name, o.Status.ID)
		} else if err != nil {
			return nil, err
		}
	case s.ServerName != "":
		nets, err := uc.FindByName(ctx, "networkconf", s.ServerName)
		if err != nil {
			return nil, err
		}
		switch len(nets) {
		case 0:
			return nil, dependencyNotReady("no UniFi network named %q for serverName", s.ServerName)
		case 1:
			srv = nets[0]
		default:
			return nil, invalidSpec("%d UniFi networks are named %q; serverName must be unique", len(nets), s.ServerName)
		}
	default:
		return nil, invalidSpec("set serverRef or serverName")
	}
	if t, _ := srv["vpn_type"].(string); t != "wireguard-server" {
		return nil, invalidSpec("network %q (id %s) is not a WireGuard server (vpn_type %q)", srv.Name(), srv.ID(), t)
	}
	return srv, nil
}

// Identity: peers are matched by name within their server.
func (WireGuardPeerKind) Identity(d *Desired) (string, string) {
	v, _ := d.Fields["name"].(string)
	return "name", v
}

func (k WireGuardPeerKind) Desired(ctx context.Context, kube client.Client, uc *unifi.Client, p *unifiv1alpha1.WireGuardPeer) (*Desired, error) {
	s := p.Spec
	srv, err := k.server(ctx, uc, p)
	if err != nil {
		return nil, err
	}
	p.Status.ServerID = srv.ID()
	ip := net.ParseIP(s.InterfaceIP)
	if ip == nil || ip.To4() == nil {
		return nil, invalidSpec("interfaceIP %q is not an IPv4 address", s.InterfaceIP)
	}
	if sub, _ := srv["ip_subnet"].(string); sub != "" {
		if gw, n, err := net.ParseCIDR(sub); err == nil {
			if !n.Contains(ip) {
				return nil, invalidSpec("interfaceIP %s is outside the server's subnet %s", ip, sub)
			}
			if gw.Equal(ip) {
				return nil, invalidSpec("interfaceIP %s is the server's own address", ip)
			}
		}
	}
	allowed := s.AllowedIPs
	if allowed == nil {
		allowed = []string{}
	}
	d := &Desired{
		Fields: unifi.Object{
			"name":         or(s.Name, p.Name),
			"interface_ip": s.InterfaceIP,
			"public_key":   s.PublicKey,
			"allowed_ips":  allowed,
		},
		Secrets: unifi.Object{},
	}
	if s.InterfaceIPv6 != "" {
		d.Fields["interface_ipv6"] = s.InterfaceIPv6
	}
	if ref := s.PresharedKeySecretRef; ref != nil {
		psk, err := readSecret(ctx, kube, p.Namespace, *ref)
		if err != nil {
			return nil, dependencyNotReady("%s", err)
		}
		if !isWireGuardKey(psk) {
			return nil, invalidSpec("pre-shared key in Secret %s/%s is not a WireGuard key (44 characters of base64)",
				ref.Name, ref.Key)
		}
		d.Secrets["preshared_key"] = psk
	}
	return d, nil
}

// isWireGuardKey reports whether k is a WireGuard key: 32 bytes, base64.
func isWireGuardKey(k string) bool {
	b, err := base64.StdEncoding.DecodeString(k)
	return err == nil && len(b) == 32
}
