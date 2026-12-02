package controller

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/event"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func device(name, mac string, annotations map[string]string) *unifiv1alpha1.Device {
	return &unifiv1alpha1.Device{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name), Annotations: annotations},
		Spec:       unifiv1alpha1.DeviceSpec{ManagedSpec: home(), MAC: mac},
	}
}

// observed returns an env with the demo site and four Devices (one not on
// the controller), after one UnifiController reconcile.
func observed(t *testing.T) (*env, *UnifiControllerReconciler) {
	t.Helper()
	e := newEnv(t,
		device("gateway", fake.DemoGatewayMAC, nil),
		device("switch", fake.DemoSwitchMAC, nil),
		device("ap", fake.DemoAPMAC, nil),
		device("ghost", "aa:bb:cc:00:00:09", nil))
	e.api.SeedDemo()
	r := &UnifiControllerReconciler{Client: e.kube}
	if res := e.reconcile(r, "home"); res.RequeueAfter != time.Minute {
		t.Fatalf("expected requeue at the default observeInterval (1m), got %v", res.RequeueAfter)
	}
	return e, r
}

func observedDevice(e *env, name string) *unifiv1alpha1.DeviceObserved {
	var dev unifiv1alpha1.Device
	e.get(&dev, name)
	return dev.Status.Observed
}

// The UnifiController reads stat/device, stat/sta and stat/health once per
// observeInterval, whatever the number of Devices, and writes status.site.
func TestObserveSite(t *testing.T) {
	e, _ := observed(t)
	for _, s := range []string{"device", "sta", "health"} {
		if n := e.api.Count("GET", "stat/"+s); n != 1 {
			t.Fatalf("stat/%s read %d times for 4 Devices, want once", s, n)
		}
	}
	var uc unifiv1alpha1.UnifiController
	e.get(&uc, "home")
	site := uc.Status.Site
	if site == nil || site.WAN == nil || site.ObservedAt.IsZero() {
		t.Fatalf("status.site not set: %+v", uc.Status)
	}
	want := unifiv1alpha1.WANState{Up: true, IP: "203.0.113.7", ISP: "Example ISP", LatencyMs: 11,
		DownloadBps: 125000, UploadBps: 25000, Uptime: 86000, Availability: "99.98"}
	if *site.WAN != want || site.Clients != (unifiv1alpha1.ClientCounts{Wired: 2, Wireless: 1}) {
		t.Fatalf("site = %+v, wan = %+v", site, *site.WAN)
	}
	if !meta.IsStatusConditionTrue(uc.Status.Conditions, unifiv1alpha1.ConditionObserved) {
		t.Fatalf("Observed condition not true: %+v", uc.Status.Conditions)
	}
}

// Each Device gets its own state, ports with their wired clients, and wireless clients.
func TestObservedSwitch(t *testing.T) {
	e, _ := observed(t)
	o := observedDevice(e, "switch")
	if o == nil || o.State != "Connected" || o.Model != "US8P60" || o.Type != "usw" || o.Version != "7.0.50" ||
		!o.Upgradable || o.UpgradeTo != "7.1.26" || o.IP != "192.168.1.2" || o.Uptime != 3600 || len(o.Ports) != 8 {
		t.Fatalf("switch observed = %+v", o)
	}
	p1, p2, p8 := o.Ports[0], o.Ports[1], o.Ports[7]
	if p1.Idx != 1 || !p1.Up || p1.Speed != 1000 || p1.PoE == nil || p1.PoE.Mode != "auto" || p1.PoE.PowerW != "4.20" ||
		len(p1.Clients) != 1 || p1.Clients[0] != (unifiv1alpha1.PortClient{MAC: "00:11:22:33:44:01", IP: "192.168.1.50", Name: "nas"}) {
		t.Fatalf("port 1 = %+v", p1)
	}
	if p2.PoE == nil || p2.PoE.Mode != "off" || p8.Idx != 8 || p8.PoE != nil || len(p8.Clients) != 0 {
		t.Fatalf("port 2 = %+v, port 8 = %+v", p2, p8)
	}
}

