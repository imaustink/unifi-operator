package export

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

// Summary is a short human-readable account of the export, one line per entry.
func (r *Result) Summary() []string {
	all := r.all()
	pending := 0
	for _, it := range all {
		if len(it.Pending) > 0 {
			pending++
		}
	}
	lines := []string{fmt.Sprintf(
		"networks: %d, WiFi networks: %d, port forwards: %d, NAT rules: %d, firewall zones: %d, "+
			"firewall policies: %d, DHCP reservations: %d, devices: %d, settings: %d, other objects: %d, "+
			"skipped: %d, would change: %d",
		len(r.Networks), len(r.WiFi), len(r.PortForwards), len(r.NATRules), len(r.Zones), len(r.Policies),
		len(r.Reservations), len(r.Devices), len(r.Settings), len(r.Objects), len(r.Skipped), pending)}
	if len(r.Skipped) > 0 {
		lines = append(lines, "skipped (left untouched):")
		for _, s := range r.Skipped {
			lines = append(lines, fmt.Sprintf("  %s %q: %s", s.Collection, s.Name, s.Reason))
		}
	}
	var secretLines []string
	for _, it := range all {
		if len(it.Secrets) > 0 {
			secretLines = append(secretLines, fmt.Sprintf("  %s/%s: %s", it.Object.GetObjectKind().GroupVersionKind().Kind,
				it.Object.GetName(), strings.Join(it.Secrets, ", ")))
		}
	}
	if len(secretLines) > 0 {
		lines = append(lines, "fields holding secrets, left out and unmanaged (use secretFields to manage top-level ones):")
		lines = append(lines, secretLines...)
	}
	if pending > 0 {
		lines = append(lines, "would change in Manage mode (review before switching mode to Manage):")
		for _, it := range all {
			if len(it.Pending) > 0 {
				lines = append(lines, fmt.Sprintf("  %s/%s: %s", it.Object.GetObjectKind().GroupVersionKind().Kind,
					it.Object.GetName(), strings.Join(it.Pending, ", ")))
			}
		}
	}
	return lines
}

func (r *Result) all() []Item {
	var all []Item
	all = append(all, r.Networks...)
	all = append(all, r.WiFi...)
	all = append(all, r.PortForwards...)
	all = append(all, r.NATRules...)
	all = append(all, r.Zones...)
	all = append(all, r.Policies...)
	all = append(all, r.Reservations...)
	all = append(all, r.Devices...)
	all = append(all, r.Settings...)
	return append(all, r.Objects...)
}

// YAML renders every exported resource as a multi-document stream. The summary
// and each resource's round-trip result are YAML comments, so the output can
// be applied or committed as is.
func (r *Result) YAML(header []string) ([]byte, error) {
	return render(append(header, r.Summary()...), r.all())
}

// Files renders the export as one file per kind, numbered in the order they
// depend on each other (WiFi references networks), for a GitOps directory.
// Kinds with nothing exported get no file.
func (r *Result) Files(header []string) (map[string][]byte, error) {
	groups := []struct {
		name  string
		items []Item
	}{
		{"010-networks.yaml", r.Networks},
		{"020-wifi.yaml", r.WiFi},
		{"030-port-forwards.yaml", r.PortForwards},
		{"035-nat-rules.yaml", r.NATRules},
		{"036-firewall-zones.yaml", r.Zones},
		{"037-firewall-policies.yaml", r.Policies},
		{"040-dhcp-reservations.yaml", r.Reservations},
		{"050-devices.yaml", r.Devices},
		{"060-site-settings.yaml", r.Settings},
		{"070-objects.yaml", r.Objects},
	}
	files := map[string][]byte{}
	for _, g := range groups {
		if len(g.items) == 0 {
			continue
		}
		b, err := render(header, g.items)
		if err != nil {
			return nil, err
		}
		files[g.name] = b
	}
	return files, nil
}

func render(header []string, items []Item) ([]byte, error) {
	var buf bytes.Buffer
	for _, l := range header {
		fmt.Fprintf(&buf, "# %s\n", l)
	}
	for _, it := range items {
		doc, err := clean(it)
		if err != nil {
			return nil, err
		}
		buf.WriteString("---\n")
		state := "matches the spec"
		if len(it.Pending) > 0 {
			state = "Manage mode would change: " + strings.Join(it.Pending, ", ")
		}
		fmt.Fprintf(&buf, "# UniFi id %s: %s\n", it.ID, state)
		buf.Write(doc)
	}
	return buf.Bytes(), nil
}

// clean drops status and empty metadata so the output reads like a hand-written manifest.
func clean(it Item) ([]byte, error) {
	raw, err := json.Marshal(it.Object)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "status")
	if md, ok := m["metadata"].(map[string]any); ok {
		delete(md, "creationTimestamp")
	}
	return yaml.Marshal(m)
}
