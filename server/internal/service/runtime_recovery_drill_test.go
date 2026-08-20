package service

// W10 故障恢复演练 (failure-recovery drills), service half.
//
// These tests pin the service-layer contracts of the drill scenarios whose
// logic lives in TaskService rather than in the sweeper tick:
//
//	Drill 1 (prior-session propagation) — the retry child of a lease-expired
//	          run carries the dead run's session_id/work_dir, and the claim-side
//	          resume resolution follows the documented rules: the workdir is
//	          offered to any runtime, the provider session only to the runtime
//	          that ran the prior attempt (a cross-runtime session id cannot be
//	          resolved by the new runtime, so it is withheld while the workdir
//	          still rides along).
//	Drill 3 (waiting_local_directory) — a task parked on the local-directory
//	          path lock is invisible to the pool claim path and to the legacy
//	          queued-candidate listing; its recovery semantics (StartAgentTask
//	          once the lock is acquired, RecoverOrphanedTasksForRuntime at
//	          daemon restart, FailTasksForOfflineRuntimes when the runtime goes
//	          offline) are deliberately different from scheduling, so pool
//	          claiming must never pick it up.
//	Drill 4 (chain exhaustion through the service retry entry) — the
//	          MaybeRetryFailedTask budget gate for lease_expired.

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// recoveryDrillSvcPool is a drill-unique pool name so these tests can never
// claim another test's queued rows through the shared-pool listing.
const recoveryDrillSvcPool = "w10drillsvc"

// drillSvcFixture extends the W6 pool-claim fixture with the two-runtimes +
// one-pool-agent shape every recovery drill starts from: runtime A is the one
// that loses its lease, runtime B is the healthy survivor. issueFor seeds one
// issue per (agent, issue) pair the drill needs — idx_one_pending_task_per_
// issue_agent_v2 allows only ONE queued/dispatched row per pair, so a drill
// that queues a second attempt must hand it a fresh issue.
type drillSvcFixture struct {
	*poolClaimFixture
	agentID  string
	runtimeA string
	runtimeB string
	issueID  string
}

func newDrillSvcFixture(t *testing.T) *drillSvcFixture {
	t.Helper()
	f := newPoolClaimFixture(t)
	runtimeA := f.addRuntime(t, "w10 drill rt A (victim)", recoveryDrillSvcPool, "online", `{}`, `{}`, 2)
	runtimeB := f.addRuntime(t, "w10 drill rt B (survivor)", recoveryDrillSvcPool, "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "w10 drill agent", "", 2)
	return &drillSvcFixture{
		poolClaimFixture: f,
		agentID:          agent,
		runtimeA:         runtimeA,
		runtimeB:         runtimeB,
		issueID:          f.addIssue(t, "w10 drill issue"),
	}
}

// issueFor returns an issue id dedicated to the n-th concurrent attempt of
// this fixture's agent. Attempt 0 reuses the base issue; later attempts get
// their own, because the pending-task unique index permits one queued or
// dispatched row per (issue, agent).
func (f *drillSvcFixture) issueFor(t *testing.T, n int) string {
	t.Helper()
	if n == 0 {
		return f.issueID
	}
	return f.addIssue(t, "w10 drill issue (lane "+string(rune('A'+n))+")")
}

// addDrillPoolTask queues one pool task carrying a mid-run session snapshot
// (the shape a lease-expired run has when the daemon pinned its session before
// dying) and returns its id.
func (f *drillSvcFixture) addDrillPoolTask(t *testing.T, issueID, sessionID, workDir string, attempt, maxAttempts int32) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO agent_task_queue (
			agent_id, issue_id, status, priority, context,
			pool, runtime_selector, attempt, max_attempts,
			session_id, work_dir
		)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb,
			$3, $4::jsonb, $5, $6, $7, $8)
		RETURNING id
	`, f.agentID, issueID, recoveryDrillSvcPool,
		`{"pool":"`+recoveryDrillSvcPool+`"}`, attempt, maxAttempts,
		sessionID, workDir).Scan(&id); err != nil {
		t.Fatalf("queue drill pool task: %v", err)
	}
	return id
}

// failAsLeaseExpired rewrites the row exactly the way the lease sweeper leaves
// it: terminal failed with reason lease_expired and both lease columns
// cleared. This is the post-reap state the retry machinery consumes.
func (f *drillSvcFixture) failAsLeaseExpired(t *testing.T, taskID string) db.AgentTaskQueue {
	t.Helper()
	var task db.AgentTaskQueue
	if err := f.pool.QueryRow(context.Background(), `
		UPDATE agent_task_queue
		SET status = 'failed', completed_at = now(), error = 'task lease expired',
		    failure_reason = 'lease_expired', attempt = GREATEST(attempt, 1),
		    prepare_lease_expires_at = NULL,
		    lease_expires_at = NULL, lease_owner_runtime_id = NULL
		WHERE id = $1
		RETURNING id, agent_id, issue_id, status, attempt, max_attempts,
		          session_id, work_dir, runtime_id, failure_reason, error
	`, taskID).Scan(
		&task.ID, &task.AgentID, &task.IssueID, &task.Status,
		&task.Attempt, &task.MaxAttempts, &task.SessionID, &task.WorkDir,
		&task.RuntimeID, &task.FailureReason, &task.Error,
	); err != nil {
		t.Fatalf("fail as lease_expired: %v", err)
	}
	return task
}

// setParkedLease stamps an (already lapsed) execution lease on a parked row so
// the test can prove the lease sweeper deliberately ignores it.
func (f *drillSvcFixture) setParkedLease(t *testing.T, taskID, offsetInterval string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE agent_task_queue
		SET lease_expires_at = now() + ($2::interval),
		    lease_owner_runtime_id = runtime_id
		WHERE id = $1
	`, taskID, offsetInterval); err != nil {
		t.Fatalf("stamp parked lease: %v", err)
	}
}

