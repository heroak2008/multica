package handler

// W10 drill, handler half: the claim response the surviving daemon receives
// after a lease-expired recovery. buildClaimedTaskResponse resolves the prior
// session/workdir from the (agent, issue) history via GetLastTaskSession and
// applies the runtime guard — prior_session_id only when the prior terminal
// row ran on the claiming runtime, prior_work_dir regardless. This locks the
// wire contract for the "another runtime picks the retry up" recovery path.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

// drillClaimResponse issues one pool-capable claim against the handler and
// returns the decoded task payload.
func drillClaimResponse(t *testing.T, runtimeID string) *claimRuntimeGuardTask {
	t.Helper()
	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/claim", nil,
		testWorkspaceID, "w10-drill-claim")
	req.Header.Add("X-Client-Capabilities", protocol.DaemonCapabilityPoolSchedV1)
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.ClaimTaskByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("claim by %s: expected 200, got %d: %s", runtimeID, w.Code, w.Body.String())
	}
	var resp struct {
		Task *claimRuntimeGuardTask `json:"task"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode claim response: %v", err)
	}
	if resp.Task == nil {
		t.Fatalf("claim by %s returned no task: %s", runtimeID, w.Body.String())
	}
	return resp.Task
}

// seedDrillDeadAttempt inserts the terminal row the lease sweeper leaves
// behind: failed with reason lease_expired on the given runtime, session
// pinned mid-run.
func seedDrillDeadAttempt(t *testing.T, ctx context.Context, agentID, runtimeID, issueID, sessionID, workDir string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority, context,
			dispatched_at, started_at, attempt, max_attempts,
			session_id, work_dir, failure_reason, error, completed_at
		)
		VALUES ($1, $2, $3, 'failed', 0, '{}'::jsonb,
			now() - interval '5 minutes', now() - interval '5 minutes', 1, 2,
			$4, $5, 'lease_expired', 'task lease expired', now() - interval '1 minute')
		RETURNING id
	`, agentID, runtimeID, issueID, sessionID, workDir).Scan(&id); err != nil {
		t.Fatalf("seed dead attempt: %v", err)
	}
	return id
}

// seedDrillRetryRow inserts one queued pool retry child that points at the
// dead attempt (the shape CreateRetryTask produces for a resume-safe
// lease_expired parent: back in the pool, lineage set, session/workdir kept).
func seedDrillRetryRow(t *testing.T, ctx context.Context, agentID, issueID, deadTaskID, sessionID, workDir string, attempt, maxAttempts int32) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, issue_id, status, priority, context,
			pool, runtime_selector, attempt, max_attempts,
			parent_task_id, retry_of_task_id,
			session_id, work_dir
		)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb,
			'w10drillh', '{"pool":"w10drillh"}'::jsonb, $4, $5,
			$3, $3,
			$6, $7)
		RETURNING id
	`, agentID, issueID, deadTaskID, attempt, maxAttempts, sessionID, workDir).Scan(&id); err != nil {
		t.Fatalf("seed drill retry row: %v", err)
	}
	return id
}

// TestDrillClaimResponsePriorSessionAfterLeaseExpiredRetry drives the recovery
// claim through the real handler on both shapes the runtime guard
// distinguishes:
//
//   - cross-runtime (the mainline "another runtime picks it up"): the retry is
//     claimed by a runtime other than the one the dead attempt ran on, so
//     prior_work_dir rides along and prior_session_id is withheld;
//   - same-runtime: the claiming runtime IS the one the dead attempt ran on,
//     so the session is offered and the run resumes it.
//
// Each half uses its own (agent, issue) pair so GetLastTaskSession's history
// is scoped to that half only.
func TestDrillClaimResponsePriorSessionAfterLeaseExpiredRetry(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")
	ctx := context.Background()

	runtimeA := createClaimReclaimRuntime(t, ctx, "W10 drill rt A")
	runtimeB := createClaimReclaimRuntime(t, ctx, "W10 drill rt B")
	// Both drill runtimes live in the drill pool; the retry's selector asks
	// for it, and poolsched.Match hard-rejects a runtime whose pool differs.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET pool = 'w10drillh' WHERE id IN ($1, $2)
	`, runtimeA, runtimeB); err != nil {
		t.Fatalf("assign drill pool: %v", err)
	}

	// Cross-runtime half.
	agentX, issueX := createClaimReclaimAgentAndIssue(t, ctx, runtimeA, "W10 drill agent X")
	deadX := seedDrillDeadAttempt(t, ctx, agentX, runtimeA, issueX,
		"w10-drill-x-session", "/tmp/w10-drill-x-workdir")
	retryX := seedDrillRetryRow(t, ctx, agentX, issueX, deadX,
		"w10-drill-x-session", "/tmp/w10-drill-x-workdir", 2, 2)

	taskB := drillClaimResponse(t, runtimeB)
	if taskB.ID != retryX {
		t.Fatalf("cross-runtime claim returned %s, want the retry %s", taskB.ID, retryX)
	}
	if taskB.PriorSessionID != "" {
		t.Fatalf("cross-runtime retry claim carried prior_session_id %q; a session owned by another runtime must be withheld", taskB.PriorSessionID)
	}
	if taskB.PriorWorkDir != "/tmp/w10-drill-x-workdir" {
		t.Fatalf("cross-runtime retry claim prior_work_dir = %q, want /tmp/w10-drill-x-workdir", taskB.PriorWorkDir)
	}

	// Same-runtime half: a clean (agent, issue) whose only terminal history is
	// the dead attempt on runtime A; runtime A claims its retry.
	agentS, issueS := createClaimReclaimAgentAndIssue(t, ctx, runtimeA, "W10 drill agent S")
	deadS := seedDrillDeadAttempt(t, ctx, agentS, runtimeA, issueS,
		"w10-drill-s-session", "/tmp/w10-drill-s-workdir")
	retryS := seedDrillRetryRow(t, ctx, agentS, issueS, deadS,
		"w10-drill-s-session", "/tmp/w10-drill-s-workdir", 2, 2)

	taskA := drillClaimResponse(t, runtimeA)
	if taskA.ID != retryS {
		t.Fatalf("same-runtime claim returned %s, want %s", taskA.ID, retryS)
	}
	if taskA.PriorSessionID != "w10-drill-s-session" {
		t.Fatalf("same-runtime retry claim prior_session_id = %q, want w10-drill-s-session (the dead attempt ran on this runtime)", taskA.PriorSessionID)
	}
	if taskA.PriorWorkDir != "/tmp/w10-drill-s-workdir" {
		t.Fatalf("same-runtime retry claim prior_work_dir = %q, want /tmp/w10-drill-s-workdir", taskA.PriorWorkDir)
	}
}
