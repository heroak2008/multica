package poolsched

import (
	"math"
	"testing"
	"time"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// cand is a terse constructor for table tests: a fully-capable, idle, online
// default-pool runtime unless overridden.
func cand(id string, created time.Time, mutate func(*RuntimeCandidate)) RuntimeCandidate {
	c := RuntimeCandidate{
		RuntimeID:      id,
		Pool:           "default",
		Status:         "online",
		Labels:         map[string]string{},
		Tools:          map[string]any{},
		Actions:        []string{"code-edit", "test"},
		MaxConcurrency: 2,
		CreatedAt:      created,
	}
	if mutate != nil {
		mutate(&c)
	}
	return c
}

// ids extracts the RuntimeID ordering from a Match result.
func ids(scored []ScoredCandidate) []string {
	out := make([]string, 0, len(scored))
	for _, s := range scored {
		out = append(out, s.Candidate.RuntimeID)
	}
	return out
}

// near reports whether a and b differ by less than 1e-9 (float score compare).
func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestMatchHardConstraints(t *testing.T) {
	tests := []struct {
		name       string
		selector   RuntimeSelector
		candidates []RuntimeCandidate
		want       []string
	}{
		{
			name:       "empty selector: every online, non-full runtime passes",
			selector:   RuntimeSelector{},
			candidates: baseRoster(),
			want:       []string{"rt-online-idle", "rt-online-pinned-region", "rt-online-half"},
		},
		{
			name:     "empty selector normalizes to pool default",
			selector: RuntimeSelector{},
			candidates: []RuntimeCandidate{
				cand("rt-a", epoch, nil),
				cand("rt-empty-pool", epoch, func(c *RuntimeCandidate) { c.Pool = "" }),
			},
			want: []string{"rt-a", "rt-empty-pool"},
		},
		{
			name:     "pool mismatch excluded",
			selector: RuntimeSelector{Pool: "gpu"},
			candidates: []RuntimeCandidate{
				cand("rt-default", epoch, nil),
				cand("rt-gpu", epoch, func(c *RuntimeCandidate) { c.Pool = "gpu" }),
			},
			want: []string{"rt-gpu"},
		},
		{
			name:     "selector pool empty matches runtime pool default",
			selector: RuntimeSelector{Pool: ""},
			candidates: []RuntimeCandidate{
				cand("rt-default", epoch, nil),
				cand("rt-gpu", epoch, func(c *RuntimeCandidate) { c.Pool = "gpu" }),
			},
			want: []string{"rt-default"},
		},
		{
			name:     "selector pool explicit default matches runtime pool default",
			selector: RuntimeSelector{Pool: "default"},
			candidates: []RuntimeCandidate{
				cand("rt-default", epoch, nil),
				cand("rt-gpu", epoch, func(c *RuntimeCandidate) { c.Pool = "gpu" }),
			},
			want: []string{"rt-default"},
		},
		{
			name:     "status offline excluded",
			selector: RuntimeSelector{},
			candidates: []RuntimeCandidate{
				cand("rt-offline", epoch, func(c *RuntimeCandidate) { c.Status = "offline" }),
				cand("rt-online", epoch, nil),
			},
			want: []string{"rt-online"},
		},
		{
			name:     "status draining excluded",
			selector: RuntimeSelector{},
			candidates: []RuntimeCandidate{
				cand("rt-draining", epoch, func(c *RuntimeCandidate) { c.Status = "draining" }),
				cand("rt-online", epoch, nil),
			},
			want: []string{"rt-online"},
		},
		{
			name:     "status busy: occupancy == max excluded, below passes",
			selector: RuntimeSelector{},
			candidates: []RuntimeCandidate{
				cand("rt-full", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 2 }),
				cand("rt-below", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 1 }),
			},
			want: []string{"rt-below"},
		},
		{
			name:     "max_concurrency 0 excluded",
			selector: RuntimeSelector{},
			candidates: []RuntimeCandidate{
				cand("rt-zero", epoch, func(c *RuntimeCandidate) { c.MaxConcurrency = 0 }),
				cand("rt-ok", epoch, nil),
			},
			want: []string{"rt-ok"},
		},
		{
			name:     "labels: subset match passes, missing key excluded",
			selector: RuntimeSelector{Requires: SelectorRequires{Labels: map[string]string{"gpu": "a100"}}},
			candidates: []RuntimeCandidate{
				cand("rt-labeled", epoch, func(c *RuntimeCandidate) { c.Labels["gpu"] = "a100" }),
				cand("rt-unlabeled", epoch, nil),
			},
			want: []string{"rt-labeled"},
		},
		{
			name:     "labels: differing value excluded",
			selector: RuntimeSelector{Requires: SelectorRequires{Labels: map[string]string{"gpu": "a100"}}},
			candidates: []RuntimeCandidate{
				cand("rt-a100", epoch, func(c *RuntimeCandidate) { c.Labels["gpu"] = "a100" }),
				cand("rt-h100", epoch, func(c *RuntimeCandidate) { c.Labels["gpu"] = "h100" }),
			},
			want: []string{"rt-a100"},
		},
		{
			name:     "labels: candidate superset passes (extra labels irrelevant)",
			selector: RuntimeSelector{Requires: SelectorRequires{Labels: map[string]string{"gpu": "a100"}}},
			candidates: []RuntimeCandidate{
				cand("rt-superset", epoch, func(c *RuntimeCandidate) {
					c.Labels["gpu"] = "a100"
					c.Labels["region"] = "us"
				}),
			},
			want: []string{"rt-superset"},
		},
		{
			name:     "os: exact match required",
			selector: RuntimeSelector{Requires: SelectorRequires{OS: "linux"}},
			candidates: []RuntimeCandidate{
				cand("rt-linux", epoch, func(c *RuntimeCandidate) { c.Labels["os"] = "linux" }),
				cand("rt-darwin", epoch, func(c *RuntimeCandidate) { c.Labels["os"] = "darwin" }),
				cand("rt-nolabel", epoch, nil),
			},
			want: []string{"rt-linux"},
		},
		{
			name:     "arch: exact match required",
			selector: RuntimeSelector{Requires: SelectorRequires{Arch: "arm64"}},
			candidates: []RuntimeCandidate{
				cand("rt-arm64", epoch, func(c *RuntimeCandidate) { c.Labels["arch"] = "arm64" }),
				cand("rt-amd64", epoch, func(c *RuntimeCandidate) { c.Labels["arch"] = "amd64" }),
			},
			want: []string{"rt-arm64"},
		},
		{
			name: "actions: full coverage passes, partial excluded",
			selector: RuntimeSelector{
				Requires: SelectorRequires{Actions: []string{"code-edit", "test", "pr-create"}},
			},
			candidates: []RuntimeCandidate{
				cand("rt-full", epoch, func(c *RuntimeCandidate) {
					c.Actions = []string{"code-edit", "test", "pr-create", "deploy"}
				}),
				cand("rt-partial", epoch, nil), // code-edit, test only
			},
			want: []string{"rt-full"},
		},
		{
			name: "actions: empty require always passes",
			selector: RuntimeSelector{
				Requires: SelectorRequires{Actions: nil},
			},
			candidates: []RuntimeCandidate{cand("rt-none", epoch, func(c *RuntimeCandidate) { c.Actions = nil })},
			want:       []string{"rt-none"},
		},
		{
			name: "tools: present tool with version satisfies bare version constraint",
			selector: RuntimeSelector{
				Requires: SelectorRequires{Tools: map[string]string{"git": "2.43.0"}},
			},
			candidates: []RuntimeCandidate{
				cand("rt-git", epoch, func(c *RuntimeCandidate) { c.Tools["git"] = "2.43.0" }),
				cand("rt-old", epoch, func(c *RuntimeCandidate) { c.Tools["git"] = "2.30.1" }),
				cand("rt-nogit", epoch, nil),
			},
			want: []string{"rt-git"},
		},
		{
			name: "tools: all required tools must satisfy",
			selector: RuntimeSelector{
				Requires: SelectorRequires{Tools: map[string]string{"git": "true", "docker": ">=24"}},
			},
			candidates: []RuntimeCandidate{
				cand("rt-both", epoch, func(c *RuntimeCandidate) {
					c.Tools["git"] = "2.43.0"
					c.Tools["docker"] = "24.0.7"
				}),
				cand("rt-docker-only", epoch, func(c *RuntimeCandidate) { c.Tools["docker"] = "25.0.0" }),
			},
			want: []string{"rt-both"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ids(Match(tt.selector, tt.candidates))
			if len(got) != len(tt.want) {
				t.Fatalf("Match() = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("Match() = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// baseRoster is the shared candidate set: a mix of pools, statuses and load.
func baseRoster() []RuntimeCandidate {
	return []RuntimeCandidate{
		cand("rt-offline", epoch, func(c *RuntimeCandidate) { c.Status = "offline" }),
		cand("rt-draining", epoch, func(c *RuntimeCandidate) { c.Status = "draining" }),
		cand("rt-full", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 2 }),
		cand("rt-other-pool", epoch, func(c *RuntimeCandidate) { c.Pool = "gpu" }),
		cand("rt-online-idle", epoch, nil),
		cand("rt-online-half", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 1 }),
		cand("rt-online-pinned-region", epoch, func(c *RuntimeCandidate) {
			c.Labels["region"] = "us"
			c.Labels["os"] = "linux"
			c.Labels["arch"] = "arm64"
		}),
	}
}

func TestMatchEmptyInputAndNoMatch(t *testing.T) {
	if got := Match(RuntimeSelector{}, nil); len(got) != 0 {
		t.Fatalf("Match(nil candidates) = %v, want empty", got)
	}
	if got := Match(RuntimeSelector{}, []RuntimeCandidate{}); len(got) != 0 {
		t.Fatalf("Match(empty candidates) = %v, want empty", got)
	}
	// Nothing satisfies: result is empty (nil-safe for callers ranging it).
	got := Match(RuntimeSelector{Pool: "nowhere"}, baseRoster())
	if len(got) != 0 {
		t.Fatalf("Match(no pool hit) = %v, want empty", got)
	}
}

func TestMatchDeterministicOrdering(t *testing.T) {
	// Equal scores (identical load and no prefers): CreatedAt ASC, then
	// RuntimeID ASC.
	candidates := []RuntimeCandidate{
		cand("rt-b", epoch.Add(2*time.Hour), nil),
		cand("rt-a", epoch.Add(2*time.Hour), nil), // same CreatedAt as rt-b → id breaks tie
		cand("rt-old", epoch, nil),                // earliest CreatedAt wins
		cand("rt-new", epoch.Add(24*time.Hour), nil),
	}
	want := []string{"rt-old", "rt-a", "rt-b", "rt-new"}
	for run := 0; run < 50; run++ {
		got := ids(Match(RuntimeSelector{}, candidates))
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("run %d: Match() = %v, want %v", run, got, want)
			}
		}
	}
}

func TestMatchScoring(t *testing.T) {
	tests := []struct {
		name     string
		selector RuntimeSelector
		cand     RuntimeCandidate
		wantS    float64
		wantR    []string
	}{
		{
			name:     "idle runtime: full idle reward, no penalties",
			selector: RuntimeSelector{},
			cand:     cand("rt", epoch, nil),
			wantS:    weightIdle * 1.0,
			wantR:    []string{"idle"},
		},
		{
			name:     "half-loaded runtime: idle reward minus queue penalty",
			selector: RuntimeSelector{},
			cand:     cand("rt", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 1 }),
			wantS:    weightIdle*0.5 - weightQueue*0.5,
			wantR:    []string{"idle", "queue_pressure"},
		},
		{
			name: "prefers workspace_cache adds fixed affinity",
			selector: RuntimeSelector{
				Prefers: []string{"workspace_cache"},
			},
			cand:  cand("rt", epoch, nil),
			wantS: weightIdle*1.0 + weightAffinity,
			wantR: []string{"idle", "affinity:workspace_cache"},
		},
		{
			name: "prefers matching region adds region bonus",
			selector: RuntimeSelector{
				Prefers: []string{"us"},
			},
			cand: cand("rt", epoch, func(c *RuntimeCandidate) { c.Labels["region"] = "us" }),
			// idle 1.0 + region 0.25
			wantS: weightIdle*1.0 + weightRegion,
			wantR: []string{"idle", "region:us"},
		},
		{
			name: "prefers non-matching region adds nothing",
			selector: RuntimeSelector{
				Prefers: []string{"eu"},
			},
			cand:  cand("rt", epoch, func(c *RuntimeCandidate) { c.Labels["region"] = "us" }),
			wantS: weightIdle * 1.0,
			wantR: []string{"idle"},
		},
		{
			name: "prefers workspace_cache plus matching region stack",
			selector: RuntimeSelector{
				Prefers: []string{"workspace_cache", "us"},
			},
			cand:  cand("rt", epoch, func(c *RuntimeCandidate) { c.Labels["region"] = "us" }),
			wantS: weightIdle*1.0 + weightAffinity + weightRegion,
			wantR: []string{"idle", "affinity:workspace_cache", "region:us"},
		},
		{
			name: "duplicate prefers entries counted once",
			selector: RuntimeSelector{
				Prefers: []string{"workspace_cache", "WORKSPACE_CACHE"},
			},
			cand:  cand("rt", epoch, nil),
			wantS: weightIdle*1.0 + weightAffinity,
			wantR: []string{"idle", "affinity:workspace_cache"},
		},
		{
			name: "unknown prefers values ignored, carried in selector only",
			selector: RuntimeSelector{
				Prefers: []string{"turbo-mode", "closest"},
			},
			cand:  cand("rt", epoch, nil),
			wantS: weightIdle * 1.0,
			wantR: []string{"idle"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Match(tt.selector, []RuntimeCandidate{tt.cand})
			if len(got) != 1 {
				t.Fatalf("Match() returned %d results, want 1", len(got))
			}
			if !near(got[0].Score, tt.wantS) {
				t.Fatalf("score = %v, want %v", got[0].Score, tt.wantS)
			}
			if len(got[0].Reasons) != len(tt.wantR) {
				t.Fatalf("reasons = %v, want %v", got[0].Reasons, tt.wantR)
			}
			for i := range tt.wantR {
				if got[0].Reasons[i] != tt.wantR[i] {
					t.Fatalf("reasons = %v, want %v", got[0].Reasons, tt.wantR)
				}
			}
		})
	}
}

