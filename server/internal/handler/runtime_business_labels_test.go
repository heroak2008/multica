package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// patchRuntimeBusinessLabels PATCHes /api/runtimes/:id with the given body
// as the actor and returns the recorder.
func patchRuntimeBusinessLabels(actorID, runtimeID string, body map[string]any) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, http.MethodPatch, "/api/runtimes/"+runtimeID, body)
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.UpdateAgentRuntime(w, req)
	return w
}

func readBusinessLabels(t *testing.T, runtimeID string) []byte {
	t.Helper()
	var raw []byte
	if err := testPool.QueryRow(context.Background(),
		`SELECT business_labels FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&raw); err != nil {
		t.Fatalf("read business_labels: %v", err)
	}
	return raw
}

// TestUpdateAgentRuntime_BusinessLabelsPatchApplies covers the W11 write
// path: the owner sets business attributes, an empty object clears them, and
// a JSON null / absent field leaves the stored document untouched. The
// response must carry the new fields (runtime_kind included).
func TestUpdateAgentRuntime_BusinessLabelsPatchApplies(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)

	// Set: keys/values are trimmed before storing.
	w := patchRuntimeBusinessLabels(runtimeOwnerID, runtimeID, map[string]any{
		"business_labels": map[string]any{" team ": " payments ", "env": "prod"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH business_labels: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp AgentRuntimeResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.BusinessLabels["team"] != "payments" || resp.BusinessLabels["env"] != "prod" {
		t.Fatalf("business_labels = %v, want trimmed team=payments env=prod", resp.BusinessLabels)
	}
	if resp.RuntimeKind != "cli" {
		t.Fatalf("runtime_kind = %q, want cli (column default)", resp.RuntimeKind)
	}
	if got := readBusinessLabels(t, runtimeID); !jsonbSemanticallyEqual(got, []byte(`{"team":"payments","env":"prod"}`)) {
		t.Fatalf("stored business_labels = %s", got)
	}

	// Absent field leaves the document untouched (a custom_name-only PATCH
	// must not clear it).
	w = patchRuntimeBusinessLabels(runtimeOwnerID, runtimeID, map[string]any{"custom_name": "Still Prod"})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH custom_name: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := readBusinessLabels(t, runtimeID); !jsonbSemanticallyEqual(got, []byte(`{"team":"payments","env":"prod"}`)) {
		t.Fatalf("business_labels after unrelated PATCH = %s, want unchanged", got)
	}

	// Explicit JSON null also means "unchanged".
	w = patchRuntimeBusinessLabels(runtimeOwnerID, runtimeID, map[string]any{"business_labels": nil})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH business_labels null: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := readBusinessLabels(t, runtimeID); !jsonbSemanticallyEqual(got, []byte(`{"team":"payments","env":"prod"}`)) {
		t.Fatalf("business_labels after null PATCH = %s, want unchanged", got)
	}

	// Empty object clears the layer.
	w = patchRuntimeBusinessLabels(runtimeOwnerID, runtimeID, map[string]any{
		"business_labels": map[string]any{},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH clear business_labels: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := readBusinessLabels(t, runtimeID); string(got) != "{}" {
		t.Fatalf("business_labels after clear = %s, want {}", got)
	}
}

// TestUpdateAgentRuntime_BusinessLabelsValidation rejects malformed
// documents before any mutation runs.
func TestUpdateAgentRuntime_BusinessLabelsValidation(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)

	tooMany := map[string]any{}
	for i := 0; i < maxBusinessLabelEntries+1; i++ {
		tooMany[fmt.Sprintf("key-%02d", i)] = "v"
	}

	cases := []struct {
		name string
		body map[string]any
	}{
		{"whitespace-only key", map[string]any{"business_labels": map[string]any{"   ": "v"}}},
		{"over-long key", map[string]any{"business_labels": map[string]any{strings.Repeat("k", maxBusinessLabelKeyLen+1): "v"}}},
		{"over-long value", map[string]any{"business_labels": map[string]any{"k": strings.Repeat("v", maxBusinessLabelValueLen+1)}}},
		{"too many entries", map[string]any{"business_labels": tooMany}},
		{"null value", map[string]any{"business_labels": map[string]any{"team": nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := patchRuntimeBusinessLabels(runtimeOwnerID, runtimeID, tc.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
		})
	}

	// Nothing was stored by the rejected PATCHes.
	if got := readBusinessLabels(t, runtimeID); string(got) != "{}" {
		t.Fatalf("business_labels = %s after rejected PATCHes, want {}", got)
	}
}

// TestUpdateAgentRuntime_BusinessLabelsForbidden pins the canEditRuntime
// gate: a plain member cannot set business attributes on someone else's
// runtime.
func TestUpdateAgentRuntime_BusinessLabelsForbidden(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, _, plainMemberID := runtimeVisibilityFixture(t)

	w := patchRuntimeBusinessLabels(plainMemberID, runtimeID, map[string]any{
		"business_labels": map[string]any{"team": "hijack"},
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", w.Code, w.Body.String())
	}
	if got := readBusinessLabels(t, runtimeID); string(got) != "{}" {
		t.Fatalf("business_labels = %s after forbidden PATCH, want {}", got)
	}
}

// TestDaemonHeartbeat_NeverOverwritesBusinessLabels is the W11 ownership
// lock: business_labels is server-owned, so a daemon heartbeat that changes
// the machine labels (triggering the W2 change-detection write) must leave
// the business layer byte-identical.
func TestDaemonHeartbeat_NeverOverwritesBusinessLabels(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	runtimeID := registerPoolInfoRuntime(t, nil)

	// Operator sets business attributes directly (same UPDATE the PATCH
	// path runs; the PATCH write path itself is covered above).
	if _, err := testPool.Exec(ctx,
		`UPDATE agent_runtime SET business_labels = $1 WHERE id = $2`,
		`{"team":"payments"}`, runtimeID); err != nil {
		t.Fatalf("seed business_labels: %v", err)
	}

	// Heartbeat carrying CHANGED machine labels — the W2 diff fires and the
	// pool-info write runs. business_labels must survive it.
	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/heartbeat", map[string]any{
		"runtime_id": runtimeID,
		"pool":       "gpu",
		"labels":     map[string]string{"region": "us"},
	}, testWorkspaceID, "biz-hb")
	testHandler.DaemonHeartbeat(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DaemonHeartbeat: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	if got := readBusinessLabels(t, runtimeID); !jsonbSemanticallyEqual(got, []byte(`{"team":"payments"}`)) {
		t.Fatalf("business_labels = %s after heartbeat, want {\"team\":\"payments\"} untouched", got)
	}
}

// TestDaemonRegister_RuntimeKind pins the W11 register contract: an
// advertised kind lands on the row, an omitted kind lands on the 'cli'
// default, and an unrecognized kind is rejected with 400 (same fail-fast
// policy as a malformed capabilities document).
func TestDaemonRegister_RuntimeKind(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	readKind := func(runtimeID string) string {
		t.Helper()
		var kind string
		if err := testPool.QueryRow(ctx,
			`SELECT runtime_kind FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&kind); err != nil {
			t.Fatalf("read runtime_kind: %v", err)
		}
		return kind
	}

	// Advertised kind lands on the row and the register response.
	runtimeID := registerPoolInfoRuntime(t, map[string]any{"runtime_kind": "server"})
	if kind := readKind(runtimeID); kind != "server" {
		t.Fatalf("runtime_kind = %q, want server", kind)
	}

	// Omitted kind defaults to 'cli'.
	runtimeID = registerPoolInfoRuntime(t, nil)
	if kind := readKind(runtimeID); kind != "cli" {
		t.Fatalf("runtime_kind = %q, want cli default", kind)
	}

	// Unrecognized kind is rejected before any upsert runs.
	w := httptest.NewRecorder()
	daemonID := "pool-info-" + uuid.NewString()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    daemonID,
		"runtimes": []map[string]any{
			{"name": "rt", "type": "claude", "version": "1.0.0", "status": "online"},
		},
		"runtime_kind": "quantum",
	}, testWorkspaceID, daemonID)
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DaemonRegister with invalid runtime_kind: expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

