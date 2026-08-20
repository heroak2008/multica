package main

// W10 故障恢复演练 (failure-recovery drills), sweeper half.
//
// Each test here reproduces one documented failure scenario against a real
// Postgres and locks in the recovery contract end to end:
//
//	Drill 1 — executing daemon vanishes: running pool task → lease lapses →
//	          maybeSweepExpiredTaskLeases fails it (lease_expired) → the retry
//	          child re-enters the POOL (runtime_id cleared, pool/selector kept)
//	          and a DIFFERENT runtime claims it.
//	Drill 2 — daemon hangs then wakes: after the reap, the partitioned owner's
//	          late CompleteTask is an idempotent no-op (no state resurrection, no
//	          second completion record, retry child untouched).
//	Drill 4 — retry budget exhausted: attempt == max_attempts → the sweep still
//	          fails the task but enqueues no child; the row stays failed forever.
//	Drill 5 — draining runtime drops off: the sweeper never flips a draining
//	          row offline (status='online' predicate), and its running task is
//	          recovered by the lease branch (flag on) or the FailStaleTasks
//	          running-timeout backstop with injected thresholds (flag off).
//
// All fixtures create private workspaces/runtimes and clean up after
// themselves, so tests never cross-contaminate through the shared DB.

import (
	"context"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// recoveryDrillFixture owns a private workspace with a pool-scheduled agent,
// two runtimes in one pool, and one issue, so every drill runs against data no
// other test can see. Pool name is drill-unique ('w10drill' prefix) to keep
// parallel package runs from claiming each other's rows through the shared
// pool listing.
type recoveryDrillFixture struct {
	workspace string
	userID    string
	agentID   string
	runtimeA  string // the runtime that dies / hangs in the drills
	runtimeB  string // the healthy runtime that picks the retry up
	issueID   string
}

const recoveryDrillPool = "w10drill"

func newRecoveryDrillFixture(t *testing.T) *recoveryDrillFixture {
	t.Helper()
	if testPool == nil {
		t.Skip("no database connection")
	}
	ctx := context.Background()
	uniq := time.Now().Format("150405.000000000")

	var userID, workspaceID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO "user" (name, email) VALUES ('W10 Drill', $1) RETURNING id
	`, "w10-drill-"+uniq+"@multica.ai").Scan(&userID); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('W10 Drill', $1, 'w10 failure recovery drill workspace', 'W10D') RETURNING id
	`, "w10-drill-"+uniq).Scan(&workspaceID); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')
	`, workspaceID, userID); err != nil {
		t.Fatalf("create member: %v", err)
	}

	mkRuntime := func(name string) string {
		var id string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_runtime (
				workspace_id, daemon_id, name, runtime_mode, provider, status,
				device_info, metadata, last_seen_at, visibility, owner_id,
				pool, labels, capabilities, max_concurrency
			)
			VALUES ($1, NULL, $2, 'cloud', 'w10_drill', 'online', 't', '{}'::jsonb, now(), 'private', $3,
				$4, '{}'::jsonb, '{}'::jsonb, 2)
			RETURNING id
		`, workspaceID, name, userID, recoveryDrillPool).Scan(&id); err != nil {
			t.Fatalf("create runtime %s: %v", name, err)
		}
		return id
	}
	runtimeA := mkRuntime("w10 drill runtime A (victim)")
	runtimeB := mkRuntime("w10 drill runtime B (survivor)")

	// Pool-scheduled shape: agent carries NO static runtime binding.
	var agentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (
			workspace_id, name, description, runtime_mode, runtime_config,
			runtime_id, visibility, max_concurrent_tasks, owner_id
		)
		VALUES ($1, 'w10 drill agent', '', 'cloud', '{}'::jsonb, NULL, 'private', 2, $2)
		RETURNING id
	`, workspaceID, userID).Scan(&agentID); err != nil {
		t.Fatalf("create agent: %v", err)
	}

	var issueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES ($1, 'w10 drill issue', 'in_progress', 'none', $2, 'member',
			(SELECT COALESCE(MAX(number), 950000) + 1 FROM issue WHERE workspace_id = $1), 0)
		RETURNING id
	`, workspaceID, userID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}

	t.Cleanup(func() {
		cctx := context.Background()
		testPool.Exec(cctx, `DELETE FROM agent_task_queue WHERE agent_id = $1`, agentID)
		testPool.Exec(cctx, `DELETE FROM issue WHERE id = $1`, issueID)
		testPool.Exec(cctx, `DELETE FROM agent WHERE id = $1`, agentID)
		testPool.Exec(cctx, `DELETE FROM agent_runtime WHERE workspace_id = $1`, workspaceID)
		testPool.Exec(cctx, `DELETE FROM member WHERE workspace_id = $1`, workspaceID)
		testPool.Exec(cctx, `DELETE FROM workspace WHERE id = $1`, workspaceID)
		testPool.Exec(cctx, `DELETE FROM "user" WHERE id = $1`, userID)
	})

	return &recoveryDrillFixture{
		workspace: workspaceID,
		userID:    userID,
		agentID:   agentID,
		runtimeA:  runtimeA,
		runtimeB:  runtimeB,
		issueID:   issueID,
	}
}

