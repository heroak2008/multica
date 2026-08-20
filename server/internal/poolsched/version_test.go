package poolsched

import "testing"

// TestToolConstraintMatrix pins the selector-vs-advertised comparison rules,
// including the W2 semantics for "true" (present, version unknown).
func TestToolConstraintMatrix(t *testing.T) {
	tests := []struct {
		name       string
		constraint string
		advertised any
		want       bool
	}{
		// "21" vs true — version-bounded constraint never satisfied by an
		// unknown version.
		{name: `bare "21" vs true`, constraint: "21", advertised: true, want: false},
		{name: `"=21" vs true`, constraint: "=21", advertised: true, want: false},
		{name: `">=21" vs true`, constraint: ">=21", advertised: true, want: false},
		{name: `">21" vs true`, constraint: ">21", advertised: true, want: false},
		{name: `"<22" vs true`, constraint: "<22", advertised: true, want: false},
		// "21" vs "21.2.0" — bare constraint pins the major only.
		{name: `"21" vs "21.2.0"`, constraint: "21", advertised: "21.2.0", want: true},
		{name: `"21" vs "20.9.0"`, constraint: "21", advertised: "20.9.0", want: false},
		{name: `"21" vs "22.0.0"`, constraint: "21", advertised: "22.0.0", want: false},
		{name: `"21" vs "21"`, constraint: "21", advertised: "21", want: true},
		{name: `"21" vs "21.0"`, constraint: "21", advertised: "21.0", want: true},
		// "=21" is exact on major.
		{name: `"=21" vs "21.9.9"`, constraint: "=21", advertised: "21.9.9", want: true},
		{name: `"=21" vs "22"`, constraint: "=21", advertised: "22", want: false},
		// Minor precision narrows the exact match.
		{name: `"=21.2" vs "21.2.9"`, constraint: "=21.2", advertised: "21.2.9", want: true},
		{name: `"=21.2" vs "21.3.0"`, constraint: "=21.2", advertised: "21.3.0", want: false},
		{name: `"=21.2.0" vs "21.2.0"`, constraint: "=21.2.0", advertised: "21.2.0", want: true},
		{name: `"=21.2.0" vs "21.2.1"`, constraint: "=21.2.0", advertised: "21.2.1", want: false},
		// ">21" vs "21.0.0" — strictly greater required.
		{name: `">21" vs "21.0.0"`, constraint: ">21", advertised: "21.0.0", want: false},
		{name: `">21" vs "21.0.1"`, constraint: ">21", advertised: "21.0.1", want: true},
		{name: `">21" vs "22.0.0"`, constraint: ">21", advertised: "22.0.0", want: true},
		{name: `">21" vs "20.5.0"`, constraint: ">21", advertised: "20.5.0", want: false},
		// ">=21" vs "21.2.0".
		{name: `">=21" vs "21.2.0"`, constraint: ">=21", advertised: "21.2.0", want: true},
		{name: `">=21" vs "21.0.0"`, constraint: ">=21", advertised: "21.0.0", want: true},
		{name: `">=21" vs "20.9.9"`, constraint: ">=21", advertised: "20.9.9", want: false},
		{name: `">=21.2" vs "21.1.9"`, constraint: ">=21.2", advertised: "21.1.9", want: false},
		{name: `">=21.2" vs "21.2.0"`, constraint: ">=21.2", advertised: "21.2.0", want: true},
		// "<22" vs "21.9.9".
		{name: `"<22" vs "21.9.9"`, constraint: "<22", advertised: "21.9.9", want: true},
		{name: `"<22" vs "22.0.0"`, constraint: "<22", advertised: "22.0.0", want: false},
		{name: `"<22" vs "23.1.0"`, constraint: "<22", advertised: "23.1.0", want: false},
		{name: `"<22.0.1" vs "22.0.0"`, constraint: "<22.0.1", advertised: "22.0.0", want: true},
		// "true" matches any advertised form (version or true).
		{name: `"true" vs true`, constraint: "true", advertised: true, want: true},
		{name: `"TRUE" vs true`, constraint: "TRUE", advertised: true, want: true},
		{name: `"true" vs "2.43.0"`, constraint: "true", advertised: "2.43.0", want: true},
		{name: `"true" vs "0.1"`, constraint: "true", advertised: "0.1", want: true},
		// Missing tool never satisfies anything.
		{name: `"true" vs missing`, constraint: "true", advertised: nil, want: false},
		{name: `"21" vs missing`, constraint: "21", advertised: nil, want: false},
		{name: `">=21" vs missing`, constraint: ">=21", advertised: nil, want: false},
		// Malformed constraints fail closed.
		{name: "empty constraint", constraint: "", advertised: "21.0.0", want: false},
		{name: "whitespace constraint", constraint: "   ", advertised: "21.0.0", want: false},
		{name: "garbage constraint", constraint: "latest", advertised: "21.0.0", want: false},
		{name: "constraint with operator prefix and garbage", constraint: ">=latest", advertised: "21.0.0", want: false},
		{name: "negative version", constraint: ">=-1", advertised: "21.0.0", want: false},
		{name: "leading zero segment", constraint: ">=021", advertised: "21.0.0", want: false},
		{name: "four segments", constraint: ">=1.2.3.4", advertised: "1.2.3.4", want: false},
		{name: "empty version after operator", constraint: ">=", advertised: "21.0.0", want: false},
		{name: "trailing dot", constraint: "21.", advertised: "21.0.0", want: false},
		{name: "unparseable operator", constraint: "~>21", advertised: "21.0.0", want: false},
		{name: `"true" decorated with operator`, constraint: ">=true", advertised: true, want: false},
		// Unorderable advertised versions fail closed too.
		{name: `"true" vs "latest"`, constraint: "true", advertised: "latest", want: true},
		{name: `">=21" vs "latest"`, constraint: ">=21", advertised: "latest", want: false},
		{name: `">=21" vs "v21.2.0"`, constraint: ">=21", advertised: "v21.2.0", want: false},
		// Numeric non-bool advertised values (JSON number) are not versions.
		{name: `">=21" vs 21 (number)`, constraint: ">=21", advertised: 21, want: false},
		{name: `"true" vs 21 (number)`, constraint: "true", advertised: 21, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolSatisfied(tt.constraint, tt.advertised); got != tt.want {
				t.Fatalf("toolSatisfied(%q, %v) = %v, want %v", tt.constraint, tt.advertised, got, tt.want)
			}
		})
	}
}

