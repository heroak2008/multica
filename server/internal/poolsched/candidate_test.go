package poolsched

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestCandidateFromRow(t *testing.T) {
	id := pgtype.UUID{Bytes: [16]byte{0x01}, Valid: true}
	created := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	row := db.ListAgentRuntimesWithOccupancyRow{
		ID: id,
		// Empty pool falls back to the default.
		Pool:             "",
		Status:           "online",
		Labels:           []byte(`{"gpu":"a100","region":"us","os":"linux","arch":"arm64"}`),
		Capabilities:     []byte(`{"tools":{"git":"2.43.0","docker":true},"actions":["code-edit","test","pr-create"]}`),
		MaxConcurrency:   3,
		CurrentOccupancy: 1,
		IsBusy:           false,
		CreatedAt:        pgtype.Timestamptz{Time: created, Valid: true},
	}

	cand := CandidateFromRow(row)
	if cand.RuntimeID != id.String() {
		t.Fatalf("RuntimeID = %q, want %q", cand.RuntimeID, id.String())
	}
	if cand.Pool != "default" {
		t.Fatalf("Pool = %q, want %q (NULL pool normalizes to default)", cand.Pool, "default")
	}
	if cand.Status != "online" {
		t.Fatalf("Status = %q", cand.Status)
	}
	for k, want := range map[string]string{"gpu": "a100", "region": "us", "os": "linux", "arch": "arm64"} {
		if cand.Labels[k] != want {
			t.Fatalf("labels[%q] = %q, want %q", k, cand.Labels[k], want)
		}
	}
	if cand.Tools["git"] != "2.43.0" || cand.Tools["docker"] != true {
		t.Fatalf("tools = %+v", cand.Tools)
	}
	if len(cand.Actions) != 3 || cand.Actions[2] != "pr-create" {
		t.Fatalf("actions = %v", cand.Actions)
	}
	if cand.MaxConcurrency != 3 || cand.CurrentOccupancy != 1 {
		t.Fatalf("concurrency fields = %d/%d", cand.CurrentOccupancy, cand.MaxConcurrency)
	}
	if !cand.CreatedAt.Equal(created) {
		t.Fatalf("CreatedAt = %v, want %v", cand.CreatedAt, created)
	}
}

func TestCandidateFromRowDegenerateDocuments(t *testing.T) {
	tests := []struct {
		name         string
		labels       []byte
		capabilities []byte
		check        func(t *testing.T, cand RuntimeCandidate)
	}{
		{
			name:         "nil documents decode to empty",
			labels:       nil,
			capabilities: nil,
			check: func(t *testing.T, cand RuntimeCandidate) {
				if cand.Labels != nil || cand.Tools != nil || cand.Actions != nil {
					t.Fatalf("want nil documents, got %+v", cand)
				}
			},
		},
		{
			name:         "invalid JSON decodes to empty, not an error",
			labels:       []byte(`{"gpu":`),
			capabilities: []byte(`not json`),
			check: func(t *testing.T, cand RuntimeCandidate) {
				if cand.Labels != nil || cand.Tools != nil || cand.Actions != nil {
					t.Fatalf("want nil documents, got %+v", cand)
				}
			},
		},
		{
			name:         "non-object documents decode to empty",
			labels:       []byte(`["gpu"]`),
			capabilities: []byte(`"nope"`),
			check: func(t *testing.T, cand RuntimeCandidate) {
				if cand.Labels != nil || cand.Tools != nil || cand.Actions != nil {
					t.Fatalf("want nil documents, got %+v", cand)
				}
			},
		},
		{
			name:         "empty capabilities document has no tools",
			labels:       []byte(`{}`),
			capabilities: []byte(`{}`),
			check: func(t *testing.T, cand RuntimeCandidate) {
				if len(cand.Labels) != 0 || cand.Tools != nil || cand.Actions != nil {
					t.Fatalf("want empty documents, got %+v", cand)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cand := CandidateFromRow(db.ListAgentRuntimesWithOccupancyRow{
				ID:               pgtype.UUID{Valid: true},
				Pool:             "gpu",
				Status:           "draining",
				Labels:           tt.labels,
				Capabilities:     tt.capabilities,
				MaxConcurrency:   2,
				CurrentOccupancy: 0,
			})
			if cand.Pool != "gpu" || cand.Status != "draining" {
				t.Fatalf("row mapping = %+v", cand)
			}
			tt.check(t, cand)
		})
	}
}

// TestCandidateFromRowFeedsMatch is the W6 integration contract: rows from W3's
// occupancy query flow through CandidateFromRow into Match unchanged.
func TestCandidateFromRowFeedsMatch(t *testing.T) {
	created := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	rows := []db.ListAgentRuntimesWithOccupancyRow{
		{
			ID:               pgtype.UUID{Bytes: [16]byte{0x02}, Valid: true},
			Pool:             "gpu",
			Status:           "online",
			Labels:           []byte(`{"gpu":"a100"}`),
			Capabilities:     []byte(`{"tools":{"docker":true},"actions":["code-edit"]}`),
			MaxConcurrency:   2,
			CurrentOccupancy: 0,
			CreatedAt:        pgtype.Timestamptz{Time: created, Valid: true},
		},
		{
			ID:               pgtype.UUID{Bytes: [16]byte{0x03}, Valid: true},
			Pool:             "gpu",
			Status:           "online",
			Labels:           []byte(`{"gpu":"h100"}`),
			Capabilities:     []byte(`{"tools":{},"actions":["code-edit"]}`),
			MaxConcurrency:   2,
			CurrentOccupancy: 1,
			CreatedAt:        pgtype.Timestamptz{Time: created.Add(time.Second), Valid: true},
		},
		{
			ID:               pgtype.UUID{Bytes: [16]byte{0x04}, Valid: true},
			Pool:             "gpu",
			Status:           "draining",
			Labels:           []byte(`{"gpu":"a100"}`),
			Capabilities:     []byte(`{"tools":{"docker":"25.0.0"},"actions":["code-edit"]}`),
			MaxConcurrency:   2,
			CurrentOccupancy: 0,
			CreatedAt:        pgtype.Timestamptz{Time: created.Add(2 * time.Second), Valid: true},
		},
	}
	candidates := make([]RuntimeCandidate, 0, len(rows))
	for _, r := range rows {
		candidates = append(candidates, CandidateFromRow(r))
	}
	sel, err := ParseRuntimeSelector([]byte(`{"pool":"gpu","requires":{"labels":{"gpu":"a100"},"tools":{"docker":"true"}}}`))
	if err != nil {
		t.Fatalf("ParseRuntimeSelector: %v", err)
	}
	got := ids(Match(sel, candidates))
	if len(got) != 1 {
		t.Fatalf("Match() = %v, want exactly the first row", got)
	}
	if got[0] != rows[0].ID.String() {
		t.Fatalf("Match()[0] = %v, want %v", got[0], rows[0].ID.String())
	}
}
