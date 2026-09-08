package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// schedulerIssueFixture creates a private workspace with one online runtime,
// one agent bound to it, and one member-created issue assigned to that agent
// — the shape EnqueueTaskForIssue needs. Everything is cleaned up on test
// end, so the test cannot pollute the shared database.
func schedulerIssueFixture(t *testing.T, pool *pgxpool.Pool) (workspaceID, userID, agentID, issueID, runtimeID string) {
	t.Helper()
	ctx := context.Background()

	suffix := time.Now().UnixNano()
	if err := pool.QueryRow(ctx, `
		INSERT INTO "user" (name, email) VALUES ('Scheduler Adapter Test', $1) RETURNING id
	`, fmt.Sprintf("scheduler-adapter-%d@multica.ai", suffix)).Scan(&userID); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM "user" WHERE id = $1`, userID) })

	if err := pool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Scheduler Adapter Test', $1, 'w7 scheduler adapter test workspace', 'W7S') RETURNING id
	`, fmt.Sprintf("scheduler-adapter-%d", suffix)).Scan(&workspaceID); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, workspaceID) })

	if _, err := pool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, workspaceID, userID); err != nil {
		t.Fatalf("create member: %v", err)
	}

	if err := pool.QueryRow(ctx, `
		INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, device_info, metadata, owner_id)
		VALUES ($1, 'scheduler-adapter-runtime', 'cloud', 'scheduler_test', 'online', 't', '{}'::jsonb, $2)
		RETURNING id
	`, workspaceID, userID).Scan(&runtimeID); err != nil {
		t.Fatalf("create runtime: %v", err)
	}

	if err := pool.QueryRow(ctx, `
		INSERT INTO agent (workspace_id, name, description, runtime_mode, runtime_config, runtime_id, visibility,
			max_concurrent_tasks, owner_id)
		VALUES ($1, 'scheduler-adapter-agent', '', 'cloud', '{}'::jsonb, $2, 'private', 2, $3)
		RETURNING id
	`, workspaceID, runtimeID, userID).Scan(&agentID); err != nil {
		t.Fatalf("create agent: %v", err)
	}

	if err := pool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position,
			assignee_type, assignee_id)
		VALUES ($1, 'scheduler adapter issue', 'in_progress', 'medium', $2, 'member',
			(SELECT COALESCE(MAX(number), 950000) + 1 FROM issue WHERE workspace_id = $1), 0, 'agent', $3)
		RETURNING id
	`, workspaceID, userID, agentID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	return workspaceID, userID, agentID, issueID, runtimeID
}

// schedulerSecondIssue adds one more issue assigned to the same agent so the
// seam path can enqueue a fresh task after the direct-path task was consumed.
func schedulerSecondIssue(t *testing.T, pool *pgxpool.Pool, workspaceID, userID, agentID string) string {
	t.Helper()
	ctx := context.Background()
	var issueID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position,
			assignee_type, assignee_id)
		VALUES ($1, 'scheduler adapter issue 2', 'in_progress', 'medium', $2, 'member',
			(SELECT COALESCE(MAX(number), 950000) + 1 FROM issue WHERE workspace_id = $1), 0, 'agent', $3)
		RETURNING id
	`, workspaceID, userID, agentID).Scan(&issueID); err != nil {
		t.Fatalf("create second issue: %v", err)
	}
	return issueID
}

// schedulerIssue mirrors the db.Issue fields enqueueIssueTask reads: the
// assignee drives the agent, the creator drives attribution, and workspace +
// priority are stamped onto the task row.
func schedulerIssue(workspaceID, userID, agentID, issueID string) db.Issue {
	return db.Issue{
		ID:           util.MustParseUUID(issueID),
		WorkspaceID:  util.MustParseUUID(workspaceID),
		CreatorType:  "member",
		CreatorID:    util.MustParseUUID(userID),
		AssigneeType: pgtype.Text{String: "agent", Valid: true},
		AssigneeID:   util.MustParseUUID(agentID),
		Priority:     "medium",
	}
}

