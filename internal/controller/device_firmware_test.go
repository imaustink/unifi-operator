package controller

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

// offered is the upgrade the demo switch is offered.
const offered = "7.1.26"

func withFirmware(d *unifiv1alpha1.Device, version string) *unifiv1alpha1.Device {
	d.Spec.Firmware = &unifiv1alpha1.DeviceFirmware{Version: version}
	return d
}

func firmwareCond(t *testing.T, e *env, name string) *metav1.Condition {
	t.Helper()
	var dev unifiv1alpha1.Device
	e.get(&dev, name)
	return meta.FindStatusCondition(dev.Status.Conditions, unifiv1alpha1.ConditionFirmware)
}

func wantFirmware(t *testing.T, e *env, name string, status metav1.ConditionStatus, reason, msg string) {
	t.Helper()
	c := firmwareCond(t, e, name)
	if c == nil || c.Status != status || c.Reason != reason || !strings.Contains(c.Message, msg) {
		t.Fatalf("%s Firmware condition = %+v, want %s/%s containing %q", name, c, status, reason, msg)
	}
}

func upgrades(e *env) int {
	n := 0
	for _, c := range e.api.DevMgrCommands() {
		if c["cmd"] == "upgrade" {
			n++
		}
	}
	return n
}

func setFirmware(t *testing.T, e *env, name string, fw *unifiv1alpha1.DeviceFirmware, mode unifiv1alpha1.ManagementMode) {
	t.Helper()
	var dev unifiv1alpha1.Device
	e.get(&dev, name)
	dev.Spec.Firmware = fw
	if mode != "" {
		dev.Spec.Mode = mode
	}
	if err := e.kube.Update(e.ctx, &dev); err != nil {
		t.Fatal(err)
	}
}

func liveDevice(e *env, mac string) string {
	for _, d := range e.api.Objects("device") {
		if d["mac"] == mac {
			id, _ := d["_id"].(string)
			return id
		}
	}
	return ""
}

// spec.firmware.version upgrades once to the version the controller offers,
// then reports UpToDate.
func TestFirmwareUpgrade(t *testing.T) {
	e := newEnv(t, withFirmware(device("switch", fake.DemoSwitchMAC, nil), offered))
	e.api.SeedDemo()
	e.api.SlowUpgrades = true
	rec := events.NewFakeRecorder(10)
	r := NewDeviceReconciler(e.kube)
	r.Recorder = rec

	e.reconcile(r, "switch")
	if upgrades(e) != 1 {
		t.Fatalf("devmgr = %v", e.api.DevMgrCommands())
	}
	a := actions(t, e, "switch")[ActionFirmware]
	if a.Request != offered || a.Result != unifiv1alpha1.ActionSucceeded || a.Message != "upgrade from 7.0.50 to 7.1.26 requested" {
		t.Fatalf("firmware action = %+v", a)
	}
	if ev := <-rec.Events; !strings.HasPrefix(ev, "Normal FirmwareUpgrade firmware: upgrade from 7.0.50 to 7.1.26") {
		t.Fatalf("event = %q", ev)
	}
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgrading, "to 7.1.26 requested")

	// While the device is upgrading, nothing is sent again.
	e.reconcile(r, "switch")
	if upgrades(e) != 1 {
		t.Fatal("upgrade sent again while upgrading")
	}
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgrading, "upgrading from 7.0.50")

	e.api.FinishUpgrades()
	e.reconcile(r, "switch")
	wantFirmware(t, e, "switch", metav1.ConditionTrue, unifiv1alpha1.ReasonUpToDate, "running 7.1.26")
	if upgrades(e) != 1 || len(rec.Events) != 0 {
		t.Fatal("nothing must happen once up to date")
	}
	var dev unifiv1alpha1.Device
	e.get(&dev, "switch")
	if c := ready(t, &dev.Status.ManagedStatus); c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %+v", c)
	}
}

