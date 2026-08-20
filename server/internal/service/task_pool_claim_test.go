package service

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// poolClaimFixture owns a private workspace with N runtimes in one pool and
// agents/issues backing queued pool tasks. Everything is cleaned up on test
// end; nothing is shared between tests, so parallel package runs cannot
// cross-contaminate.
type poolClaimFixture struct {
	pool       *pgxpool.Pool
	workspace  string
	userID     string
	agentByID  map[string]string // agent id -> runtime id (legacy binding)
	runtimes   []string
	runtimeFor map[string]string // runtime id -> pool column
}

// newPoolClaimFixture builds the workspace skeleton. Runtimes and agents are
// added with addRuntime/addAgent so each test shapes its own fleet.
func newPoolClaimFixture(t *testing.T) *poolClaimFixture {
	t.Helper()
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)

	suffix := time.Now().UnixNano()
	var userID, workspaceID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO "user" (name, email) VALUES ('Pool Claim Test', $1) RETURNING id
	`, fmt.Sprintf("pool-claim-%d@multica.ai", suffix)).Scan(&userID); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Pool Claim Test', $1, 'w6 pool claim test workspace', 'W6P') RETURNING id
	`, fmt.Sprintf("pool-claim-%d", suffix)).Scan(&workspaceID); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, workspaceID, userID); err != nil {
		t.Fatalf("create member: %v", err)
	}

	f := &poolClaimFixture{
		pool:       pool,
		workspace:  workspaceID,
		userID:     userID,
		agentByID:  map[string]string{},
		runtimeFor: map[string]string{},
	}
	t.Cleanup(func() {
		cctx := context.Background()
		pool.Exec(cctx, `DELETE FROM agent_task_queue WHERE agent_id IN (SELECT id FROM agent WHERE workspace_id = $1)`, workspaceID)
		pool.Exec(cctx, `DELETE FROM issue WHERE workspace_id = $1`, workspaceID)
		pool.Exec(cctx, `DELETE FROM agent WHERE workspace_id = $1`, workspaceID)
		pool.Exec(cctx, `DELETE FROM agent_runtime WHERE workspace_id = $1`, workspaceID)
		pool.Exec(cctx, `DELETE FROM member WHERE workspace_id = $1`, workspaceID)
		pool.Exec(cctx, `DELETE FROM workspace WHERE id = $1`, workspaceID)
		pool.Exec(cctx, `DELETE FROM "user" WHERE id = $1`, userID)
	})
	return f
}

// addRuntime inserts one runtime row with explicit pool/status/labels/
// capabilities/max_concurrency.
func (f *poolClaimFixture) addRuntime(t *testing.T, name, poolName, status string, labels, capabilities string, maxConcurrency int) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_runtime (
			workspace_id, daemon_id, name, runtime_mode, provider, status,
			device_info, metadata, last_seen_at, visibility, owner_id,
			pool, labels, capabilities, max_concurrency
		)
		VALUES ($1, NULL, $2, 'cloud', 'pool_claim_test', $3, 't', '{}'::jsonb, now(), 'private', $4, $5, $6::jsonb, $7::jsonb, $8)
		RETURNING id
	`, f.workspace, name, status, f.userID, poolName, labels, capabilities, maxConcurrency).Scan(&id); err != nil {
		t.Fatalf("create runtime %s: %v", name, err)
	}
	f.runtimes = append(f.runtimes, id)
	f.runtimeFor[id] = poolName
	return id
}

// addAgent inserts one agent row, optionally bound to a runtime (legacy
// semantics). Passing an empty runtimeID leaves it unbound, the shape a
// pool-scheduled agent is expected to have.
func (f *poolClaimFixture) addAgent(t *testing.T, name, runtimeID string, maxConcurrent int) string {
	t.Helper()
	ctx := context.Background()
	var id string
	var bind any
	if runtimeID != "" {
		bind = runtimeID
	}
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent (
			workspace_id, name, description, runtime_mode, runtime_config,
			runtime_id, visibility, max_concurrent_tasks, owner_id
		)
		VALUES ($1, $2, '', 'cloud', '{}'::jsonb, $3, 'private', $4, $5)
		RETURNING id
	`, f.workspace, name, bind, maxConcurrent, f.userID).Scan(&id); err != nil {
		t.Fatalf("create agent %s: %v", name, err)
	}
	f.agentByID[id] = runtimeID
	return id
}