// TestDrillRetryCarriesPriorSessionToClaimingRuntime is drill 1's prior-session
// contract. Two halves, matching how buildClaimedTaskResponse resolves the
// resume context (handler/daemon.go, non-rerun branch): GetLastTaskSession
// offers work_dir regardless of runtime, but prior_session_id only when the
// prior terminal row ran on the SAME runtime as the claim.
func TestDrillRetryCarriesPriorSessionToClaimingRuntime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDrillSvcFixture(t)
	queries := db.New(f.pool)

	const (
		priorSession = "drill-prior-session-001"
		priorWorkDir = "/tmp/w10-drill-workdir"
	)

	// Half 1 — the common recovery shape: the retry is claimed by a DIFFERENT
	// runtime. The child row carries the prior session/workdir (CreateRetryTask
	// inherits them for resume-safe lease_expired), the workdir is offered to
	// the new runtime, and the session id is withheld (cross-runtime).
	taskA := f.addDrillPoolTask(t, f.issueFor(t, 0), priorSession, priorWorkDir, 1, 2)
	if _, err := f.pool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1
	`, taskA, f.runtimeA); err != nil {
		t.Fatalf("bind victim attempt to runtime A: %v", err)
	}
	failedA := f.failAsLeaseExpired(t, taskA)

	childA, err := f.service().MaybeRetryFailedTask(ctx, failedA)
	if err != nil {
		t.Fatalf("retry lease-expired run: %v", err)
	}
	if childA == nil {
		t.Fatal("expected a retry child for a within-budget lease_expired run")
	}
	if !childA.SessionID.Valid || childA.SessionID.String != priorSession {
		t.Fatalf("retry child session = %v, want the dead run's %q (lease_expired is resume-safe)", childA.SessionID, priorSession)
	}
	if !childA.WorkDir.Valid || childA.WorkDir.String != priorWorkDir {
		t.Fatalf("retry child work_dir = %v, want %q", childA.WorkDir, priorWorkDir)
	}
	if got := util.UUIDToString(childA.RuntimeID); got != "" {
		t.Fatalf("retry child runtime = %s, want empty (re-enters the pool)", got)
	}
	if got := childA.Pool.String; got != recoveryDrillSvcPool {
		t.Fatalf("retry child pool = %q, want %q", got, recoveryDrillSvcPool)
	}

	// Runtime B claims the retry; the claim-side resume resolution is what the
	// daemon will see in its claim response.
	claimedB, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeB))
	if err != nil || claimedB == nil {
		t.Fatalf("runtime B claim: task=%v err=%v", claimedB, err)
	}
	prior, err := queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
		AgentID: claimedB.AgentID,
		IssueID: claimedB.IssueID,
	})
	if err != nil {
		t.Fatalf("resolve prior session: %v", err)
	}
	if !prior.SessionID.Valid || prior.SessionID.String != priorSession {
		t.Fatalf("GetLastTaskSession = %v, want the dead run's %q (lease_expired must not poison the session)", prior.SessionID, priorSession)
	}
	if prior.WorkDir.String != priorWorkDir {
		t.Fatalf("GetLastTaskSession work_dir = %q, want %q", prior.WorkDir.String, priorWorkDir)
	}
	// The runtime guard buildClaimedTaskResponse applies: cross-runtime
	// session ids are withheld while the workdir still rides along.
	if prior.RuntimeID == claimedB.RuntimeID {
		t.Fatalf("fixture error: prior runtime %s equals claiming runtime; the cross-runtime half needs them distinct", util.UUIDToString(prior.RuntimeID))
	}

	// Half 2 — same-runtime recovery: the prior run and the retry claim land on
	// the same runtime, so the session IS offered (resume on). A separate
	// issue keeps half 2's queued row clear of half 1's pending rows (the
	// per-(issue, agent) unique index) and keeps GetLastTaskSession scoped to
	// this half's own history.
	taskB := f.addDrillPoolTask(t, f.issueFor(t, 1), "drill-prior-session-002", "/tmp/w10-drill-workdir-2", 1, 2)
	if _, err := f.pool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1
	`, taskB, f.runtimeA); err != nil {
		t.Fatalf("bind victim attempt to runtime A: %v", err)
	}
	failedB := f.failAsLeaseExpired(t, taskB)
	if _, err := f.service().MaybeRetryFailedTask(ctx, failedB); err != nil {
		t.Fatalf("retry lease-expired run (half 2): %v", err)
	}
	claimedA, err := f.service().ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeA))
	if err != nil || claimedA == nil {
		t.Fatalf("runtime A claim: task=%v err=%v", claimedA, err)
	}
	priorSame, err := queries.GetLastTaskSession(ctx, db.GetLastTaskSessionParams{
		AgentID: claimedA.AgentID,
		IssueID: claimedA.IssueID,
	})
	if err != nil {
		t.Fatalf("resolve prior session (half 2): %v", err)
	}
	if priorSame.RuntimeID != claimedA.RuntimeID {
		t.Fatalf("half 2 fixture drift: prior runtime %s != claiming %s", util.UUIDToString(priorSame.RuntimeID), util.UUIDToString(claimedA.RuntimeID))
	}
	if priorSame.SessionID.String != "drill-prior-session-002" {
		t.Fatalf("same-runtime prior session = %q, want drill-prior-session-002", priorSame.SessionID.String)
	}
}