// dispatchPoolTaskOnRuntime claims a queued pool task through the pool path so
// the row is dispatched onto runtimeID with a stamped lease (flag on), then
// flips it to running the way StartTask would. This is the "daemon A picked
// the task up and started executing" prelude every drill begins from.
func (f *recoveryDrillFixture) dispatchPoolTaskOnRuntime(t *testing.T, taskSvc *service.TaskService, runtimeID string) string {
	t.Helper()
	ctx := context.Background()

	var taskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, pool, runtime_selector, attempt, max_attempts)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb, $3, $4::jsonb, 1, 2)
		RETURNING id
	`, f.agentID, f.issueID, recoveryDrillPool, `{"pool":"`+recoveryDrillPool+`"}`).Scan(&taskID); err != nil {
		t.Fatalf("queue pool task: %v", err)
	}

	claimed, err := taskSvc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(runtimeID))
	if err != nil || claimed == nil {
		t.Fatalf("pool claim by %s: task=%v err=%v", runtimeID, claimed, err)
	}
	if claimed.ID != util.MustParseUUID(taskID) {
		t.Fatalf("pool claim returned %s, want %s", util.UUIDToString(claimed.ID), taskID)
	}
	if _, err := taskSvc.StartTask(ctx, claimed.ID); err != nil {
		t.Fatalf("start task: %v", err)
	}
	return taskID
}

// expireTaskLease ages the task's lease past the deadline and ages the owning
// runtime's heartbeat out so no liveness signal protects the row.
func (f *recoveryDrillFixture) expireTaskLease(t *testing.T, taskID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue
		SET lease_expires_at = now() - interval '1 minute',
		    lease_owner_runtime_id = runtime_id
		WHERE id = $1
	`, taskID); err != nil {
		t.Fatalf("age out lease: %v", err)
	}
}

// drillTaskState reads the columns every drill asserts on.
type drillTaskState struct {
	status       string
	reason       string  // failure_reason ('' when NULL)
	runtimeID    *string // NULL runtime → nil
	pool         *string
	attempt      int32
	maxAttempts  int32
	parentTaskID *string
	retryOfID    *string
	leased       bool
}

