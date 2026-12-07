// Package unifi is a small client for the UniFi Network application's REST API.
//
// It targets the "classic" Network API (/api/s/<site>/rest/<collection>) which
// covers every configurable object (networks, WLANs, port forwards, firewall,
// ...). It authenticates either with a local admin's username and password
// (a session cookie plus CSRF token, supported by every controller version) or
// with an API key (X-API-KEY), which not every firmware accepts on the classic
// API.
//
// Objects are handled as untyped maps on purpose: the operator only owns the
// fields it sets, and every other field the controller returns is round-tripped
// unchanged on update. That keeps the operator forward compatible with new
// controller versions without having to model the full schema.
package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Object is a single UniFi configuration object as returned by the API.
type Object map[string]any

// ID returns the object's _id.
func (o Object) ID() string { s, _ := o["_id"].(string); return s }

// Name returns the object's name.
func (o Object) Name() string { s, _ := o["name"].(string); return s }

// APIStyle selects the URL layout of the controller.
type APIStyle string

const (
	// APIStyleUnifiOS is a UniFi OS console (UDM, UCG, UDR, UX, Cloud Key Gen2+, ...).
	// The Network application lives under /proxy/network.
	APIStyleUnifiOS APIStyle = "UnifiOS"
	// APIStyleStandalone is the self-hosted Network application (no /proxy/network prefix).
	APIStyleStandalone APIStyle = "Standalone"
)

// Config configures a Client.
type Config struct {
	// BaseURL of the console, e.g. https://192.168.1.1
	BaseURL string
	// Site is the site *name* (the short id in the URL, "default" for most setups).
	Site string
	// APIKey authenticates with X-API-KEY. Set this or Username and Password.
	APIKey string
	// Username and Password of a local admin, for session login.
	Username           string
	Password           string
	APIStyle           APIStyle
	InsecureSkipVerify bool
	Timeout            time.Duration
	// HTTPClient overrides the HTTP client (tests).
	HTTPClient *http.Client
}

// Client talks to one site of one UniFi Network application. It is safe for
// concurrent use; with session login it logs in once and again only when the
// session expires.
type Client struct {
	base   *url.URL
	site   string
	apiKey string
	prefix string
	style  APIStyle
	http   *http.Client

	username, password string
	mu                 sync.Mutex
	csrf               string
	loggedIn           bool
	logins             int
}

// New creates a Client.
func New(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		return nil, errors.New("unifi: base URL is required")
	}
	if cfg.APIKey == "" && (cfg.Username == "" || cfg.Password == "") {
		return nil, errors.New("unifi: an API key or a username and password is required")
	}
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("unifi: invalid base URL: %w", err)
	}
	site := cfg.Site
	if site == "" {
		site = "default"
	}
	prefix := "/proxy/network"
	if cfg.APIStyle == APIStyleStandalone {
		prefix = ""
	}
	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		// Consoles ship self-signed certificates; users opt in explicitly.
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec
		hc = &http.Client{Timeout: timeout, Transport: tr}
	} else {
		cp := *hc
		hc = &cp
	}
	if hc.Jar == nil {
		jar, _ := cookiejar.New(nil)
		hc.Jar = jar
	}
	style := cfg.APIStyle
	if style == "" {
		style = APIStyleUnifiOS
	}
	return &Client{
		base: u, site: site, apiKey: cfg.APIKey, prefix: prefix, style: style, http: hc,
		username: cfg.Username, password: cfg.Password,
	}, nil
}

// usesLogin reports whether the client authenticates with a session.
func (c *Client) usesLogin() bool { return c.apiKey == "" }

// APIError is returned when the controller rejects a request.
type APIError struct {
	StatusCode int
	Code       string // meta.rc or v2 "code"
	Message    string // meta.msg or v2 "message", e.g. api.err.InvalidPayload
	Method     string
	Path       string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	return fmt.Sprintf("unifi: %s %s: %d %s", e.Method, e.Path, e.StatusCode, msg)
}

// ErrNotFound is returned (wrapped) when an object does not exist.
var ErrNotFound = errors.New("unifi: object not found")

// IsNotFound reports whether err means the object does not exist.
func IsNotFound(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusNotFound {
			return true
		}
		switch apiErr.Message {
		case "api.err.IdInvalid", "api.err.ObjectNotFound", "api.err.NotFound":
			return true
		}
	}
	return false
}

