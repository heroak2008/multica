package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

// poolClaimHandlerFixture owns a runtime + agent + issue in the shared test
// workspace, plus queued tasks. Cleaned up per test.
type poolClaimHandlerFixture struct {
	runtimeID string
	agentID   string
	issueID   string
	taskIDs   []string
}

// newPoolClaimHandlerFixture creates one online runtime in the 'w6test' pool
// (NOT 'default', so parallel handler tests cannot claim each other's rows
// through the shared-pool listing) with an unbound agent and an issue.
func newPoolClaimHandlerFixture(t *testing.T) *poolClaimHandlerFixture {
	t.Helper()
	ctx := context.Background()
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	suffix := time.Now().UnixNano()

	var runtimeID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_runtime (
			workspace_id, daemon_id, name, runtime_mode, provider, status,
			device_info, metadata, last_seen_at, visibility, owner_id,
			pool, labels, capabilities, max_concurrency
		)
		VALUES ($1, NULL, $2, 'cloud', 'handler_pool_test', 'online', 't', '{}'::jsonb, now(), 'private', $3,
			'w6test', '{}'::jsonb, '{}'::jsonb, 2)
		RETURNING id
	`, testWorkspaceID, fmt.Sprintf("W6 Pool Runtime %d", suffix), testUserID).Scan(&runtimeID); err != nil {
		t.Fatalf("create runtime: %v", err)
	}

	var agentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent (
			workspace_id, name, description, runtime_mode, runtime_config,
			runtime_id, visibility, max_concurrent_tasks, owner_id
		)
		VALUES ($1, $2, '', 'cloud', '{}'::jsonb, NULL, 'private', 2, $3)
		RETURNING id
	`, testWorkspaceID, fmt.Sprintf("W6 Pool Agent %d", suffix), testUserID).Scan(&agentID); err != nil {
		t.Fatalf("create agent: %v", err)
	}

	var issueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES ($1, $2, 'in_progress', 'none', $3, 'member',
			(SELECT COALESCE(MAX(number), 910000) + 1 FROM issue WHERE workspace_id = $1), 0)
		RETURNING id
	`, testWorkspaceID, fmt.Sprintf("W6 Pool Issue %d", suffix), testUserID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}

	f := &poolClaimHandlerFixture{runtimeID: runtimeID, agentID: agentID, issueID: issueID}
	t.Cleanup(func() {
		cctx := context.Background()
		for _, id := range f.taskIDs {
			testPool.Exec(cctx, `DELETE FROM plugin_execution_manifest WHERE task_id = $1`, id)
		}
		testPool.Exec(cctx, `DELETE FROM agent_task_queue WHERE agent_id = $1`, agentID)
		testPool.Exec(cctx, `DELETE FROM issue WHERE id = $1`, issueID)
		testPool.Exec(cctx, `DELETE FROM agent WHERE id = $1`, agentID)
		testPool.Exec(cctx, `DELETE FROM agent_runtime WHERE id = $1`, runtimeID)
	})
	return f
}

// addPoolTask queues one pool task addressed to the fixture's pool.
func (f *poolClaimHandlerFixture) addPoolTask(t *testing.T, selector string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, pool, runtime_selector)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb, 'w6test', $3::jsonb)
		RETURNING id
	`, f.agentID, f.issueID, selector).Scan(&id); err != nil {
		t.Fatalf("create pool task: %v", err)
	}
	f.taskIDs = append(f.taskIDs, id)
	return id
}

