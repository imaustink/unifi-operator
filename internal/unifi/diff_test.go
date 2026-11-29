package unifi

import (
	"slices"
	"testing"
)

func TestDiff(t *testing.T) {
	cur := Object{
		"_id": "abc", "name": "x", "dst_port": "443", "vlan": float64(20), "enabled": true,
		"ids": []any{"b", "a"}, "unmanaged": "whatever",
	}
	cases := []struct {
		name    string
		desired Object
		want    []string
	}{
		{"equal with type coercion", Object{"dst_port": 443, "vlan": "20", "enabled": true}, nil},
		{"list order ignored", Object{"ids": []string{"a", "b"}}, nil},
		{"missing key equals zero value", Object{"log": false, "domain_name": "", "dhcpd_dns_1": ""}, nil},
		{"missing key differs from non-zero", Object{"log": true}, []string{"log"}},
		{"changed values", Object{"name": "y", "vlan": 30, "ids": []string{"a"}}, []string{"ids", "name", "vlan"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Diff(cur, tc.desired); !slices.Equal(got, tc.want) {
				t.Fatalf("Diff = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMergeDoesNotMutate(t *testing.T) {
	base := Object{"a": 1, "b": 2}
	out := Merge(base, Object{"b": 3}, Object{"c": 4})
	if base["b"] != 2 || out["b"] != 3 || out["c"] != 4 || out["a"] != 1 {
		t.Fatalf("bad merge: base=%v out=%v", base, out)
	}
}

func TestMergeObjects(t *testing.T) {
	current := Object{"f": map[string]any{"address": "10.0.0.0/8", "own": "keep"}, "flat": map[string]any{"a": 1}}
	merged := Merge(current, Object{"f": map[string]any{"address": "192.168.1.0/24"}, "flat": map[string]any{"b": 2}})
	got := MergeObjects(current, merged, []string{"f"})
	f := got["f"].(map[string]any)
	if f["address"] != "192.168.1.0/24" || f["own"] != "keep" {
		t.Fatalf("nested merge: %v", f)
	}
	// Fields not listed keep the shallow behaviour.
	if flat := got["flat"].(map[string]any); flat["a"] != nil || flat["b"] != 2 {
		t.Fatalf("unlisted field should be replaced: %v", flat)
	}
	if c := current["f"].(map[string]any); c["address"] != "10.0.0.0/8" {
		t.Fatal("current mutated")
	}
}

func TestKeyedLists(t *testing.T) {
	keys := ListKeys{"radio_table": "radio", "port_overrides": "port_idx"}
	cur := Object{
		"name": "AP",
		"radio_table": []any{
			map[string]any{"radio": "ng", "channel": float64(6), "ht": float64(20), "min_rssi": float64(-80)},
			map[string]any{"radio": "na", "channel": "44", "ht": float64(80)},
		},
		"port_overrides": []any{map[string]any{"port_idx": float64(1), "name": "Port 1", "poe_mode": "auto"}},
	}
	same := Object{"radio_table": []any{map[string]any{"radio": "na", "channel": float64(44)}}}
	if d := DiffKeyed(cur, same, keys); len(d) != 0 {
		t.Fatalf("subset of one element must match, got %v", d)
	}
	want := Object{
		"name":           "AP",
		"radio_table":    []any{map[string]any{"radio": "ng", "channel": "11"}},
		"port_overrides": []any{map[string]any{"port_idx": 8, "tagged_vlan_mgmt": "block_all"}},
	}
	if d := DiffKeyed(cur, want, keys); !slices.Equal(d, []string{"port_overrides", "radio_table"}) {
		t.Fatalf("got %v", d)
	}
	merged := MergeKeyed(cur, keys, want)
	if d := DiffKeyed(merged, want, keys); len(d) != 0 {
		t.Fatalf("merged object still differs: %v", d)
	}
	radios := merged["radio_table"].([]any)
	if len(radios) != 2 || radios[0].(map[string]any)["min_rssi"] != float64(-80) || radios[1].(map[string]any)["ht"] != float64(80) {
		t.Fatalf("unmanaged elements/fields lost: %v", radios)
	}
	if ports := merged["port_overrides"].([]any); len(ports) != 2 {
		t.Fatalf("new port override not appended: %v", ports)
	}
	if len(cur["port_overrides"].([]any)) != 1 {
		t.Fatal("MergeKeyed mutated its input")
	}
}