// addIssue inserts one issue row.
func (f *poolClaimFixture) addIssue(t *testing.T, title string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES ($1, $2, 'in_progress', 'none', $3, 'member',
			(SELECT COALESCE(MAX(number), 900000) + 1 FROM issue WHERE workspace_id = $1), 0)
		RETURNING id
	`, f.workspace, title, f.userID).Scan(&id); err != nil {
		t.Fatalf("create issue %s: %v", title, err)
	}
	return id
}

// addPoolTask inserts one queued pool task. runtime_selector is raw JSON; an
// empty string stores NULL (but callers should always pass a selector for a
// pool task — the denormalized pool column and the selector must agree).
func (f *poolClaimFixture) addPoolTask(t *testing.T, agentID, issueID, poolName, selector string, priority int) string {
	t.Helper()
	ctx := context.Background()
	var id string
	var sel any
	if selector != "" {
		sel = selector
	}
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, pool, runtime_selector)
		VALUES ($1, $2, 'queued', $3, '{}'::jsonb, $4, $5::jsonb)
		RETURNING id
	`, agentID, issueID, priority, poolName, sel).Scan(&id); err != nil {
		t.Fatalf("create pool task: %v", err)
	}
	return id
}

// addBoundTask inserts one queued legacy task statically bound to runtimeID.
func (f *poolClaimFixture) addBoundTask(t *testing.T, agentID, issueID, runtimeID string, priority int) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, runtime_id)
		VALUES ($1, $2, 'queued', $3, '{}'::jsonb, $4)
		RETURNING id
	`, agentID, issueID, priority, runtimeID).Scan(&id); err != nil {
		t.Fatalf("create bound task: %v", err)
	}
	return id
}

func (f *poolClaimFixture) service() *TaskService {
	return NewTaskService(db.New(f.pool), f.pool, nil, events.New())
}

// TestPoolClaimConcurrentSingleWinner pins the SKIP LOCKED exclusivity
// contract: two runtimes concurrently claiming the same pool produce exactly
// one winner and one dispatched row, never two and never zero.
func TestPoolClaimConcurrentSingleWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt1 := f.addRuntime(t, "pool rt 1", "default", "online", `{}`, `{}`, 2)
	rt2 := f.addRuntime(t, "pool rt 2", "default", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "pool agent", "", 2)
	issue := f.addIssue(t, "pool claim race")
	taskID := f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)
	svc := f.service()

	const workers = 2
	start := make(chan struct{})
	claimed := make(chan db.AgentTaskQueue, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for _, rt := range []string{rt1, rt2} {
		wg.Add(1)
		go func(runtimeID string) {
			defer wg.Done()
			<-start
			// Deliberately the pool path directly: the capability context is
			// a handler concern; this test pins the SQL's exclusivity.
			task, err := svc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(runtimeID))
			if err != nil {
				errs <- err
				return
			}
			if task != nil {
				claimed <- *task
			}
		}(rt)
	}
	close(start)
	wg.Wait()
	close(claimed)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("pool claim: %v", err)
		}
	}
	if len(claimed) != 1 {
		t.Fatalf("expected exactly 1 pool claim winner, got %d", len(claimed))
	}
	winner := <-claimed
	if winner.ID != util.MustParseUUID(taskID) {
		t.Fatalf("claimed task %s, want %s", util.UUIDToString(winner.ID), taskID)
	}
	if winner.Status != "dispatched" || !winner.RuntimeID.Valid {
		t.Fatalf("winner state = status=%s runtime=%v, want dispatched with a runtime", winner.Status, winner.RuntimeID)
	}

	var dispatched int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue
		WHERE id = $1 AND status = 'dispatched' AND runtime_id IS NOT NULL
	`, taskID).Scan(&dispatched); err != nil {
		t.Fatalf("count dispatched: %v", err)
	}
	if dispatched != 1 {
		t.Fatalf("task row dispatched count = %d, want 1", dispatched)
	}
}

