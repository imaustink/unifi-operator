// Package fake provides an in-memory UniFi Network API for tests and local development.
package fake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Server is an in-memory UniFi Network application behind a UniFi OS proxy.
// It implements http.Handler; NewServer also starts it on a test listener.
type Server struct {
	// Server is set by NewServer only.
	*httptest.Server
	// APIKey enables X-API-KEY auth when non-empty.
	APIKey string
	// Username and Password enable session login (POST /api/auth/login) when non-empty.
	Username, Password string
	// HideSecrets strips x_* fields (passphrases) from responses, like controllers
	// accessed with a read-limited key do.
	HideSecrets bool
	// SlowUpgrades leaves a device Upgrading (state 4) after a devmgr
	// upgrade, until FinishUpgrades, instead of installing it at once.
	SlowUpgrades bool

	mu          sync.Mutex
	collections map[string]map[string]map[string]any // collection -> id -> object (site "default" only)
	apGroups    []map[string]any
	// Requests counts requests by "METHOD collection", e.g. "PUT portforward".
	Requests map[string]int
	// sessions maps a TOKEN cookie to its CSRF token.
	sessions map[string]string
	logins   int
	// devmgr records accepted cmd/devmgr commands.
	devmgr []map[string]any
}

// Logins returns how many successful logins the server has seen.
func (s *Server) Logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins
}

// ExpireSessions drops every session, as a console restart or timeout does.
func (s *Server) ExpireSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = map[string]string{}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var creds struct{ Username, Password string }
	if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": "BAD_REQUEST", "message": "Bad request"})
		return
	}
	if s.Username == "" || creds.Username != s.Username || creds.Password != s.Password {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"code": "AUTHENTICATION_FAILED_INVALID_CREDENTIALS", "message": "Invalid username or password"})
		return
	}
	token, csrf := randomHex(16), randomHex(16)
	s.sessions[token] = csrf
	s.logins++
	http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: token, Path: "/", HttpOnly: true})
	w.Header().Set("X-CSRF-Token", csrf)
	writeJSON(w, http.StatusOK, map[string]any{"username": creds.Username})
}

// authorize checks the API key or the session cookie, and the CSRF token on writes.
func (s *Server) authorize(r *http.Request) (int, string) {
	if s.APIKey != "" && r.Header.Get("X-API-KEY") == s.APIKey {
		return 0, ""
	}
	if ck, err := r.Cookie("TOKEN"); err == nil {
		if csrf, ok := s.sessions[ck.Value]; ok {
			if r.Method != http.MethodGet && r.Header.Get("X-CSRF-Token") != csrf {
				return http.StatusForbidden, "Invalid CSRF token"
			}
			return 0, ""
		}
	}
	return http.StatusUnauthorized, "Unauthorized"
}

// NewServer starts a fake controller on a local test listener. Call Close when done.
func NewServer(apiKey string) *Server {
	s := New(apiKey)
	s.Server = httptest.NewServer(s)
	return s
}

// New returns a fake controller serving site "default" with a default AP group,
// user group and LAN network, mirroring a factory-reset console.
func New(apiKey string) *Server {
	s := &Server{
		APIKey:      apiKey,
		collections: map[string]map[string]map[string]any{},
		sessions:    map[string]string{},
		Requests:    map[string]int{},
		apGroups: []map[string]any{
			{"_id": "apgroup-default", "name": "All APs", "attr_no_delete": true, "attr_hidden_id": "default"},
		},
	}
	s.Seed("usergroup", map[string]any{"_id": "usergroup-default", "name": "Default", "attr_hidden_id": "Default"})
	s.Seed("networkconf", map[string]any{"_id": "net-default", "name": "Default", "purpose": "corporate", "attr_hidden_id": "LAN", "ip_subnet": "192.168.1.1/24"})
	for _, z := range builtinZones {
		nets := []any{}
		if z.key == "internal" {
			nets = []any{"net-default"}
		}
		s.Seed(v2Zones, map[string]any{"_id": z.id, "name": z.name, "zone_key": z.key,
			"default_zone": true, "attr_no_edit": false, "cloud_template": nil, "network_ids": nets})
	}
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_fake/devmgr" && r.Method == http.MethodGet {
		s.serveDevMgrLog(w, r)
		return
	}
	if r.URL.Path == "/_fake/finish-upgrades" && r.Method == http.MethodPost {
		s.FinishUpgrades()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.handle(w, r)
}

