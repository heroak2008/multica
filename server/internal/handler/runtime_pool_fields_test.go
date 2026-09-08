package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// listRuntimesAs invokes the workspace-wide list handler directly with the
// given actor, mirroring postRuntimeDrainAction's direct-handler style.
func listRuntimesAs(actorID string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, http.MethodGet, "/api/runtimes", nil)
	testHandler.ListAgentRuntimes(w, req)
	return w
}

// TestListAgentRuntimes_ExposesPoolFields pins the W9 read contract: the
// workspace-wide list carries pool / labels / capabilities / max_concurrency
// plus the occupancy-joined current_occupancy for every runtime row.
func TestListAgentRuntimes_ExposesPoolFields(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime
		SET pool = 'gpu', labels = $2::jsonb, capabilities = $3::jsonb, max_concurrency = 4
		WHERE id = $1
	`, runtimeID,
		`{"os":"linux","arch":"arm64"}`,
		`{"tools":{"node":"22.4.0","docker":true},"actions":["code-edit","test","deploy"]}`,
	); err != nil {
		t.Fatalf("set pool fields: %v", err)
	}

	agentID := createHandlerTestAgent(t, fmt.Sprintf("pool-fields-agent-%d", time.Now().UnixNano()), []byte(`{}`))
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent WHERE id = $1`, agentID)
	})
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority)
		VALUES ($1, $2, 'running', 0)
	`, agentID, runtimeID); err != nil {
		t.Fatalf("seed running task: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE runtime_id = $1`, runtimeID)
	})

	w := listRuntimesAs(runtimeOwnerID)
	if w.Code != http.StatusOK {
		t.Fatalf("list runtimes: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp []AgentRuntimeResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	var target *AgentRuntimeResponse
	for i := range resp {
		if resp[i].ID == runtimeID {
			target = &resp[i]
		}
	}
	if target == nil {
		t.Fatalf("runtime %s missing from list response (%d rows)", runtimeID, len(resp))
	}

	if target.Pool != "gpu" {
		t.Errorf("pool = %q, want gpu", target.Pool)
	}
	if v, ok := target.Labels["os"]; !ok || v != "linux" {
		t.Errorf("labels[os] = %q (ok=%v), want linux", v, ok)
	}
	tools, ok := target.Capabilities["tools"].(map[string]any)
	if !ok {
		t.Fatalf("capabilities.tools missing or wrong type: %#v", target.Capabilities)
	}
	if v, _ := tools["node"].(string); v != "22.4.0" {
		t.Errorf("capabilities.tools.node = %q, want 22.4.0", v)
	}
	if target.MaxConcurrency != 4 {
		t.Errorf("max_concurrency = %d, want 4", target.MaxConcurrency)
	}
	if target.CurrentOccupancy == nil || *target.CurrentOccupancy != 1 {
		t.Errorf("current_occupancy = %v, want 1 (one running task)", target.CurrentOccupancy)
	}
}

// TestListAgentRuntimes_DefaultsLegacyPoolRows pins the backward-compat read:
// a row written before W1 (no pool) surfaces as pool "default" with an empty
// labels/capabilities document and a zero occupancy, so clients can group
// without a null branch.
func TestListAgentRuntimes_DefaultsLegacyPoolRows(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)

	w := listRuntimesAs(runtimeOwnerID)
	if w.Code != http.StatusOK {
		t.Fatalf("list runtimes: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp []AgentRuntimeResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	var target *AgentRuntimeResponse
	for i := range resp {
		if resp[i].ID == runtimeID {
			target = &resp[i]
		}
	}
	if target == nil {
		t.Fatalf("runtime %s missing from list response", runtimeID)
	}

	if target.Pool != "default" {
		t.Errorf("pool = %q, want default (legacy row normalization)", target.Pool)
	}
	if len(target.Labels) != 0 || len(target.Capabilities) != 0 {
		t.Errorf("legacy row should expose empty labels/capabilities, got %v / %v", target.Labels, target.Capabilities)
	}
	if target.CurrentOccupancy == nil || *target.CurrentOccupancy != 0 {
		t.Errorf("current_occupancy = %v, want 0", target.CurrentOccupancy)
	}
}
