package service

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// poolWakeupRecorder captures both wakeup shapes so tests can assert the W8
// branch a notify took: runtime-scoped (legacy) vs pool-targeted.
type poolWakeupRecorder struct {
	runtimeCalls []struct{ runtimeID, taskID string }
	poolCalls    []struct{ workspaceID, pool, taskID string }
}

func (r *poolWakeupRecorder) NotifyTaskAvailable(runtimeID, taskID string) {
	r.runtimeCalls = append(r.runtimeCalls, struct{ runtimeID, taskID string }{runtimeID, taskID})
}

func (r *poolWakeupRecorder) NotifyPoolTaskAvailable(workspaceID, pool, taskID string) {
	r.poolCalls = append(r.poolCalls, struct{ workspaceID, pool, taskID string }{workspaceID, pool, taskID})
}

// TestNotifyTaskAvailable_PoolTaskTakesPoolBranch (W8) pins the service half
// of pool wakeups: enqueueing a task that carries agent_task_queue.pool emits
// ONE pool-targeted wakeup addressed (workspace, pool) and NO runtime-scoped
// wakeup — a pool task has no runtime to address. It also bumps the empty-claim
// version of every runtime in that pool so the woken daemon's claim is not
// short-circuited by a cached empty verdict.
func TestNotifyTaskAvailable_PoolTaskTakesPoolBranch(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test requires a database")
	}
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	gpuRT := f.addRuntime(t, "wakeup gpu rt", "gpu", "online", `{}`, `{}`, 2)
	cpuRT := f.addRuntime(t, "wakeup cpu rt", "cpu", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "wakeup pool agent", "", 2)
	issue := f.addIssue(t, "wakeup pool issue")
	taskID := f.addPoolTask(t, agent, issue, "gpu", `{"pool":"gpu"}`, 0)

	rdb := newRedisTestClient(t)
	cache := NewEmptyClaimCache(rdb)
	wakeup := &poolWakeupRecorder{}
	svc := &TaskService{
		Queries:    db.New(f.pool),
		TxStarter:  f.pool,
		EmptyClaim: cache,
		Wakeup:     wakeup,
	}

	// Pre-seed cached empty verdicts for both pools' runtimes: the pool enqueue
	// must invalidate the gpu one (its runtimes may be woken and claim), while
	// the cpu runtime's verdict is untouched — it lives in another pool and no
	// wakeup will reach it.
	for _, rt := range []string{gpuRT, cpuRT} {
		cache.MarkEmpty(ctx, rt, cache.CurrentVersion(ctx, rt))
		if !cache.IsEmpty(ctx, rt) {
			t.Fatalf("precondition: runtime %s should cache as empty", rt)
		}
	}

	task := loadPoolWakeupTask(t, f, taskID)
	svc.NotifyTaskEnqueued(ctx, task)

	if got := len(wakeup.poolCalls); got != 1 {
		t.Fatalf("pool wakeups = %d, want exactly 1 (got %+v)", got, wakeup.poolCalls)
	}
	call := wakeup.poolCalls[0]
	if call.pool != "gpu" {
		t.Fatalf("pool wakeup pool = %q, want gpu", call.pool)
	}
	if call.taskID != taskID {
		t.Fatalf("pool wakeup task = %q, want %q", call.taskID, taskID)
	}
	if call.workspaceID != f.workspace {
		t.Fatalf("pool wakeup workspace = %q, want %q", call.workspaceID, f.workspace)
	}
	if got := len(wakeup.runtimeCalls); got != 0 {
		t.Fatalf("pool task must not emit runtime wakeups, got %d (%+v)", got, wakeup.runtimeCalls)
	}

	// Empty-claim invalidation follows the pool, not the workspace: the gpu
	// runtime's stale verdict is rejected, the cpu runtime's survives.
	if cache.IsEmpty(ctx, gpuRT) {
		t.Fatal("gpu runtime empty verdict must be invalidated by a gpu pool enqueue")
	}
	if !cache.IsEmpty(ctx, cpuRT) {
		t.Fatal("cpu runtime empty verdict must survive a gpu pool enqueue")
	}
}

