package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Carried arguments: a monitor's call is its own, and an argument of it may
// take its value from what the last look read. carry maps an argument to a
// path in the whole result (not the part path compares), the path syntax
// of path. A source that tells what came after a position, and gives the
// position it reached, then loses nothing between two looks, whatever
// happened in between (the source restarted, moved, was down a day):
// {"after": "position"} gives at each look the position the last one read.
// Nothing here knows a source: the names are the monitor's, as its
// arguments are.
//
// The first look, with nothing read yet, sends the argument as args has it,
// or not at all. A look that reads no value at the path keeps the last one.
// A carried value is data from the source, sent back to it only: the
// user's yes on the monitor shows which argument is carried and from where,
// and each look is checked with the arguments it sends (monitorWhy).

const (
	monitorCarryMax      = 4    // carried arguments
	monitorCarryValueMax = 2000 // characters of a carried value
)

var monitorArgNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

// checkCarry checks the carried arguments of a spec.
func (s *monitorSpec) checkCarry() error {
	if len(s.Carry) == 0 {
		s.Carry = nil
		return nil
	}
	if len(s.Carry) > monitorCarryMax {
		return fmt.Errorf("carry: %d arguments at most", monitorCarryMax)
	}
	for arg, path := range s.Carry {
		path = strings.TrimSpace(path)
		if !monitorArgNameRe.MatchString(arg) {
			return fmt.Errorf("carry: %q is not an argument's name", arg)
		}
		if path == "" || len(path) > monitorPathMax {
			return fmt.Errorf("carry: %s needs a path in the result, at most %d characters", arg, monitorPathMax)
		}
		if _, err := parsePath(path); err != nil {
			return fmt.Errorf("carry: %s: %v", arg, err)
		}
		s.Carry[arg] = path
	}
	return nil
}

// withCarried is the call a look makes: the spec's arguments, each carried
// one set to what the last look read, when it read one.
func (s monitorSpec) withCarried(st monitorLook) monitorSpec {
	if len(s.Carry) == 0 || len(st.Carried) == 0 {
		return s
	}
	args := make(map[string]any, len(s.Args)+len(st.Carried))
	for k, v := range s.Args {
		args[k] = v
	}
	for arg := range s.Carry {
		if v, ok := st.Carried[arg]; ok {
			args[arg] = v
		}
	}
	s.Args = args
	return s
}

// noteCarried keeps what a look read at each carried path, for the next
// look; a path that reads nothing keeps the last value.
func noteCarried(s monitorSpec, st *monitorLook, whole any) error {
	var errs []error
	for arg, path := range s.Carry {
		v, err := extract(whole, path)
		if err != nil || v == nil {
			continue
		}
		switch v.(type) {
		case string, float64, bool:
		default:
			v = valueText(v)
		}
		if len(valueText(v)) > monitorCarryValueMax {
			errs = append(errs, fmt.Errorf("carry: %s read more than %d characters at %s: kept the last value", arg, monitorCarryValueMax, path))
			continue
		}
		if st.Carried == nil {
			st.Carried = map[string]any{}
		}
		st.Carried[arg] = v
	}
	return errors.Join(errs...)
}

// resourceURI is the URI a resource is read at: its arguments, if any, in
// its query, as a URI template's form-style query ({?after}) expands them.
func resourceURI(uri string, args map[string]any) string {
	if len(args) == 0 {
		return uri
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	q := make([]string, 0, len(keys))
	for _, k := range keys {
		v, ok := args[k].(string)
		if !ok {
			v = valueText(args[k])
		}
		q = append(q, url.QueryEscape(k)+"="+url.QueryEscape(v))
	}
	sep := "?"
	if strings.Contains(uri, "?") {
		sep = "&"
	}
	return uri + sep + strings.Join(q, "&")
}

// scalarArgs tells whether every argument is a string, a number or a
// boolean, as a resource's query holds them.
func scalarArgs(args map[string]any) bool {
	return !slices.ContainsFunc(mapValues(args), func(v any) bool {
		switch v.(type) {
		case string, float64, int, bool:
			return false
		}
		return true
	})
}

func mapValues(m map[string]any) []any {
	out := make([]any, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// carryText is what the card and the monitor's page say of its carried
// arguments: each argument and the path it takes its value from.
func (s monitorSpec) carryText() string {
	args := make([]string, 0, len(s.Carry))
	for arg := range s.Carry {
		args = append(args, arg)
	}
	sort.Strings(args)
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, arg+" ← "+s.Carry[arg])
	}
	return strings.Join(parts, ", ")
}