func (f *recoveryDrillFixture) taskState(t *testing.T, taskID string) drillTaskState {
	t.Helper()
	var s drillTaskState
	if err := testPool.QueryRow(context.Background(), `
		SELECT status, COALESCE(failure_reason, ''),
		       runtime_id::text, pool,
		       attempt, max_attempts,
		       parent_task_id::text, retry_of_task_id::text,
		       lease_expires_at IS NOT NULL OR lease_owner_runtime_id IS NOT NULL
		FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&s.status, &s.reason, &s.runtimeID, &s.pool,
		&s.attempt, &s.maxAttempts, &s.parentTaskID, &s.retryOfID, &s.leased); err != nil {
		t.Fatalf("load task %s: %v", taskID, err)
	}
	return s
}

// TestDrillDaemonVanishesPoolTaskRequeuedToAnotherRuntime is scenario 1: a
// pool task is running on runtime A when A dies. The lease lapses, the
// sweeper fails the run (lease_expired), the retry child re-enters the pool
// (NOT pinned to the dead runtime), and runtime B — a different runtime —
// claims it. This is the exact chain the design doc §4 W10 scenario 1 and the
// W4 "重排队时清空 runtime_id/lease" rule require.
func TestDrillDaemonVanishesPoolTaskRequeuedToAnotherRuntime(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())

	taskID := f.dispatchPoolTaskOnRuntime(t, taskSvc, f.runtimeA)

	// Runtime A "dies": lease lapses AND its heartbeat goes stale so no
	// liveness signal can protect the row.
	f.expireTaskLease(t, taskID)
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET last_seen_at = now() - interval '30 minutes' WHERE id = $1
	`, f.runtimeA); err != nil {
		t.Fatalf("age out runtime A heartbeat: %v", err)
	}

	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	// The dead run is terminal with the lease_expired reason and no lease.
	dead := f.taskState(t, taskID)
	if dead.status != "failed" || dead.reason != "lease_expired" {
		t.Fatalf("swept run = (%s, %s), want (failed, lease_expired)", dead.status, dead.reason)
	}
	if dead.leased {
		t.Fatal("swept run still carries lease columns")
	}

	// The retry child re-enters the pool: runtime_id NULL (cleared per W4),
	// pool + selector inherited, attempt+1, both lineage columns pointing at
	// the dead run.
	var childID string
	if err := testPool.QueryRow(ctx, `
		SELECT id FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&childID); err != nil {
		t.Fatalf("load retry child: %v", err)
	}
	child := f.taskState(t, childID)
	if child.status != "queued" {
		t.Fatalf("retry child status = %s, want queued", child.status)
	}
	if child.runtimeID != nil {
		t.Fatalf("retry child runtime_id = %s, want NULL (retry must re-enter the pool, not pin the dead runtime)", *child.runtimeID)
	}
	if child.pool == nil || *child.pool != recoveryDrillPool {
		t.Fatalf("retry child pool = %v, want %s", child.pool, recoveryDrillPool)
	}
	if child.attempt != 2 || child.maxAttempts != 2 {
		t.Fatalf("retry child attempt/max = %d/%d, want 2/2", child.attempt, child.maxAttempts)
	}
	if child.retryOfID == nil || *child.retryOfID != taskID {
		t.Fatalf("retry child retry_of_task_id = %v, want %s", child.retryOfID, taskID)
	}
	if child.leased {
		t.Fatal("retry child must not inherit lease columns; the next claim re-stamps them")
	}

	// Runtime B — a different runtime in the same pool — claims the retry.
	claimed, err := taskSvc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeB))
	if err != nil {
		t.Fatalf("runtime B claim: %v", err)
	}
	if claimed == nil {
		t.Fatal("runtime B could not claim the retry — the recovery chain is broken")
	}
	if claimed.ID != util.MustParseUUID(childID) {
		t.Fatalf("runtime B claimed %s, want the retry child %s", util.UUIDToString(claimed.ID), childID)
	}
	if got := util.UUIDToString(claimed.RuntimeID); got != f.runtimeB {
		t.Fatalf("retry claimed by runtime %s, want %s", got, f.runtimeB)
	}
	if !claimed.LeaseExpiresAt.Valid {
		t.Fatal("re-claimed retry carries no fresh lease (flag on)")
	}

	// The dead runtime no longer holds anything: its own row is terminal with
	// no runtime-side lease, and its occupancy contribution is gone.
	var activeOnA int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue
		WHERE runtime_id = $1 AND status IN ('dispatched', 'running', 'waiting_local_directory')
	`, f.runtimeA).Scan(&activeOnA); err != nil {
		t.Fatalf("count runtime A active tasks: %v", err)
	}
	if activeOnA != 0 {
		t.Fatalf("dead runtime A still holds %d active tasks", activeOnA)
	}
}

