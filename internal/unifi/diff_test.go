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