type envelope struct {
	Meta struct {
		RC  string `json:"rc"`
		Msg string `json:"msg"`
	} `json:"meta"`
	Data []Object `json:"data"`
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	if !c.usesLogin() {
		return c.doOnce(ctx, method, path, body, out)
	}
	if err := c.ensureLogin(ctx); err != nil {
		return err
	}
	err := c.doOnce(ctx, method, path, body, out)
	if isAuthFailure(err) {
		// The session expired (or the console restarted): log in again, once.
		c.invalidate()
		if lerr := c.ensureLogin(ctx); lerr != nil {
			return lerr
		}
		err = c.doOnce(ctx, method, path, body, out)
	}
	return err
}

func isAuthFailure(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) &&
		(apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden)
}

func (c *Client) doOnce(ctx context.Context, method, path string, body any, out any) error {
	u := *c.base
	u.Path = c.base.Path + c.prefix + path

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return err
	}
	if c.apiKey != "" {
		req.Header.Set("X-API-KEY", c.apiKey)
	} else if csrf := c.csrfToken(); csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unifi: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	// UniFi OS rotates the CSRF token and announces the new one on responses.
	if t := resp.Header.Get("X-Updated-CSRF-Token"); t != "" {
		c.setCSRF(t)
	}

	if resp.StatusCode >= 300 {
		apiErr := &APIError{StatusCode: resp.StatusCode, Method: method, Path: path}
		var env envelope
		var v2 struct{ Code, Message string }
		if json.Unmarshal(raw, &env) == nil && env.Meta.Msg != "" {
			apiErr.Code, apiErr.Message = env.Meta.RC, env.Meta.Msg
		} else if json.Unmarshal(raw, &v2) == nil {
			apiErr.Code, apiErr.Message = v2.Code, v2.Message
		}
		return apiErr
	}
	if b, ok := out.(*[]byte); ok {
		*b = raw
		return nil
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("unifi: %s %s: decoding response: %w", method, path, err)
	}
	if env, ok := out.(*envelope); ok && env.Meta.RC != "" && env.Meta.RC != "ok" {
		return &APIError{StatusCode: resp.StatusCode, Code: env.Meta.RC, Message: env.Meta.Msg, Method: method, Path: path}
	}
	return nil
}

func (c *Client) sitePath(format string, args ...any) string {
	return "/api/s/" + c.site + fmt.Sprintf(format, args...)
}

// List returns all objects of a REST collection, e.g. "portforward", "wlanconf", "networkconf".
func (c *Client) List(ctx context.Context, collection string) ([]Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodGet, c.sitePath("/rest/%s", collection), nil, &env); err != nil {
		return nil, err
	}
	return env.Data, nil
}

// Get returns a single object by id.
func (c *Client) Get(ctx context.Context, collection, id string) (Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodGet, c.sitePath("/rest/%s/%s", collection, id), nil, &env); err != nil {
		return nil, err
	}
	if len(env.Data) == 0 {
		return nil, fmt.Errorf("%s/%s: %w", collection, id, ErrNotFound)
	}
	return env.Data[0], nil
}

// Create creates an object and returns it as stored by the controller.
func (c *Client) Create(ctx context.Context, collection string, obj Object) (Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodPost, c.sitePath("/rest/%s", collection), obj, &env); err != nil {
		return nil, err
	}
	if len(env.Data) == 0 {
		return nil, fmt.Errorf("unifi: create %s returned no object", collection)
	}
	return env.Data[0], nil
}

// Update replaces an object and returns it as stored by the controller.
func (c *Client) Update(ctx context.Context, collection, id string, obj Object) (Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodPut, c.sitePath("/rest/%s/%s", collection, id), obj, &env); err != nil {
		return nil, err
	}
	if len(env.Data) == 0 {
		return obj, nil
	}
	return env.Data[0], nil
}

// Delete deletes an object. Deleting a missing object is not an error.
func (c *Client) Delete(ctx context.Context, collection, id string) error {
	err := c.do(ctx, http.MethodDelete, c.sitePath("/rest/%s/%s", collection, id), nil, &envelope{})
	if IsNotFound(err) {
		return nil
	}
	return err
}