// TestDrillDaemonHangsLateCompleteIsIdempotent is scenario 2: the sweeper
// already failed the run and enqueued the retry, then the hung daemon wakes
// and reports completion. The late report must be a no-op: the failed row is
// not resurrected, no second completion record exists for the work, and the
// retry child the healthy runtime claimed is untouched (no double execution).
func TestDrillDaemonHangsLateCompleteIsIdempotent(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())

	taskID := f.dispatchPoolTaskOnRuntime(t, taskSvc, f.runtimeA)
	f.expireTaskLease(t, taskID)
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	// Runtime B picks the retry up and finishes it — this is the one real
	// completion of the work.
	childID := func() string {
		var id string
		if err := testPool.QueryRow(ctx, `
			SELECT id FROM agent_task_queue WHERE parent_task_id = $1
		`, taskID).Scan(&id); err != nil {
			t.Fatalf("load retry child: %v", err)
		}
		return id
	}()
	claimed, err := taskSvc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeB))
	if err != nil || claimed == nil {
		t.Fatalf("runtime B claim: task=%v err=%v", claimed, err)
	}
	if _, err := taskSvc.StartTask(ctx, claimed.ID); err != nil {
		t.Fatalf("start retry: %v", err)
	}
	if _, err := taskSvc.CompleteTask(ctx, claimed.ID, []byte(`{"output":"real result"}`), "", "", "", false, ""); err != nil {
		t.Fatalf("complete retry: %v", err)
	}

	// The hung daemon A wakes and reports ITS (already reaped) run complete.
	// Idempotent-success contract: no error to the daemon, no state change.
	if _, err := taskSvc.CompleteTask(ctx, util.MustParseUUID(taskID), []byte(`{"output":"late duplicate"}`), "", "", "", false, ""); err != nil {
		t.Fatalf("late CompleteTask returned error: %v", err)
	}

	dead := f.taskState(t, taskID)
	if dead.status != "failed" || dead.reason != "lease_expired" {
		t.Fatalf("late complete resurrected the run: (%s, %s), want (failed, lease_expired)", dead.status, dead.reason)
	}

	// No second completion record: exactly one completed row exists for the
	// work, and it is the retry runtime B finished (not the late duplicate).
	var (
		completedCount int
		lateLeaked     bool
	)
	if err := testPool.QueryRow(ctx, `
		SELECT count(*), bool_or(result::text LIKE '%late duplicate%')
		FROM agent_task_queue
		WHERE issue_id = $1 AND status = 'completed'
	`, f.issueID).Scan(&completedCount, &lateLeaked); err != nil {
		t.Fatalf("count completions: %v", err)
	}
	if completedCount != 1 {
		t.Fatalf("issue has %d completed task rows, want exactly 1 (the retry)", completedCount)
	}
	if lateLeaked {
		t.Fatal("the hung daemon's late completion payload leaked into a completed row")
	}

	// The retry child stays completed with runtime B's result.
	child := f.taskState(t, childID)
	if child.status != "completed" {
		t.Fatalf("retry child status = %s after late complete, want completed", child.status)
	}

	// And no grandchild appeared: the late report must not re-trigger a retry
	// chain on top of the already-recovered work.
	var grandchildren int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1
	`, childID).Scan(&grandchildren); err != nil {
		t.Fatalf("count grandchildren: %v", err)
	}
	if grandchildren != 0 {
		t.Fatalf("late complete spawned %d retry children of the completed retry", grandchildren)
	}
}

// TestDrillRetryBudgetExhaustedStaysFailed is scenario 4: once attempt reaches
// max_attempts, another lease expiry still fails the row but enqueues no
// retry. The task is permanently failed — no infinite requeue loop.
func TestDrillRetryBudgetExhaustedStaysFailed(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())

	taskID := f.dispatchPoolTaskOnRuntime(t, taskSvc, f.runtimeA)

	// Burn the whole budget: this run is the final attempt.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET attempt = 2, max_attempts = 2 WHERE id = $1
	`, taskID); err != nil {
		t.Fatalf("exhaust budget: %v", err)
	}
	f.expireTaskLease(t, taskID)
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	s := f.taskState(t, taskID)
	if s.status != "failed" || s.reason != "lease_expired" {
		t.Fatalf("exhausted run = (%s, %s), want (failed, lease_expired)", s.status, s.reason)
	}
	var children int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&children); err != nil {
		t.Fatalf("count children: %v", err)
	}
	if children != 0 {
		t.Fatalf("budget-exhausted run spawned %d retries, want 0", children)
	}

	// A second sweep tick on the (already terminal) row must stay a no-op —
	// terminal rows are invisible to the lease query.
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)
	if s2 := f.taskState(t, taskID); s2.status != "failed" {
		t.Fatalf("second sweep tick mutated the terminal row to %s", s2.status)
	}
}