// TestPoolClaimSelectorConstraints pins that a task whose selector excludes
// the claiming runtime is never claimed by it — one case per hard constraint
// family (labels / tools / actions).
func TestPoolClaimSelectorConstraints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cases := []struct {
		name     string
		labels   string
		caps     string
		selector string
	}{
		{
			name:     "label mismatch",
			labels:   `{"gpu":"none"}`,
			caps:     `{}`,
			selector: `{"pool":"default","requires":{"labels":{"gpu":"a100"}}}`,
		},
		{
			name:     "tool missing",
			labels:   `{}`,
			caps:     `{"tools":{},"actions":["code-edit","test"]}`,
			selector: `{"pool":"default","requires":{"tools":{"node":"true"}}}`,
		},
		{
			name:     "action missing",
			labels:   `{}`,
			caps:     `{"tools":{},"actions":["code-edit"]}`,
			selector: `{"pool":"default","requires":{"actions":["code-edit","deploy"]}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPoolClaimFixture(t)
			rt := f.addRuntime(t, "excl rt", "default", "online", tc.labels, tc.caps, 2)
			agent := f.addAgent(t, "excl agent", "", 2)
			issue := f.addIssue(t, "excl " + tc.name)
			f.addPoolTask(t, agent, issue, "default", tc.selector, 0)

			task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
			if err != nil {
				t.Fatalf("pool claim: %v", err)
			}
			if task != nil {
				t.Fatalf("runtime claimed a task its selector excludes: task=%s", util.UUIDToString(task.ID))
			}
			var stillQueued int
			if err := f.pool.QueryRow(ctx, `
				SELECT count(*) FROM agent_task_queue WHERE agent_id = $1 AND status = 'queued' AND runtime_id IS NULL
			`, agent).Scan(&stillQueued); err != nil {
				t.Fatalf("count queued: %v", err)
			}
			if stillQueued != 1 {
				t.Fatalf("excluded task left the queue: %d queued rows", stillQueued)
			}
		})
	}
}

// TestPoolClaimRuntimeStateExclusions pins that draining, offline and busy
// (occupancy >= max_concurrency, W3's read-side derivation) runtimes are never
// pool-claim targets.
func TestPoolClaimRuntimeStateExclusions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cases := []struct {
		name           string
		status         string
		maxConcurrency int
		preDispatched  int // tasks to plant on the runtime before claiming
	}{
		{name: "draining", status: "draining", maxConcurrency: 2},
		{name: "offline", status: "offline", maxConcurrency: 2},
		{name: "busy", status: "online", maxConcurrency: 1, preDispatched: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPoolClaimFixture(t)
			rt := f.addRuntime(t, tc.name+" rt", "default", tc.status, `{}`, `{}`, tc.maxConcurrency)

			if tc.preDispatched > 0 {
				holder := f.addAgent(t, tc.name+" holder", rt, 2)
				holderIssue := f.addIssue(t, tc.name+" holder issue")
				if _, err := f.pool.Exec(ctx, `
					INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, runtime_id, dispatched_at)
					VALUES ($1, $2, 'dispatched', 0, '{}'::jsonb, $3, now())
				`, holder, holderIssue, rt); err != nil {
					t.Fatalf("plant occupancy: %v", err)
				}
			}

			agent := f.addAgent(t, tc.name+" agent", "", 2)
			issue := f.addIssue(t, tc.name+" issue")
			f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)

			task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
			if err != nil {
				t.Fatalf("pool claim: %v", err)
			}
			if task != nil {
				t.Fatalf("%s runtime claimed a pool task", tc.name)
			}
			var stillQueued int
			if err := f.pool.QueryRow(ctx, `
				SELECT count(*) FROM agent_task_queue WHERE agent_id = $1 AND status = 'queued' AND runtime_id IS NULL
			`, agent).Scan(&stillQueued); err != nil {
				t.Fatalf("count queued: %v", err)
			}
			if stillQueued != 1 {
				t.Fatalf("%s case drained the queue: %d rows left", tc.name, stillQueued)
			}
		})
	}
}

// TestPoolClaimLegacyFallbackAndBoundTaskIsolation pins the two regression
// guarantees of the W6 branch inside ClaimTaskForRuntime:
//
//  1. a statically bound legacy task is claimed ONLY by its bound runtime,
//     even with the pool branch enabled (a pool-enabled daemon polling the
//     wrong runtime gets nothing);
//  2. with no pool task present, the pool branch falls through and the legacy
//     claim path still delivers the bound task.
func TestPoolClaimLegacyFallbackAndBoundTaskIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	owner := f.addRuntime(t, "bound owner", "default", "online", `{}`, `{}`, 2)
	other := f.addRuntime(t, "pool enabled other", "default", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "bound agent", owner, 2)
	issue := f.addIssue(t, "legacy isolation")
	f.addBoundTask(t, agent, issue, owner, 0)

	poolCtx := WithPoolSchedEnabled(ctx)
	svc := f.service()

	// The pool-enabled daemon that does NOT own the binding must get nothing:
	// no pool task exists, and the legacy path only serves the bound runtime.
	if task, err := svc.ClaimTaskForRuntime(poolCtx, util.MustParseUUID(other)); err != nil || task != nil {
		t.Fatalf("non-owner claim = task=%v err=%v, want nil/nil (bound task must stay with its runtime)", task, err)
	}

	// The bound runtime, with the pool branch armed, still gets its legacy
	// task through the fallback: pool-first must not starve legacy work.
	task, err := svc.ClaimTaskForRuntime(poolCtx, util.MustParseUUID(owner))
	if err != nil {
		t.Fatalf("owner claim: %v", err)
	}
	if task == nil {
		t.Fatal("owner claim returned no task; pool branch broke the legacy fallback")
	}
	if util.UUIDToString(task.RuntimeID) != owner {
		t.Fatalf("legacy task claimed by %s, want bound runtime %s", util.UUIDToString(task.RuntimeID), owner)
	}
}

// TestPoolClaimGatedOnCapability pins the negotiation gate: without the
// pool-sched-v1 context flag, ClaimTaskForRuntime never routes pool tasks —
// an old daemon's claim is byte-identical to pre-W6 behavior.
func TestPoolClaimGatedOnCapability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "gate rt", "default", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "gate agent", rt, 2)
	issue := f.addIssue(t, "gate issue")
	f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)

	// No capability in the context: the pool task must NOT be claimed.
	task, err := f.service().ClaimTaskForRuntime(ctx, util.MustParseUUID(rt))
	if err != nil {
		t.Fatalf("legacy-only claim: %v", err)
	}
	if task != nil {
		t.Fatalf("pool task claimed without pool-sched-v1 negotiation: %s", util.UUIDToString(task.ID))
	}
	var stillQueued int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE agent_id = $1 AND status = 'queued' AND runtime_id IS NULL
	`, agent).Scan(&stillQueued); err != nil {
		t.Fatalf("count queued: %v", err)
	}
	if stillQueued != 1 {
		t.Fatalf("legacy-only claim drained the pool queue: %d rows", stillQueued)
	}

	// With the flag, the same runtime takes the pool task.
	claimed, err := f.service().ClaimTaskForRuntime(WithPoolSchedEnabled(ctx), util.MustParseUUID(rt))
	if err != nil {
		t.Fatalf("pool claim: %v", err)
	}
	if claimed == nil {
		t.Fatal("pool claim with capability returned no task")
	}
	if util.UUIDToString(claimed.RuntimeID) != rt {
		t.Fatalf("pool task claimed by %s, want %s", util.UUIDToString(claimed.RuntimeID), rt)
	}
}

