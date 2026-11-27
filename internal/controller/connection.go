package controller

import (
	"context"
	"fmt"
	"strings"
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

// Connect builds a UniFi client from the named UnifiController and its API key Secret.
func Connect(ctx context.Context, kube client.Client, namespace, name string) (*Connection, error) {
	var uc unifiv1alpha1.UnifiController
	if err := kube.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &uc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &controllerGoneError{name: name}
		}
		return nil, err
	}
	apiKey, err := readSecret(ctx, kube, namespace, uc.Spec.APIKeySecretRef)
	if err != nil {
		return nil, err
	}
	c, err := unifi.New(unifi.Config{
		BaseURL:            uc.Spec.URL,
		Site:               uc.Spec.Site,
		APIKey:             apiKey,
		APIStyle:           unifi.APIStyle(uc.Spec.APIStyle),
		InsecureSkipVerify: uc.Spec.InsecureSkipVerify,
	})
	if err != nil {
		return nil, err
	}
	interval := defaultSyncInterval
	if uc.Spec.SyncInterval != nil && uc.Spec.SyncInterval.Duration > 0 {
		interval = uc.Spec.SyncInterval.Duration
	}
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
