package unifi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Session login, as the UniFi web UI does it:
//
//   - UniFi OS consoles: POST /api/auth/login sets a TOKEN cookie (a JWT) and
//     returns an X-CSRF-Token header. Every later request sends the cookie, and
//     writes also send the CSRF token. The token is also inside the JWT.
//   - Standalone Network application: POST /api/login sets unifises and
//     csrf_token cookies.
//
// Only local admin accounts work: cloud (ui.com) accounts with MFA cannot log
// in to the local API.

func (c *Client) csrfToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.csrf
}

func (c *Client) setCSRF(t string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.csrf = t
}

func (c *Client) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loggedIn = false
}

// Logins returns how many times the client has logged in (for tests and metrics).
func (c *Client) Logins() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logins
}

func (c *Client) ensureLogin(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loggedIn {
		return nil
	}
	if err := c.login(ctx); err != nil {
		return err
	}
	c.loggedIn = true
	c.logins++
	return nil
}

// login must be called with c.mu held.
func (c *Client) login(ctx context.Context) error {
	path := "/api/auth/login"
	if c.style == APIStyleStandalone {
		path = "/api/login"
	}
	u := *c.base
	u.Path = c.base.Path + path
	body, _ := json.Marshal(map[string]any{"username": c.username, "password": c.password, "remember": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unifi: login: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode >= 300 {
		apiErr := &APIError{StatusCode: resp.StatusCode, Method: http.MethodPost, Path: path}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest:
			apiErr.Message = "login rejected: check the username and password, and use a local admin account without MFA"
		case http.StatusTooManyRequests:
			apiErr.Message = "login rate limited by the console; it will be retried"
		default:
			var v2 struct{ Message string }
			if json.Unmarshal(raw, &v2) == nil {
				apiErr.Message = v2.Message
			}
		}
		return apiErr
	}

	csrf := resp.Header.Get("X-Updated-CSRF-Token")
	if csrf == "" {
		csrf = resp.Header.Get("X-CSRF-Token")
	}
	for _, ck := range resp.Cookies() {
		switch {
		case csrf == "" && ck.Name == "TOKEN":
			csrf = csrfFromJWT(ck.Value)
		case csrf == "" && ck.Name == "csrf_token":
			csrf = ck.Value
		}
	}
	c.csrf = csrf
	return nil
}

// csrfFromJWT reads the csrfToken claim from a UniFi OS TOKEN cookie.
func csrfFromJWT(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		CSRFToken string `json:"csrfToken"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.CSRFToken
}
