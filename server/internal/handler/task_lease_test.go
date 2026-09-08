package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// extendTaskLeaseForTest issues POST /api/daemon/tasks/{taskId}/lease/extend
// against the shared test handler and returns the recorded response.
func extendTaskLeaseForTest(t *testing.T, taskID, runtimeID string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/tasks/"+taskID+"/lease/extend",
		ExtendTaskLeaseRequest{RuntimeID: runtimeID}, testWorkspaceID, "lease-extend-test")
	req = withURLParam(req, "taskId", taskID)
	testHandler.ExtendTaskLease(w, req)
	return w
}

// TestExtendTaskLeaseEndpoint covers the W4 renewal endpoint: the lease owner
// refreshes lease_expires_at (200 + new expiry), a different runtime is
// refused (404, same as cross-runtime prepare-lease access), and a terminal
// task refuses even its owner (409 — the zombie/brain-split guard).
func TestExtendTaskLeaseEndpoint(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	t.Setenv("MULTICA_LEASE_V2", "1")

	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "Lease extend runtime")
	otherRuntimeID := createClaimReclaimRuntime(t, ctx, "Lease extend other runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Lease extend agent")
	taskID := createDispatchedClaimFixtureTask(t, ctx, agentID, runtimeID, issueID, "30 seconds", false)

	// Stamp a nearly-expired lease owned by the claiming runtime so a
	// successful renewal is observably a refresh.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue
		SET lease_expires_at = now() + interval '5 seconds', lease_owner_runtime_id = $2
		WHERE id = $1
	`, taskID, runtimeID); err != nil {
		t.Fatalf("stamp lease: %v", err)
	}

	// A different runtime of the same daemon is refused like any
	// cross-runtime access on the prepare-lease endpoint: 404.
	if w := extendTaskLeaseForTest(t, taskID, otherRuntimeID); w.Code != http.StatusNotFound {
		t.Fatalf("wrong-runtime extend: expected 404, got %d: %s", w.Code, w.Body.String())
	}

	// The owner renews; the response carries the refreshed expiry.
	w := extendTaskLeaseForTest(t, taskID, runtimeID)
	if w.Code != http.StatusOK {
		t.Fatalf("owner extend: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp ExtendTaskLeaseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode extend response: %v", err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, resp.LeaseExpiresAt)
	if err != nil {
		t.Fatalf("parse lease_expires_at %q: %v", resp.LeaseExpiresAt, err)
	}
	if d := time.Until(expiresAt); d < 60*time.Second {
		t.Fatalf("renewed lease expires in %s, want ~120s", d)
	}

	// Terminal task: even the owner gets 409 — a zombie daemon must stop
	// renewing instead of reviving a finalized run.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET status = 'failed', completed_at = now() WHERE id = $1
	`, taskID); err != nil {
		t.Fatalf("fail task: %v", err)
	}
	if w := extendTaskLeaseForTest(t, taskID, runtimeID); w.Code != http.StatusConflict {
		t.Fatalf("terminal-task extend: expected 409, got %d: %s", w.Code, w.Body.String())
	}
}

// TestExtendTaskLeaseFlagOff is the flag-off regression: with
// MULTICA_LEASE_V2 unset the endpoint behaves like a server that predates the
// route — 404 before any task lookup — and writes nothing.
func TestExtendTaskLeaseFlagOff(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	t.Setenv("MULTICA_LEASE_V2", "")

	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "Lease flag-off runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Lease flag-off agent")
	taskID := createDispatchedClaimFixtureTask(t, ctx, agentID, runtimeID, issueID, "30 seconds", false)

	if w := extendTaskLeaseForTest(t, taskID, runtimeID); w.Code != http.StatusNotFound {
		t.Fatalf("flag-off extend: expected 404, got %d: %s", w.Code, w.Body.String())
	}
	var leased bool
	if err := testPool.QueryRow(ctx, `
		SELECT lease_expires_at IS NOT NULL FROM agent_task_queue WHERE id = $1
	`, taskID).Scan(&leased); err != nil {
		t.Fatalf("load task: %v", err)
	}
	if leased {
		t.Fatal("flag-off extend mutated the lease")
	}
}

// claimTaskLeaseField claims the fixture runtime's next task and returns the
// raw lease_expires_at value (nil when the key is absent) plus the task id.
func claimTaskLeaseField(t *testing.T, runtimeID string) (taskID string, lease *string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil,
		testWorkspaceID, "lease-claim-test")
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.ClaimTaskByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("claim: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Task *struct {
			ID             string  `json:"id"`
			LeaseExpiresAt *string `json:"lease_expires_at"`
		} `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode claim response: %v", err)
	}
	if resp.Task == nil {
		t.Fatal("claim returned no task")
	}
	return resp.Task.ID, resp.Task.LeaseExpiresAt
}

func createQueuedLeaseClaimTask(t *testing.T, ctx context.Context, agentID, runtimeID, issueID string) {
	t.Helper()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, context)
		VALUES ($1, $2, $3, 'queued', 0, '{}'::jsonb)
	`, agentID, runtimeID, issueID); err != nil {
		t.Fatalf("create queued task: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE agent_id = $1`, agentID)
	})
}

// TestClaimResponseLeaseFieldNegotiation pins the server→daemon negotiation:
// flag on → the claim response carries lease_expires_at (and the DB row is
// leased to the claiming runtime); flag off → the key is absent and the row
// stays unleased, exactly like a pre-W4 server.
func TestClaimResponseLeaseFieldNegotiation(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	t.Run("flag on advertises lease", func(t *testing.T) {
		t.Setenv("MULTICA_LEASE_V2", "1")
		runtimeID := createClaimReclaimRuntime(t, ctx, "Lease claim runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Lease claim agent")
		createQueuedLeaseClaimTask(t, ctx, agentID, runtimeID, issueID)

		taskID, lease := claimTaskLeaseField(t, runtimeID)
		if lease == nil {
			t.Fatal("flag-on claim response is missing lease_expires_at")
		}
		expiresAt, err := time.Parse(time.RFC3339Nano, *lease)
		if err != nil {
			t.Fatalf("parse lease_expires_at %q: %v", *lease, err)
		}
		if d := time.Until(expiresAt); d < 60*time.Second {
			t.Fatalf("claim lease expires in %s, want ~120s", d)
		}
		var owner string
		if err := testPool.QueryRow(ctx, `
			SELECT lease_owner_runtime_id FROM agent_task_queue WHERE id = $1
		`, taskID).Scan(&owner); err != nil {
			t.Fatalf("load claimed task: %v", err)
		}
		if owner != runtimeID {
			t.Fatalf("lease owner = %s, want claiming runtime %s", owner, runtimeID)
		}
	})

	t.Run("flag off omits lease", func(t *testing.T) {
		t.Setenv("MULTICA_LEASE_V2", "")
		runtimeID := createClaimReclaimRuntime(t, ctx, "No-lease claim runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "No-lease claim agent")
		createQueuedLeaseClaimTask(t, ctx, agentID, runtimeID, issueID)

		taskID, lease := claimTaskLeaseField(t, runtimeID)
		if lease != nil {
			t.Fatalf("flag-off claim response carried lease_expires_at %q", *lease)
		}
		var leased bool
		if err := testPool.QueryRow(ctx, `
			SELECT lease_expires_at IS NOT NULL OR lease_owner_runtime_id IS NOT NULL
			FROM agent_task_queue WHERE id = $1
		`, taskID).Scan(&leased); err != nil {
			t.Fatalf("load claimed task: %v", err)
		}
		if leased {
			t.Fatal("flag-off claim wrote lease columns")
		}
	})
}
