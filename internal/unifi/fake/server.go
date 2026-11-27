// Package fake provides an in-memory UniFi Network API for tests and local development.
package fake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	APIKey string
	// HideSecrets strips x_* fields (passphrases) from responses, like controllers
	// accessed with a read-limited key do.
	HideSecrets bool

	mu          sync.Mutex
	collections map[string]map[string]map[string]any // collection -> id -> object (site "default" only)
	apGroups    []map[string]any
	// Requests counts requests by "METHOD collection", e.g. "PUT portforward".
	Requests map[string]int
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
		Requests:    map[string]int{},
		apGroups: []map[string]any{
			{"_id": "apgroup-default", "name": "All APs", "attr_no_delete": true, "attr_hidden_id": "default"},
		},
	}
	s.Seed("usergroup", map[string]any{"_id": "usergroup-default", "name": "Default", "attr_hidden_id": "Default"})
	s.Seed("networkconf", map[string]any{"_id": "net-default", "name": "Default", "purpose": "corporate", "attr_hidden_id": "LAN", "ip_subnet": "192.168.1.1/24"})
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handle(w, r) }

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
	obj["site_id"] = "site-default"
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

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-API-KEY") != s.APIKey {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED", "message": "Unauthorized"})
		return
	}
	path, found := strings.CutPrefix(r.URL.Path, "/proxy/network")
	if !found {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")

	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case len(parts) == 5 && parts[0] == "v2" && parts[4] == "apgroups": // /v2/api/site/{site}/apgroups
		writeJSON(w, http.StatusOK, s.apGroups)
	case len(parts) == 5 && parts[0] == "api" && parts[3] == "stat" && parts[4] == "sysinfo": // /api/s/{site}/stat/sysinfo
		s.ok(w, map[string]any{"version": "9.5.21", "name": "fake-console"})
	case (len(parts) == 5 || len(parts) == 6) && parts[0] == "api" && parts[1] == "s" && parts[3] == "rest":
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
		obj["site_id"] = "site-default"
		s.collections[k][id] = obj
		s.ok(w, maps.Clone(obj))
	case r.Method == http.MethodDelete && id != "":
		delete(s.collections[k], id)
		s.ok(w)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
