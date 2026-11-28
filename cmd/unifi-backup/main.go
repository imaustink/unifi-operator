// Command unifi-backup asks the UniFi Network application for a fresh
// settings backup (.unf) and stores it in a directory, keeping the newest N.
// A .unf restores every Network setting, including what unifi-operator
// doesn't manage and the secrets it never exports.
//
// Credentials come from the environment, like unifi-export:
//
//	UNIFI_USERNAME / UNIFI_PASSWORD   a local admin (or UNIFI_API_KEY)
//
//	unifi-backup --url https://192.168.1.1 --insecure --dir /backups --keep 30
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/imaustink/unifi-operator/internal/backup"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

func main() {
	url := flag.String("url", os.Getenv("UNIFI_URL"), "console URL, e.g. https://192.168.1.1")
	site := flag.String("site", "default", "UniFi site name")
	style := flag.String("api-style", "UnifiOS", "UnifiOS or Standalone")
	insecure := flag.Bool("insecure", false, "skip TLS verification (consoles use self-signed certificates)")
	dir := flag.String("dir", "/backups", "directory to write backups to")
	keep := flag.Int("keep", 30, "number of backups to keep (oldest are deleted)")
	flag.Parse()
	if *url == "" {
		fail("--url (or UNIFI_URL) is required")
	}
	if *keep < 1 {
		fail("--keep must be at least 1")
	}
	uc, err := unifi.New(unifi.Config{
		BaseURL: *url, Site: *site, APIStyle: unifi.APIStyle(*style), InsecureSkipVerify: *insecure,
		APIKey: os.Getenv("UNIFI_API_KEY"), Username: os.Getenv("UNIFI_USERNAME"), Password: os.Getenv("UNIFI_PASSWORD"),
		Timeout: 5 * time.Minute,
	})
	if err != nil {
		fail(err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := backup.Run(ctx, uc, *dir, *keep, time.Now())
	if err != nil {
		fail(err.Error())
	}
	fmt.Printf("wrote %s (%d bytes); kept %d, deleted %d\n", res.Path, res.Size, res.Kept, len(res.Deleted))
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "unifi-backup:", msg)
	os.Exit(1)
}