func TestObservedGatewayAPAndMissing(t *testing.T) {
	e, _ := observed(t)
	if gw := observedDevice(e, "gateway"); gw == nil || gw.Ports[0].Idx != 1 || gw.Ports[0].Clients[0].Name != "Office printer" {
		t.Fatalf("gateway observed = %+v", gw)
	}
	want := unifiv1alpha1.WirelessClient{MAC: "00:11:22:33:44:03", IP: "192.168.1.60", Name: "phone", ESSID: "Home",
		Signal: -52, RxBytes: 123456, TxBytes: 654321}
	if ap := observedDevice(e, "ap"); ap == nil || len(ap.Clients) != 1 || ap.Clients[0] != want {
		t.Fatalf("ap observed = %+v", ap)
	}
	if ghost := observedDevice(e, "ghost"); ghost != nil {
		t.Fatalf("a device not on the controller has no observed state, got %+v", ghost)
	}
}

// Live state is refreshed every interval, survives the Device controller's
// own status writes, and is cleared when observation is turned off.
func TestObserveRefreshAndOff(t *testing.T) {
	e, r := observed(t)
	e.reconcile(NewDeviceReconciler(e.kube), "switch")
	var sw unifiv1alpha1.Device
	e.get(&sw, "switch")
	if sw.Status.Observed == nil || sw.Status.ID != "dev-switch" {
		t.Fatalf("observed lost on Device reconcile: %+v", sw.Status)
	}

	e.api.Mutate("device", "dev-switch", func(d map[string]any) { d["state"] = float64(4) })
	e.reconcile(r, "home")
	if o := observedDevice(e, "switch"); o.State != "Upgrading" {
		t.Fatalf("state = %q", o.State)
	}
	reads := e.api.Count("GET", "stat/device")

	var uc unifiv1alpha1.UnifiController
	e.get(&uc, "home")
	uc.Spec.ObserveInterval = &metav1.Duration{}
	if err := e.kube.Update(e.ctx, &uc); err != nil {
		t.Fatal(err)
	}
	if res := e.reconcile(r, "home"); res.RequeueAfter != healthInterval {
		t.Fatalf("expected requeue at the health interval, got %v", res.RequeueAfter)
	}
	e.get(&uc, "home")
	if o := observedDevice(e, "switch"); uc.Status.Site != nil || o != nil ||
		meta.FindStatusCondition(uc.Status.Conditions, unifiv1alpha1.ConditionObserved) != nil {
		t.Fatalf("observation off must clear state: site=%+v observed=%+v", uc.Status.Site, o)
	}
	if e.api.Count("GET", "stat/device") != reads {
		t.Fatal("observation off must not read devices")
	}
}

func TestDeviceStateNames(t *testing.T) {
	for v, want := range map[any]string{float64(0): "Disconnected", float64(1): "Connected", float64(2): "Adopting",
		float64(4): "Upgrading", float64(5): "Provisioning", float64(6): "Heartbeat missed", float64(7): "Adopting",
		float64(11): "Unknown", nil: "Unknown", "1": "Connected"} {
		if got := deviceState(v); got != want {
			t.Errorf("state %v = %q, want %q", v, got, want)
		}
	}
}

func actions(t *testing.T, e *env, name string) map[string]unifiv1alpha1.DeviceAction {
	t.Helper()
	var dev unifiv1alpha1.Device
	e.get(&dev, name)
	out := map[string]unifiv1alpha1.DeviceAction{}
	for _, a := range dev.Status.Actions {
		out[a.Name] = a
	}
	return out
}

func annotate(t *testing.T, e *env, name string, kv ...string) {
	t.Helper()
	var dev unifiv1alpha1.Device
	e.get(&dev, name)
	for i := 0; i < len(kv); i += 2 {
		dev.Annotations[kv[i]] = kv[i+1]
	}
	if err := e.kube.Update(e.ctx, &dev); err != nil {
		t.Fatal(err)
	}
}

