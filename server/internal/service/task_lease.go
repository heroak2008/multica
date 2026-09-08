package service

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// W4 (workbench P1): task execution lease.
//
// prepare_lease_expires_at only covers the dispatched→started window and is
// cleared by StartAgentTask; afterwards a task proves liveness only via the
// daemon-wide runtime heartbeat, which lets a partitioned-but-online daemon
// pin a task until the coarse wall-clock sweeper backstop fires. The
// execution lease closes that gap: the claiming runtime takes a short lease
// at claim time and renews it for the whole dispatched→running lifetime, and
// the sweeper fails (then auto-retries) any non-terminal task whose lease
// lapsed.
//
// The whole path is gated behind the MULTICA_LEASE_V2 env flag so deployments
// can ship the schema + code dark and enable it deliberately. With the flag
// off, claim writes no lease columns, the sweeper runs no lease branch, and
// the extend endpoint is not mounted — byte-identical legacy behavior.

// taskLeaseDuration is the lease TTL written at claim and at every renewal.
// The daemon renews every taskLeaseRenewInterval (30s client-side), so 120s
// tolerates several lost renewals before the sweeper may reap the task.
const taskLeaseDuration = 120 * time.Second

// LeaseV2Enabled reports whether the W4 execution-lease path is armed
// (MULTICA_LEASE_V2=1). Read dynamically so tests can toggle it with
// t.Setenv; the process env is fixed at startup in production.
func LeaseV2Enabled() bool {
	return os.Getenv("MULTICA_LEASE_V2") == "1"
}

// setTaskLease stamps a fresh execution lease on a just-claimed (or
// reclaimed) task. The claiming runtime becomes the lease owner — the only
// actor ExtendAgentTaskLease will accept renewals from. No-op when the flag
// is off; the task is returned unchanged so callers can use the result
// unconditionally.
func setTaskLease(ctx context.Context, q *db.Queries, task db.AgentTaskQueue) (db.AgentTaskQueue, error) {
	if !LeaseV2Enabled() {
		return task, nil
	}
	leased, err := q.SetAgentTaskLease(ctx, db.SetAgentTaskLeaseParams{
		TaskID:              task.ID,
		LeaseOwnerRuntimeID: task.RuntimeID,
		LeaseSecs:           taskLeaseDuration.Seconds(),
	})
	if err != nil {
		return task, fmt.Errorf("set task lease: %w", err)
	}
	return leased, nil
}

// refreshTaskLeaseBestEffort re-stamps the lease on a reclaimed task. The
// reclaim path has already committed the redelivery, so a lease-write failure
// must not fail the claim: the row simply keeps a NULL/stale lease, which the
// sweeper's lease branch ignores, degrading to legacy timeout semantics.
func (s *TaskService) refreshTaskLeaseBestEffort(ctx context.Context, task db.AgentTaskQueue) db.AgentTaskQueue {
	if !LeaseV2Enabled() {
		return task
	}
	leased, err := setTaskLease(ctx, s.Queries, task)
	if err != nil {
		slog.Warn("task lease: stamp on reclaim failed; task degrades to legacy timeout semantics",
			"task_id", util.UUIDToString(task.ID), "error", err)
		return task
	}
	return leased
}

// ExtendTaskLease renews the execution lease of a non-terminal task owned by
// the calling runtime. Returns pgx.ErrNoRows (wrapped) when the caller is not
// the lease owner or the task already reached a terminal state — the handler
// maps that to 409 so a zombie daemon stops renewing instead of reviving a
// finished/retried run.
func (s *TaskService) ExtendTaskLease(ctx context.Context, taskID, runtimeID pgtype.UUID) (*db.AgentTaskQueue, error) {
	task, err := s.Queries.ExtendAgentTaskLease(ctx, db.ExtendAgentTaskLeaseParams{
		TaskID:              taskID,
		LeaseOwnerRuntimeID: runtimeID,
		LeaseSecs:           taskLeaseDuration.Seconds(),
	})
	if err != nil {
		return nil, fmt.Errorf("extend task lease: %w", err)
	}
	return &task, nil
}
