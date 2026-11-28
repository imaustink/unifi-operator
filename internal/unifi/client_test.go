package unifi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/imaustink/unifi-operator/internal/unifi"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func newClient(t *testing.T, url, key string, style unifi.APIStyle) *unifi.Client {
	t.Helper()
	c, err := unifi.New(unifi.Config{BaseURL: url, APIKey: key, APIStyle: style})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCRUD(t *testing.T) {
	ctx := context.Background()
	s := fake.NewServer("k")
	defer s.Close()
	c := newClient(t, s.URL, "k", unifi.APIStyleUnifiOS)

	created, err := c.Create(ctx, "portforward", unifi.Object{"name": "a", "dst_port": "80"})
	if err != nil || created.ID() == "" {
		t.Fatalf("create: %v %v", created, err)
	}
	got, err := c.Get(ctx, "portforward", created.ID())
	if err != nil || got.Name() != "a" {
		t.Fatalf("get: %v %v", got, err)
	}
	got["dst_port"] = "81"
	if _, err := c.Update(ctx, "portforward", created.ID(), got); err != nil {
		t.Fatal(err)
	}
	matches, err := c.FindByName(ctx, "portforward", "a")
	if err != nil || len(matches) != 1 || matches[0]["dst_port"] != "81" {
		t.Fatalf("find: %v %v", matches, err)
	}
	if err := c.Delete(ctx, "portforward", created.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, "portforward", created.ID()); !unifi.IsNotFound(err) {
		t.Fatalf("expected not found after delete, got %v", err)
	}
	if err := c.Delete(ctx, "portforward", created.ID()); err != nil {
		t.Fatalf("deleting a missing object must succeed, got %v", err)
	}
	groups, err := c.APGroups(ctx)
	if err != nil || len(groups) != 1 {
		t.Fatalf("apgroups: %v %v", groups, err)
	}
	info, err := c.SysInfo(ctx)
	if err != nil || info["version"] == nil {
		t.Fatalf("sysinfo: %v %v", info, err)
	}
}

func TestUnauthorized(t *testing.T) {
	s := fake.NewServer("right")
	defer s.Close()
	_, err := newClient(t, s.URL, "wrong", "").List(context.Background(), "wlanconf")
	var apiErr *unifi.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.Message != "Unauthorized" {
		t.Fatalf("expected 401 APIError, got %#v", err)
	}
	if unifi.IsNotFound(err) {
		t.Fatal("401 must not look like not-found")
	}
}

func TestAPIStyleAndErrorEnvelope(t *testing.T) {
	var gotPath, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotKey = r.URL.Path, r.Header.Get("X-API-KEY")
		// Some versions answer 200 with rc=error.
		_, _ = w.Write([]byte(`{"meta":{"rc":"error","msg":"api.err.InvalidPayload"},"data":[]}`))
	}))
	defer srv.Close()

	c, err := unifi.New(unifi.Config{BaseURL: srv.URL + "/", Site: "lab site", APIKey: "k", APIStyle: unifi.APIStyleStandalone})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Create(context.Background(), "networkconf", unifi.Object{"name": "x"})
	var apiErr *unifi.APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "api.err.InvalidPayload" {
		t.Fatalf("expected rc=error to surface, got %v", err)
	}
	if gotPath != "/api/s/lab site/rest/networkconf" || gotKey != "k" {
		t.Fatalf("standalone request went to %q with key %q", gotPath, gotKey)
	}
}

func TestConfigValidation(t *testing.T) {
	if _, err := unifi.New(unifi.Config{APIKey: "k"}); err == nil {
		t.Error("expected error without base URL")
	}
	if _, err := unifi.New(unifi.Config{BaseURL: "https://x"}); err == nil {
		t.Error("expected error without API key")
	}
}

// A collection that refuses GET by id (wlangroup) is read from its list.
func TestGetFallsBackToList(t *testing.T) {
	ctx := context.Background()
	s := fake.NewServer("k")
	defer s.Close()
	c := newClient(t, s.URL, "k", unifi.APIStyleUnifiOS)
	id := s.Seed("wlangroup", map[string]any{"name": "Default"})

	if _, err := c.Get(ctx, "wlangroup", id); err == nil {
		t.Fatal("fake must refuse GET by id on wlangroup")
	}
	got, err := c.REST("wlangroup").Get(ctx, id)
	if err != nil || got.Name() != "Default" {
		t.Fatalf("store get: %v %v", got, err)
	}
	if _, err := c.REST("wlangroup").Get(ctx, "missing"); !unifi.IsNotFound(err) {
		t.Fatalf("missing id must be NotFound, got %v", err)
	}
}
