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
