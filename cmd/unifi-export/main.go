// Command unifi-export reads an existing UniFi setup and prints unifi-operator
// resources that adopt all of it: networks, WiFi, port forwards, DHCP
// reservations, devices, site settings and every other REST collection.
//
// Credentials come from the environment, so it can run as a Job with the same
// Secret the operator uses:
//
//	UNIFI_USERNAME / UNIFI_PASSWORD   a local admin (or UNIFI_API_KEY)
//
//	unifi-export --url https://192.168.1.1 --insecure > unifi.yaml
//
// It only reads. Generated resources default to mode: Observe and
// deletionPolicy: Orphan, so applying them changes nothing on the controller.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/export"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

func main() {
	url := flag.String("url", os.Getenv("UNIFI_URL"), "console URL, e.g. https://192.168.1.1")
	site := flag.String("site", "default", "UniFi site name")
	style := flag.String("api-style", "UnifiOS", "UnifiOS or Standalone")
	insecure := flag.Bool("insecure", false, "skip TLS verification (consoles use self-signed certificates)")
	ns := flag.String("namespace", "unifi-operator", "namespace for the generated resources")
	ref := flag.String("controller", "home", "UnifiController the resources reference")
	mode := flag.String("mode", string(unifiv1alpha1.ModeObserve), "mode for generated resources: Observe or Manage")
	policy := flag.String("deletion-policy", string(unifiv1alpha1.DeletionPolicyOrphan), "Orphan or Delete")
	outDir := flag.String("out-dir", "",
		"write one file per kind (010-networks.yaml ... 070-objects.yaml) into this directory instead of stdout")
	flag.Parse()

	if *url == "" {
		fail("--url (or UNIFI_URL) is required")
	}
	if *mode != string(unifiv1alpha1.ModeObserve) && *mode != string(unifiv1alpha1.ModeManage) {
		fail("--mode must be Observe or Manage")
	}
	if *policy != string(unifiv1alpha1.DeletionPolicyOrphan) && *policy != string(unifiv1alpha1.DeletionPolicyDelete) {
		fail("--deletion-policy must be Orphan or Delete")
	}
	uc, err := unifi.New(unifi.Config{
		BaseURL: *url, Site: *site, APIStyle: unifi.APIStyle(*style), InsecureSkipVerify: *insecure,
		APIKey: os.Getenv("UNIFI_API_KEY"), Username: os.Getenv("UNIFI_USERNAME"), Password: os.Getenv("UNIFI_PASSWORD"),
	})
	if err != nil {
		fail(err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := export.Export(ctx, uc, export.Options{
		Namespace: *ns, ControllerRef: *ref,
		Mode: unifiv1alpha1.ManagementMode(*mode), DeletionPolicy: unifiv1alpha1.DeletionPolicy(*policy),
	})
	if err != nil {
		fail(err.Error())
	}
	header := []string{
		fmt.Sprintf("Exported by unifi-export from %s (site %s) at %s.", *url, *site, time.Now().UTC().Format(time.RFC3339)),
		fmt.Sprintf("mode: %s, deletionPolicy: %s. Secrets (passwords, keys, tokens) are never exported.", *mode, *policy),
	}
	if *outDir != "" {
		writeFiles(res, header, *outDir)
		return
	}
	out, err := res.YAML(header)
	if err != nil {
		fail(err.Error())
	}
	_, _ = os.Stdout.Write(out)
}

// writeFiles writes one file per kind and prints the summary to stderr.
func writeFiles(res *export.Result, header []string, dir string) {
	files, err := res.Files(header)
	if err != nil {
		fail(err.Error())
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(err.Error())
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		//nolint:gosec // manifests, not secrets
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			fail(err.Error())
		}
	}
	for _, l := range res.Summary() {
		fmt.Fprintln(os.Stderr, l)
	}
	fmt.Fprintf(os.Stderr, "wrote %s to %s\n", strings.Join(names, ", "), dir)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "unifi-export:", msg)
	os.Exit(1)
}
