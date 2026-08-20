package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemonws"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// TestDaemonRPCHandler_TasksClaimPoolCapability (W8 verification) pins the
// capability transport for the WS RPC batch claim: the connection's captured
// X-Client-Capabilities must reach the reused HTTP handler as a header, so a
// pool-sched-v1 daemon's WS claim takes the pool branch exactly like its HTTP
// claim. Without the replay an otherwise-identical daemon would silently keep
// the legacy claim path and pool tasks would starve on WS-first deployments.
func TestDaemonRPCHandler_TasksClaimPoolCapability(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	f := newPoolClaimHandlerFixture(t)
	taskID := f.addPoolTask(t, `{"pool":"w6test"}`)

	identity := daemonws.ClientIdentity{
		DaemonID:     "ws-pool-daemon",
		UserID:       testUserID,
		WorkspaceID:  testWorkspaceID,
		WorkspaceIDs: []string{testWorkspaceID},
		RuntimeIDs:   []string{f.runtimeID},
		Capabilities: "rpc-v1," + protocol.DaemonCapabilityPoolSchedV1,
	}
	body, _ := json.Marshal(map[string]any{
		"daemon_id":   "ws-pool-daemon",
		"runtime_ids": []string{f.runtimeID},
		"max_tasks":   5,
	})

	status, respBody, err := testHandler.DaemonRPCHandler(context.Background(), identity, "tasks.claim", body)
	if err != nil {
		t.Fatalf("DaemonRPCHandler: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", status, string(respBody))
	}
	var resp batchClaimReceiptResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].ID != taskID {
		t.Fatalf("claimed %+v, want the queued pool task %s", resp.Tasks, taskID)
	}
	if resp.Tasks[0].RuntimeID != f.runtimeID {
		t.Fatalf("claimed runtime = %s, want %s", resp.Tasks[0].RuntimeID, f.runtimeID)
	}

	var dbStatus string
	if err := testPool.QueryRow(context.Background(),
		`SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&dbStatus); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if dbStatus != "dispatched" {
		t.Fatalf("task status = %s, want dispatched", dbStatus)
	}
}

// TestDaemonRPCHandler_TasksClaimWithoutPoolCapabilityGetsNoPoolTask is the
// negative half: a WS connection that did NOT negotiate pool-sched-v1 must not
// receive pool tasks even over RPC — same gate as the HTTP path, so both
// transports stay interchangeable.
func TestDaemonRPCHandler_TasksClaimWithoutPoolCapabilityGetsNoPoolTask(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	f := newPoolClaimHandlerFixture(t)
	taskID := f.addPoolTask(t, `{"pool":"w6test"}`)

	identity := daemonws.ClientIdentity{
		DaemonID:     "ws-legacy-daemon",
		UserID:       testUserID,
		WorkspaceID:  testWorkspaceID,
		WorkspaceIDs: []string{testWorkspaceID},
		RuntimeIDs:   []string{f.runtimeID},
		Capabilities: "rpc-v1",
	}
	body, _ := json.Marshal(map[string]any{
		"daemon_id":   "ws-legacy-daemon",
		"runtime_ids": []string{f.runtimeID},
		"max_tasks":   5,
	})

	status, respBody, err := testHandler.DaemonRPCHandler(context.Background(), identity, "tasks.claim", body)
	if err != nil {
		t.Fatalf("DaemonRPCHandler: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", status, string(respBody))
	}
	var resp batchClaimReceiptResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Tasks) != 0 {
		t.Fatalf("legacy WS connection received a pool task: %+v", resp.Tasks)
	}

	var dbStatus string
	var runtimeSet bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT status, runtime_id IS NOT NULL FROM agent_task_queue WHERE id = $1`, taskID,
	).Scan(&dbStatus, &runtimeSet); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if dbStatus != "queued" || runtimeSet {
		t.Fatalf("task state = %s runtime_set=%v, want queued/false", dbStatus, runtimeSet)
	}
}
