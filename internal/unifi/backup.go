package unifi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Backup asks the Network application for a fresh settings-only backup and
// returns the .unf file and its name. days=0 leaves statistics out, which
// keeps the file small (~100 KB); it restores every setting.
func (c *Client) Backup(ctx context.Context) (string, []byte, error) {
	var env envelope
	if err := c.do(ctx, http.MethodPost, c.sitePath("/cmd/backup"), map[string]any{"cmd": "backup", "days": 0}, &env); err != nil {
		return "", nil, err
	}
	if len(env.Data) == 0 {
		return "", nil, fmt.Errorf("unifi: backup returned no file")
	}
	u, _ := env.Data[0]["url"].(string)
	if !strings.HasPrefix(u, "/dl/") {
		return "", nil, fmt.Errorf("unifi: unexpected backup url %q", u)
	}
	var raw []byte
	if err := c.do(ctx, http.MethodGet, u, nil, &raw); err != nil {
		return "", nil, err
	}
	if len(raw) == 0 {
		return "", nil, fmt.Errorf("unifi: downloaded backup %s is empty", u)
	}
	return u[strings.LastIndex(u, "/")+1:], raw, nil
}
