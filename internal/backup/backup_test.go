package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/imaustink/unifi-operator/internal/unifi"
	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func TestRunWritesAndRotates(t *testing.T) {
	api := fake.NewServer("k")
	defer api.Close()
	uc, err := unifi.New(unifi.Config{BaseURL: api.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unrelated.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	var last *Result
	for i := range 4 {
		if last, err = Run(context.Background(), uc, dir, 3, start.Add(time.Duration(i)*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if filepath.Base(last.Path) != "unifi-20261201T030000Z-9.5.21.unf" || last.Size == 0 {
		t.Fatalf("unexpected backup %+v", last)
	}
	data, _ := os.ReadFile(last.Path)
	if string(data) != "fake-unf-backup" {
		t.Fatalf("backup content %q", data)
	}
	if last.Kept != 3 || len(last.Deleted) != 1 || last.Deleted[0] != "unifi-20261128T030000Z-9.5.21.unf" {
		t.Fatalf("rotation: %+v", last)
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated.txt")); err != nil {
		t.Fatal("rotation must only touch backups")
	}
	if n := api.Count("POST", "cmd/backup"); n != 4 {
		t.Fatalf("expected 4 backup requests, got %d", n)
	}
}