// TestNotifyTaskAvailable_LegacyTaskKeepsRuntimeWakeup locks the W8 red line:
// a task without pool fields keeps the exact pre-W8 behavior — one
// runtime-scoped wakeup, no pool wakeup, empty-claim bump only for the bound
// runtime. This is the regression guard for the branch added in
// notifyTaskAvailable.
func TestNotifyTaskAvailable_LegacyTaskKeepsRuntimeWakeup(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test requires a database")
	}
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	rt := f.addRuntime(t, "wakeup legacy rt", "default", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "wakeup legacy agent", rt, 2)
	issue := f.addIssue(t, "wakeup legacy issue")
	taskID := f.addBoundTask(t, agent, issue, rt, 0)

	rdb := newRedisTestClient(t)
	cache := NewEmptyClaimCache(rdb)
	wakeup := &poolWakeupRecorder{}
	svc := &TaskService{
		Queries:    db.New(f.pool),
		TxStarter:  f.pool,
		EmptyClaim: cache,
		Wakeup:     wakeup,
	}

	other := f.addRuntime(t, "wakeup untouched rt", "default", "online", `{}`, `{}`, 2)
	cache.MarkEmpty(ctx, other, cache.CurrentVersion(ctx, other))

	task := loadPoolWakeupTask(t, f, taskID)
	svc.NotifyTaskEnqueued(ctx, task)

	if got := len(wakeup.runtimeCalls); got != 1 {
		t.Fatalf("runtime wakeups = %d, want exactly 1", got)
	}
	if wakeup.runtimeCalls[0].runtimeID != rt || wakeup.runtimeCalls[0].taskID != taskID {
		t.Fatalf("runtime wakeup = %+v, want runtime %s task %s", wakeup.runtimeCalls[0], rt, taskID)
	}
	if got := len(wakeup.poolCalls); got != 0 {
		t.Fatalf("legacy task must not emit pool wakeups, got %d (%+v)", got, wakeup.poolCalls)
	}
	// The untouched runtime in the same workspace keeps its cached verdict:
	// legacy wakeups invalidate only the bound runtime, exactly as before W8.
	if !cache.IsEmpty(ctx, other) {
		t.Fatal("unrelated runtime's empty verdict must not be invalidated by a legacy enqueue")
	}
}

// TestNotifyTaskAvailable_PoolTaskWithLegacyNotifierIsNoop pins the
// degraded wiring: a notifier without the W8 surface cannot target a pool, so
// the notify must neither panic nor fall back to a bogus runtime-scoped
// wakeup. Claim polling remains the path to the task.
func TestNotifyTaskAvailable_PoolTaskWithLegacyNotifierIsNoop(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test requires a database")
	}
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	f.addRuntime(t, "wakeup noop rt", "gpu", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "wakeup noop agent", "", 2)
	issue := f.addIssue(t, "wakeup noop issue")
	taskID := f.addPoolTask(t, agent, issue, "gpu", `{"pool":"gpu"}`, 0)

	svc := &TaskService{
		Queries:   db.New(f.pool),
		TxStarter: f.pool,
		Wakeup:    &stubWakeup{}, // legacy surface only
	}
	task := loadPoolWakeupTask(t, f, taskID)
	svc.NotifyTaskEnqueued(ctx, task)
}

// TestNotifyTaskAvailable_RequeuedPoolTaskUsesRuntimeWakeup pins the requeue
// half of the branch: RequeueAgentTaskAfterClaimFailure does NOT clear
// runtime_id, so a pool task that comes back from a failed claim still carries
// its runtime binding and must keep the precise runtime-scoped wakeup (and the
// per-runtime cache bump) rather than re-entering the pool fanout.
func TestNotifyTaskAvailable_RequeuedPoolTaskUsesRuntimeWakeup(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test requires a database")
	}
	ctx := context.Background()
	f := newPoolClaimFixture(t)
	gpuRT := f.addRuntime(t, "wakeup requeue rt", "gpu", "online", `{}`, `{}`, 2)
	agent := f.addAgent(t, "wakeup requeue agent", "", 2)
	issue := f.addIssue(t, "wakeup requeue issue")
	taskID := f.addPoolTask(t, agent, issue, "gpu", `{"pool":"gpu"}`, 0)

	// Simulate the post-claim-failure shape: pool column kept, runtime stamped.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_task_queue SET runtime_id = $1, status = 'queued' WHERE id = $2`,
		gpuRT, taskID); err != nil {
		t.Fatalf("stamp runtime on pool task: %v", err)
	}

	rdb := newRedisTestClient(t)
	wakeup := &poolWakeupRecorder{}
	svc := &TaskService{
		Queries:    db.New(f.pool),
		TxStarter:  f.pool,
		EmptyClaim: NewEmptyClaimCache(rdb),
		Wakeup:     wakeup,
	}

	task := loadPoolWakeupTask(t, f, taskID)
	svc.NotifyTaskEnqueued(ctx, task)

	if got := len(wakeup.runtimeCalls); got != 1 {
		t.Fatalf("runtime wakeups = %d, want exactly 1 for a runtime-bound requeued task", got)
	}
	if wakeup.runtimeCalls[0].runtimeID != gpuRT || wakeup.runtimeCalls[0].taskID != taskID {
		t.Fatalf("runtime wakeup = %+v, want runtime %s task %s", wakeup.runtimeCalls[0], gpuRT, taskID)
	}
	if got := len(wakeup.poolCalls); got != 0 {
		t.Fatalf("requeued runtime-bound task must not emit pool wakeups, got %d", got)
	}
}

// loadPoolWakeupTask reads the inserted task row back through the sqlc model,
// so the notify path sees exactly the shape the enqueue path produces
// (including the pgtype.Text pool column).
func loadPoolWakeupTask(t *testing.T, f *poolClaimFixture, taskID string) db.AgentTaskQueue {
	t.Helper()
	uid, err := util.ParseUUID(taskID)
	if err != nil {
		t.Fatalf("parse task id: %v", err)
	}
	task, err := db.New(f.pool).GetAgentTask(context.Background(), uid)
	if err != nil {
		t.Fatalf("load task: %v", err)
	}
	return task
}