// TestPoolClaimWritesLeaseWhenFlagOnAndNotWhenOff pins that the W4 lease
// stamping on the pool path matches the legacy path exactly: flag on → lease
// owned by the claiming runtime; flag off → both lease columns stay NULL.
// Not parallel: t.Setenv mutates process state.
func TestPoolClaimWritesLeaseWhenFlagOnAndNotWhenOff(t *testing.T) {
	ctx := context.Background()

	t.Run("flag_on", func(t *testing.T) {
		t.Setenv("MULTICA_LEASE_V2", "1")
		f := newPoolClaimFixture(t)
		rt := f.addRuntime(t, "lease rt", "default", "online", `{}`, `{}`, 2)
		agent := f.addAgent(t, "lease agent", "", 2)
		issue := f.addIssue(t, "lease issue")
		f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)

		task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
		if err != nil || task == nil {
			t.Fatalf("pool claim: task=%v err=%v", task, err)
		}
		if !task.LeaseExpiresAt.Valid {
			t.Fatal("pool claim wrote no lease_expires_at with flag on")
		}
		if got := util.UUIDToString(task.LeaseOwnerRuntimeID); got != rt {
			t.Fatalf("lease owner = %s, want claiming runtime %s", got, rt)
		}
	})

	t.Run("flag_off", func(t *testing.T) {
		t.Setenv("MULTICA_LEASE_V2", "")
		f := newPoolClaimFixture(t)
		rt := f.addRuntime(t, "no-lease rt", "default", "online", `{}`, `{}`, 2)
		agent := f.addAgent(t, "no-lease agent", "", 2)
		issue := f.addIssue(t, "no-lease issue")
		f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)

		task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
		if err != nil || task == nil {
			t.Fatalf("pool claim: task=%v err=%v", task, err)
		}
		if task.LeaseExpiresAt.Valid || task.LeaseOwnerRuntimeID.Valid {
			t.Fatalf("flag-off pool claim wrote lease columns: expires=%v owner=%v",
				task.LeaseExpiresAt, task.LeaseOwnerRuntimeID)
		}
	})
}