// Seed inserts an object into site "default" without going through the API.
func (s *Server) Seed(collection string, obj map[string]any) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.insert(collection, obj)
}

func (s *Server) insert(k string, obj map[string]any) string {
	obj = maps.Clone(obj)
	id, _ := obj["_id"].(string)
	if id == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		id = hex.EncodeToString(b)
		obj["_id"] = id
	}
	obj["site_id"] = siteID
	if s.collections[k] == nil {
		s.collections[k] = map[string]map[string]any{}
	}
	s.collections[k][id] = obj
	return id
}

// Objects returns a snapshot of a collection in site "default".
func (s *Server) Objects(collection string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	objs := s.collections[collection]
	out := make([]map[string]any, 0, len(objs))
	for _, o := range objs {
		out = append(out, maps.Clone(o))
	}
	return out
}

// Mutate edits an object in place, simulating a change made in the UniFi UI.
func (s *Server) Mutate(collection, id string, fn func(map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.collections[collection][id]; o != nil {
		fn(o)
	}
}

// Remove deletes an object, simulating its deletion in the UniFi UI.
func (s *Server) Remove(collection, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.collections[collection], id)
}

// Count returns the number of requests seen for "METHOD collection".
func (s *Server) Count(method, collection string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Requests[method+" "+collection]
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) ok(w http.ResponseWriter, data ...map[string]any) {
	if s.HideSecrets {
		for _, o := range data {
			for k := range o {
				if strings.HasPrefix(k, "x_") {
					delete(o, k)
				}
			}
		}
	}
	if data == nil {
		data = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"meta": map[string]any{"rc": "ok"}, "data": data})
}

// fail writes a classic-API error; the real controller uses 400 for all of these.
func fail(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"meta": map[string]any{"rc": "error", "msg": msg}, "data": []any{}})
}