// SysInfo returns controller information; used as a health check.
func (c *Client) SysInfo(ctx context.Context) (Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodGet, c.sitePath("/stat/sysinfo"), nil, &env); err != nil {
		return nil, err
	}
	if len(env.Data) == 0 {
		return Object{}, nil
	}
	return env.Data[0], nil
}

// APGroups lists the site's AP groups (v2 API). WLANs must be bound to at least one.
func (c *Client) APGroups(ctx context.Context) ([]Object, error) {
	var out []Object
	if err := c.do(ctx, http.MethodGet, "/v2/api/site/"+c.site+"/apgroups", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FindByName returns the objects in a collection with the given name.
func (c *Client) FindByName(ctx context.Context, collection, name string) ([]Object, error) {
	return c.FindBy(ctx, collection, "name", name)
}

// FindBy returns the objects in a collection whose string field equals value.
// MAC addresses are compared case-insensitively.
func (c *Client) FindBy(ctx context.Context, collection, field, value string) ([]Object, error) {
	return FindIn(ctx, c.REST(collection), field, value)
}

// CreateClientRecord creates a client record (collection "user"). UniFi does
// not accept POST on rest/user; new clients go through group/user instead.
func (c *Client) CreateClientRecord(ctx context.Context, obj Object) (Object, error) {
	body := map[string]any{"objects": []map[string]any{{"data": obj}}}
	var resp struct {
		envelope
		Data []struct {
			Meta struct {
				RC  string `json:"rc"`
				Msg string `json:"msg"`
			} `json:"meta"`
			Data []Object `json:"data"`
		} `json:"data"`
	}
	path := c.sitePath("/group/user")
	if err := c.do(ctx, http.MethodPost, path, body, &resp); err != nil {
		return nil, err
	}
	if resp.Meta.RC != "" && resp.Meta.RC != "ok" {
		return nil, &APIError{StatusCode: http.StatusOK, Code: resp.Meta.RC, Message: resp.Meta.Msg, Method: http.MethodPost, Path: path}
	}
	if len(resp.Data) == 0 || len(resp.Data[0].Data) == 0 {
		msg := "no object returned"
		if len(resp.Data) > 0 && resp.Data[0].Meta.Msg != "" {
			msg = resp.Data[0].Meta.Msg
		}
		return nil, &APIError{StatusCode: http.StatusOK, Code: "error", Message: msg, Method: http.MethodPost, Path: path}
	}
	return resp.Data[0].Data[0], nil
}

// stat reads /api/s/<site>/stat/<name>.
func (c *Client) stat(ctx context.Context, name string) ([]Object, error) {
	var env envelope
	if err := c.do(ctx, http.MethodGet, c.sitePath("/stat/%s", name), nil, &env); err != nil {
		return nil, err
	}
	return env.Data, nil
}

// DeviceStats lists the site's devices with their live state (stat/device):
// state, firmware, port_table, uptime, ...
func (c *Client) DeviceStats(ctx context.Context) ([]Object, error) { return c.stat(ctx, "device") }

// ActiveClients lists the clients connected now (stat/sta).
func (c *Client) ActiveClients(ctx context.Context) ([]Object, error) { return c.stat(ctx, "sta") }

// ClientsV2 lists the clients connected now as the v2 API has them
// (/v2/api/site/<site>/clients/active). Unlike stat/sta it includes clients
// connected through Teleport (type TELEPORT) and the VPN servers.
func (c *Client) ClientsV2(ctx context.Context) ([]Object, error) {
	var out []Object
	if err := c.do(ctx, http.MethodGet, "/v2/api/site/"+c.site+"/clients/active", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Health lists the site's subsystems (stat/health): wan, www, lan, wlan, vpn.
func (c *Client) Health(ctx context.Context) ([]Object, error) { return c.stat(ctx, "health") }

// DevMgr sends a device manager command (cmd/devmgr), e.g. restart, upgrade
// or power-cycle. args are sent next to cmd.
func (c *Client) DevMgr(ctx context.Context, cmd string, args Object) error {
	body := Object{"cmd": cmd}
	maps.Copy(body, args)
	return c.do(ctx, http.MethodPost, c.sitePath("/cmd/devmgr"), body, &envelope{})
}