// TestDrillWaitingLocalDirectoryInvisibleToPoolClaim is drill 3: a task parked
// in waiting_local_directory is not pool-schedulable. It already HAS an owner
// (the parked runtime holds the path lock), so neither ListQueuedPoolTasks
// (runtime_id IS NULL AND status='queued') nor ClaimAgentTask can hand it to
// anyone; the lease sweeper also ignores it (its branch covers
// dispatched/running only). Its recovery is StartAgentTask after the lock or
// RecoverOrphanedTasksForRuntime at daemon restart — never re-scheduling.
func TestDrillWaitingLocalDirectoryInvisibleToPoolClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDrillSvcFixture(t)
	svc := f.service()

	// The parked task: dispatched onto runtime A, then parked by the daemon
	// while another in-flight task owns the local_directory path lock.
	parked := f.addDrillPoolTask(t, f.issueFor(t, 0), "", "", 1, 2)
	if _, err := f.pool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = now(), runtime_id = $2 WHERE id = $1
	`, parked, f.runtimeA); err != nil {
		t.Fatalf("dispatch park candidate: %v", err)
	}
	if _, err := svc.MarkTaskWaitingLocalDirectory(ctx, util.MustParseUUID(parked), "/repo held by another run"); err != nil {
		t.Fatalf("park task: %v", err)
	}

	// A competing queued pool task in the SAME pool must be what runtime B
	// claims — never the parked row.
	claimable := f.addDrillPoolTask(t, f.issueFor(t, 1), "", "", 1, 2)

	claimed, err := svc.ClaimPoolTaskForRuntime(ctx, util.MustParseUUID(f.runtimeB))
	if err != nil {
		t.Fatalf("pool claim: %v", err)
	}
	if claimed == nil {
		t.Fatal("pool claim returned nothing; the queued pool task should be claimable")
	}
	if util.UUIDToString(claimed.ID) != claimable {
		t.Fatalf("pool claim took %s, want the queued pool task %s (never the parked row)", util.UUIDToString(claimed.ID), claimable)
	}

	// The parked row is untouched: still parked, still owned by runtime A.
	var (
		status   string
		runtime  *string
		waitHint string
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT status, runtime_id::text, COALESCE(wait_reason, '') FROM agent_task_queue WHERE id = $1
	`, parked).Scan(&status, &runtime, &waitHint); err != nil {
		t.Fatalf("load parked row: %v", err)
	}
	if status != "waiting_local_directory" {
		t.Fatalf("parked row status = %s, want waiting_local_directory", status)
	}
	if runtime == nil || *runtime != f.runtimeA {
		t.Fatalf("parked row runtime = %v, want the parking runtime %s", runtime, f.runtimeA)
	}
	if waitHint == "" {
		t.Fatal("parked row lost its wait_reason")
	}

	// The parked row is equally invisible to the legacy queued-candidate
	// listing (per-runtime claim path): it is neither queued nor unowned.
	var legacyCandidates int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue
		WHERE runtime_id = $1 AND status = 'queued'
	`, f.runtimeA).Scan(&legacyCandidates); err != nil {
		t.Fatalf("count legacy candidates: %v", err)
	}
	if legacyCandidates != 0 {
		t.Fatalf("legacy claim listing exposes %d queued rows on the parking runtime", legacyCandidates)
	}

	// The lease sweeper branch must not reap the parked row either: its
	// status set is dispatched/running, and the parked row waits on a local
	// lock, not on liveness.
	f.setParkedLease(t, parked, "-1 minute")
	reaped, err := db.New(f.pool).FailExpiredLeaseTasks(ctx, 100)
	if err != nil {
		t.Fatalf("FailExpiredLeaseTasks: %v", err)
	}
	for _, r := range reaped {
		if util.UUIDToString(r.ID) == parked {
			t.Fatal("lease sweeper reaped a waiting_local_directory row; the local-directory wait is not a liveness failure")
		}
	}

	// And its documented recovery path still works: once the daemon acquires
	// the lock, StartAgentTask flips parked → running on the SAME runtime.
	started, err := svc.StartTask(ctx, util.MustParseUUID(parked))
	if err != nil {
		t.Fatalf("StartTask from waiting_local_directory: %v", err)
	}
	if started.Status != "running" {
		t.Fatalf("recovered parked row status = %s, want running", started.Status)
	}
	if got := util.UUIDToString(started.RuntimeID); got != f.runtimeA {
		t.Fatalf("recovered parked row runtime = %s, want the parking runtime %s", got, f.runtimeA)
	}
}

// TestDrillLeaseExpiredBudgetGateAtServiceEntry is drill 4's service-side
// lock: MaybeRetryFailedTask refuses a lease_expired parent whose attempt
// budget is spent, regardless of how the failure row was produced (sweeper,
// offline sweep or manual), so no caller can restart the requeue loop.
func TestDrillLeaseExpiredBudgetGateAtServiceEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDrillSvcFixture(t)
	svc := f.service()

	exhausted := f.addDrillPoolTask(t, f.issueFor(t, 0), "drill-final-session", "/tmp/w10-drill-final", 2, 2)
	if _, err := f.pool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1
	`, exhausted, f.runtimeA); err != nil {
		t.Fatalf("bind exhausted attempt: %v", err)
	}
	parent := f.failAsLeaseExpired(t, exhausted)

	child, err := svc.MaybeRetryFailedTask(ctx, parent)
	if err != nil {
		t.Fatalf("retry exhausted run: %v", err)
	}
	if child != nil {
		t.Fatalf("budget-exhausted lease_expired run spawned retry %s", util.UUIDToString(child.ID))
	}

	// Repeating the call must stay a no-op (idempotent gate, no loop).
	child, err = svc.MaybeRetryFailedTask(ctx, parent)
	if err != nil {
		t.Fatalf("repeat retry: %v", err)
	}
	if child != nil {
		t.Fatalf("second MaybeRetryFailedTask call spawned retry %s", util.UUIDToString(child.ID))
	}

	var children int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1
	`, exhausted).Scan(&children); err != nil {
		t.Fatalf("count children: %v", err)
	}
	if children != 0 {
		t.Fatalf("exhausted run has %d children, want 0", children)
	}
}

// TestDrillLateFailReportDoesNotDisturbRecovery locks the other half of the
// hung-daemon idempotency (scenario 2): after the sweeper reaped the run and
// the retry was enqueued, the hung daemon's late FailTask for the same,
// already-terminal run is refused, the failed row keeps the sweeper's verdict
// and no second retry appears, so exactly one recovery attempt exists.
func TestDrillLateFailReportDoesNotDisturbRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newDrillSvcFixture(t)
	svc := f.service()

	taskID := f.addDrillPoolTask(t, f.issueFor(t, 0), "drill-late-session", "/tmp/w10-drill-late", 1, 2)
	if _, err := f.pool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1
	`, taskID, f.runtimeA); err != nil {
		t.Fatalf("bind victim attempt: %v", err)
	}
	parent := f.failAsLeaseExpired(t, taskID)

	child, err := svc.MaybeRetryFailedTask(ctx, parent)
	if err != nil || child == nil {
		t.Fatalf("retry: child=%v err=%v", child, err)
	}

	// The hung daemon wakes and reports a DIFFERENT failure for the same,
	// already-terminal run. FailTask is an idempotent success like
	// CompleteTask: the row's status guard (status IN dispatched/running/
	// waiting_local_directory) matches nothing, the caller gets the existing
	// terminal row back, and NO state is rewritten.
	lateFailed, err := svc.FailTask(ctx, util.MustParseUUID(taskID), "agent exploded late", "late-session", "/tmp/late", "", "agent_error", false, "")
	if err != nil {
		t.Fatalf("late FailTask returned error: %v (idempotent no-op expected)", err)
	}
	if lateFailed == nil || lateFailed.Status != "failed" {
		t.Fatalf("late FailTask returned %v, want the existing failed row", lateFailed)
	}

	// The sweeper's verdict is what survives, and the retry count is still 1.
	var (
		reason    string
		children  int
		lateError string
	)
	if err := f.pool.QueryRow(ctx, `
		SELECT COALESCE(failure_reason, ''), COALESCE(error, '') FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&reason, &lateError); err != nil {
		t.Fatalf("load failed row: %v", err)
	}
	if reason != "lease_expired" {
		t.Fatalf("late FailTask overwrote failure_reason to %q, want lease_expired", reason)
	}
	if lateError != "task lease expired" {
		t.Fatalf("late FailTask overwrote error to %q, want the sweeper's verdict", lateError)
	}
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue WHERE parent_task_id = $1
	`, taskID).Scan(&children); err != nil {
		t.Fatalf("count children: %v", err)
	}
	if children != 1 {
		t.Fatalf("recovery produced %d retries, want exactly 1", children)
	}
}