const (
	apiPrefix   = "api"
	restSegment = "rest"
	siteID      = "site-default"
)

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if r.URL.Path == "/api/auth/login" && r.Method == http.MethodPost {
		s.handleLogin(w, r)
		return
	}
	if code, msg := s.authorize(r); code != 0 {
		writeJSON(w, code, map[string]any{"code": strings.ToUpper(strings.ReplaceAll(msg, " ", "_")), "message": msg})
		return
	}
	path, found := strings.CutPrefix(r.URL.Path, "/proxy/network")
	if !found {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")

	switch {
	case len(parts) == 5 && parts[0] == "v2" && parts[4] == "apgroups": // /v2/api/site/{site}/apgroups
		writeJSON(w, http.StatusOK, s.apGroups)
	case s.serveWireGuardPeers(w, r, parts):
		// /v2/api/site/{site}/wireguard/{networkId}/users[/batch|/batch_delete]
	case len(parts) >= 5 && parts[0] == "v2" && v2Collection(parts[4:]) != "":
		// /v2/api/site/{site}/{collection}[/{id}], collection possibly "firewall/zone"
		c := v2Collection(parts[4:])
		id := strings.TrimPrefix(strings.TrimPrefix(strings.Join(parts[4:], "/"), c), "/")
		s.Requests[r.Method+" v2/"+c]++
		s.handleV2(w, r, "v2/"+c, id)
	case s.handleExtra(w, r, parts):
		// devices, settings and backups
	case s.handleStats(w, r, parts):
		// stat/sta, stat/health, cmd/devmgr and v2 clients/active
	case len(parts) == 5 && parts[0] == apiPrefix && parts[3] == "stat" && parts[4] == "sysinfo": // /api/s/{site}/stat/sysinfo
		s.ok(w, map[string]any{"version": "9.5.21", "name": "fake-console"})
	case len(parts) == 5 && parts[0] == apiPrefix && parts[3] == "group" && parts[4] == "user" && r.Method == http.MethodPost:
		// /api/s/{site}/group/user: how client records are created.
		s.Requests["POST group/user"]++
		s.handleCreateClients(w, r)
	case (len(parts) == 5 || len(parts) == 6) && parts[0] == apiPrefix && parts[1] == "s" && parts[3] == restSegment:
		// /api/s/{site}/rest/{collection}[/{id}]
		if parts[2] != "default" {
			fail(w, "api.err.NoSiteContext")
			return
		}
		id := ""
		if len(parts) == 6 {
			id = parts[5]
		}
		s.Requests[r.Method+" "+parts[4]]++
		s.handleREST(w, r, parts[4], id)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleREST(w http.ResponseWriter, r *http.Request, collection, id string) {
	k := collection
	if r.Method == http.MethodGet && id != "" && collection == "wlangroup" {
		// Like Network 9+: the legacy WLAN groups list, but GET by id is refused.
		fail(w, "api.err.InvalidObject")
		return
	}
	_, exists := s.collections[k][id]
	if id != "" && !exists {
		fail(w, "api.err.IdInvalid")
		return
	}
	switch {
	case r.Method == http.MethodGet && id == "":
		out := make([]map[string]any, 0, len(s.collections[k]))
		for _, o := range s.collections[k] {
			out = append(out, maps.Clone(o))
		}
		s.ok(w, out...)
	case r.Method == http.MethodGet:
		s.ok(w, maps.Clone(s.collections[k][id]))
	case r.Method == http.MethodPost && id == "":
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			fail(w, "api.err.InvalidPayload")
			return
		}
		delete(obj, "_id")
		if collection == "user" {
			// Client records can't be created through rest/user, only group/user.
			fail(w, "api.err.NotSupported")
			return
		}
		if collection == "wlanconf" && obj["ap_group_ids"] == nil {
			// Real controllers (7.x+) reject WLANs that are not bound to an AP group.
			fail(w, "api.err.ApGroupMissing")
			return
		}
		newID := s.insert(k, obj)
		s.ok(w, maps.Clone(s.collections[k][newID]))
	case r.Method == http.MethodPut && id != "":
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			fail(w, "api.err.InvalidPayload")
			return
		}
		obj["_id"] = id
		obj["site_id"] = siteID
		s.collections[k][id] = obj
		s.ok(w, maps.Clone(obj))
	case r.Method == http.MethodDelete && id != "":
		delete(s.collections[k], id)
		s.ok(w)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// v2Collections are the v2 collections the fake serves with handleV2.
var v2Collections = []string{"nat", "firewall/zone", "firewall-policies"}

// v2Zones is the fake's key for the firewall zone collection.
const v2Zones = "v2/firewall/zone"

// v2Defaults adds the keys the real v2 API adds to a written object.
func (s *Server) v2Defaults(k, method string, obj map[string]any) {
	for _, f := range []string{"source_filter", "destination_filter"} {
		if m, ok := obj[f].(map[string]any); ok {
			if _, set := m["firewall_group_ids"]; !set {
				m["firewall_group_ids"] = []any{}
			}
		}
	}
	switch k {
	case "v2/firewall-policies":
		for _, f := range []string{"source", "destination"} {
			if m, ok := obj[f].(map[string]any); ok && m["matching_target"] == "IP" {
				if _, set := m["match_mac"]; !set {
					m["match_mac"] = false
				}
			}
		}
		for f, v := range map[string]any{"predefined": false, "hits": float64(0), "report_flow_supported": true} {
			if _, set := obj[f]; !set {
				obj[f] = v
			}
		}
	case v2Zones:
		if method != http.MethodPost {
			return
		}
		obj["default_zone"], obj["attr_no_edit"], obj["cloud_template"], obj["zone_key"] = false, false, nil, nil
		obj["external_id"] = fmt.Sprintf("ext-%d", len(s.collections[k]))
		if _, set := obj["network_ids"]; !set {
			obj["network_ids"] = []any{}
		}
	}
}

// zonePut checks a zone PUT like Network 9 does: it takes only _id, name and
// network_ids, and any other key (attr_no_edit, external_id, ...) is a 400.
// site_id is the fake's own bookkeeping, not sent by a real client. The keys
// it doesn't take are kept as they were.
func (s *Server) zonePut(w http.ResponseWriter, id string, obj map[string]any) (map[string]any, bool) {
	for key := range obj {
		switch key {
		case "_id", "name", "network_ids", "site_id":
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": 400,
				"message": "JSON parse error: Unrecognized field \"" + key + "\", not marked as ignorable"})
			return nil, false
		}
	}
	merged := maps.Clone(s.collections[v2Zones][id])
	maps.Copy(merged, obj)
	return merged, true
}