// A device that comes back on the old version is not upgraded again until
// the spec changes (here: removed and set again).
func TestFirmwareNoLoop(t *testing.T) {
	e := newEnv(t, withFirmware(device("switch", fake.DemoSwitchMAC, nil), offered))
	e.api.SeedDemo()
	e.api.SlowUpgrades = true
	r := NewDeviceReconciler(e.kube)
	e.reconcile(r, "switch")
	// The upgrade "fails": the device is back, on the old version, still offered the new one.
	e.api.Mutate("device", liveDevice(e, fake.DemoSwitchMAC), func(d map[string]any) { d["state"] = float64(1) })

	e.reconcile(r, "switch")
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgrading, "requested at")

	// Past the grace period, it's reported as failed, still without resending.
	var dev unifiv1alpha1.Device
	e.get(&dev, "switch")
	dev.Status.Actions[0].Time = metav1.NewTime(time.Now().Add(-time.Hour))
	if err := e.kube.Status().Update(e.ctx, &dev); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "switch")
	e.reconcile(r, "switch")
	if upgrades(e) != 1 {
		t.Fatal("upgrade retried without a spec change")
	}
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgradeFailed, "runs 7.0.50")

	// Removing spec.firmware drops the condition and the record...
	setFirmware(t, e, "switch", nil, "")
	e.reconcile(r, "switch")
	if c := firmwareCond(t, e, "switch"); c != nil {
		t.Fatalf("condition left behind: %+v", c)
	}
	if _, ok := actions(t, e, "switch")[ActionFirmware]; ok {
		t.Fatal("firmware record left behind")
	}
	// ... so setting it again is a new attempt.
	setFirmware(t, e, "switch", &unifiv1alpha1.DeviceFirmware{Version: offered}, "")
	e.reconcile(r, "switch")
	if upgrades(e) != 2 {
		t.Fatal("setting spec.firmware again must try again")
	}
}

// A version the controller doesn't offer is never installed (no downgrades).
func TestFirmwareNotOffered(t *testing.T) {
	e := newEnv(t,
		withFirmware(device("newer", fake.DemoSwitchMAC, nil), "7.2.0"),
		withFirmware(device("ap", fake.DemoAPMAC, nil), "6.0.1"),
		withFirmware(device("gateway", fake.DemoGatewayMAC, nil), unifiv1alpha1.FirmwareLatest),
		withFirmware(device("ghost", "aa:bb:cc:00:00:09", nil), "1.0.0"))
	e.api.SeedDemo()
	r := NewDeviceReconciler(e.kube)
	for _, n := range []string{"newer", "ap", "gateway", "ghost"} {
		e.reconcile(r, n)
	}
	if upgrades(e) != 0 {
		t.Fatalf("devmgr = %v", e.api.DevMgrCommands())
	}
	wantFirmware(t, e, "newer", metav1.ConditionFalse, unifiv1alpha1.ReasonNotOffered,
		"running 7.0.50; 7.2.0 is not offered (the controller offers 7.1.26)")
	wantFirmware(t, e, "ap", metav1.ConditionFalse, unifiv1alpha1.ReasonNotOffered, "offers no upgrade")
	wantFirmware(t, e, "gateway", metav1.ConditionTrue, unifiv1alpha1.ReasonUpToDate, "offers no upgrade")
	wantFirmware(t, e, "ghost", metav1.ConditionFalse, unifiv1alpha1.ReasonDeviceNotFound, "not on the controller")
}

// latest installs whatever is offered; Observe mode only reports it.
func TestFirmwareLatestAndObserve(t *testing.T) {
	sw := withFirmware(device("switch", fake.DemoSwitchMAC, nil), unifiv1alpha1.FirmwareLatest)
	sw.Spec.Mode = unifiv1alpha1.ModeObserve
	e := newEnv(t, sw)
	e.api.SeedDemo()
	r := NewDeviceReconciler(e.kube)

	e.reconcile(r, "switch")
	if upgrades(e) != 0 {
		t.Fatal("Observe mode must not upgrade")
	}
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgradePending,
		"Manage mode would upgrade to 7.1.26")

	setFirmware(t, e, "switch", &unifiv1alpha1.DeviceFirmware{Version: unifiv1alpha1.FirmwareLatest}, unifiv1alpha1.ModeManage)
	e.reconcile(r, "switch")
	if upgrades(e) != 1 || actions(t, e, "switch")[ActionFirmware].Request != offered {
		t.Fatalf("latest: devmgr = %v, actions = %v", e.api.DevMgrCommands(), actions(t, e, "switch"))
	}
	e.reconcile(r, "switch")
	wantFirmware(t, e, "switch", metav1.ConditionTrue, unifiv1alpha1.ReasonUpToDate, "running 7.1.26")
}

// An upgrade annotation acted on in the same reconcile isn't doubled by spec.firmware.
func TestFirmwareWithUpgradeAnnotation(t *testing.T) {
	e := newEnv(t, withFirmware(device("switch", fake.DemoSwitchMAC,
		map[string]string{ActionAnnotationPrefix + ActionUpgrade: "t1"}), offered))
	e.api.SeedDemo()
	e.api.SlowUpgrades = true
	r := NewDeviceReconciler(e.kube)
	e.reconcile(r, "switch")
	if upgrades(e) != 1 {
		t.Fatalf("devmgr = %v", e.api.DevMgrCommands())
	}
	wantFirmware(t, e, "switch", metav1.ConditionFalse, unifiv1alpha1.ReasonUpgrading, "upgrading from 7.0.50")
}
