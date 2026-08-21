package poolsched

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestMergedLabels pins the W11 overlay semantics: business attributes are
// operator intent and beat the daemon-advertised machine attributes on a key
// conflict, while disjoint keys from both layers survive.
func TestMergedLabels(t *testing.T) {
	tests := []struct {
		name     string
		machine  map[string]string
		business map[string]string
		want     map[string]string
	}{
		{
			name:     "both empty stays nil",
			machine:  nil,
			business: nil,
			want:     nil,
		},
		{
			name:     "machine only",
			machine:  map[string]string{"os": "linux"},
			business: nil,
			want:     map[string]string{"os": "linux"},
		},
		{
			name:     "business only",
			machine:  nil,
			business: map[string]string{"team": "payments"},
			want:     map[string]string{"team": "payments"},
		},
		{
			name:     "business wins on key conflict",
			machine:  map[string]string{"region": "us", "os": "linux"},
			business: map[string]string{"region": "eu"},
			want:     map[string]string{"region": "eu", "os": "linux"},
		},
		{
			name:     "disjoint keys merge",
			machine:  map[string]string{"arch": "arm64"},
			business: map[string]string{"cost_center": "cc-1"},
			want:     map[string]string{"arch": "arm64", "cost_center": "cc-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MergedLabels(tt.machine, tt.business)
			if len(got) != len(tt.want) {
				t.Fatalf("MergedLabels = %v, want %v", got, tt.want)
			}
			for k, want := range tt.want {
				if got[k] != want {
					t.Fatalf("MergedLabels[%q] = %q, want %q", k, got[k], want)
				}
			}
		})
	}
}

// TestCandidateFromRowMergesBusinessLabels pins the W5 consumption contract:
// a runtime's candidate labels are the machine labels overlaid with the
// server-owned business labels, so a selector's requires.labels matches
// either layer without knowing which one carries the key.
func TestCandidateFromRowMergesBusinessLabels(t *testing.T) {
	row := db.ListAgentRuntimesWithOccupancyRow{
		ID:             pgtype.UUID{Bytes: [16]byte{0x0b}, Valid: true},
		Pool:           "gpu",
		Status:         "online",
		Labels:         []byte(`{"gpu":"a100","region":"us"}`),
		BusinessLabels: []byte(`{"region":"eu","team":"payments"}`),
		MaxConcurrency: 2,
	}
	cand := CandidateFromRow(row)
	want := map[string]string{"gpu": "a100", "region": "eu", "team": "payments"}
	if len(cand.Labels) != len(want) {
		t.Fatalf("Labels = %v, want %v", cand.Labels, want)
	}
	for k, v := range want {
		if cand.Labels[k] != v {
			t.Fatalf("Labels[%q] = %q, want %q", k, cand.Labels[k], v)
		}
	}

	// A selector requiring a business-only label must match this runtime.
	sel, err := ParseRuntimeSelector([]byte(`{"pool":"gpu","requires":{"labels":{"team":"payments","region":"eu"}}}`))
	if err != nil {
		t.Fatalf("ParseRuntimeSelector: %v", err)
	}
	if got := Match(sel, []RuntimeCandidate{cand}); len(got) != 1 {
		t.Fatalf("Match() = %d candidates, want 1 (business labels must participate)", len(got))
	}
}

// TestCandidateFromRowDegenerateBusinessLabels: a malformed business_labels
// document must never break the candidate — machine labels survive and the
// row still matches, mirroring the labels/capabilities decode contract.
func TestCandidateFromRowDegenerateBusinessLabels(t *testing.T) {
	cand := CandidateFromRow(db.ListAgentRuntimesWithOccupancyRow{
		ID:             pgtype.UUID{Valid: true},
		Pool:           "default",
		Status:         "online",
		Labels:         []byte(`{"os":"linux"}`),
		BusinessLabels: []byte(`["not","an","object"]`),
	})
	if len(cand.Labels) != 1 || cand.Labels["os"] != "linux" {
		t.Fatalf("Labels = %v, want only the machine labels", cand.Labels)
	}
}
