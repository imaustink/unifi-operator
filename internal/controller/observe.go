package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

const defaultObserveInterval = time.Minute

// observeInterval is how often uc's live state is read; 0 means never.
func observeInterval(uc *unifiv1alpha1.UnifiController) time.Duration {
	if uc.Spec.ObserveInterval == nil {
		return defaultObserveInterval
	}
	return max(uc.Spec.ObserveInterval.Duration, 0)
}

// liveState is one read of a site's live state.
type liveState struct {
	devices, clients, health []unifi.Object
	// For status.site.remoteAccess: the networks (for the VPN servers), the
	// teleport setting and the v2 client list; remote is false when any of
	// them couldn't be read.
	networks, teleport, clientsV2 []unifi.Object
	remote                        bool
}

// readLive reads stat/device, stat/sta and stat/health once, and what
// status.site.remoteAccess needs. Those last are best-effort: a controller
// without them (v2 clients/active is Network 7.x and later) is still observed.
func readLive(ctx context.Context, uc *unifi.Client) (*liveState, error) {
	var l liveState
	var err error
	if l.devices, err = uc.DeviceStats(ctx); err != nil {
		return nil, err
	}
	if l.clients, err = uc.ActiveClients(ctx); err != nil {
		return nil, err
	}
	if l.health, err = uc.Health(ctx); err != nil {
		return nil, err
	}
	var errN, errT, errC error
	l.networks, errN = uc.List(ctx, "networkconf")
	l.teleport, errT = uc.Settings("teleport").List(ctx)
	l.clientsV2, errC = uc.ClientsV2(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.remote = errN == nil && errT == nil && errC == nil
	return &l, nil
}

// observe reads the site's live state once and writes it to uc.Status.Site
// (saved by the caller) and to the status.observed of every Device of uc.
func observe(ctx context.Context, kube client.Client, uc *unifiv1alpha1.UnifiController, api *unifi.Client) error {
	live, err := readLive(ctx, api)
	if err != nil {
		return err
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	uc.Status.Site = siteState(live, now)
	byMAC := map[string]unifi.Object{}
	for _, d := range live.devices {
		byMAC[mac(d, "mac")] = d
	}
	return patchObserved(ctx, kube, uc, func(dev *unifiv1alpha1.Device) *unifiv1alpha1.DeviceObserved {
		if d, ok := byMAC[strings.ToLower(dev.Spec.MAC)]; ok {
			return deviceObserved(d, live.clients, now)
		}
		return nil
	})
}

// patchObserved sets status.observed of each Device of uc to what observed
// returns. Only status.observed is patched (a merge patch, so it never
// conflicts with the Device controller's own status writes).
func patchObserved(ctx context.Context, kube client.Client, uc *unifiv1alpha1.UnifiController,
	observed func(*unifiv1alpha1.Device) *unifiv1alpha1.DeviceObserved) error {
	var devices unifiv1alpha1.DeviceList
	if err := kube.List(ctx, &devices, client.InNamespace(uc.Namespace)); err != nil {
		return err
	}
	var errs []error
	for i := range devices.Items {
		dev := &devices.Items[i]
		if dev.Spec.ControllerRef.Name != uc.Name || !dev.DeletionTimestamp.IsZero() {
			continue
		}
		orig := dev.DeepCopy()
		dev.Status.Observed = observed(dev)
		if equality.Semantic.DeepEqual(orig.Status.Observed, dev.Status.Observed) {
			continue
		}
		if err := kube.Status().Patch(ctx, dev, client.MergeFrom(orig)); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("device %s: %w", dev.Name, err))
		}
	}
	return errors.Join(errs...)
}

// deviceStates maps UniFi's numeric device state.
var deviceStates = map[int]string{
	0: unifiv1alpha1.DeviceStateDisconnected,
	1: unifiv1alpha1.DeviceStateConnected,
	2: unifiv1alpha1.DeviceStateAdopting, // pending adoption
	4: unifiv1alpha1.DeviceStateUpgrading,
	5: unifiv1alpha1.DeviceStateProvisioning,
	6: unifiv1alpha1.DeviceStateHeartbeatMissed,
	7: unifiv1alpha1.DeviceStateAdopting,
}

