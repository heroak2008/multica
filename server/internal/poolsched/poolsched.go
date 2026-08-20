// Package poolsched is the W5 runtime-pool matcher: a pure-function package
// that turns a task's runtime_selector plus a snapshot of runtime candidates
// into a deterministic best-first ordering. W6's ClaimPoolTask query feeds it
// rows; the claim path walks the result and attempts a claim per candidate.
//
// It has no I/O and no knowledge of tasks or leases. Everything it needs is
// carried in by the caller — which is what keeps the matching rules testable
// as a plain table and keeps the SQL side free of duplicated constraint logic.
//
// NOT server/internal/scheduler: that path is the existing cron/autopilot job
// scheduler (manager.go, jobs_*.go, spec.go) and keeps its name. This package
// is the runtime-pool matcher the plan's W5 card describes, renamed to avoid
// the collision. W7's TaskScheduler interface work will extend that existing
// package, not this one.
package poolsched

import (
	"time"
)

// RuntimeSelector is the JSON document stored in agent_task_queue.runtime_selector.
// A zero selector (or an absent document) means "any online runtime in the
// default pool that is not full" — matching the pre-pool behavior where every
// runtime effectively lived in pool 'default'.
type RuntimeSelector struct {
	// Pool the runtime must belong to. Empty means 'default' (the column
	// default both in agent_task_queue.pool and agent_runtime.pool).
	Pool string `json:"pool,omitempty"`
	// Requires are the hard constraints; violating any one excludes the
	// runtime regardless of score.
	Requires SelectorRequires `json:"requires,omitempty"`
	// Prefers are soft hints (no runtime is excluded for ignoring them).
	// v1 only recognizes the fixed hints below; unknown values are carried
	// through untouched so W6 can attach real affinity data without a
	// selector-format migration.
	Prefers []string `json:"prefers,omitempty"`
}

// SelectorRequires holds the hard-constraint half of a RuntimeSelector.
type SelectorRequires struct {
	// Labels must be a subset of the runtime's labels, with equal values.
	Labels map[string]string `json:"labels,omitempty"`
	// Tools maps a tool name to a version constraint:
	//
	//   "true"   — the tool must be present (any version, or present with an
	//              unknown version)
	//   "21"     — shorthand for an exact major-version match
	//   "=21"    — exact
	//   ">=21", ">21", "<22" — simplified ordered comparison, segments
	//              compared numerically (major[.minor[.patch]])
	//
	// A runtime advertising the tool as true (present, version unknown)
	// satisfies only the "true" constraint: any version-bounded constraint
	// reads as NOT satisfied, per the W2 delivery report's semantics — the
	// scheduler must not guess a version it cannot see.
	Tools map[string]string `json:"tools,omitempty"`
	// Actions must all appear among the runtime's advertised actions
	// (daemon capabilities document "actions", default {"code-edit","test"}).
	Actions []string `json:"actions,omitempty"`
	// OS, when set, must equal the runtime's labels["os"] exactly.
	OS string `json:"os,omitempty"`
	// Arch, when set, must equal the runtime's labels["arch"] exactly.
	Arch string `json:"arch,omitempty"`
}

// Soft-preference hint values recognized by v1 scoring. They are compared
// after case-folding so a hand-written selector still works.
const (
	// PreferWorkspaceCache boosts a runtime believed to hold a warm checkout.
	// Real affinity data arrives with W6; v1 applies a fixed constant.
	PreferWorkspaceCache = "workspace_cache"
)

// RuntimeCandidate mirrors one row of W3's ListAgentRuntimesWithOccupancy plus
// the decoded labels/capabilities documents. Callers outside tests build it
// with CandidateFromRow.
type RuntimeCandidate struct {
	RuntimeID string
	// Pool is the runtime's pool; empty never occurs for DB rows (the column
	// is NOT NULL DEFAULT 'default') but normalizes to 'default' anyway.
	Pool   string
	Status string // online | offline | draining
	// Labels is agent_runtime.labels decoded; nil-safe everywhere.
	Labels map[string]string
	// Tools is the capabilities document's "tools" object: a version string
	// ("2.43.0") or true (present, version unknown). Absent = not installed.
	Tools map[string]any
	// Actions is the capabilities document's "actions" array.
	Actions          []string
	MaxConcurrency   int
	CurrentOccupancy int
	// CreatedAt breaks score ties so the ordering is a function of the input
	// alone. It is agent_runtime.created_at, not last_seen_at: registration
	// order is stable across heartbeats, liveness is not.
	CreatedAt time.Time
}

// ScoredCandidate is one matcher output row.
type ScoredCandidate struct {
	Candidate RuntimeCandidate
	Score     float64
	// Reasons names the soft factors that contributed, for audit and debug
	// output. Hard-constraint filtering is not represented here — a filtered
	// runtime simply does not appear.
	Reasons []string
}
