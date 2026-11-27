package unifi_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imaustink/unifi-operator/internal/unifi"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func loginServer(t *testing.T) *fake.Server {
	t.Helper()
	s := fake.NewServer("") // API keys disabled: only session login works
	s.Username, s.Password = "operator", "hunter22"
	t.Cleanup(s.Close)
	return s
}

func TestSessionLogin(t *testing.T) {
	ctx := context.Background()
	s := loginServer(t)
	c, err := unifi.New(unifi.Config{BaseURL: s.URL, Username: "operator", Password: "hunter22"})
	if err != nil {
		t.Fatal(err)
	}

	// Reads and writes share one session; writes need the CSRF token.
	created, err := c.Create(ctx, "portforward", unifi.Object{"name": "a"})
	if err != nil {
		t.Fatalf("create with session: %v", err)
	}
	created["fwd"] = "10.0.0.1"
	if _, err := c.Update(ctx, "portforward", created.ID(), created); err != nil {
		t.Fatalf("update with session: %v", err)
	}
	if _, err := c.List(ctx, "portforward"); err != nil {
		t.Fatal(err)
	}
	if s.Logins() != 1 || c.Logins() != 1 {
		t.Fatalf("expected one login for several calls, server=%d client=%d", s.Logins(), c.Logins())
	}

	// Expired session: the next call logs in again transparently.
	s.ExpireSessions()
	if err := c.Delete(ctx, "portforward", created.ID()); err != nil {
		t.Fatalf("delete after session expiry: %v", err)
	}
	if s.Logins() != 2 {
		t.Fatalf("expected a re-login after expiry, got %d logins", s.Logins())
	}
}

func TestSessionLoginBadPassword(t *testing.T) {
	s := loginServer(t)
	c, err := unifi.New(unifi.Config{BaseURL: s.URL, Username: "operator", Password: "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SysInfo(context.Background())
	var apiErr *unifi.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(apiErr.Message, "local admin") {
		t.Fatalf("expected a helpful login error, got %v", err)
	}
	if s.Logins() != 0 {
		t.Fatal("no session should exist")
	}
}

func TestAPIKeyRejectedWhenServerOnlyAllowsLogin(t *testing.T) {
	s := loginServer(t)
	c, _ := unifi.New(unifi.Config{BaseURL: s.URL, APIKey: "some-key"})
	if _, err := c.SysInfo(context.Background()); err == nil {
		t.Fatal("expected 401 for an API key the server does not accept")
	}
}

// Real UniFi OS consoles may omit the X-CSRF-Token header; the token is then in
// the TOKEN cookie's JWT claims.
func TestCSRFFromJWTCookie(t *testing.T) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"csrfToken":"from-jwt"}`))
	jwt := "eyJhbGciOiJIUzI1NiJ9." + claims + ".sig"
	var gotCSRF string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "TOKEN", Value: jwt, Path: "/"})
			return
		}
		gotCSRF = r.Header.Get("X-CSRF-Token")
		_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[{"_id":"1"}]}`))
	}))
	defer srv.Close()
	c, _ := unifi.New(unifi.Config{BaseURL: srv.URL, Username: "u", Password: "p"})
	if _, err := c.Create(context.Background(), "portforward", unifi.Object{"name": "x"}); err != nil {
		t.Fatal(err)
	}
	if gotCSRF != "from-jwt" {
		t.Fatalf("CSRF header = %q, want token from the JWT", gotCSRF)
	}
}
