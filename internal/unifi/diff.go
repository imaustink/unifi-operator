package unifi

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
)

// Normalize round-trips v through JSON so that typed Go values compare equal to
// values decoded from the API (ints become float64, structs become maps, ...).
func Normalize(v Object) Object {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out Object
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

// Diff returns the sorted keys of desired whose value differs from current.
// Only keys present in desired are compared: fields the operator does not
// manage are ignored. Comparison is deliberately loose because the controller
// is inconsistent about types (ports and VLAN ids come back as strings or
// numbers depending on version), and list order is not significant.
func Diff(current, desired Object) []string {
	cur, des := Normalize(current), Normalize(desired)
	var out []string
	for k, dv := range des {
		// A missing key is treated as the zero value: controllers omit unset fields.
		if !looseEqual(cur[k], dv) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func looseEqual(a, b any) bool {
	switch av := a.(type) {
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			// treat null and [] as equal
			return len(av) == 0 && b == nil
		}
		as, bs := make([]string, len(av)), make([]string, len(bv))
		for i := range av {
			as[i], bs[i] = scalarString(av[i]), scalarString(bv[i])
		}
		slices.Sort(as)
		slices.Sort(bs)
		return slices.Equal(as, bs)
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range bv {
			if !looseEqual(av[k], v) {
				return false
			}
		}
		return true
	case nil:
		if bl, ok := b.([]any); ok {
			return len(bl) == 0
		}
		return b == nil || b == "" || b == false || b == float64(0)
	default:
		return scalarString(a) == scalarString(b)
	}
}

func scalarString(v any) string {
	switch t := v.(type) {
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case map[string]any, []any:
		b, _ := json.Marshal(t)
		return string(b)
	default:
		return fmt.Sprint(t)
	}
}

// Merge returns a copy of base with every key of overlay set on top.
func Merge(base Object, overlays ...Object) Object {
	out := maps.Clone(base)
	if out == nil {
		out = Object{}
	}
	for _, o := range overlays {
		maps.Copy(out, o)
	}
	return out
}

// ListKeys names list fields whose elements are objects identified by a key
// field, e.g. {"radio_table": "radio", "port_overrides": "port_idx"}. Desired
// elements are matched to current ones by that key: only the fields they set
// are compared and merged, and current elements they don't mention are kept.
type ListKeys map[string]string

// DiffKeyed is Diff with keyed lists compared element by element.
func DiffKeyed(current, desired Object, keys ListKeys) []string {
	if len(keys) == 0 {
		return Diff(current, desired)
	}
	cur, des := Normalize(current), Normalize(desired)
	plain := Object{}
	var out []string
	for k, dv := range des {
		key, keyed := keys[k]
		if !keyed {
			plain[k] = dv
			continue
		}
		if !keyedSubset(cur[k], dv, key) {
			out = append(out, k)
		}
	}
	out = append(out, Diff(cur, plain)...)
	sort.Strings(out)
	return out
}

// MergeKeyed is Merge with keyed lists merged element by element.
func MergeKeyed(base Object, keys ListKeys, overlays ...Object) Object {
	out := Merge(Normalize(base))
	for _, o := range overlays {
		for k, v := range Normalize(o) {
			if key, keyed := keys[k]; keyed {
				out[k] = mergeList(out[k], v, key)
			} else {
				out[k] = v
			}
		}
	}
	return out
}

// MergeObjects merges the object-valued fields named in fields key by key:
// for each, the result holds current's keys with merged's on top, so keys the
// controller adds to a nested object (and the operator doesn't set) survive an
// update. merged is the shallow merge of current and the desired fields.
func MergeObjects(current, merged Object, fields []string) Object {
	if len(fields) == 0 {
		return merged
	}
	cur := Normalize(current)
	out := maps.Clone(merged)
	for _, f := range fields {
		c, cok := cur[f].(map[string]any)
		m, mok := out[f].(map[string]any)
		if !cok || !mok {
			continue
		}
		n := maps.Clone(c)
		maps.Copy(n, m)
		out[f] = n
	}
	return out
}

func elems(v any) []map[string]any {
	l, _ := v.([]any)
	out := make([]map[string]any, 0, len(l))
	for _, e := range l {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func find(list []map[string]any, key string, val any) map[string]any {
	for _, e := range list {
		if scalarString(e[key]) == scalarString(val) {
			return e
		}
	}
	return nil
}

func keyedSubset(current, desired any, key string) bool {
	cur := elems(current)
	for _, d := range elems(desired) {
		c := find(cur, key, d[key])
		if c == nil || !looseEqual(c, d) {
			return false
		}
	}
	return true
}

func mergeList(current, desired any, key string) []any {
	cur := elems(current)
	out := make([]any, 0, len(cur))
	used := map[string]bool{}
	for _, c := range cur {
		e := maps.Clone(c)
		if d := find(elems(desired), key, c[key]); d != nil {
			maps.Copy(e, d)
			used[scalarString(c[key])] = true
		}
		out = append(out, e)
	}
	for _, d := range elems(desired) {
		if !used[scalarString(d[key])] {
			out = append(out, maps.Clone(d))
		}
	}
	return out
}
