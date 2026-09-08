package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// claimLeaseRuntime resolves the runtime a claimed task was dispatched to,
// for lease-owner assertions against fixtures that only return the agent id.
func claimLeaseRuntime(t *testing.T, ctx context.Context, pool *pgxpool.Pool, agentID string) string {
	t.Helper()
	var runtimeID string
	if err := pool.QueryRow(ctx, `SELECT runtime_id FROM agent WHERE id = $1`, agentID).Scan(&runtimeID); err != nil {
		t.Fatalf("resolve agent runtime: %v", err)
	}
	return runtimeID
}

// TestClaimTaskWritesLeaseWhenFlagOn pins the W4 claim contract: with
// MULTICA_LEASE_V2=1 the successful claim stamps a ~120s execution lease
// owned by the claiming runtime, in the same transaction as the dispatch.
func TestClaimTaskWritesLeaseWhenFlagOn(t *testing.T) {
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	runtimeID := claimLeaseRuntime(t, ctx, pool, agentID)
	svc := NewTaskService(db.New(pool), pool, nil, events.New())

	before := time.Now()
	task, err := svc.ClaimTask(ctx, util.MustParseUUID(agentID))
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if task == nil {
		t.Fatal("expected a claimed task")
	}
	if !task.LeaseExpiresAt.Valid {
		t.Fatal("claimed task has no lease_expires_at")
	}
	if got := util.UUIDToString(task.LeaseOwnerRuntimeID); got != runtimeID {
		t.Fatalf("lease owner = %s, want claiming runtime %s", got, runtimeID)
	}
	if d := task.LeaseExpiresAt.Time.Sub(before); d < 90*time.Second || d > 130*time.Second {
		t.Fatalf("lease TTL = %s, want ~120s", d)
	}
}

// TestClaimTaskNoLeaseWhenFlagOff is the flag-off regression: the claim path
// must not touch the lease columns, leaving them NULL exactly as a pre-W4
// server would.
func TestClaimTaskNoLeaseWhenFlagOff(t *testing.T) {
	t.Setenv("MULTICA_LEASE_V2", "")
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	svc := NewTaskService(db.New(pool), pool, nil, events.New())

	task, err := svc.ClaimTask(ctx, util.MustParseUUID(agentID))
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if task == nil {
		t.Fatal("expected a claimed task")
	}
	if task.LeaseExpiresAt.Valid || task.LeaseOwnerRuntimeID.Valid {
		t.Fatalf("flag-off claim wrote lease columns: expires=%v owner=%v",
			task.LeaseExpiresAt, task.LeaseOwnerRuntimeID)
	}
}

// TestClaimTaskConcurrentSingleWinnerWithLease extends the SKIP LOCKED
// exclusivity contract (TestClaimTaskConcurrentCapacityRespected) to the
// lease columns: two racing claims over the same agent's queue produce
// exactly one winner, and the winner carries a lease owned by its runtime.
func TestClaimTaskConcurrentSingleWinnerWithLease(t *testing.T) {
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	runtimeID := claimLeaseRuntime(t, ctx, pool, agentID)
	agentUUID := util.MustParseUUID(agentID)
	svc := NewTaskService(db.New(pool), pool, nil, events.New())

	const workers = 2
	start := make(chan struct{})
	claimed := make(chan db.AgentTaskQueue, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			task, err := svc.ClaimTask(ctx, agentUUID)
			if err != nil {
				errs <- err
				return
			}
			if task != nil {
				claimed <- *task
			}
		}()
	}
	close(start)
	wg.Wait()
	close(claimed)
	close(errs)

	for err := range errs {
		t.Fatalf("claim: %v", err)
	}
	var winners []db.AgentTaskQueue
	for task := range claimed {
		winners = append(winners, task)
	}
	if len(winners) != 1 {
		t.Fatalf("concurrent claims produced %d winners, want exactly 1", len(winners))
	}
	winner := winners[0]
	if !winner.LeaseExpiresAt.Valid {
		t.Fatal("winning claim has no lease_expires_at")
	}
	if got := util.UUIDToString(winner.LeaseOwnerRuntimeID); got != runtimeID {
		t.Fatalf("lease owner = %s, want %s", got, runtimeID)
	}
}