// TestDaemonHeartbeat_RuntimeKindChange pins the heartbeat half: a kind
// advertised alongside the pool triple participates in the W2 change
// detection and lands via the same write.
func TestDaemonHeartbeat_RuntimeKindChange(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	runtimeID := registerPoolInfoRuntime(t, map[string]any{"pool": "gpu"})

	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/heartbeat", map[string]any{
		"runtime_id":   runtimeID,
		"pool":         "gpu",
		"runtime_kind": "rest_agent",
	}, testWorkspaceID, "kind-hb")
	testHandler.DaemonHeartbeat(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DaemonHeartbeat: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var kind string
	if err := testPool.QueryRow(ctx,
		`SELECT runtime_kind FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&kind); err != nil {
		t.Fatalf("read runtime_kind: %v", err)
	}
	if kind != "rest_agent" {
		t.Fatalf("runtime_kind = %q, want rest_agent after heartbeat", kind)
	}

	// An unrecognized kind must not fail the beat and must not clobber the
	// stored kind (the whole pool-info write is skipped).
	w = httptest.NewRecorder()
	req = newDaemonTokenRequest(http.MethodPost, "/api/daemon/heartbeat", map[string]any{
		"runtime_id":   runtimeID,
		"pool":         "gpu",
		"runtime_kind": "quantum",
	}, testWorkspaceID, "kind-hb")
	testHandler.DaemonHeartbeat(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DaemonHeartbeat with invalid kind: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if err := testPool.QueryRow(ctx,
		`SELECT runtime_kind FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&kind); err != nil {
		t.Fatalf("read runtime_kind: %v", err)
	}
	if kind != "rest_agent" {
		t.Fatalf("runtime_kind = %q after invalid heartbeat, want rest_agent untouched", kind)
	}
}