func TestMatchScoringPrefersBestFirst(t *testing.T) {
	// idle > half-loaded regardless of registration order.
	idle := cand("rt-idle-newer", epoch.Add(time.Hour), nil)
	half := cand("rt-half-older", epoch, func(c *RuntimeCandidate) { c.CurrentOccupancy = 1 })
	got := ids(Match(RuntimeSelector{}, []RuntimeCandidate{half, idle}))
	if len(got) != 2 || got[0] != "rt-idle-newer" {
		t.Fatalf("Match() = %v, want [rt-idle-newer rt-half-older]", got)
	}

	// A half-loaded runtime with both soft bonuses still loses to an idle one:
	// 1.0 vs (0.5 + 0.5 + 0.25 - 0.5) = 0.75.
	bonusHalf := cand("rt-bonus-half", epoch, func(c *RuntimeCandidate) {
		c.CurrentOccupancy = 1
		c.Labels["region"] = "us"
	})
	got = ids(Match(
		RuntimeSelector{Prefers: []string{"workspace_cache", "us"}},
		[]RuntimeCandidate{bonusHalf, idle},
	))
	if len(got) != 2 || got[0] != "rt-idle-newer" {
		t.Fatalf("Match() = %v, want [rt-idle-newer rt-bonus-half]", got)
	}
}
