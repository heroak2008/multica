package poolsched

import (
	"encoding/json"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// capabilitiesDocument mirrors the daemon's capabilities JSON
// (internal/daemon/capability_probe.go: {"tools":{...},"actions":[...]}).
// Decoding here rather than importing the daemon package keeps poolsched free
// of daemon-side dependencies (exec, config, probes).
type capabilitiesDocument struct {
	Tools   map[string]any `json:"tools"`
	Actions []string       `json:"actions"`
}

// labelsDocument mirrors agent_runtime.labels (map[string]string).
type labelsDocument map[string]string

// CandidateFromRow adapts one ListAgentRuntimesWithOccupancyRow (W3) into a
// RuntimeCandidate — the entire seam between the DB read and the matcher. It
// never fails: a malformed or non-object labels/capabilities document decodes
// to empty, and a runtime with no advertised capabilities simply matches no
// tool/action-constrained selector (never a runtime that must be matched).
// W6 calls this per row before handing the slice to Match.
func CandidateFromRow(row db.ListAgentRuntimesWithOccupancyRow) RuntimeCandidate {
	cand := RuntimeCandidate{
		RuntimeID:        row.ID.String(),
		Pool:             poolOrDefault(row.Pool),
		Status:           row.Status,
		MaxConcurrency:   int(row.MaxConcurrency),
		CurrentOccupancy: int(row.CurrentOccupancy),
	}
	if row.CreatedAt.Valid {
		cand.CreatedAt = row.CreatedAt.Time
	}
	if len(row.Labels) > 0 {
		var labels labelsDocument
		if err := json.Unmarshal(row.Labels, &labels); err == nil {
			cand.Labels = labels
		}
	}
	if len(row.Capabilities) > 0 {
		var doc capabilitiesDocument
		if err := json.Unmarshal(row.Capabilities, &doc); err == nil {
			cand.Tools = doc.Tools
			cand.Actions = doc.Actions
		}
	}
	return cand
}

// poolOrDefault normalizes a row's pool to DefaultPool. The column is NOT NULL
// DEFAULT 'default', so the fallback only guards a zero-value row a test or
// future query variant might hand us.
func poolOrDefault(pool string) string {
	if pool == "" {
		return DefaultPool
	}
	return pool
}