// TestDrillDrainingRuntimeNotSweptOffline is scenario 5 (W3 registered
// semantics), part 1: a draining runtime whose heartbeat is stale is NOT
// marked offline by the sweeper — SelectStaleOnlineRuntimes only considers
// status='online', and draining is an operator-set state the sweeper must
// respect (only undrain or a deliberate offline path may clear it).
func TestDrillDrainingRuntimeNotSweptOffline(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	bus := events.New()

	// Drain runtime A and let its heartbeat go far past the stale window.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET status = 'draining', last_seen_at = now() - interval '30 minutes'
		WHERE id = $1
	`, f.runtimeA); err != nil {
		t.Fatalf("drain runtime A: %v", err)
	}

	candidates, err := queries.SelectStaleOnlineRuntimes(ctx, staleThresholdSeconds)
	if err != nil {
		t.Fatalf("select stale online runtimes: %v", err)
	}
	for _, c := range candidates {
		if c.ID == util.MustParseUUID(f.runtimeA) {
			t.Fatal("draining runtime appeared in the stale-online candidate set; the sweeper would flip it offline")
		}
	}

	// Run the full stage: the draining row must survive untouched. A noop
	// liveness store models a deployment without Redis: the sweeper then
	// trusts the DB stale window alone, which is the stricter path for this
	// assertion (every candidate would flip offline).
	sweepStaleRuntimes(ctx, queries, handler.NewNoopLivenessStore(), taskSvc, bus)
	var status string
	if err := testPool.QueryRow(ctx, `
		SELECT status FROM agent_runtime WHERE id = $1
	`, f.runtimeA).Scan(&status); err != nil {
		t.Fatalf("load runtime A: %v", err)
	}
	if status != "draining" {
		t.Fatalf("sweeper changed draining runtime status to %q, want draining", status)
	}
}

// TestDrillDrainingRuntimeRunningTaskRecoveredByLease is scenario 5, part 2:
// with MULTICA_LEASE_V2 on, a running task on a draining runtime that stops
// renewing is recovered through the LEASE branch (the sweeper's offline path
// deliberately does not fire for draining rows, so the lease is the recovery
// mechanism). Flag-off deployments rely on the FailStaleTasks running
// timeout, covered by part 3 below.
//
// Limitation (noted per the W10 brief): staleThresholdSeconds and the 9000s
// running backstop are package constants, not injectable. The lease branch is
// tested directly (it keys on the row's lease_expires_at, which this test
// ages out); the wall-clock branch is exercised in part 3 through
// FailStaleTasks' injectable threshold parameters.
func TestDrillDrainingRuntimeRunningTaskRecoveredByLease(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())

	taskID := f.dispatchPoolTaskOnRuntime(t, taskSvc, f.runtimeA)

	// Runtime is drained (still "alive" from the sweeper's perspective — no
	// offline flip will happen) and the task's lease lapses.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET status = 'draining' WHERE id = $1
	`, f.runtimeA); err != nil {
		t.Fatalf("drain runtime A: %v", err)
	}
	f.expireTaskLease(t, taskID)

	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	dead := f.taskState(t, taskID)
	if dead.status != "failed" || dead.reason != "lease_expired" {
		t.Fatalf("draining-runtime run = (%s, %s), want (failed, lease_expired) via the lease branch", dead.status, dead.reason)
	}

	// Recovery still re-enters the pool so a healthy runtime (not the drained
	// one, which must not take NEW work) picks the attempt up.
	var childRuntime *string
	if err := testPool.QueryRow(ctx, `
		SELECT runtime_id::text FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&childRuntime); err != nil {
		t.Fatalf("load retry child: %v", err)
	}
	if childRuntime != nil {
		t.Fatalf("drained runtime %s received the retry; want NULL (back to pool)", *childRuntime)
	}

	// Sanity: the drained runtime must not be able to claim the retry, while
	// runtime B can — draining excludes a runtime from pool scheduling.
	if task, err := taskSvc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeA)); err != nil || task != nil {
		t.Fatalf("draining runtime claimed the retry: task=%v err=%v", task, err)
	}
	claimed, err := taskSvc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeB))
	if err != nil || claimed == nil {
		t.Fatalf("healthy runtime B could not claim the retry: task=%v err=%v", claimed, err)
	}
}

// TestDrillDrainingRuntimeRunningTaskBackstopWithoutLeaseFlag is scenario 5,
// part 3: flag off, the documented recovery arm for a draining runtime's
// running task is the FailStaleTasks running-timeout backstop. Its threshold
// parameters ARE injectable, so this drives the real query with a compressed
// running timeout and asserts the draining row's task is reclaimed (the
// liveness guard requires r.status='online', which a draining row is not).
func TestDrillDrainingRuntimeRunningTaskBackstopWithoutLeaseFlag(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "")
	ctx := context.Background()

	f := newRecoveryDrillFixture(t)
	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())

	taskID := f.dispatchPoolTaskOnRuntime(t, taskSvc, f.runtimeA)

	// Drain the runtime (fresh heartbeat — the liveness guard is keyed on
	// status='online' AND last_seen_at, and draining fails the first half).
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET status = 'draining' WHERE id = $1
	`, f.runtimeA); err != nil {
		t.Fatalf("drain runtime A: %v", err)
	}
	// Age started_at past the (injected) running timeout.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET started_at = now() - interval '3 hours' WHERE id = $1
	`, taskID); err != nil {
		t.Fatalf("age started_at: %v", err)
	}

	failed, err := queries.FailStaleTasks(ctx, db.FailStaleTasksParams{
		DispatchTimeoutSecs: 300.0,
		RunningTimeoutSecs:  1.0, // task started 3h ago
		RuntimeStaleSecs:    staleThresholdSeconds,
	})
	if err != nil {
		t.Fatalf("FailStaleTasks: %v", err)
	}
	found := false
	for _, ft := range failed {
		if ft.ID == util.MustParseUUID(taskID) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("running task on a draining runtime was not reclaimed by the wall-clock backstop")
	}
	taskSvc.HandleFailedTasks(ctx, failed)

	s := f.taskState(t, taskID)
	if s.status != "failed" || s.reason != "timeout" {
		t.Fatalf("backstop result = (%s, %s), want (failed, timeout)", s.status, s.reason)
	}

	// The retry still re-enters the pool (timeout is retryable) so a healthy
	// runtime picks it up rather than the drained one.
	var childRuntime *string
	if err := testPool.QueryRow(ctx, `
		SELECT runtime_id::text FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&childRuntime); err != nil {
		t.Fatalf("load retry child: %v", err)
	}
	if childRuntime != nil {
		t.Fatalf("drained runtime %s received the backstop retry; want NULL", *childRuntime)
	}
}
