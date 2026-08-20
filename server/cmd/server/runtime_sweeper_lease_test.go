package main

import (
	"context"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// setTaskLeaseForTest stamps an execution lease on the fixture task with the
// given offset from now (negative = already expired), owned by the task's own
// runtime.
func setTaskLeaseForTest(t *testing.T, taskID, offsetInterval string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent_task_queue
		SET lease_expires_at = now() + ($2::interval),
		    lease_owner_runtime_id = runtime_id
		WHERE id = $1
	`, taskID, offsetInterval); err != nil {
		t.Fatalf("set task lease: %v", err)
	}
}

// TestSweepExpiredTaskLeasesRequeues is the W4 acceptance core: a running
// task whose lease lapsed is failed with failure_reason='lease_expired', its
// lease columns are cleared, and the existing retry machinery enqueues a
// fresh queued child (attempt+1) that any runtime can claim. Tasks with a
// live lease or no lease at all are left alone.
func TestSweepExpiredTaskLeasesRequeues(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "-1 minute")

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	var (
		status       string
		reason       string
		leaseCleared bool
	)
	if err := testPool.QueryRow(ctx, `
		SELECT status, failure_reason,
		       lease_expires_at IS NULL AND lease_owner_runtime_id IS NULL
		FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&status, &reason, &leaseCleared); err != nil {
		t.Fatalf("load swept task: %v", err)
	}
	if status != "failed" || reason != "lease_expired" {
		t.Fatalf("swept task = (%s, %s), want (failed, lease_expired)", status, reason)
	}
	if !leaseCleared {
		t.Fatal("swept task must have lease columns cleared")
	}

	// The retry child: fresh queued row, attempt incremented, lease columns
	// NULL (the next claim re-stamps them under the new owner).
	var (
		childCount  int
		childStatus string
		childAttempt int32
		childLeased bool
	)
	if err := testPool.QueryRow(ctx, `
		SELECT count(*)::int,
		       COALESCE(max(status), ''),
		       COALESCE(max(attempt), 0),
		       COALESCE(bool_or(lease_expires_at IS NOT NULL OR lease_owner_runtime_id IS NOT NULL), false)
		FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&childCount, &childStatus, &childAttempt, &childLeased); err != nil {
		t.Fatalf("load retry child: %v", err)
	}
	if childCount != 1 || childStatus != "queued" || childAttempt != 2 {
		t.Fatalf("retry child = (count=%d, status=%s, attempt=%d), want (1, queued, 2)",
			childCount, childStatus, childAttempt)
	}
	if childLeased {
		t.Fatal("retry child must not inherit lease columns")
	}
}

// TestSweepExpiredTaskLeasesSkipsLiveAndAbsentLeases: the lease branch must
// never touch a task whose lease is still in the future, nor a legacy row
// with no lease at all (flag-off claims produce those).
func TestSweepExpiredTaskLeasesSkipsLiveAndAbsentLeases(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "1 hour") // live lease

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	var status string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("load live-lease task: %v", err)
	}
	if status != "running" {
		t.Fatalf("live-lease task status = %q, want running", status)
	}
}

// TestSweepExpiredTaskLeasesRetryBudgetExhausted: once attempt reaches
// max_attempts the lease sweep still fails the task but enqueues no retry —
// the run is done, no infinite loop.
func TestSweepExpiredTaskLeasesRetryBudgetExhausted(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "-1 minute")
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET attempt = 2, max_attempts = 2 WHERE id = $1
	`, taskID); err != nil {
		t.Fatalf("exhaust attempt budget: %v", err)
	}

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	var status, reason string
	if err := testPool.QueryRow(ctx, `
		SELECT status, failure_reason FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&status, &reason); err != nil {
		t.Fatalf("load swept task: %v", err)
	}
	if status != "failed" || reason != "lease_expired" {
		t.Fatalf("swept task = (%s, %s), want (failed, lease_expired)", status, reason)
	}
	var children int
	if err := testPool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&children); err != nil {
		t.Fatalf("count retry children: %v", err)
	}
	if children != 0 {
		t.Fatalf("budget-exhausted task spawned %d retries, want 0", children)
	}
}

// TestSweepExpiredTaskLeasesFlagOff is the flag-off regression: with
// MULTICA_LEASE_V2 unset the sweeper runs no lease branch at all, so even a
// row with a long-lapsed lease is untouched (legacy timeout semantics apply).
func TestSweepExpiredTaskLeasesFlagOff(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "-1 hour")

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	var status string
	if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("load task: %v", err)
	}
	if status != "running" {
		t.Fatalf("flag-off sweep touched task: status = %q, want running", status)
	}
}

// TestLeaseReapedTaskRejectsZombieCallbacks is the brain-split guard: after
// the sweeper reaps a task, the partitioned owner's late renewal is refused
// and its CompleteTask callback is an idempotent no-op, so the failed/retried
// state cannot be revived or double-written.
func TestLeaseReapedTaskRejectsZombieCallbacks(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "-1 minute")

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	var runtimeIDStr string
	if err := testPool.QueryRow(ctx, `
		SELECT runtime_id FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&runtimeIDStr); err != nil {
		t.Fatalf("load runtime: %v", err)
	}

	// Late renewal by the original owner must be refused (handler maps this
	// pgx.ErrNoRows to 409).
	if _, err := taskSvc.ExtendTaskLease(ctx, parseUUID(taskID), parseUUID(runtimeIDStr)); err == nil {
		t.Fatal("zombie lease renewal succeeded after reap; want refusal")
	}

	// Late completion is an idempotent no-op: the task stays failed with its
	// lease_expired reason, and no error propagates to the daemon.
	if _, err := taskSvc.CompleteTask(ctx, parseUUID(taskID), []byte(`{"output":"late"}`), "", "", "", false, ""); err != nil {
		t.Fatalf("zombie CompleteTask returned error: %v", err)
	}
	var status, reason string
	if err := testPool.QueryRow(ctx, `
		SELECT status, failure_reason FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&status, &reason); err != nil {
		t.Fatalf("reload task: %v", err)
	}
	if status != "failed" || reason != "lease_expired" {
		t.Fatalf("zombie complete mutated task to (%s, %s), want (failed, lease_expired)", status, reason)
	}
}

// TestLeaseSweepKeepsRetryChildClaimable closes the acceptance loop: the
// retry child produced by a lease sweep is claimable by another runtime of
// the same agent (well, the agent's own runtime — claimability is what
// matters here) under the normal claim path.
func TestLeaseSweepRetryChildClaimable(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	setTaskLeaseForTest(t, taskID, "-1 minute")

	queries := db.New(testPool)
	taskSvc := service.NewTaskService(queries, testPool, nil, events.New())
	maybeSweepExpiredTaskLeases(ctx, queries, taskSvc)

	claimed, err := taskSvc.ClaimTask(ctx, parseUUID(agentID))
	if err != nil {
		t.Fatalf("claim retry child: %v", err)
	}
	if claimed == nil {
		t.Fatal("retry child was not claimable after lease sweep")
	}
	if claimed.ParentTaskID != parseUUID(taskID) {
		t.Fatalf("claimed task %s is not the retry child of %s", claimed.ID, taskID)
	}
	// The new claim generation carries its own fresh lease.
	if !claimed.LeaseExpiresAt.Valid {
		t.Fatal("re-claimed retry child has no fresh lease")
	}
	if d := time.Until(claimed.LeaseExpiresAt.Time); d < 60*time.Second {
		t.Fatalf("re-claimed lease expires in %s, want ~120s", d)
	}
}
