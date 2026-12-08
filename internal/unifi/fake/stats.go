package fake

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

// Live state served by the fake: devices are the "device" collection (with
// port_table, state, upgradable, ... as seeded), connected clients the "sta"
// collection (stat/sta) and site subsystems the "health" collection
// (stat/health). Seed them with Seed. The v2 client list
// (v2/clients/active), which also has Teleport and VPN clients, is the
// ClientsActive collection.

// ClientsActive is the collection served as v2 clients/active.
const ClientsActive = "clients-active"

const (
	statSegment = "stat"
	poeOff      = "off"
)

// serveDevMgrLog answers GET /_fake/devmgr, a test hook (not a UniFi
// endpoint) listing the devmgr commands accepted so far.
func (s *Server) serveDevMgrLog(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if code, msg := s.authorize(r); code != 0 {
		writeJSON(w, code, map[string]any{"message": msg})
		return
	}
	writeJSON(w, http.StatusOK, s.devmgr)
}

// DevMgrCommands returns the cmd/devmgr commands the server accepted, in order.
func (s *Server) DevMgrCommands() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.devmgr))
	for _, c := range s.devmgr {
		out = append(out, maps.Clone(c))
	}
	return out
}

// handleStats serves stat/sta, stat/health, cmd/devmgr and v2 clients/active.
// It reports whether it handled the request.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) == 6 && parts[0] == "v2" && parts[4] == "clients" && parts[5] == "active" && r.Method == http.MethodGet {
		// /v2/api/site/{site}/clients/active: bare JSON, no envelope
		s.Requests["GET v2/clients/active"]++
		writeJSON(w, http.StatusOK, s.list(ClientsActive))
		return true
	}
	if len(parts) != 5 || parts[0] != apiPrefix {
		return false
	}
	switch {
	case parts[3] == statSegment && (parts[4] == "sta" || parts[4] == "health") && r.Method == http.MethodGet:
		s.Requests["GET stat/"+parts[4]]++
		s.ok(w, s.list(parts[4])...)
	case parts[3] == "cmd" && parts[4] == "devmgr" && r.Method == http.MethodPost:
		s.Requests["POST cmd/devmgr"]++
		s.handleDevMgr(w, r)
	default:
		return false
	}
	return true
}

func (s *Server) list(collection string) []map[string]any {
	out := make([]map[string]any, 0, len(s.collections[collection]))
	for _, o := range s.collections[collection] {
		out = append(out, maps.Clone(o))
	}
	return out
}

// handleDevMgr implements restart, upgrade and power-cycle like a console:
// the device must exist, an upgrade needs one to be available (and installs
// it at once, or with SlowUpgrades leaves the device Upgrading until
// FinishUpgrades), and a power cycle needs a PoE port with PoE on.
func (s *Server) handleDevMgr(w http.ResponseWriter, r *http.Request) {
	var cmd map[string]any
	if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
		fail(w, "api.err.InvalidPayload")
		return
	}
	mac, _ := cmd["mac"].(string)
	var dev map[string]any
	for _, d := range s.collections["device"] {
		if m, _ := d["mac"].(string); mac != "" && strings.EqualFold(m, mac) {
			dev = d
		}
	}
	if dev == nil {
		fail(w, "api.err.UnknownDevice")
		return
	}
	switch cmd["cmd"] {
	case "restart":
	case "upgrade":
		if dev["upgradable"] != true {
			fail(w, "api.err.NoUpgradeAvailable")
			return
		}
		if s.SlowUpgrades {
			dev["state"] = float64(4) // upgrading, until FinishUpgrades
			break
		}
		installUpgrade(dev)
	case "power-cycle":
		idx, _ := cmd["port_idx"].(float64)
		if p := port(dev, idx); p == nil || p["port_poe"] != true || p["poe_mode"] == poeOff {
			fail(w, "api.err.InvalidTarget")
			return
		}
	default:
		fail(w, "api.err.InvalidCommand")
		return
	}
	s.devmgr = append(s.devmgr, cmd)
	s.ok(w)
}

func installUpgrade(dev map[string]any) {
	dev["version"], dev["upgradable"], dev["state"] = dev["upgrade_to_firmware"], false, float64(1)
	delete(dev, "upgrade_to_firmware")
}

// FinishUpgrades completes the upgrades started while SlowUpgrades was set:
// each upgrading device runs the version it was offered and is connected again.
func (s *Server) FinishUpgrades() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.collections["device"] {
		if d["state"] == float64(4) {
			installUpgrade(d)
		}
	}
}