// TestCompareSegments pins the segment-wise comparison helper directly.
func TestCompareSegments(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"21", "21", 0},
		{"21", "21.0.0", 0},
		{"21.0", "21", 0},
		{"21", "20.9.9", 1},
		{"21", "22", -1},
		{"21.2", "21.10", -1}, // numeric, not lexicographic ("2" < "10")
		{"21.10", "21.2", 1},
		{"2.43.0", "2.9.9", 1},
		{"0.1", "0.0.1", 1},
	}
	for _, tt := range tests {
		if got := compareSegments(tt.a, tt.b); got != tt.want {
			t.Errorf("compareSegments(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

// TestToolAdvertisedCaseFolding pins tool-name lookup normalization.
func TestToolAdvertisedCaseFolding(t *testing.T) {
	tools := map[string]any{"Git": "2.43.0"}
	if v := toolAdvertised(tools, "git"); v != "2.43.0" {
		t.Fatalf(`toolAdvertised(tools, "git") = %v, want "2.43.0"`, v)
	}
	if v := toolAdvertised(tools, "docker"); v != nil {
		t.Fatalf(`toolAdvertised(tools, "docker") = %v, want nil`, v)
	}
	if v := toolAdvertised(nil, "git"); v != nil {
		t.Fatalf("toolAdvertised(nil, %q) = %v, want nil", "git", v)
	}
}
