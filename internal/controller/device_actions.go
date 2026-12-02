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
	"k8s.io/apimachinery/pkg/api/meta"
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
	// ActionFirmware is the status.actions entry of upgrades made for
	// spec.firmware (not an annotation).
	ActionFirmware = "firmware"
	// ActionPowerCyclePort, followed by a port index, power-cycles PoE on that port.
	ActionPowerCyclePort = "power-cycle-port."

	poeModeOff = "off"

	// upgradeGrace is how long after sending a firmware upgrade a device
	// that still runs the old version (and isn't upgrading yet) is taken to
	// be about to start, rather than to have failed.
	upgradeGrace = 15 * time.Minute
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

func (a *actedTokens) forget(dev *unifiv1alpha1.Device, name string) {
	if a != nil {
		a.m.Delete(a.key(dev, name))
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

// Act carries out restart, upgrade and power-cycle-port.<idx> requests, and
// the upgrade spec.firmware asks for (see firmware).
func (k DeviceKind) Act(ctx context.Context, kube client.Client, rec events.EventRecorder, uc *unifi.Client,
	dev *unifiv1alpha1.Device) error {
	pending := k.pendingActions(dev)
	if len(pending) == 0 && dev.Spec.Firmware == nil {
		if meta.RemoveStatusCondition(&dev.Status.Conditions, unifiv1alpha1.ConditionFirmware) {
			// spec.firmware was removed: forget the firmware record too, so
			// setting it again tries again.
			removeAction(&dev.Status.Actions, ActionFirmware)
			k.acted.forget(dev, ActionFirmware)
		}
		return nil
	}
	devices, err := uc.DeviceStats(ctx)
	if err != nil {
		return fmt.Errorf("reading devices: %w", err)
	}
	var live unifi.Object
	for _, d := range devices {
		if mac(d, "mac") == strings.ToLower(dev.Spec.MAC) {
			live = d
		}
	}
	upgradeSent := false
	for _, req := range pending {
		result, eventType, reason := unifiv1alpha1.ActionSucceeded, corev1.EventTypeNormal, "ActionSucceeded"
		msg, err := runAction(ctx, uc, dev.Spec.MAC, live, req.name)
		if err != nil {
			result, eventType, reason, msg = unifiv1alpha1.ActionFailed, corev1.EventTypeWarning, "ActionFailed", err.Error()
		}
		k.acted.mark(dev, req.name, req.token)
		upgradeSent = upgradeSent || (req.name == ActionUpgrade && err == nil)
		if rec != nil {
			rec.Eventf(dev, nil, eventType, reason, req.name, "%s: %s", req.name, msg)
		}
		if err := k.record(ctx, kube, dev, unifiv1alpha1.DeviceAction{Name: req.name, Request: req.token, Result: result,
			Message: msg}); err != nil {
			return err
		}
	}
	if dev.Spec.Firmware == nil {
		return nil
	}
	return k.firmware(ctx, kube, rec, uc, dev, live, upgradeSent)
}

// record writes a to dev's status.actions at once, with a merge patch, so
// it's saved whatever else happens in this reconcile.
func (k DeviceKind) record(ctx context.Context, kube client.Client, dev *unifiv1alpha1.Device,
	a unifiv1alpha1.DeviceAction) error {
	orig := dev.DeepCopy()
	a.Time = metav1.NewTime(time.Now().Truncate(time.Second))
	setAction(&dev.Status.Actions, a)
	if err := kube.Status().Patch(ctx, dev, client.MergeFrom(orig)); err != nil {
		return fmt.Errorf("recording %s: %w", a.Name, err)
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

// removeAction drops the entry named name.
func removeAction(actions *[]unifiv1alpha1.DeviceAction, name string) {
	for i := range *actions {
		if (*actions)[i].Name == name {
			*actions = append((*actions)[:i], (*actions)[i+1:]...)
			return
		}
	}
}

func findAction(actions []unifiv1alpha1.DeviceAction, name string) *unifiv1alpha1.DeviceAction {
	for i := range actions {
		if actions[i].Name == name {
			return &actions[i]
		}
	}
	return nil
}

// firmware works towards spec.firmware and sets the Firmware condition.
//
// The device is upgraded only to a version the controller offers (never
// downgraded), once per version: the attempt is recorded in status.actions
// as firmware, with the version as its request, and not repeated while that
// record stands, whatever the outcome. In Observe mode nothing is sent and
// the condition says what Manage mode would do. upgradeSent means an
// upgrade annotation was acted on in this reconcile (live predates it).
func (k DeviceKind) firmware(ctx context.Context, kube client.Client, rec events.EventRecorder, uc *unifi.Client,
	dev *unifiv1alpha1.Device, live unifi.Object, upgradeSent bool) error {
	want := dev.Spec.Firmware.Version
	cond := metav1.Condition{Type: unifiv1alpha1.ConditionFirmware, Status: metav1.ConditionFalse,
		ObservedGeneration: dev.Generation}
	set := func(reason, format string, args ...any) error {
		cond.Reason, cond.Message = reason, fmt.Sprintf(format, args...)
		if reason == unifiv1alpha1.ReasonUpToDate {
			cond.Status = metav1.ConditionTrue
		}
		meta.SetStatusCondition(&dev.Status.Conditions, cond)
		return nil
	}
	if live == nil {
		return set(unifiv1alpha1.ReasonDeviceNotFound, "device %s is not on the controller", dev.Spec.MAC)
	}
	running, offered, upgradable := str(live, "version"), str(live, "upgrade_to_firmware"), live["upgradable"] == true
	if !upgradable {
		offered = ""
	}
	latest := want == unifiv1alpha1.FirmwareLatest
	switch {
	case running == want:
		return set(unifiv1alpha1.ReasonUpToDate, "running %s", running)
	case latest && !upgradable:
		return set(unifiv1alpha1.ReasonUpToDate, "running %s; the controller offers no upgrade", running)
	}
	target := want
	if latest {
		target = offered
	}
	if deviceState(live["state"]) == unifiv1alpha1.DeviceStateUpgrading || upgradeSent {
		return set(unifiv1alpha1.ReasonUpgrading, "upgrading from %s", running)
	}
	if a := findAction(dev.Status.Actions, ActionFirmware); (a != nil && a.Request == target) ||
		k.acted.seen(dev, ActionFirmware, target) {
		if a != nil && a.Result == unifiv1alpha1.ActionFailed {
			return set(unifiv1alpha1.ReasonUpgradeFailed,
				"upgrade to %s failed: %s; change spec.firmware (or remove it and set it again) to try again", target, a.Message)
		}
		when := ""
		if a != nil {
			when = " at " + a.Time.UTC().Format(time.RFC3339)
			if time.Since(a.Time.Time) < upgradeGrace {
				return set(unifiv1alpha1.ReasonUpgrading, "upgrade from %s to %s requested%s", running, target, when)
			}
		}
		return set(unifiv1alpha1.ReasonUpgradeFailed,
			"upgrade to %s was sent%s but the device runs %s; change spec.firmware (or remove it and set it again) to try again",
			target, when, running)
	}
	if offered == "" || (!latest && offered != want) {
		what := "no upgrade"
		if offered != "" {
			what = offered
		}
		return set(unifiv1alpha1.ReasonNotOffered,
			"running %s; %s is not offered (the controller offers %s); the operator never downgrades", running, want, what)
	}
	if dev.Spec.Mode == unifiv1alpha1.ModeObserve {
		return set(unifiv1alpha1.ReasonUpgradePending, "running %s; Manage mode would upgrade to %s", running, target)
	}

	result, eventType, reason := unifiv1alpha1.ActionSucceeded, corev1.EventTypeNormal, "FirmwareUpgrade"
	msg := fmt.Sprintf("upgrade from %s to %s requested", running, target)
	if err := uc.DevMgr(ctx, "upgrade", unifi.Object{"mac": dev.Spec.MAC}); err != nil {
		result, eventType, reason, msg = unifiv1alpha1.ActionFailed, corev1.EventTypeWarning, "FirmwareUpgradeFailed", err.Error()
	}
	k.acted.mark(dev, ActionFirmware, target)
	if rec != nil {
		rec.Eventf(dev, nil, eventType, reason, ActionFirmware, "firmware: %s", msg)
	}
	if err := k.record(ctx, kube, dev, unifiv1alpha1.DeviceAction{Name: ActionFirmware, Request: target,
		Result: result, Message: msg}); err != nil {
		return err
	}
	if result == unifiv1alpha1.ActionFailed {
		return set(unifiv1alpha1.ReasonUpgradeFailed,
			"upgrade to %s failed: %s; change spec.firmware (or remove it and set it again) to try again", target, msg)
	}
	return set(unifiv1alpha1.ReasonUpgrading, "upgrade from %s to %s requested", running, target)
}
