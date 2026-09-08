package poolsched

import (
	"strconv"
	"strings"
)

// versionConstraint is one parsed selector tool constraint.
type versionConstraint struct {
	// requireVersion distinguishes "true" (presence only) from a
	// version-bounded constraint.
	requireVersion bool
	op             constraintOp
	// segments is the constraint's dotted numeric version, 1-3 segments
	// (major[.minor[.patch]]).
	segments []int
}

type constraintOp string

const (
	opExact    constraintOp = "="
	opAtLeast  constraintOp = ">="
	opGreater  constraintOp = ">"
	opLessThan constraintOp = "<"
)

// parseSegments parses a dotted numeric version of 1-3 segments. Leading zeros
// ("021") and non-numeric segments are rejected: they cannot be ordered
// numerically, and accepting them would silently change comparisons.
func parseSegments(v string) ([]int, bool) {
	if v == "" {
		return nil, false
	}
	parts := strings.Split(v, ".")
	if len(parts) > 3 {
		return nil, false
	}
	segments := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || (len(p) > 1 && p[0] == '0') {
			return nil, false
		}
		segments = append(segments, n)
	}
	return segments, true
}

// parseVersionConstraint parses a selector tool value. A parse failure
// (unknown operator, empty or non-numeric version, leading zeros, more than
// three segments) yields ok=false, which toolSatisfied treats as NOT
// satisfied — a malformed constraint must never widen into "match anything".
func parseVersionConstraint(value string) (versionConstraint, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return versionConstraint{}, false
	}
	// "true" (any casing) only in its bare form: "true" prefixed with an
	// operator is a version literal and must not parse.
	if strings.EqualFold(v, "true") {
		return versionConstraint{}, true
	}
	c := versionConstraint{requireVersion: true}
	switch {
	case strings.HasPrefix(v, ">="):
		c.op = opAtLeast
		v = v[2:]
	case strings.HasPrefix(v, ">"):
		c.op = opGreater
		v = v[1:]
	case strings.HasPrefix(v, "<"):
		c.op = opLessThan
		v = v[1:]
	case strings.HasPrefix(v, "="):
		c.op = opExact
		v = v[1:]
	default:
		// "21" is shorthand for an exact major match, per the selector
		// contract in selector.go's Tools field comment.
		c.op = opExact
	}
	segments, ok := parseSegments(strings.TrimSpace(v))
	if !ok {
		return versionConstraint{}, false
	}
	c.segments = segments
	return c, true
}

// compareSegments compares dotted numeric versions segment by segment;
// missing trailing segments read as 0 ("21" == "21.0.0"). Returns -1, 0 or 1.
func compareSegments(a, b string) int {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return 0
}

// constraintVersion renders the parsed constraint back as a dotted version for
// compareSegments.
func constraintVersion(c versionConstraint) string {
	parts := make([]string, len(c.segments))
	for i, s := range c.segments {
		parts[i] = strconv.Itoa(s)
	}
	return strings.Join(parts, ".")
}

// prefixEqual reports whether version's leading segments equal the
// constraint's. This is the exact-match rule: "21" pins only the major, so it
// matches every 21.*.*, and "21.2.0" pins all three. Tool versions are
// advertised in full ("2.43.0"), so a major-only exact constraint that
// required 21.0.0 verbatim could never match a real runtime.
func prefixEqual(version string, segments []int) bool {
	parts := strings.Split(version, ".")
	for i, want := range segments {
		got := 0
		if i < len(parts) {
			got, _ = strconv.Atoi(parts[i])
		}
		if got != want {
			return false
		}
	}
	return true
}

// toolSatisfied reports whether the advertised value for one tool satisfies
// the selector's constraint. advertised is the capabilities-document value:
// nil (tool absent), a version string, or true (present, version unknown).
func toolSatisfied(constraint string, advertised any) bool {
	c, ok := parseVersionConstraint(constraint)
	if !ok {
		// Malformed constraint: conservatively unsatisfied.
		return false
	}
	if advertised == nil {
		return false // tool not installed
	}
	// The only presence-only constraint: any advertised form satisfies it.
	if !c.requireVersion {
		return true
	}
	version, isVersion := advertised.(string)
	if !isVersion {
		// true — present with an unknown version. A version-bounded
		// constraint is NOT satisfied: the matcher never guesses a version.
		return false
	}
	if _, ok := parseSegments(version); !ok {
		// Unorderable advertised version ("latest", "v21.2.0"): refuse the
		// match rather than treating it as 0.
		return false
	}
	switch c.op {
	case opExact:
		return prefixEqual(version, c.segments)
	case opAtLeast:
		return compareSegments(version, constraintVersion(c)) >= 0
	case opGreater:
		return compareSegments(version, constraintVersion(c)) > 0
	case opLessThan:
		return compareSegments(version, constraintVersion(c)) < 0
	}
	return false
}

// toolAdvertised returns the capabilities value for a tool name, falling back
// to a case-insensitive lookup so keys decoded from operator-edited JSONB are
// still found.
func toolAdvertised(tools map[string]any, name string) any {
	if v, ok := tools[name]; ok {
		return v
	}
	for k, v := range tools {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return nil
}
