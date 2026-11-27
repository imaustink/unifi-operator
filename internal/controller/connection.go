package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

const defaultSyncInterval = 10 * time.Minute

// Connection is a ready-to-use UniFi client plus the settings of its UnifiController.
type Connection struct {
	Client       *unifi.Client
	SyncInterval time.Duration
}

// controllerGoneError means the referenced UnifiController does not exist.
type controllerGoneError struct{ name string }

func (e *controllerGoneError) Error() string {
	return fmt.Sprintf("UnifiController %q not found", e.name)
}

// clients caches one UniFi client per UnifiController, so a session login is
// reused across reconciles instead of logging in every time (consoles
// rate-limit logins). An entry is replaced when its settings or credentials change.
var clients = struct {
	sync.Mutex
	m map[types.NamespacedName]cachedClient
}{m: map[types.NamespacedName]cachedClient{}}

type cachedClient struct {
	fingerprint string
	client      *unifi.Client
}

// Connect returns a UniFi client for the named UnifiController, built from its
// spec and the Secret it references.
func Connect(ctx context.Context, kube client.Client, namespace, name string) (*Connection, error) {
	key := types.NamespacedName{Namespace: namespace, Name: name}
	var uc unifiv1alpha1.UnifiController
	if err := kube.Get(ctx, key, &uc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &controllerGoneError{name: name}
		}
		return nil, err
	}
	cfg := unifi.Config{
		BaseURL:            uc.Spec.URL,
		Site:               uc.Spec.Site,
		APIStyle:           unifi.APIStyle(uc.Spec.APIStyle),
		InsecureSkipVerify: uc.Spec.InsecureSkipVerify,
	}
	switch {
	case uc.Spec.CredentialsSecretRef != nil:
		ref := uc.Spec.CredentialsSecretRef
		var err error
		if cfg.Username, err = readSecret(ctx, kube, namespace, unifiv1alpha1.SecretKeySelector{
			Name: ref.Name, Key: or(ref.UsernameKey, "username")}); err != nil {
			return nil, err
		}
		if cfg.Password, err = readSecret(ctx, kube, namespace, unifiv1alpha1.SecretKeySelector{
			Name: ref.Name, Key: or(ref.PasswordKey, "password")}); err != nil {
			return nil, err
		}
	case uc.Spec.APIKeySecretRef != nil:
		var err error
		if cfg.APIKey, err = readSecret(ctx, kube, namespace, *uc.Spec.APIKeySecretRef); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("UnifiController %q sets neither credentialsSecretRef nor apiKeySecretRef", name)
	}

	interval := defaultSyncInterval
	if uc.Spec.SyncInterval != nil && uc.Spec.SyncInterval.Duration > 0 {
		interval = uc.Spec.SyncInterval.Duration
	}

	sum := sha256.Sum256([]byte(strings.Join([]string{cfg.BaseURL, cfg.Site, string(cfg.APIStyle),
		fmt.Sprint(cfg.InsecureSkipVerify), cfg.APIKey, cfg.Username, cfg.Password}, "\x00")))
	fingerprint := hex.EncodeToString(sum[:])

	clients.Lock()
	defer clients.Unlock()
	if cached, ok := clients.m[key]; ok && cached.fingerprint == fingerprint {
		return &Connection{Client: cached.client, SyncInterval: interval}, nil
	}
	c, err := unifi.New(cfg)
	if err != nil {
		return nil, err
	}
	clients.m[key] = cachedClient{fingerprint: fingerprint, client: c}
	return &Connection{Client: c, SyncInterval: interval}, nil
}

func readSecret(ctx context.Context, kube client.Client, namespace string, ref unifiv1alpha1.SecretKeySelector) (string, error) {
	var s corev1.Secret
	if err := kube.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &s); err != nil {
		return "", fmt.Errorf("reading Secret %q: %w", ref.Name, err)
	}
	v, ok := s.Data[ref.Key]
	if !ok {
		return "", fmt.Errorf("secret %q has no key %q", ref.Name, ref.Key)
	}
	return strings.TrimSpace(string(v)), nil
}