// claimThroughHandler drives ClaimTaskByRuntime the way the router does,
// optionally advertising capabilities.
func claimThroughHandler(t *testing.T, fixture *poolClaimHandlerFixture, capabilities ...string) (*AgentTaskResponse, int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/runtimes/"+fixture.runtimeID+"/tasks/claim", nil,
		testWorkspaceID, "w6-pool-claim-handler")
	for _, c := range capabilities {
		req.Header.Add("X-Client-Capabilities", c)
	}
	req = withURLParam(req, "runtimeId", fixture.runtimeID)
	testHandler.ClaimTaskByRuntime(w, req)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		return nil, w.Code, body
	}
	var response struct {
		Task *AgentTaskResponse `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode claim response: %v: %s", err, body)
	}
	return response.Task, w.Code, body
}

// TestClaimByRuntimePoolCapabilityGate pins the handler-level negotiation: a
// pool task is delivered only when the daemon advertised pool-sched-v1; an
// unadorned claim (old daemon) gets no task and leaves the row queued.
func TestClaimByRuntimePoolCapabilityGate(t *testing.T) {
	f := newPoolClaimHandlerFixture(t)
	taskID := f.addPoolTask(t, `{"pool":"w6test"}`)

	// Old daemon: no capability header at all.
	task, code, body := claimThroughHandler(t, f)
	if code != http.StatusOK {
		t.Fatalf("legacy claim status = %d: %s", code, body)
	}
	if task != nil {
		t.Fatalf("old daemon received a pool task: %s", task.ID)
	}

	// New daemon advertising other capabilities but not pool-sched-v1.
	task, code, body = claimThroughHandler(t, f, protocol.DaemonCapabilityCoalescedCommentsV1)
	if code != http.StatusOK {
		t.Fatalf("partial-capability claim status = %d: %s", code, body)
	}
	if task != nil {
		t.Fatalf("daemon without pool-sched-v1 received a pool task: %s", task.ID)
	}

	// The queued row must be untouched by both attempts.
	var status string
	var runtimeSet bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT status, runtime_id IS NOT NULL FROM agent_task_queue WHERE id = $1`, taskID,
	).Scan(&status, &runtimeSet); err != nil {
		t.Fatalf("load task: %v", err)
	}
	if status != "queued" || runtimeSet {
		t.Fatalf("task state = %s runtime_set=%v, want queued/false", status, runtimeSet)
	}

	// Daemon advertising pool-sched-v1 gets the task, fully built.
	task, code, body = claimThroughHandler(t, f, protocol.DaemonCapabilityPoolSchedV1)
	if code != http.StatusOK {
		t.Fatalf("pool claim status = %d: %s", code, body)
	}
	if task == nil {
		t.Fatalf("pool-capable daemon got no task: %s", body)
	}
	if task.ID != taskID {
		t.Fatalf("claimed %s, want %s", task.ID, taskID)
	}
	if task.RuntimeID != f.runtimeID {
		t.Fatalf("claimed runtime = %s, want %s", task.RuntimeID, f.runtimeID)
	}
	if task.Status != "dispatched" {
		t.Fatalf("claimed status = %s, want dispatched", task.Status)
	}
	if task.AuthToken == "" {
		t.Fatal("pool claim response has no task token")
	}
	if task.Agent == nil || task.Agent.ID != f.agentID {
		t.Fatalf("pool claim response missing the agent payload (instructions/model source): %+v", task.Agent)
	}
	if task.WorkspaceID != testWorkspaceID {
		t.Fatalf("pool claim workspace = %s, want %s", task.WorkspaceID, testWorkspaceID)
	}
}

// TestClaimByRuntimePoolResponseBuildsAgentContext pins that the claim
// response for a pool task carries the same agent-authored context a legacy
// claim builds: instructions, model, thread name and repos all resolve from
// the task's agent_id, not from any runtime binding.
func TestClaimByRuntimePoolResponseBuildsAgentContext(t *testing.T) {
	ctx := context.Background()
	f := newPoolClaimHandlerFixture(t)

	// Give the agent authored content the response must carry.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent SET instructions = $1, model = $2 WHERE id = $3
	`, "W6 pool instructions", "gpt-test", f.agentID); err != nil {
		t.Fatalf("author agent: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		UPDATE issue SET title = $1 WHERE id = $2
	`, "W6 pool thread title", f.issueID); err != nil {
		t.Fatalf("title issue: %v", err)
	}
	f.addPoolTask(t, `{"pool":"w6test"}`)

	task, code, body := claimThroughHandler(t, f, protocol.DaemonCapabilityPoolSchedV1)
	if code != http.StatusOK || task == nil {
		t.Fatalf("pool claim status=%d task=%v body=%s", code, task, body)
	}
	if task.Agent == nil {
		t.Fatal("no agent payload")
	}
	if task.Agent.Instructions != "W6 pool instructions" {
		t.Fatalf("instructions = %q, want the agent's own", task.Agent.Instructions)
	}
	if task.Agent.Model != "gpt-test" {
		t.Fatalf("model = %q, want the agent's own", task.Agent.Model)
	}
	if task.ThreadName != "W6 pool thread title" {
		t.Fatalf("thread name = %q, want the issue's title", task.ThreadName)
	}
	if task.IssueID != f.issueID {
		t.Fatalf("issue id = %s, want %s", task.IssueID, f.issueID)
	}
}

// TestClaimByRuntimePoolFallbackToLegacy pins the fallback ordering through
// the real handler: with the pool branch armed and no pool task present, the
// bound legacy task still ships — pool-first never starves legacy work.
func TestClaimByRuntimePoolFallbackToLegacy(t *testing.T) {
	ctx := context.Background()
	f := newPoolClaimHandlerFixture(t)

	// A legacy task statically bound to the fixture's runtime.
	var legacyTaskID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, issue_id, status, priority, context, runtime_id)
		VALUES ($1, $2, 'queued', 0, '{}'::jsonb, $3)
		RETURNING id
	`, f.agentID, f.issueID, f.runtimeID).Scan(&legacyTaskID); err != nil {
		t.Fatalf("create legacy task: %v", err)
	}
	f.taskIDs = append(f.taskIDs, legacyTaskID)

	task, code, body := claimThroughHandler(t, f, protocol.DaemonCapabilityPoolSchedV1)
	if code != http.StatusOK || task == nil {
		t.Fatalf("claim status=%d task=%v body=%s", code, task, body)
	}
	if task.ID != legacyTaskID {
		t.Fatalf("claimed %s, want the legacy bound task %s", task.ID, legacyTaskID)
	}
	if task.RuntimeID != f.runtimeID {
		t.Fatalf("legacy task runtime = %s, want %s", task.RuntimeID, f.runtimeID)
	}
}