func deviceState(v any) string {
	n, ok := number(v)
	if s, known := deviceStates[int(n)]; ok && known {
		return s
	}
	return unifiv1alpha1.DeviceStateUnknown
}

// deviceObserved converts a stat/device entry, with the stat/sta clients
// attached to it, to a Device's status.observed.
func deviceObserved(d unifi.Object, clients []unifi.Object, now metav1.Time) *unifiv1alpha1.DeviceObserved {
	o := &unifiv1alpha1.DeviceObserved{
		State: deviceState(d["state"]), Model: str(d, "model"), Type: str(d, "type"), Version: str(d, "version"),
		Upgradable: d["upgradable"] == true, UpgradeTo: str(d, "upgrade_to_firmware"), IP: str(d, "ip"),
		Uptime: integer(d["uptime"]), ObservedAt: now,
	}
	devMAC := mac(d, "mac")
	ports := map[int32]int{}
	table, _ := d["port_table"].([]any)
	for _, raw := range table {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		port := unifiv1alpha1.DevicePort{Idx: int32(integer(p["port_idx"])), Name: str(p, "name"), Up: p["up"] == true,
			Speed: int32(integer(p["speed"]))}
		if poeCapable(p) {
			port.PoE = &unifiv1alpha1.PortPoE{Capable: true, Mode: str(p, "poe_mode"), PowerW: str(p, "poe_power")}
		}
		ports[port.Idx] = len(o.Ports)
		o.Ports = append(o.Ports, port)
	}
	for _, c := range clients {
		name := str(c, "name")
		if name == "" {
			name = str(c, "hostname")
		}
		switch {
		case c["is_wired"] == true && mac(c, "sw_mac") == devMAC:
			if i, ok := ports[int32(integer(c["sw_port"]))]; ok {
				o.Ports[i].Clients = append(o.Ports[i].Clients,
					unifiv1alpha1.PortClient{MAC: mac(c, "mac"), IP: str(c, "ip"), Name: name})
			}
		case c["is_wired"] != true && mac(c, "ap_mac") == devMAC:
			o.Clients = append(o.Clients, unifiv1alpha1.WirelessClient{MAC: mac(c, "mac"), IP: str(c, "ip"), Name: name,
				ESSID: str(c, "essid"), Signal: int32(integer(c["signal"])), RxBytes: integer(c["rx_bytes"]),
				TxBytes: integer(c["tx_bytes"])})
		}
	}
	sort.Slice(o.Ports, func(i, j int) bool { return o.Ports[i].Idx < o.Ports[j].Idx })
	for i := range o.Ports {
		sort.Slice(o.Ports[i].Clients, func(a, b int) bool { return o.Ports[i].Clients[a].MAC < o.Ports[i].Clients[b].MAC })
	}
	sort.Slice(o.Clients, func(a, b int) bool { return o.Clients[a].MAC < o.Clients[b].MAC })
	return o
}

// poeCapable reports whether a port_table entry is a PoE port.
func poeCapable(p map[string]any) bool {
	caps, _ := number(p["poe_caps"])
	return p["port_poe"] == true || caps > 0
}

