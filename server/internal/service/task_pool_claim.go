package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/poolsched"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Pool claim (workbench P1/W6).
//
// A pool task carries runtime_selector/pool instead of agent.runtime_id's
// static binding: any healthy runtime in the target pool may claim it. This
// file holds the pool half of the claim path; TaskService.ClaimTaskForRuntime
// (task.go) routes here first when the calling daemon advertised
// protocol.DaemonCapabilityPoolSchedV1 and falls straight back to the legacy
// per-agent path when it did not — so a daemon that never upgraded keeps
// byte-identical behavior.
//
// Two phases, one atomic decision:
//
//  1. READ: one ListQueuedPoolTasks (workspace + pool scoped, read-only) plus
//     one ListAgentRuntimesWithOccupancy for the claiming runtime's workspace.
//     Each task's runtime_selector is parsed with poolsched.ParseRuntimeSelector
//     and the claiming runtime is filtered by poolsched.Match — every hard
//     constraint (labels / tools / actions / os / arch, status='online',
//     occupancy < max_concurrency) is enforced here, in memory, on the runtime
//     side, where those facts live.
//  2. WRITE: ClaimPoolTask — one UPDATE ... FOR UPDATE SKIP LOCKED that stamps
//     the claiming runtime onto the chosen still-unclaimed queued row. Two
//     runtimes racing for the same row contend on the row lock and exactly one
//     wins, the same single-statement contract ClaimAgentTask has. There is no
//     second concurrent claim path.

// poolClaimScanLimit bounds how many queued pool tasks one claim attempt
// inspects. Tasks deep in the list are only reachable when every earlier task
// is unrunnable by this runtime (selector nobody satisfies here), so the cap
// bounds worst-case work per poll without affecting a healthy queue's
// head-first behavior. Generous enough that a burst of unsatisfiable tasks
// does not hide satisfiable ones behind it.
const poolClaimScanLimit = 32

// poolSchedKey is an unexported context key. WithPoolSchedEnabled is its only
// writer, so an absent/false value can only mean "capability not negotiated".
type poolSchedKey struct{}

// WithPoolSchedEnabled returns a context whose claim path may route pool
// tasks. Callers must only enable it for a request whose daemon advertised
// protocol.DaemonCapabilityPoolSchedV1 (X-Client-Capabilities on HTTP, the WS
// connection's captured header via daemon_rpc.go). An unadorned context —
// which is what every internal caller and every old daemon produces — leaves
// the claim path entirely on the legacy agent-bound semantics.
func WithPoolSchedEnabled(ctx context.Context) context.Context {
	return context.WithValue(ctx, poolSchedKey{}, true)
}

// poolSchedEnabled reports whether ctx carries the pool-sched-v1 negotiation.
// Service code cannot read HTTP headers, so the handler stamps the negotiated
// capability into the request context.
func poolSchedEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(poolSchedKey{}).(bool)
	return enabled
}