// TestExtendTaskLeaseSemantics covers the renewal contract: the owner
// refreshes lease_expires_at; a non-owner runtime and a terminal task are
// both refused with pgx.ErrNoRows (the handler maps it to 409).
func TestExtendTaskLeaseSemantics(t *testing.T) {
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	runtimeID := claimLeaseRuntime(t, ctx, pool, agentID)
	svc := NewTaskService(db.New(pool), pool, nil, events.New())

	task, err := svc.ClaimTask(ctx, util.MustParseUUID(agentID))
	if err != nil || task == nil {
		t.Fatalf("claim: task=%v err=%v", task, err)
	}
	runtimeUUID := util.MustParseUUID(runtimeID)

	// Shrink the lease so a successful renewal is observably a refresh.
	if _, err := pool.Exec(ctx, `
		UPDATE agent_task_queue SET lease_expires_at = now() + interval '5 seconds' WHERE id = $1
	`, task.ID); err != nil {
		t.Fatalf("shrink lease: %v", err)
	}
	renewed, err := svc.ExtendTaskLease(ctx, task.ID, runtimeUUID)
	if err != nil {
		t.Fatalf("owner extend: %v", err)
	}
	if d := time.Until(renewed.LeaseExpiresAt.Time); d < 60*time.Second {
		t.Fatalf("renewed lease expires in %s, want ~120s", d)
	}

	// Non-owner runtime is refused.
	nonOwner := pgtype.UUID{Bytes: [16]byte{0xde, 0xad}, Valid: true}
	if _, err := svc.ExtendTaskLease(ctx, task.ID, nonOwner); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("non-owner extend err = %v, want pgx.ErrNoRows", err)
	}

	// Terminal task is refused even for the owner (brain-split guard: a
	// zombie daemon must not revive a finalized run).
	if _, err := pool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1
	`, task.ID); err != nil {
		t.Fatalf("finalize task: %v", err)
	}
	if _, err := svc.ExtendTaskLease(ctx, task.ID, runtimeUUID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("terminal-task extend err = %v, want pgx.ErrNoRows", err)
	}
}

// leaseFailedTaskFixture inserts a failed task row as the lease sweeper would
// have written it (reason lease_expired, leases cleared) and returns its id.
func leaseFailedTaskFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, agentID, issueID string, attempt, maxAttempts int32) string {
	t.Helper()
	var taskID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, context,
			dispatched_at, started_at, completed_at,
			error, failure_reason, attempt, max_attempts
		)
		SELECT a.id, a.runtime_id, $2, 'failed', 0, '{}'::jsonb,
		       now() - interval '10 minutes', now() - interval '10 minutes', now(),
		       'task lease expired', 'lease_expired', $3, $4
		FROM agent a WHERE a.id = $1
		RETURNING id
	`, agentID, issueID, attempt, maxAttempts).Scan(&taskID); err != nil {
		t.Fatalf("create failed lease task: %v", err)
	}
	return taskID
}