// siteState converts stat/health (and the stat/sta client count) to status.site.
func siteState(l *liveState, now metav1.Time) *unifiv1alpha1.SiteState {
	s := &unifiv1alpha1.SiteState{ObservedAt: now}
	for _, c := range l.clients {
		if c["is_wired"] == true {
			s.Clients.Wired++
		} else {
			s.Clients.Wireless++
		}
	}
	if l.remote {
		s.RemoteAccess = remoteAccess(l)
	}
	sub := map[string]unifi.Object{}
	for _, h := range l.health {
		sub[str(h, "subsystem")] = h
	}
	wan, www := sub["wan"], sub["www"]
	if wan == nil && www == nil {
		return s
	}
	// first returns the first of the values that is set.
	first := func(vs ...any) any {
		for _, v := range vs {
			if v != nil {
				return v
			}
		}
		return nil
	}
	stats, _ := path(wan, "uptime_stats", "WAN").(map[string]any)
	w := &unifiv1alpha1.WANState{
		IP:          str(wan, "wan_ip"),
		ISP:         first(nonEmpty(wan["isp_name"]), nonEmpty(wan["isp_organization"]), "").(string),
		LatencyMs:   int32(integer(first(www["latency"], stats["latency_average"]))),
		DownloadBps: integer(first(wan["rx_bytes-r"], www["rx_bytes-r"])),
		UploadBps:   integer(first(wan["tx_bytes-r"], www["tx_bytes-r"])),
		Uptime:      integer(first(www["uptime"], stats["uptime"])),
	}
	if wan != nil {
		w.Up = wan["status"] == "ok"
	} else {
		w.Up = www["status"] == "ok"
	}
	if a, ok := number(stats["availability"]); ok {
		w.Availability = strconv.FormatFloat(a, 'f', -1, 64)
	}
	s.WAN = w
	return s
}

// remoteAccess lists the remote-user VPN servers and Teleport that are on,
// each with the clients of the v2 client list in its subnet (or, for
// Teleport, of type TELEPORT).
func remoteAccess(l *liveState) []unifiv1alpha1.RemoteAccessServer {
	type srv struct {
		unifiv1alpha1.RemoteAccessServer
		net *net.IPNet
	}
	var servers []srv
	add := func(s unifiv1alpha1.RemoteAccessServer) {
		_, n, _ := net.ParseCIDR(s.Subnet)
		servers = append(servers, srv{s, n})
	}
	for _, n := range l.networks {
		if str(n, "purpose") != "remote-user-vpn" || n["enabled"] == false {
			continue
		}
		add(unifiv1alpha1.RemoteAccessServer{Type: strings.TrimSuffix(str(n, "vpn_type"), "-server"), Name: n.Name(),
			Subnet: str(n, "ip_subnet"), Port: int32(integer(n["local_port"]))})
	}
	for _, t := range l.teleport {
		if t["enabled"] == true {
			add(unifiv1alpha1.RemoteAccessServer{Type: "teleport", Name: "Teleport", Subnet: str(t, "subnet_cidr")})
		}
	}
	sort.SliceStable(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	for _, c := range l.clientsV2 {
		ip := net.ParseIP(str(c, "ip"))
		for i := range servers {
			s := &servers[i]
			if (s.net != nil && ip != nil && s.net.Contains(ip)) || (s.Type == "teleport" && strings.EqualFold(str(c, "type"), "teleport")) {
				name := firstString(str(c, "display_name"), str(c, "name"), str(c, "hostname"), str(c, "ip"))
				s.Clients = append(s.Clients, unifiv1alpha1.RemoteAccessClient{Name: name, IP: str(c, "ip"),
					Uptime: integer(c["uptime"]), RxBytes: integer(c["rx_bytes"]), TxBytes: integer(c["tx_bytes"])})
				break
			}
		}
	}
	out := make([]unifiv1alpha1.RemoteAccessServer, 0, len(servers))
	for _, s := range servers {
		sort.Slice(s.Clients, func(a, b int) bool { return s.Clients[a].IP < s.Clients[b].IP })
		out = append(out, s.RemoteAccessServer)
	}
	return out
}

func firstString(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func nonEmpty(v any) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return nil
}

// path returns o[k1][k2]..., or nil.
func path(o map[string]any, keys ...string) any {
	var cur any = o
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

// str returns o[k] as a string; numbers are formatted (UniFi is not
// consistent about which it sends).
func str(o map[string]any, k string) string {
	switch v := o[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	}
	return ""
}

func mac(o map[string]any, k string) string { return strings.ToLower(str(o, k)) }

// number returns v as a float64; numeric strings count.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	return 0, false
}

// integer returns v rounded to an int64 (0 when it isn't a number).
func integer(v any) int64 {
	n, _ := number(v)
	return int64(math.Round(n))
}
