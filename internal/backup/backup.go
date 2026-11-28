// Package backup stores UniFi settings backups in a directory with rotation.
package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/imaustink/unifi-operator/internal/unifi"
)

const prefix, suffix = "unifi-", ".unf"

// Result describes one backup run.
type Result struct {
	Path    string
	Size    int
	Kept    int
	Deleted []string
}

// Run takes a backup into dir as unifi-<UTC timestamp>-<controller file name>
// and deletes the oldest backups beyond keep. The file is written to a
// temporary name and renamed, so a failed run never leaves a partial backup.
func Run(ctx context.Context, uc *unifi.Client, dir string, keep int, now time.Time) (*Result, error) {
	name, data, err := uc.Backup(ctx)
	if err != nil {
		return nil, fmt.Errorf("taking backup: %w", err)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, prefix+now.UTC().Format("20060102T150405Z")+"-"+strings.TrimSuffix(filepath.Base(name), suffix)+suffix)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	res := &Result{Path: path, Size: len(data)}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var backups []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), suffix) {
			backups = append(backups, e.Name())
		}
	}
	slices.Sort(backups) // timestamps sort chronologically
	for len(backups) > keep {
		if err := os.Remove(filepath.Join(dir, backups[0])); err != nil {
			return nil, err
		}
		res.Deleted = append(res.Deleted, backups[0])
		backups = backups[1:]
	}
	res.Kept = len(backups)
	return res, nil
}
