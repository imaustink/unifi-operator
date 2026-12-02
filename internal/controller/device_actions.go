package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// Device actions are requested by annotating a Device with
// unifi.imaustink.github.io/<action>: <token>. The operator acts once per
// token, records the outcome in status.actions and never removes the
// annotation: set a new token (e.g. the current time) to ask again.
const (
	ActionAnnotationPrefix = "unifi.imaustink.github.io/"
	// ActionRestart restarts the device.
	ActionRestart = "restart"
	// ActionUpgrade installs the firmware upgrade UniFi offers.
	ActionUpgrade = "upgrade"
	// ActionPowerCyclePort, followed by a port index, power-cycles PoE on that port.
	ActionPowerCyclePort = "power-cycle-port."

	poeModeOff = "off"
)

// actedTokens remembers, per Device UID and action, the last token acted on.
// status.actions is the record; this only guards against acting twice when
// the next reconcile reads a cached Device that doesn't show it yet.
type actedTokens struct{ m sync.Map }

func (a *actedTokens) key(dev *unifiv1alpha1.Device, name string) string {
	return string(dev.UID) + "/" + name
}

func (a *actedTokens) seen(dev *unifiv1alpha1.Device, name, token string) bool {
	if a == nil {
		return false
	}
	v, ok := a.m.Load(a.key(dev, name))
	return ok && v == token
}

func (a *actedTokens) mark(dev *unifiv1alpha1.Device, name, token string) {
	if a != nil {
		a.m.Store(a.key(dev, name), token)
	}
}

type actionRequest struct{ name, token string }

// pendingActions returns the action annotations whose token hasn't been acted on, by name.
func (k DeviceKind) pendingActions(dev *unifiv1alpha1.Device) []actionRequest {
	done := map[string]string{}
	for _, a := range dev.Status.Actions {
		done[a.Name] = a.Request
	}
	var out []actionRequest
	for key, token := range dev.Annotations {
		name, ok := strings.CutPrefix(key, ActionAnnotationPrefix)
		if !ok || token == "" || done[name] == token || k.acted.seen(dev, name, token) {
			continue
		}
		if name == ActionRestart || name == ActionUpgrade || strings.HasPrefix(name, ActionPowerCyclePort) {
			out = append(out, actionRequest{name, token})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// Act carries out restart, upgrade and power-cycle-port.<idx> requests.
func (k DeviceKind) Act(ctx context.Context, kube client.Client, rec events.EventRecorder, uc *unifi.Client,
	dev *unifiv1alpha1.Device) error {
	pending := k.pendingActions(dev)
	if len(pending) == 0 {
		return nil
	}
	devices, err := uc.DeviceStats(ctx)
	if err != nil {
		return fmt.Errorf("reading devices for %s: %w", pending[0].name, err)
	}
	var live unifi.Object
	for _, d := range devices {
		if mac(d, "mac") == strings.ToLower(dev.Spec.MAC) {
			live = d
		}
	}
	for _, req := range pending {
		result, eventType, reason := unifiv1alpha1.ActionSucceeded, corev1.EventTypeNormal, "ActionSucceeded"
		msg, err := runAction(ctx, uc, dev.Spec.MAC, live, req.name)
		if err != nil {
			result, eventType, reason, msg = unifiv1alpha1.ActionFailed, corev1.EventTypeWarning, "ActionFailed", err.Error()
		}
		k.acted.mark(dev, req.name, req.token)
		if rec != nil {
			rec.Eventf(dev, nil, eventType, reason, req.name, "%s: %s", req.name, msg)
		}
		orig := dev.DeepCopy()
		setAction(&dev.Status.Actions, unifiv1alpha1.DeviceAction{Name: req.name, Request: req.token, Result: result,
			Message: msg, Time: metav1.NewTime(time.Now().Truncate(time.Second))})
		// A merge patch: written now, whatever else changes in this reconcile.
		if err := kube.Status().Patch(ctx, dev, client.MergeFrom(orig)); err != nil {
			return fmt.Errorf("recording %s: %w", req.name, err)
		}
	}
	return nil
}

// runAction sends one action to the controller and describes what it did.
func runAction(ctx context.Context, uc *unifi.Client, devMAC string, live unifi.Object, name string) (string, error) {
	if live == nil {
		return "", fmt.Errorf("device %s is not on the controller", devMAC)
	}
	switch name {
	case ActionRestart:
		if err := uc.DevMgr(ctx, "restart", unifi.Object{"mac": devMAC}); err != nil {
			return "", err
		}
		return "restart requested", nil
	case ActionUpgrade:
		if live["upgradable"] != true {
			return "", fmt.Errorf("no firmware upgrade is available (running %s)", str(live, "version"))
		}
		if err := uc.DevMgr(ctx, "upgrade", unifi.Object{"mac": devMAC}); err != nil {
			return "", err
		}
		return fmt.Sprintf("upgrade from %s to %s requested", str(live, "version"), str(live, "upgrade_to_firmware")), nil
	default:
		idx, err := strconv.Atoi(strings.TrimPrefix(name, ActionPowerCyclePort))
		if err != nil || idx < 1 {
			return "", fmt.Errorf("%q is not a port index", strings.TrimPrefix(name, ActionPowerCyclePort))
		}
		port := portByIdx(live, idx)
		switch {
		case port == nil:
			return "", fmt.Errorf("device has no port %d", idx)
		case !poeCapable(port):
			return "", fmt.Errorf("port %d is not PoE-capable", idx)
		case str(port, "poe_mode") == poeModeOff:
			return "", fmt.Errorf("PoE is off on port %d", idx)
		}
		if err := uc.DevMgr(ctx, "power-cycle", unifi.Object{"mac": devMAC, "port_idx": idx}); err != nil {
			return "", err
		}
		return fmt.Sprintf("port %d power-cycled", idx), nil
	}
}

func portByIdx(dev unifi.Object, idx int) map[string]any {
	table, _ := dev["port_table"].([]any)
	for _, raw := range table {
		if p, ok := raw.(map[string]any); ok && integer(p["port_idx"]) == int64(idx) {
			return p
		}
	}
	return nil
}

// setAction replaces the entry named a.Name, or adds it.
func setAction(actions *[]unifiv1alpha1.DeviceAction, a unifiv1alpha1.DeviceAction) {
	for i := range *actions {
		if (*actions)[i].Name == a.Name {
			(*actions)[i] = a
			return
		}
	}
	*actions = append(*actions, a)
	sort.Slice(*actions, func(i, j int) bool { return (*actions)[i].Name < (*actions)[j].Name })
}