func port(dev map[string]any, idx float64) map[string]any {
	ports, _ := dev["port_table"].([]any)
	for _, p := range ports {
		if m, ok := p.(map[string]any); ok && m["port_idx"] == idx {
			return m
		}
	}
	return nil
}

// Demo MACs seeded by SeedDemo.
const (
	DemoGatewayMAC = "f4:e2:c6:00:00:01"
	DemoSwitchMAC  = "f4:e2:c6:00:00:02"
	DemoAPMAC      = "f4:e2:c6:00:00:03"
)

// SeedDemo seeds a small live site: a gateway, an 8-port PoE switch, an
// access point, a few clients and WAN health. Used by e2e tests and local
// development (fake-unifi --demo).
func (s *Server) SeedDemo() {
	poePort := func(idx float64, up bool, mode, power string) map[string]any {
		speed := float64(0)
		if up {
			speed = 1000
		}
		return map[string]any{"port_idx": idx, "name": fmt.Sprintf("Port %g", idx), "up": up,
			"speed": speed, "port_poe": true, "poe_caps": float64(7), "poe_mode": mode, "poe_power": power}
	}
	ports := []any{}
	for i := 1.0; i <= 8; i++ {
		switch i {
		case 1:
			ports = append(ports, poePort(i, true, "auto", "4.20"))
		case 2:
			ports = append(ports, poePort(i, true, poeOff, "0.00"))
		case 8:
			ports = append(ports, map[string]any{"port_idx": i, "name": "Uplink", "up": true, "speed": float64(1000),
				"port_poe": false, "poe_caps": float64(0)})
		default:
			ports = append(ports, poePort(i, false, "auto", "0.00"))
		}
	}
	s.Seed("device", map[string]any{"_id": "dev-gateway", "mac": DemoGatewayMAC, "name": "Gateway", "model": "UDMPRO",
		"type": "udm", "version": "4.1.13", "upgradable": false, "state": float64(1), "ip": "192.168.1.1",
		"uptime": float64(864000), "adopted": true,
		"port_table": []any{
			map[string]any{"port_idx": float64(9), "name": "WAN", "up": true, "speed": float64(1000), "port_poe": false},
			map[string]any{"port_idx": float64(1), "name": "Port 1", "up": true, "speed": float64(1000), "port_poe": false},
		}})
	s.Seed("device", map[string]any{"_id": "dev-switch", "mac": DemoSwitchMAC, "name": "Switch", "model": "US8P60",
		"type": "usw", "version": "7.0.50", "upgradable": true, "upgrade_to_firmware": "7.1.26", "state": float64(1),
		"ip": "192.168.1.2", "uptime": float64(3600), "adopted": true, "port_table": ports})
	s.Seed("device", map[string]any{"_id": "dev-ap", "mac": DemoAPMAC, "name": "Office AP", "model": "U7PG2",
		"type": "uap", "version": "6.6.77", "upgradable": false, "state": float64(1), "ip": "192.168.1.3",
		"uptime": float64(7200), "adopted": true})
	s.Seed("sta", map[string]any{"mac": "00:11:22:33:44:01", "ip": "192.168.1.50", "hostname": "nas", "is_wired": true,
		"sw_mac": DemoSwitchMAC, "sw_port": float64(1)})
	s.Seed("sta", map[string]any{"mac": "00:11:22:33:44:02", "ip": "192.168.1.51", "name": "Office printer", "hostname": "brw123",
		"is_wired": true, "sw_mac": DemoGatewayMAC, "sw_port": float64(1)})
	s.Seed("sta", map[string]any{"mac": "00:11:22:33:44:03", "ip": "192.168.1.60", "hostname": "phone", "is_wired": false,
		"ap_mac": DemoAPMAC, "essid": "Home", "signal": float64(-52), "rx_bytes": float64(123456), "tx_bytes": float64(654321)})
	s.Seed("health", map[string]any{"subsystem": "wan", "status": "ok", "wan_ip": "203.0.113.7", "isp_name": "Example ISP",
		"rx_bytes-r": float64(125000), "tx_bytes-r": float64(25000),
		"uptime_stats": map[string]any{"WAN": map[string]any{"availability": 99.98, "latency_average": float64(12),
			"uptime": float64(86400)}}})
	s.Seed("health", map[string]any{"subsystem": "www", "status": "ok", "latency": float64(11), "uptime": float64(86000),
		"rx_bytes-r": float64(125000), "tx_bytes-r": float64(25000)})
	s.Seed("health", map[string]any{"subsystem": "lan", "status": "ok", "num_user": float64(2)})
	s.Seed("health", map[string]any{"subsystem": "wlan", "status": "ok", "num_user": float64(1)})
}
