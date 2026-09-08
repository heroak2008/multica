package poolsched

import (
	"sort"
	"strings"
)

// Soft-scoring weights (v1). Tuning happens here, not inside the scoring
// function. The split between weightIdle and weightQueue is deliberate:
// idle-ness is a reward for having capacity (bounded below by 0 once a runtime
// passes the busy filter) while queue pressure is an ongoing penalty for
// already-busy runtimes (a half-full runtime still ranks below an empty one
// even though neither is excluded). Keeping them as separate constants lets
// them move independently when real load data replaces this heuristic.
const (
	// weightIdle scales the free-capacity reward
	// (1 - occupancy/maxConcurrency).
	weightIdle = 1.0
	// weightAffinity is the fixed workspace_cache bonus. Real workdir
	// affinity (warm worktree for the task's repo) lands in W6; v1 awards a
	// constant so the plumbing is exercised end to end.
	weightAffinity = 0.5
	// weightRegion scales the region-affinity bonus: a selector whose
	// prefers list contains the runtime's labels["region"] value.
	weightRegion = 0.25
	// weightQueue scales the queue-pressure penalty
	// (occupancy/maxConcurrency).
	weightQueue = 0.5
)

// runtimeStatusOnline is the only status a pool task may be claimed by.
// 'draining' is deliberately excluded — the whole point of W3's drain state
// is that no new work lands on the runtime while existing tasks finish.
const runtimeStatusOnline = "online"

// Match filters candidates by the selector's hard constraints and returns the
// survivors scored and sorted best-first. It is a pure function of its inputs:
// equal scores are ordered by CreatedAt ascending, then RuntimeID, so the same
// snapshot always yields the same order (W6's claim loop depends on this to
// retry deterministically).
func Match(selector RuntimeSelector, candidates []RuntimeCandidate) []ScoredCandidate {
	matched := make([]ScoredCandidate, 0, len(candidates))
	for _, cand := range candidates {
		if !hardConstraintsSatisfied(selector, cand) {
			continue
		}
		score, reasons := score(selector, cand)
		matched = append(matched, ScoredCandidate{Candidate: cand, Score: score, Reasons: reasons})
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].Score != matched[j].Score {
			return matched[i].Score > matched[j].Score
		}
		if !matched[i].Candidate.CreatedAt.Equal(matched[j].Candidate.CreatedAt) {
			return matched[i].Candidate.CreatedAt.Before(matched[j].Candidate.CreatedAt)
		}
		return matched[i].Candidate.RuntimeID < matched[j].Candidate.RuntimeID
	})
	return matched
}

// hardConstraintsSatisfied reports whether every hard constraint holds.
// busy (CurrentOccupancy >= MaxConcurrency) is a hard exclusion, not a score
// penalty: a claim attempt against a full runtime can only fail.
func hardConstraintsSatisfied(selector RuntimeSelector, cand RuntimeCandidate) bool {
	// Pool equality, with empty normalizing to 'default' on both sides.
	if SelectorPool(selector) != runtimePool(cand) {
		return false
	}
	if cand.Status != runtimeStatusOnline {
		return false // offline and draining both excluded
	}
	if cand.MaxConcurrency <= 0 || cand.CurrentOccupancy >= cand.MaxConcurrency {
		return false
	}
	for k, want := range selector.Requires.Labels {
		if cand.Labels[k] != want {
			return false
		}
	}
	if selector.Requires.OS != "" && cand.Labels["os"] != selector.Requires.OS {
		return false
	}
	if selector.Requires.Arch != "" && cand.Labels["arch"] != selector.Requires.Arch {
		return false
	}
	if !actionsCovered(cand.Actions, selector.Requires.Actions) {
		return false
	}
	for name, constraint := range selector.Requires.Tools {
		if !toolSatisfied(constraint, toolAdvertised(cand.Tools, name)) {
			return false
		}
	}
	return true
}

// runtimePool normalizes a candidate's pool the same way SelectorPool does for
// the selector side, so a hand-built candidate without a pool still lands in
// 'default'.
func runtimePool(cand RuntimeCandidate) string {
	if cand.Pool == "" {
		return DefaultPool
	}
	return cand.Pool
}

// actionsCovered reports whether every required action is advertised.
func actionsCovered(advertising, required []string) bool {
	if len(required) == 0 {
		return true
	}
	have := make(map[string]struct{}, len(advertising))
	for _, a := range advertising {
		have[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
	}
	for _, a := range required {
		if _, ok := have[strings.ToLower(strings.TrimSpace(a))]; !ok {
			return false
		}
	}
	return true
}

// score computes the soft score for a candidate that already passed the hard
// filter, along with the human-readable factors that contributed. Each factor
// is counted at most once even if the prefers list repeats it — "contains"
// means presence, not multiplicity.
func score(selector RuntimeSelector, cand RuntimeCandidate) (float64, []string) {
	var (
		total     float64
		reasons   []string
		affinity  bool
		regionHit bool
	)
	ratio := loadRatio(cand)
	if free := 1 - ratio; free > 0 {
		total += weightIdle * free
		reasons = append(reasons, "idle")
	}
	if queue := weightQueue * ratio; queue > 0 {
		total -= queue
		reasons = append(reasons, "queue_pressure")
	}
	for _, p := range selector.Prefers {
		switch {
		case strings.EqualFold(strings.TrimSpace(p), PreferWorkspaceCache):
			if !affinity {
				affinity = true
				total += weightAffinity
				reasons = append(reasons, "affinity:"+PreferWorkspaceCache)
			}
		case regionMatches(cand, p) && !regionHit:
			regionHit = true
			total += weightRegion
			reasons = append(reasons, "region:"+cand.Labels["region"])
		}
	}
	return total, reasons
}

// loadRatio returns occupancy/maxConcurrency, clamped to [0,1]. Callers only
// reach it after the busy filter, so the clamp is belt-and-braces for
// hand-built candidates.
func loadRatio(cand RuntimeCandidate) float64 {
	if cand.MaxConcurrency <= 0 {
		return 0
	}
	ratio := float64(cand.CurrentOccupancy) / float64(cand.MaxConcurrency)
	if ratio < 0 {
		return 0
	}
	if ratio > 1 {
		return 1
	}
	return ratio
}

// regionMatches reports whether a prefers entry equals the candidate's region
// label (case-folded). The full prefers entry is matched (not a "region:x"
// prefix form), matching the W5 brief: "prefers contains the runtime's region
// value".
func regionMatches(cand RuntimeCandidate, prefer string) bool {
	region, ok := cand.Labels["region"]
	if !ok || region == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(prefer), strings.TrimSpace(region))
}