// ClaimPoolTaskForRuntime attempts to claim one queued pool task on behalf of
// runtimeID. It returns (nil, nil) when nothing is claimable — the caller then
// falls back to the legacy agent-bound path, so a statically bound agent's
// tasks can never starve behind pool traffic.
//
// Task order is ClaimAgentTask's (priority DESC, created_at ASC); the first
// task whose selector the claiming runtime satisfies wins. poolsched.Match is
// what keeps an unsatisfiable task unclaimed: it rejects the runtime when the
// selector excludes it (wrong pool/labels/tools/actions/os/arch) or when the
// runtime is offline/draining or already at max_concurrency, so such a task
// stays queued for a runtime that can actually honor it.
func (s *TaskService) ClaimPoolTaskForRuntime(ctx context.Context, runtimeID pgtype.UUID) (*db.AgentTaskQueue, error) {
	runtime, err := s.Queries.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The runtime row vanished (deleted mid-poll). Nothing sensible
			// to claim with; the legacy path will surface the same miss.
			return nil, nil
		}
		return nil, fmt.Errorf("pool claim: load runtime: %w", err)
	}

	// Runtime pool + occupancy snapshot in one read. CandidateFromRow decodes
	// labels/capabilities; Match enforces status/occupancy/selector below.
	occRows, err := s.Queries.ListAgentRuntimesWithOccupancy(ctx, runtime.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("pool claim: list runtimes: %w", err)
	}
	var found bool
	for i := range occRows {
		if occRows[i].ID == runtimeID {
			found = true
			break
		}
	}
	if !found {
		return nil, nil
	}
	self := poolsched.CandidateFromRow(matchingOccupancyRow(occRows, runtimeID))
	poolName := self.Pool
	if poolName == "" {
		poolName = poolsched.DefaultPool
	}
	candidates := []poolsched.RuntimeCandidate{self}

	tasks, err := s.Queries.ListQueuedPoolTasks(ctx, db.ListQueuedPoolTasksParams{
		Pool:        pgtype.Text{String: poolName, Valid: true},
		WorkspaceID: runtime.WorkspaceID,
		MaxTasks:    poolClaimScanLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("pool claim: list queued pool tasks: %w", err)
	}
	if len(tasks) == 0 {
		return nil, nil
	}

	// Per-agent concurrency, mirroring ClaimTask's CountRunningTasks gate:
	// an agent at max_concurrent_tasks takes no new work no matter which
	// runtime offers it. Cached per agent for this one request — the count
	// only grows while we hold it, so a miss is authoritative for the whole
	// walk. The runtime-side cap (max_concurrency) is a Match hard constraint
	// evaluated above against the occupancy snapshot.
	agentBudget := make(map[string]bool, len(tasks))
	agentHasRoom := func(agentID pgtype.UUID) bool {
		key := util.UUIDToString(agentID)
		if ok, seen := agentBudget[key]; seen {
			return ok
		}
		ok := s.agentHasClaimCapacity(ctx, agentID)
		agentBudget[key] = ok
		return ok
	}

	for i := range tasks {
		task := tasks[i]
		selector, err := poolsched.ParseRuntimeSelector(task.RuntimeSelector)
		if err != nil {
			// An unparseable selector is a data bug, not a scheduling
			// decision. Skip loudly rather than guessing at a constraint set:
			// the task stays queued for a human to fix.
			slog.Error("pool claim: unparseable runtime_selector; leaving task queued",
				"task_id", util.UUIDToString(task.ID), "error", err)
			continue
		}
		if poolsched.SelectorPool(selector) != poolName {
			// The denormalized pool column and the selector disagree. The
			// column drove the listing; trust the selector for placement and
			// leave the row for the pool it actually asks for.
			continue
		}

		if !agentHasRoom(task.AgentID) {
			continue
		}

		if len(poolsched.Match(selector, candidates)) == 0 {
			continue
		}

		claimed, err := s.claimPoolTaskInTx(ctx, db.ClaimPoolTaskParams{
			TaskID:           task.ID,
			RuntimeID:        runtimeID,
			PrepareLeaseSecs: prepareLeaseDuration.Seconds(),
			Pool:             pgtype.Text{String: poolName, Valid: true},
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Another runtime claimed this exact row between the listing
				// and the UPDATE. Move on to the next candidate task; its own
				// WHERE re-check will judge it fresh.
				continue
			}
			return nil, fmt.Errorf("pool claim: claim task: %w", err)
		}

		slog.Info("pool task claimed",
			"task_id", util.UUIDToString(claimed.ID),
			"runtime_id", util.UUIDToString(runtimeID),
			"agent_id", util.UUIDToString(claimed.AgentID),
			"pool", poolName,
		)
		return &claimed, nil
	}
	return nil, nil
}

// matchingOccupancyRow returns the occupancy row for runtimeID. The caller has
// already established the row exists.
func matchingOccupancyRow(rows []db.ListAgentRuntimesWithOccupancyRow, runtimeID pgtype.UUID) db.ListAgentRuntimesWithOccupancyRow {
	for i := range rows {
		if rows[i].ID == runtimeID {
			return rows[i]
		}
	}
	return db.ListAgentRuntimesWithOccupancyRow{}
}

// agentHasClaimCapacity is the pool path's copy of ClaimTask's
// GetAgentForClaimUpdate + CountRunningTasks gate: an agent already holding
// max_concurrent_tasks dispatched/running/waiting tasks has no claim budget.
// Errors read as "no budget" — the safe direction is to leave the task queued.
func (s *TaskService) agentHasClaimCapacity(ctx context.Context, agentID pgtype.UUID) bool {
	agent, err := s.Queries.GetAgentForClaimUpdate(ctx, agentID)
	if err != nil {
		return false
	}
	running, err := s.Queries.CountRunningTasks(ctx, agentID)
	if err != nil {
		return false
	}
	return running < int64(agent.MaxConcurrentTasks)
}

// claimPoolTaskInTx runs ClaimPoolTask and the W4 execution-lease stamp inside
// one transaction, mirroring ClaimTask's arrangement: with the flag on, a
// committed pool dispatch always carries its liveness signal, and a lease-write
// failure rolls the claim back to queued for the next poll. With the flag off
// the lease write is skipped entirely, so the pool claim leaves the same
// columns a legacy flag-off claim leaves.
func (s *TaskService) claimPoolTaskInTx(ctx context.Context, arg db.ClaimPoolTaskParams) (db.AgentTaskQueue, error) {
	var claimed db.AgentTaskQueue
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		task, err := qtx.ClaimPoolTask(ctx, arg)
		if err != nil {
			return err
		}
		// The UPDATE above just stamped runtime_id from the claim argument, so
		// the lease owner setTaskLease records (task.RuntimeID) is the
		// claiming runtime — the only actor allowed to renew it.
		task, err = setTaskLease(ctx, qtx, task)
		if err != nil {
			return err
		}
		claimed = task
		return nil
	})
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	return claimed, nil
}