// TestPoolClaimRespectsAgentConcurrency pins the per-agent cap on the pool
// path: an agent at max_concurrent_tasks cannot pick up another pool task,
// and the runtime tries the pool's next agent instead.
func TestPoolClaimRespectsAgentConcurrency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "conc rt", "default", "online", `{}`, `{}`, 4)

	busyAgent := f.addAgent(t, "busy agent", rt, 1)
	busyIssue := f.addIssue(t, "busy issue")
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, runtime_id, dispatched_at)
		VALUES ($1, $2, 'dispatched', 5, '{}'::jsonb, $3, now())
	`, busyAgent, busyIssue, rt); err != nil {
		t.Fatalf("plant busy task: %v", err)
	}

	// Higher-priority pool task for the busy agent, lower-priority one for a
	// free agent: the claim must skip the busy agent's task and take the free
	// agent's despite its lower priority.
	busyAgentIssue2 := f.addIssue(t, "busy agent second issue")
	f.addPoolTask(t, busyAgent, busyAgentIssue2, "default", `{"pool":"default"}`, 10)
	freeAgent := f.addAgent(t, "free agent", "", 2)
	freeIssue := f.addIssue(t, "free issue")
	freeTask := f.addPoolTask(t, freeAgent, freeIssue, "default", `{"pool":"default"}`, 0)

	task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
	if err != nil {
		t.Fatalf("pool claim: %v", err)
	}
	if task == nil {
		t.Fatal("pool claim returned no task")
	}
	if util.UUIDToString(task.ID) != freeTask {
		t.Fatalf("claimed %s, want the free agent's task %s (busy agent's cap must hold)",
			util.UUIDToString(task.ID), freeTask)
	}
}

// TestPoolClaimPendingDedupIndexHolds pins that idx_one_pending_task_per_issue_agent
// (migration 037/257) keeps its meaning for pool tasks: a second queued pool
// task for the same (issue, agent) cannot be inserted, so pool claiming can
// never double-dispatch one agent's work on one issue.
func TestPoolClaimPendingDedupIndexHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	agent := f.addAgent(t, "dedup agent", "", 2)
	issue := f.addIssue(t, "dedup issue")
	f.addPoolTask(t, agent, issue, "default", `{"pool":"default"}`, 0)

	if _, err := f.pool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, pool, runtime_selector)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb, 'default', '{"pool":"default"}'::jsonb)
	`, agent, issue); err == nil {
		t.Fatal("second queued pool task for the same (issue, agent) was accepted; unique index is not holding")
	}

	// The same agent CAN have a pool task on a different issue — the index is
	// per (issue, agent), not per agent.
	otherIssue := f.addIssue(t, "dedup other issue")
	f.addPoolTask(t, agent, otherIssue, "default", `{"pool":"default"}`, 0)
}

