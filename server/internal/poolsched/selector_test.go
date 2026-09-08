package poolsched

import "testing"

func TestParseRuntimeSelector(t *testing.T) {
	tests := []struct {
		name    string
		raw     []byte
		want    RuntimeSelector
		wantErr bool
	}{
		{
			name: "nil input yields zero selector",
			raw:  nil,
			want: RuntimeSelector{},
		},
		{
			name: "empty input yields zero selector",
			raw:  []byte{},
			want: RuntimeSelector{},
		},
		{
			name: "empty object yields zero selector",
			raw:  []byte("{}"),
			want: RuntimeSelector{},
		},
		{
			name: "null yields zero selector",
			raw:  []byte("null"),
			want: RuntimeSelector{},
		},
		{
			name: "whitespace-only input yields zero selector",
			raw:  []byte("   "),
			want: RuntimeSelector{},
		},
		{
			name: "full selector round-trips",
			raw:  []byte(`{"pool":"gpu","requires":{"labels":{"gpu":"a100"},"tools":{"git":">=2.43"},"actions":["code-edit"],"os":"linux","arch":"arm64"},"prefers":["workspace_cache","us"]}`),
			want: RuntimeSelector{
				Pool: "gpu",
				Requires: SelectorRequires{
					Labels:  map[string]string{"gpu": "a100"},
					Tools:   map[string]string{"git": ">=2.43"},
					Actions: []string{"code-edit"},
					OS:      "linux",
					Arch:    "arm64",
				},
				Prefers: []string{"workspace_cache", "us"},
			},
		},
		{
			name:    "invalid JSON errors",
			raw:     []byte(`{"pool":`),
			wantErr: true,
		},
		{
			name:    "selector must be an object, not an array",
			raw:     []byte(`["gpu"]`),
			wantErr: true,
		},
		{
			name:    "selector must be an object, not a string",
			raw:     []byte(`"gpu"`),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRuntimeSelector(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseRuntimeSelector(%q) = %+v, want error", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRuntimeSelector(%q) error: %v", tt.raw, err)
			}
			if got.Pool != tt.want.Pool || got.Prefers == nil && tt.want.Prefers != nil {
				t.Fatalf("ParseRuntimeSelector(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
			if len(got.Requires.Labels) != len(tt.want.Requires.Labels) ||
				len(got.Requires.Tools) != len(tt.want.Requires.Tools) ||
				len(got.Requires.Actions) != len(tt.want.Requires.Actions) ||
				got.Requires.OS != tt.want.Requires.OS ||
				got.Requires.Arch != tt.want.Requires.Arch ||
				len(got.Prefers) != len(tt.want.Prefers) {
				t.Fatalf("ParseRuntimeSelector(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
			for k, v := range tt.want.Requires.Labels {
				if got.Requires.Labels[k] != v {
					t.Fatalf("labels[%q] = %q, want %q", k, got.Requires.Labels[k], v)
				}
			}
			for k, v := range tt.want.Requires.Tools {
				if got.Requires.Tools[k] != v {
					t.Fatalf("tools[%q] = %q, want %q", k, got.Requires.Tools[k], v)
				}
			}
			for i, v := range tt.want.Requires.Actions {
				if got.Requires.Actions[i] != v {
					t.Fatalf("actions[%d] = %q, want %q", i, got.Requires.Actions[i], v)
				}
			}
			for i, v := range tt.want.Prefers {
				if got.Prefers[i] != v {
					t.Fatalf("prefers[%d] = %q, want %q", i, got.Prefers[i], v)
				}
			}
		})
	}
}

func TestSelectorPool(t *testing.T) {
	tests := []struct {
		name string
		sel  RuntimeSelector
		want string
	}{
		{name: "zero selector", sel: RuntimeSelector{}, want: "default"},
		{name: "explicit empty pool", sel: RuntimeSelector{Pool: ""}, want: "default"},
		{name: "pinned pool", sel: RuntimeSelector{Pool: "gpu"}, want: "gpu"},
		{name: "requires only", sel: RuntimeSelector{Requires: SelectorRequires{OS: "linux"}}, want: "default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SelectorPool(tt.sel); got != tt.want {
				t.Fatalf("SelectorPool(%+v) = %q, want %q", tt.sel, got, tt.want)
			}
		})
	}
}