// leaseFailedIssue creates an issue for the fixture agent so the retry
// machinery (which requires an issue or chat link) is eligible.
func leaseFailedIssue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, agentID string) string {
	t.Helper()
	var issueID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		SELECT a.workspace_id, 'lease retry issue', 'in_progress', 'none', a.owner_id, 'member',
		       (SELECT COALESCE(MAX(number), 940000) + 1 FROM issue WHERE workspace_id = a.workspace_id), 0
		FROM agent a WHERE a.id = $1
		RETURNING id
	`, agentID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, issueID) })
	return issueID
}

// TestMaybeRetryFailedTaskLeaseExpired pins the retry half of the sweeper
// flow: a lease_expired failure requeues within the attempt budget, and the
// retry child is a fresh row with cleared lease columns (the next claim
// re-stamps them). Budget exhaustion leaves the task failed with no child.
func TestMaybeRetryFailedTaskLeaseExpired(t *testing.T) {
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	runtimeID := claimLeaseRuntime(t, ctx, pool, agentID)
	svc := NewTaskService(db.New(pool), pool, nil, events.New())

	issueID := leaseFailedIssue(t, ctx, pool, agentID)
	parentID := leaseFailedTaskFixture(t, ctx, pool, agentID, issueID, 1, 2)
	parent, err := db.New(pool).GetAgentTask(ctx, util.MustParseUUID(parentID))
	if err != nil {
		t.Fatalf("load parent: %v", err)
	}

	child, err := svc.MaybeRetryFailedTask(ctx, parent)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if child == nil {
		t.Fatal("expected a retry child for lease_expired within budget")
	}
	if child.Status != "queued" {
		t.Fatalf("child status = %q, want queued", child.Status)
	}
	if child.Attempt != 2 || child.MaxAttempts != 2 {
		t.Fatalf("child attempt/max = %d/%d, want 2/2", child.Attempt, child.MaxAttempts)
	}
	if child.LeaseExpiresAt.Valid || child.LeaseOwnerRuntimeID.Valid {
		t.Fatal("retry child must carry no lease; the next claim re-stamps it")
	}
	if got := util.UUIDToString(child.RuntimeID); got != runtimeID {
		t.Fatalf("child runtime = %s, want inherited %s", got, runtimeID)
	}

	// Budget exhausted: attempt == max_attempts → no retry, stays failed.
	exhaustedID := leaseFailedTaskFixture(t, ctx, pool, agentID, issueID, 2, 2)
	exhausted, err := db.New(pool).GetAgentTask(ctx, util.MustParseUUID(exhaustedID))
	if err != nil {
		t.Fatalf("load exhausted parent: %v", err)
	}
	child, err = svc.MaybeRetryFailedTask(ctx, exhausted)
	if err != nil {
		t.Fatalf("retry exhausted: %v", err)
	}
	if child != nil {
		t.Fatalf("expected no retry past max_attempts, got child %s", util.UUIDToString(child.ID))
	}
}

// TestTaskLeaseExtendVsExpireRace crosses the renewal loop with the reaper on
// a real database: one goroutine keeps renewing a deliberately tiny lease
// while another runs the sweeper query. Whichever interleaving wins, the row
// must end in one of exactly two consistent states — failed with cleared
// lease columns, or still running with a lease in the future. No error other
// than pgx.ErrNoRows (post-reap renewals) may escape either side.
func TestTaskLeaseExtendVsExpireRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	agentID := createClaimCapacityFixture(t, ctx, pool)
	runtimeID := claimLeaseRuntime(t, ctx, pool, agentID)
	issueID := leaseFailedIssue(t, ctx, pool, agentID)
	queries := db.New(pool)

	var taskID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, context,
			dispatched_at, started_at, lease_expires_at, lease_owner_runtime_id
		)
		VALUES ($1, $2, $3, 'running', 0, '{}'::jsonb, now(), now(),
		        now() + interval '100 milliseconds', $2)
		RETURNING id
	`, agentID, runtimeID, issueID).Scan(&taskID); err != nil {
		t.Fatalf("create running leased task: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, taskID)
	})

	taskUUID := util.MustParseUUID(taskID)
	runtimeUUID := util.MustParseUUID(runtimeID)
	deadline := time.Now().Add(1500 * time.Millisecond)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { // renewer: tiny lease so the reaper has real windows to win
		defer wg.Done()
		for time.Now().Before(deadline) {
			_, err := queries.ExtendAgentTaskLease(ctx, db.ExtendAgentTaskLeaseParams{
				TaskID:              taskUUID,
				LeaseOwnerRuntimeID: runtimeUUID,
				LeaseSecs:           0.1,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				errs <- err
				return
			}
		}
	}()
	go func() { // reaper
		defer wg.Done()
		for time.Now().Before(deadline) {
			if _, err := queries.FailExpiredLeaseTasks(ctx, 10); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("race participant failed: %v", err)
	}

	var (
		status    string
		leaseLeft bool
		leaseWhen pgtype.Timestamptz
		reason    pgtype.Text
	)
	if err := pool.QueryRow(ctx, `
		SELECT status, lease_expires_at IS NOT NULL, lease_expires_at, failure_reason
		FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&status, &leaseLeft, &leaseWhen, &reason); err != nil {
		t.Fatalf("load raced task: %v", err)
	}
	switch status {
	case "failed":
		if reason.String != "lease_expired" {
			t.Fatalf("failed with reason %q, want lease_expired", reason.String)
		}
		if leaseLeft {
			t.Fatal("failed task must have lease columns cleared")
		}
	case "running":
		if !leaseLeft || !leaseWhen.Time.After(time.Now()) {
			t.Fatal("surviving task must hold a lease in the future")
		}
	default:
		t.Fatalf("raced task ended in unexpected status %q", status)
	}
}