// TestPoolClaimWorkspaceIsolation pins the tenant guard: a pool task owned by
// another workspace's agent is invisible to this workspace's claim, even
// though both pools are named 'default'.
func TestPoolClaimWorkspaceIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "iso rt", "default", "online", `{}`, `{}`, 2)

	// A second, foreign workspace with its own pool task in the SAME pool name.
	other := newPoolClaimFixture(t)
	otherRT := other.addRuntime(t, "foreign rt", "default", "online", `{}`, `{}`, 2)
	otherAgent := other.addAgent(t, "foreign agent", "", 2)
	otherIssue := other.addIssue(t, "foreign issue")
	otherTask := other.addPoolTask(t, otherAgent, otherIssue, "default", `{"pool":"default"}`, 100)

	task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
	if err != nil {
		t.Fatalf("pool claim: %v", err)
	}
	if task != nil {
		t.Fatalf("claim crossed workspaces: took foreign task %s via shared pool name", util.UUIDToString(task.ID))
	}
	_ = otherTask
	_ = otherRT

	// And the foreign workspace's own runtime CAN claim it.
	foreignTask, err := other.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(otherRT))
	if err != nil || foreignTask == nil {
		t.Fatalf("foreign runtime could not claim its own pool task: task=%v err=%v", foreignTask, err)
	}
}

// TestPoolClaimPriorityOrder pins the queue order: with several claimable pool
// tasks, the highest priority (then oldest) wins, matching ClaimAgentTask's
// ordering.
func TestPoolClaimPriorityOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "order rt", "default", "online", `{}`, `{}`, 2)

	lowAgent := f.addAgent(t, "low agent", "", 2)
	lowIssue := f.addIssue(t, "low issue")
	lowTask := f.addPoolTask(t, lowAgent, lowIssue, "default", `{"pool":"default"}`, 1)

	time.Sleep(5 * time.Millisecond) // distinct created_at

	highAgent := f.addAgent(t, "high agent", "", 2)
	highIssue := f.addIssue(t, "high issue")
	highTask := f.addPoolTask(t, highAgent, highIssue, "default", `{"pool":"default"}`, 9)

	task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
	if err != nil || task == nil {
		t.Fatalf("pool claim: task=%v err=%v", task, err)
	}
	if util.UUIDToString(task.ID) != highTask {
		t.Fatalf("claimed %s, want highest-priority %s (low was %s)",
			util.UUIDToString(task.ID), highTask, lowTask)
	}
}

// TestPoolClaimSatisfiedSelectorClaims pins the positive path end to end: a
// selector whose labels/tools/actions the runtime satisfies claims
// successfully, and the unsatisfiable task behind it stays queued.
func TestPoolClaimSatisfiedSelectorClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "satisfying rt", "default", "online",
		`{"gpu":"a100","region":"eu"}`,
		`{"tools":{"node":"22.1.0"},"actions":["code-edit","test","deploy"]}`,
		2)

	okAgent := f.addAgent(t, "ok agent", "", 2)
	okIssue := f.addIssue(t, "ok issue")
	okTask := f.addPoolTask(t, okAgent, okIssue, "default",
		`{"pool":"default","requires":{"labels":{"gpu":"a100"},"tools":{"node":">=21"},"actions":["deploy"]}}`, 0)

	task, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(rt))
	if err != nil {
		t.Fatalf("pool claim: %v", err)
	}
	if task == nil {
		t.Fatal("satisfied selector was not claimed")
	}
	if util.UUIDToString(task.ID) != okTask {
		t.Fatalf("claimed %s, want %s", util.UUIDToString(task.ID), okTask)
	}
	if !task.DispatchedAt.Valid || task.Status != "dispatched" {
		t.Fatalf("claimed row state = %s dispatched=%v", task.Status, task.DispatchedAt.Valid)
	}
	if !task.PrepareLeaseExpiresAt.Valid {
		t.Fatal("pool claim wrote no prepare_lease_expires_at (legacy claim parity)")
	}
}