// Actions are requested by annotation and carried out once per token.
func TestDeviceActions(t *testing.T) {
	const p = ActionAnnotationPrefix
	e := newEnv(t,
		device("switch", fake.DemoSwitchMAC, map[string]string{
			p + "restart": "t1", p + "upgrade": "t1", p + "power-cycle-port.1": "t1",
			p + "power-cycle-port.2": "t1", p + "power-cycle-port.8": "t1", p + "power-cycle-port.x": "t1",
			p + "something-else": "t1", "example.com/restart": "t1",
		}),
		device("ghost", "aa:bb:cc:00:00:09", map[string]string{p + "restart": "t1"}))
	e.api.SeedDemo()
	rec := events.NewFakeRecorder(20)
	r := NewDeviceReconciler(e.kube)
	r.Recorder = rec
	e.reconcile(r, "switch")

	got := actions(t, e, "switch")
	want := map[string]struct{ result, msg string }{
		"restart":            {"Succeeded", "restart requested"},
		"upgrade":            {"Succeeded", "upgrade from 7.0.50 to 7.1.26 requested"},
		"power-cycle-port.1": {"Succeeded", "port 1 power-cycled"},
		"power-cycle-port.2": {"Failed", "PoE is off on port 2"},
		"power-cycle-port.8": {"Failed", "port 8 is not PoE-capable"},
		"power-cycle-port.x": {"Failed", `"x" is not a port index`},
	}
	if len(got) != len(want) {
		t.Fatalf("actions = %+v", got)
	}
	for name, w := range want {
		a := got[name]
		if a.Request != "t1" || a.Result != w.result || a.Message != w.msg || a.Time.IsZero() {
			t.Errorf("%s = %+v, want %+v", name, a, w)
		}
	}
	cmds := e.api.DevMgrCommands()
	if len(cmds) != 3 || cmds[0]["cmd"] != "power-cycle" || cmds[0]["port_idx"] != float64(1) ||
		cmds[0]["mac"] != fake.DemoSwitchMAC || cmds[1]["cmd"] != "restart" || cmds[2]["cmd"] != "upgrade" {
		t.Fatalf("devmgr commands = %v", cmds)
	}
	if n := len(rec.Events); n != 6 {
		t.Fatalf("expected an Event per action, got %d", n)
	}
	if ev := <-rec.Events; !strings.HasPrefix(ev, "Normal ActionSucceeded power-cycle-port.1") {
		t.Fatalf("first event = %q", ev)
	}

	// Same tokens: nothing happens again.
	e.reconcile(r, "switch")
	if len(e.api.DevMgrCommands()) != 3 {
		t.Fatal("an action was repeated for the same token")
	}

	// A new token acts again; the annotation is never removed. Upgrading
	// again fails, as the switch is now up to date.
	annotate(t, e, "switch", p+"restart", "t2", p+"upgrade", "t2")
	e.reconcile(r, "switch")
	got = actions(t, e, "switch")
	if got["restart"].Request != "t2" || got["restart"].Result != "Succeeded" || got["upgrade"].Result != "Failed" ||
		!strings.Contains(got["upgrade"].Message, "no firmware upgrade is available") {
		t.Fatalf("second round = %+v", got)
	}
	if cmds := e.api.DevMgrCommands(); len(cmds) != 4 || cmds[3]["cmd"] != "restart" {
		t.Fatalf("devmgr commands = %v", cmds)
	}
	var sw unifiv1alpha1.Device
	e.get(&sw, "switch")
	if sw.Annotations[p+"restart"] != "t2" {
		t.Fatal("annotation must be left in place")
	}

	// Observe mode still takes requests.
	sw.Spec.Mode = unifiv1alpha1.ModeObserve
	sw.Annotations[p+"restart"] = "t3"
	if err := e.kube.Update(e.ctx, &sw); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "switch")
	if got := actions(t, e, "switch"); got["restart"].Request != "t3" || len(e.api.DevMgrCommands()) != 5 {
		t.Fatalf("observe mode restart = %+v", got["restart"])
	}

	// A record missing from a stale read is not acted on twice.
	e.get(&sw, "switch")
	sw.Status.Actions = nil
	if err := e.kube.Status().Update(e.ctx, &sw); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, "switch")
	if len(e.api.DevMgrCommands()) != 5 {
		t.Fatal("acted twice on the same token")
	}

	// A device not on the controller fails the request.
	e.reconcile(r, "ghost")
	if a := actions(t, e, "ghost")["restart"]; a.Result != "Failed" || !strings.Contains(a.Message, "not on the controller") {
		t.Fatalf("ghost restart = %+v", a)
	}
}

// Devices reconcile on annotation changes (requests); other kinds only on spec changes.
func TestActionPredicate(t *testing.T) {
	old := device("switch", fake.DemoSwitchMAC, nil)
	upd := old.DeepCopy()
	upd.Annotations = map[string]string{ActionAnnotationPrefix + "restart": "t1"}
	ev := event.UpdateEvent{ObjectOld: old, ObjectNew: upd}
	if !NewDeviceReconciler(nil).changed().Update(ev) {
		t.Fatal("an annotation change must reconcile a Device")
	}
	pf, pf2 := portForward("a"), portForward("a")
	pf2.Annotations = map[string]string{"x": "y"}
	if NewPortForwardReconciler(nil).changed().Update(event.UpdateEvent{ObjectOld: pf, ObjectNew: pf2}) {
		t.Fatal("an annotation change must not reconcile a PortForward")
	}
}