// TestPostgresTaskSchedulerAdapterRoundTrip drives the W7 seam end to end
// against the real database — enqueue → claim → release — and asserts the
// adapter is behavior-identical to calling TaskService directly:
//
//   - Enqueue produces the same queued row EnqueueTaskForIssue produces
//     (assignee agent, issue link, priority mapping, no trigger comment);
//   - Claim returns the exact enqueued row in `dispatched` for the bound
//     runtime, and reports empty (nil, nil) once the queue is drained;
//   - Release puts the same row back to `queued` with its dispatch/lease
//     columns cleared, so a second claim hands it out again.
func TestPostgresTaskSchedulerAdapterRoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	workspaceID, userID, agentID, issueID, runtimeID := schedulerIssueFixture(t, pool)

	svc := NewTaskService(db.New(pool), pool, nil, events.New())
	scheduler := svc.Scheduler()
	if scheduler == nil {
		t.Fatal("Scheduler() returned nil")
	}

	// --- Baseline: the direct service calls the adapter delegates to. ----
	direct, err := svc.EnqueueTaskForIssue(ctx, schedulerIssue(workspaceID, userID, agentID, issueID))
	if err != nil {
		t.Fatalf("EnqueueTaskForIssue (direct): %v", err)
	}
	if direct.Status != "queued" {
		t.Fatalf("direct enqueue status = %q, want queued", direct.Status)
	}
	if util.UUIDToString(direct.AgentID) != agentID {
		t.Fatalf("direct enqueue agent = %s, want %s", util.UUIDToString(direct.AgentID), agentID)
	}
	if util.UUIDToString(direct.IssueID) != issueID {
		t.Fatalf("direct enqueue issue = %s, want %s", util.UUIDToString(direct.IssueID), issueID)
	}
	if direct.Priority != 2 { // priorityToInt("medium")
		t.Fatalf("direct enqueue priority = %d, want 2", direct.Priority)
	}

	directClaim, err := svc.ClaimTaskForRuntime(ctx, util.MustParseUUID(runtimeID))
	if err != nil || directClaim == nil {
		t.Fatalf("claim direct task: task=%v err=%v", directClaim, err)
	}
	if util.UUIDToString(directClaim.ID) != util.UUIDToString(direct.ID) {
		t.Fatalf("direct claim returned task %s, want %s", util.UUIDToString(directClaim.ID), util.UUIDToString(direct.ID))
	}
	// Consume the baseline task the way the daemon would (start it) instead of
	// releasing it: a released row would re-enter the queue and, being older,
	// win the next claim ahead of the seam task.
	if _, err := pool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1
	`, directClaim.ID); err != nil {
		t.Fatalf("start direct task: %v", err)
	}

	// --- Enqueue through the seam: same row shape as the direct path. ----
	secondIssueID := schedulerSecondIssue(t, pool, workspaceID, userID, agentID)
	viaSeam, err := scheduler.Enqueue(ctx, EnqueueRequest{Issue: schedulerIssue(workspaceID, userID, agentID, secondIssueID)})
	if err != nil {
		t.Fatalf("scheduler.Enqueue: %v", err)
	}
	if viaSeam.Status != "queued" {
		t.Fatalf("seam enqueue status = %q, want queued", viaSeam.Status)
	}
	if util.UUIDToString(viaSeam.AgentID) != agentID || util.UUIDToString(viaSeam.IssueID) != secondIssueID {
		t.Fatalf("seam enqueue agent/issue = %s/%s, want %s/%s",
			util.UUIDToString(viaSeam.AgentID), util.UUIDToString(viaSeam.IssueID), agentID, secondIssueID)
	}
	if viaSeam.Priority != direct.Priority {
		t.Fatalf("seam enqueue priority = %d, want %d (same issue priority)", viaSeam.Priority, direct.Priority)
	}

	// --- Claim through the seam: the queued row, dispatched. -------------
	claimed, err := scheduler.Claim(ctx, ClaimRequest{RuntimeID: util.MustParseUUID(runtimeID)})
	if err != nil {
		t.Fatalf("scheduler.Claim: %v", err)
	}
	if claimed == nil {
		t.Fatal("scheduler.Claim returned nil task, want the enqueued task")
	}
	if util.UUIDToString(claimed.ID) != util.UUIDToString(viaSeam.ID) {
		t.Fatalf("claimed task = %s, want %s", util.UUIDToString(claimed.ID), util.UUIDToString(viaSeam.ID))
	}
	if claimed.Status != "dispatched" {
		t.Fatalf("claimed status = %q, want dispatched", claimed.Status)
	}
	if util.UUIDToString(claimed.RuntimeID) != runtimeID {
		t.Fatalf("claimed runtime = %s, want %s", util.UUIDToString(claimed.RuntimeID), runtimeID)
	}

	again, err := scheduler.Claim(ctx, ClaimRequest{RuntimeID: util.MustParseUUID(runtimeID)})
	if err != nil {
		t.Fatalf("scheduler.Claim (drained): %v", err)
	}
	if again != nil {
		t.Fatalf("drained claim returned task %s, want nil", util.UUIDToString(again.ID))
	}

	// --- Release through the seam: back to queued, columns cleared. ------
	released, err := scheduler.Release(ctx, *claimed)
	if err != nil {
		t.Fatalf("scheduler.Release: %v", err)
	}
	if released == nil {
		t.Fatal("scheduler.Release returned nil task")
	}
	if released.Status != "queued" {
		t.Fatalf("released status = %q, want queued", released.Status)
	}
	if released.DispatchedAt.Valid || released.PrepareLeaseExpiresAt.Valid {
		t.Fatalf("released task kept dispatch columns: dispatched_at=%v prepare_lease=%v",
			released.DispatchedAt, released.PrepareLeaseExpiresAt)
	}
	if released.LeaseExpiresAt.Valid || released.LeaseOwnerRuntimeID.Valid {
		t.Fatalf("released task kept lease columns: expires=%v owner=%v",
			released.LeaseExpiresAt, released.LeaseOwnerRuntimeID)
	}

	// The enqueue→claim→release→claim cycle actually closes.
	reclaimed, err := scheduler.Claim(ctx, ClaimRequest{RuntimeID: util.MustParseUUID(runtimeID)})
	if err != nil {
		t.Fatalf("scheduler.Claim (after release): %v", err)
	}
	if reclaimed == nil || util.UUIDToString(reclaimed.ID) != util.UUIDToString(viaSeam.ID) {
		t.Fatalf("claim after release = %v, want task %s", reclaimed, util.UUIDToString(viaSeam.ID))
	}
}

// TestPostgresTaskSchedulerReleaseRejectsForeignGeneration pins the CAS half
// of Release: a claim snapshot whose dispatched_at does not match the row's
// current generation must be refused instead of rolling back a newer state,
// exactly like RequeueTaskAfterClaimFailure.
func TestPostgresTaskSchedulerReleaseRejectsForeignGeneration(t *testing.T) {
	ctx := context.Background()
	pool := newTaskClaimRacePool(t)
	workspaceID, userID, agentID, issueID, runtimeID := schedulerIssueFixture(t, pool)

	svc := NewTaskService(db.New(pool), pool, nil, events.New())
	scheduler := svc.Scheduler()

	// The pre-claim snapshot carries no dispatched_at; only the claim result
	// is a releasable generation.
	enqueued, err := scheduler.Enqueue(ctx, EnqueueRequest{Issue: schedulerIssue(workspaceID, userID, agentID, issueID)})
	if err != nil {
		t.Fatalf("scheduler.Enqueue: %v", err)
	}
	claimed, err := scheduler.Claim(ctx, ClaimRequest{RuntimeID: util.MustParseUUID(runtimeID)})
	if err != nil || claimed == nil {
		t.Fatalf("claim: task=%v err=%v", claimed, err)
	}

	if _, err := scheduler.Release(ctx, enqueued); err == nil {
		t.Fatal("release with a pre-claim snapshot should fail, got nil error")
	}

	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, claimed.ID).Scan(&status); err != nil {
		t.Fatalf("load task status: %v", err)
	}
	if status != "dispatched" {
		t.Fatalf("task status after refused release = %q, want dispatched", status)
	}
}
