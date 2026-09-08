package service

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskScheduler is the narrow seam over the queue's enqueue/claim/release
// operations (workbench P1/W7). Today it has exactly one implementation
// backed by the Postgres agent_task_queue table (postgresTaskScheduler in
// this file, a thin adapter around TaskService). The interface exists so a
// future implementation (external broker, sharded queue) can replace the
// mechanics without touching the dozen+ call sites.
//
// Placement note: the implementation plan drafted this as
// server/internal/scheduler/scheduler.go, but that package already exists as
// the cron job scheduler (manager.go, jobs_*.go) and a queue seam in a new
// package would also invert the dependency direction (the adapter needs
// TaskService, which lives here). It therefore lives in the service package
// next to the methods it wraps.
//
// Scope note: only the COMMON enqueue shape is converged. TaskService still
// exposes EnqueueTaskForMention / EnqueueTaskForSquadLeader(WithHandoff) /
// EnqueueTaskForThreadParent / EnqueueChatTask / EnqueueQuickCreateTask /
// EnqueueDeferred* — each takes a different trigger payload (explicit agent
// id, squad leader flags, chat session, quick-create prompt, fireAt
// deadline) and forcing them through one request struct would either lose
// typed fields or duplicate them as dead weight. Callers with those trigger
// kinds keep calling TaskService directly; only the issue-assignee form (the
// queue's canonical entry, shared by comment triggers, autopilot dispatch,
// issue assignment and the onboarding shim) flows through Enqueue.
//
// Migration policy: adoption is incremental. A call site switches to
// TaskScheduler when it needs the seam (testing with a fake, or a future
// non-Postgres queue); nothing forces the remaining call sites to migrate,
// and the migrated ones keep identical behavior because the default
// implementation only delegates.
type TaskScheduler interface {
	// Enqueue queues a run for an issue's assignee agent. It maps 1:1 to
	// TaskService.EnqueueTaskForIssue: Trigger.CommentID is optional and its
	// zero value means "no trigger comment" — the variadic tail of the
	// service method. The enqueued task is returned so callers that
	// broadcast or log the task id need no second query.
	Enqueue(ctx context.Context, trigger EnqueueRequest) (db.AgentTaskQueue, error)
	// Claim atomically claims the next runnable task for one runtime,
	// routing pool tasks first when the context carries the pool-sched-v1
	// capability (see WithPoolSchedEnabled). Maps 1:1 to
	// TaskService.ClaimTaskForRuntime: (nil, nil) means "nothing to claim".
	Claim(ctx context.Context, request ClaimRequest) (*db.AgentTaskQueue, error)
	// Release returns a claimed-but-not-started task to the queue after the
	// claim could not be delivered or finalized. Maps 1:1 to
	// TaskService.RequeueTaskAfterClaimFailure; the row's dispatched_at CAS
	// makes it release exactly the claim generation Claim handed out.
	//
	// Note on leases (W4): there is no standalone "cancel one lease"
	// operation today, and none is needed — RequeueAgentTaskAfterClaimFailure
	// clears lease_expires_at / lease_owner_runtime_id in the same UPDATE
	// that flips the row back to queued, and liveness of a started task is
	// otherwise enforced by lease expiry (FailExpiredLeaseTasks) plus
	// completion. Release is therefore the existing release semantics, not a
	// new one; the "leaseID" parameter sketched in the plan has no
	// counterpart in the schema — the claimed row itself is the lease
	// identity (task id + owning runtime + dispatched_at).
	Release(ctx context.Context, claimed db.AgentTaskQueue) (*db.AgentTaskQueue, error)
}

// EnqueueRequest is the common enqueue shape: run the agent assigned to
// Issue, optionally because of one trigger comment. Field names mirror the
// TaskService.EnqueueTaskForIssue parameters.
type EnqueueRequest struct {
	Issue            db.Issue
	TriggerCommentID pgtype.UUID // optional; zero value = no trigger comment
}

// ClaimRequest names the runtime asking for work. The pool-sched-v1
// capability travels on the context (WithPoolSchedEnabled), not here,
// because it is negotiated per daemon request by the handler layer.
type ClaimRequest struct {
	RuntimeID pgtype.UUID
}

// Scheduler returns the default Postgres-backed TaskScheduler view of this
// TaskService. The adapter holds no state of its own, so it is built on
// demand.
func (s *TaskService) Scheduler() TaskScheduler {
	return &postgresTaskScheduler{svc: s}
}

// postgresTaskScheduler adapts TaskScheduler onto TaskService. Every method
// is a one-line delegation — no business logic is copied, so behavior is
// identical to calling TaskService directly.
type postgresTaskScheduler struct {
	svc *TaskService
}

var _ TaskScheduler = (*postgresTaskScheduler)(nil)

func (p *postgresTaskScheduler) Enqueue(ctx context.Context, trigger EnqueueRequest) (db.AgentTaskQueue, error) {
	if !trigger.TriggerCommentID.Valid {
		return p.svc.EnqueueTaskForIssue(ctx, trigger.Issue)
	}
	return p.svc.EnqueueTaskForIssue(ctx, trigger.Issue, trigger.TriggerCommentID)
}

func (p *postgresTaskScheduler) Claim(ctx context.Context, request ClaimRequest) (*db.AgentTaskQueue, error) {
	return p.svc.ClaimTaskForRuntime(ctx, request.RuntimeID)
}

func (p *postgresTaskScheduler) Release(ctx context.Context, claimed db.AgentTaskQueue) (*db.AgentTaskQueue, error) {
	return p.svc.RequeueTaskAfterClaimFailure(ctx, claimed)
}