// v2Collection returns the v2 collection that the path segments after the
// site start with, or "" if none.
func v2Collection(segs []string) string {
	for _, c := range v2Collections {
		n := strings.Count(c, "/") + 1
		if (len(segs) == n || len(segs) == n+1) && strings.Join(segs[:n], "/") == c {
			return c
		}
	}
	return ""
}

// Built-in firewall zones, as a factory-reset Network 9 console has them.
var builtinZones = []struct{ id, name, key string }{
	{"zone-internal", "Internal", "internal"},
	{"zone-external", "External", "external"},
	{"zone-gateway", "Gateway", "gateway"},
	{"zone-vpn", "Vpn", "vpn"},
	{"zone-hotspot", "Hotspot", "hotspot"},
	{"zone-dmz", "Dmz", "dmz"},
}

// handleV2 serves a v2 collection like Network 9: bare JSON, no GET by id,
// PUT takes the whole object, and unknown ids are a 404. Like the real
// controller, it adds keys of its own to NAT filters and firewall policy
// matchers, moves networks out of their old zone when another zone takes
// them, and refuses writes to built-in zones and predefined policies.
func (s *Server) handleV2(w http.ResponseWriter, r *http.Request, k, id string) {
	if id != "" {
		cur, ok := s.collections[k][id]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"code": "api.err.ObjectNotFound", "message": "api.err.ObjectNotFound"})
			return
		}
		if r.Method != http.MethodGet && (cur["default_zone"] == true || cur["predefined"] == true) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": "api.err.Forbidden", "message": "built-in object"})
			return
		}
	}
	decode := func() (map[string]any, bool) {
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": "api.err.InvalidPayload", "message": err.Error()})
			return nil, false
		}
		s.v2Defaults(k, r.Method, obj)
		return obj, true
	}
	switch {
	case r.Method == http.MethodGet && id == "":
		out := make([]map[string]any, 0, len(s.collections[k]))
		for _, o := range s.collections[k] {
			out = append(out, maps.Clone(o))
		}
		writeJSON(w, http.StatusOK, out)
	case r.Method == http.MethodPost && id == "":
		obj, ok := decode()
		if !ok {
			return
		}
		delete(obj, "_id")
		newID := s.insert(k, obj)
		s.moveNetworks(k, newID)
		writeJSON(w, http.StatusOK, maps.Clone(s.collections[k][newID]))
	case r.Method == http.MethodPut && id != "":
		obj, ok := decode()
		if !ok {
			return
		}
		if k == v2Zones {
			if obj, ok = s.zonePut(w, id, obj); !ok {
				return
			}
		}
		obj["_id"] = id
		s.collections[k][id] = obj
		s.moveNetworks(k, id)
		writeJSON(w, http.StatusOK, maps.Clone(obj))
	case r.Method == http.MethodDelete && id != "":
		delete(s.collections[k], id)
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// moveNetworks takes the networks of zone id out of every other zone: a
// network is in one zone at a time.
func (s *Server) moveNetworks(k, id string) {
	if k != v2Zones {
		return
	}
	taken := map[any]bool{}
	ids, _ := s.collections[k][id]["network_ids"].([]any)
	for _, n := range ids {
		taken[n] = true
	}
	for oid, z := range s.collections[k] {
		if oid == id {
			continue
		}
		old, _ := z["network_ids"].([]any)
		kept := []any{}
		for _, n := range old {
			if !taken[n] {
				kept = append(kept, n)
			}
		}
		z["network_ids"] = kept
	}
}

// handleCreateClients implements POST group/user: {"objects":[{"data":{...}}]}.
func (s *Server) handleCreateClients(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Objects []struct {
			Data map[string]any `json:"data"`
		} `json:"objects"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Objects) == 0 {
		fail(w, "api.err.InvalidPayload")
		return
	}
	results := make([]map[string]any, 0, len(body.Objects))
	for _, o := range body.Objects {
		mac, _ := o.Data["mac"].(string)
		used := false
		for _, existing := range s.collections["user"] {
			if m, _ := existing["mac"].(string); strings.EqualFold(m, mac) {
				used = true
			}
		}
		if mac == "" || used {
			results = append(results, map[string]any{"meta": map[string]any{"rc": "error", "msg": "api.err.MacUsed"}, "data": []any{}})
			continue
		}
		obj := maps.Clone(o.Data)
		delete(obj, "_id")
		id := s.insert("user", obj)
		results = append(results, map[string]any{"meta": map[string]any{"rc": "ok"}, "data": []any{maps.Clone(s.collections["user"][id])}})
	}
	writeJSON(w, http.StatusOK, map[string]any{"meta": map[string]any{"rc": "ok"}, "data": results})
}

// handleExtra serves the endpoints that aren't plain REST collections:
// devices, settings and backups. It reports whether it handled the request.
func (s *Server) handleExtra(w http.ResponseWriter, r *http.Request, parts []string) bool {
	switch {
	case len(parts) == 5 && parts[0] == apiPrefix && parts[3] == "stat" && parts[4] == "device": // /api/s/{site}/stat/device
		s.Requests["GET stat/device"]++
		out := make([]map[string]any, 0, len(s.collections["device"]))
		for _, o := range s.collections["device"] {
			out = append(out, maps.Clone(o))
		}
		s.ok(w, out...)
	case len(parts) == 6 && parts[0] == apiPrefix && parts[3] == restSegment && parts[4] == "device" && r.Method == http.MethodPut:
		// /api/s/{site}/rest/device/{id}: partial update
		s.Requests["PUT device"]++
		dev := s.collections["device"][parts[5]]
		var patch map[string]any
		if dev == nil || json.NewDecoder(r.Body).Decode(&patch) != nil {
			fail(w, "api.err.InvalidPayload")
			return true
		}
		maps.Copy(dev, patch)
		s.ok(w, maps.Clone(dev))
	case (len(parts) == 6 || len(parts) == 7) && parts[0] == apiPrefix && parts[3] == restSegment && parts[4] == "setting":
		// /api/s/{site}/rest/setting/{key}[/{id}]
		s.handleSetting(w, r, parts[5], strings.Join(parts[6:], ""))
	case len(parts) == 5 && parts[0] == apiPrefix && parts[3] == "cmd" && parts[4] == "backup" && r.Method == http.MethodPost:
		s.Requests["POST cmd/backup"]++
		s.ok(w, map[string]any{"url": "/dl/backup/9.5.21.unf"})
	case len(parts) == 3 && parts[0] == "dl" && parts[1] == "backup" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("fake-unf-backup"))
	default:
		return false
	}
	return true
}

// handleSetting serves rest/setting/{key}[/{id}]: settings live in the
// "setting" collection, one object per key; they can only be read and updated.
func (s *Server) handleSetting(w http.ResponseWriter, r *http.Request, key, id string) {
	var match map[string]any
	for _, o := range s.collections["setting"] {
		if o["key"] == key && (id == "" || o["_id"] == id) {
			match = o
		}
	}
	switch {
	case r.Method == http.MethodGet && match == nil && id == "":
		s.ok(w)
	case match == nil:
		fail(w, "api.err.Invalid")
	case r.Method == http.MethodGet:
		s.ok(w, maps.Clone(match))
	case r.Method == http.MethodPut && id != "":
		s.Requests["PUT setting/"+key]++
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil || obj["key"] != key {
			fail(w, "api.err.InvalidPayload")
			return
		}
		obj["_id"], obj["site_id"] = id, siteID
		s.collections["setting"][id] = obj
		s.ok(w, maps.Clone(obj))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// WireGuardPeers is the fake's key for the peers of WireGuard server network
// networkID, for Objects, Seed, Mutate and Count. Count also takes the
// batch endpoints, e.g. Count("PUT", WireGuardPeers(id)+"/batch").
func WireGuardPeers(networkID string) string { return "v2/wireguard/" + networkID + "/users" }

// serveWireGuardPeers serves /v2/api/site/{site}/wireguard/{networkId}/users
// and its batch endpoints. It reports whether the path was one of them.
func (s *Server) serveWireGuardPeers(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) < 7 || parts[0] != "v2" || parts[4] != "wireguard" || parts[6] != "users" {
		return false
	}
	s.Requests[r.Method+" "+strings.Join(append([]string{WireGuardPeers(parts[5])}, parts[7:]...), "/")]++
	s.handleWireGuardPeers(w, r, parts[5], strings.Join(parts[7:], "/"))
	return true
}

// handleWireGuardPeers serves a WireGuard server's peers like Network 9/10:
// a GET of the list (bare JSON), and batches only: POST batch creates, PUT
// batch replaces whole peers (a peer sent without preshared_key loses it),
// POST batch_delete takes ids. The network must be a WireGuard server.
func (s *Server) handleWireGuardPeers(w http.ResponseWriter, r *http.Request, networkID, op string) {
	k := WireGuardPeers(networkID)
	notFound := func(msg string) {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "api.err.ObjectNotFound", "message": msg})
	}
	badRequest := func(msg string) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": "api.err.InvalidPayload", "message": msg})
	}
	if n := s.collections["networkconf"][networkID]; n == nil || n["vpn_type"] != "wireguard-server" {
		notFound("api.err.ObjectNotFound")
		return
	}
	switch {
	case r.Method == http.MethodGet && op == "":
		out := make([]map[string]any, 0, len(s.collections[k]))
		for _, o := range s.collections[k] {
			out = append(out, maps.Clone(o))
		}
		writeJSON(w, http.StatusOK, out)
	case (r.Method == http.MethodPost || r.Method == http.MethodPut) && op == "batch":
		var peers []map[string]any
		if err := json.NewDecoder(r.Body).Decode(&peers); err != nil {
			badRequest(err.Error())
			return
		}
		out := make([]map[string]any, 0, len(peers))
		for _, p := range peers {
			if _, ok := p["allowed_ips"].([]any); !ok {
				badRequest("allowed_ips must be a list")
				return
			}
			if p["public_key"] == nil || p["interface_ip"] == nil {
				badRequest("public_key and interface_ip are required")
				return
			}
			id, _ := p["_id"].(string)
			if r.Method == http.MethodPut {
				if _, ok := s.collections[k][id]; !ok {
					notFound("api.err.ObjectNotFound")
					return
				}
			} else {
				delete(p, "_id")
			}
			delete(p, "site_id")
			p["network_id"] = networkID
			id = s.insert(k, p)
			delete(s.collections[k][id], "site_id") // v2 peers carry no site_id
			out = append(out, maps.Clone(s.collections[k][id]))
		}
		writeJSON(w, http.StatusOK, out)
	case r.Method == http.MethodPost && op == "batch_delete":
		var ids []string
		if err := json.NewDecoder(r.Body).Decode(&ids); err != nil {
			badRequest(err.Error())
			return
		}
		for _, id := range ids {
			delete(s.collections[k], id)
		}
		writeJSON(w, http.StatusOK, []any{})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
