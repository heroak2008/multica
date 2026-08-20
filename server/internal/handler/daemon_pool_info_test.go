package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/daemonws"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// registerPoolInfoRuntime registers one runtime via DaemonRegister and
// returns its id. The daemonID is randomized so the partial unique index on
// (workspace_id, daemon_id, provider) never collides across tests.
func registerPoolInfoRuntime(t *testing.T, body map[string]any) string {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	daemonID := "pool-info-" + uuid.NewString()
	body["workspace_id"] = testWorkspaceID
	body["daemon_id"] = daemonID
	body["device_name"] = "pool-info-device"
	if _, ok := body["runtimes"]; !ok {
		body["runtimes"] = []map[string]any{
			{"name": "pool-info-runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		}
	}

	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/register", body, testWorkspaceID, daemonID)
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DaemonRegister: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Runtimes []struct {
			ID string `json:"id"`
		} `json:"runtimes"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil || len(resp.Runtimes) == 0 {
		t.Fatalf("DaemonRegister: bad response (err=%v): %s", err, w.Body.String())
	}
	runtimeID := resp.Runtimes[0].ID
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_runtime WHERE id = $1`, runtimeID)
	})
	return runtimeID
}

func readPoolInfo(t *testing.T, runtimeID string) (pool string, labels, capabilities []byte, updatedAt time.Time) {
	t.Helper()
	err := testPool.QueryRow(context.Background(),
		`SELECT pool, labels, capabilities, updated_at FROM agent_runtime WHERE id = $1`, runtimeID).
		Scan(&pool, &labels, &capabilities, &updatedAt)
	if err != nil {
		t.Fatalf("read pool info: %v", err)
	}
	return pool, labels, capabilities, updatedAt
}

// TestDaemonRegister_PoolLabelsCapabilities covers the new-daemon →
// new-server direction: the advertised triple lands on the runtime row.
func TestDaemonRegister_PoolLabelsCapabilities(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	runtimeID := registerPoolInfoRuntime(t, map[string]any{
		"pool":         "gpu",
		"labels":       map[string]string{"gpu": "true", "region": "us"},
		"capabilities": json.RawMessage(`{"tools":{"git":"2.43.0","docker":true},"actions":["code-edit","test"]}`),
	})

	pool, labels, capabilities, _ := readPoolInfo(t, runtimeID)
	if pool != "gpu" {
		t.Fatalf("pool = %q, want gpu", pool)
	}
	var gotLabels map[string]string
	if err := json.Unmarshal(labels, &gotLabels); err != nil {
		t.Fatalf("unmarshal labels: %v", err)
	}
	if gotLabels["gpu"] != "true" || gotLabels["region"] != "us" {
		t.Fatalf("labels = %v, want gpu=true region=us", gotLabels)
	}
	var gotCaps struct {
		Tools   map[string]any `json:"tools"`
		Actions []string       `json:"actions"`
	}
	if err := json.Unmarshal(capabilities, &gotCaps); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if gotCaps.Tools["git"] != "2.43.0" || gotCaps.Tools["docker"] != true {
		t.Fatalf("capabilities.tools = %v", gotCaps.Tools)
	}
	if len(gotCaps.Actions) != 2 || gotCaps.Actions[0] != "code-edit" || gotCaps.Actions[1] != "test" {
		t.Fatalf("capabilities.actions = %v", gotCaps.Actions)
	}
}

// TestDaemonRegister_LegacyDaemonGetsDefaults covers the old-daemon →
// new-server direction: no pool fields in the register body, and the row
// lands on the W1 column defaults.
func TestDaemonRegister_LegacyDaemonGetsDefaults(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	runtimeID := registerPoolInfoRuntime(t, nil)

	pool, labels, capabilities, _ := readPoolInfo(t, runtimeID)
	if pool != "default" {
		t.Fatalf("pool = %q, want default", pool)
	}
	if string(labels) != "{}" {
		t.Fatalf("labels = %s, want {}", labels)
	}
	if string(capabilities) != "{}" {
		t.Fatalf("capabilities = %s, want {}", capabilities)
	}
}

// TestDaemonRegister_InvalidCapabilitiesRejected pins the fail-fast behavior
// for a daemon that advertises the triple but sends malformed JSON.
func TestDaemonRegister_InvalidCapabilitiesRejected(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	w := httptest.NewRecorder()
	req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "pool-info-" + uuid.NewString(),
		"runtimes": []map[string]any{
			{"name": "rt", "type": "claude", "version": "1.0.0", "status": "online"},
		},
		"pool":         "gpu",
		"capabilities": json.RawMessage(`{"tools":`),
	}, testWorkspaceID, "pool-info-bad-caps")
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DaemonRegister with malformed capabilities: expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

// TestDaemonHeartbeat_PoolInfoWrittenOnChangeOnly pins the hot-path
// invariant: a heartbeat that re-advertises the unchanged triple produces NO
// pool-info write (updated_at untouched), while a changed triple produces
// exactly one immediate UPDATE.
func TestDaemonHeartbeat_PoolInfoWrittenOnChangeOnly(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	// Register as a legacy daemon: row starts on the defaults.
	runtimeID := registerPoolInfoRuntime(t, nil)

	heartbeat := func(body map[string]any) {
		t.Helper()
		body["runtime_id"] = runtimeID
		w := httptest.NewRecorder()
		req := newDaemonTokenRequest(http.MethodPost, "/api/daemon/heartbeat", body, testWorkspaceID, "pool-info-hb")
		testHandler.DaemonHeartbeat(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("DaemonHeartbeat: expected 200, got %d: %s", w.Code, w.Body.String())
		}
	}

	poolInfo := map[string]any{
		"pool":         "gpu",
		"labels":       map[string]string{"region": "us"},
		"capabilities": json.RawMessage(`{"tools":{"git":"2.43.0"},"actions":["code-edit","test"]}`),
	}

	// First beat with the triple: differs from the defaults -> one write.
	heartbeat(poolInfo)
	pool, labels, capabilities, _ := readPoolInfo(t, runtimeID)
	if pool != "gpu" {
		t.Fatalf("pool = %q, want gpu after first heartbeat", pool)
	}
	if !jsonbSemanticallyEqual(labels, []byte(`{"region":"us"}`)) {
		t.Fatalf("labels = %s, want region=us", labels)
	}
	if !jsonbSemanticallyEqual(capabilities, []byte(`{"tools":{"git":"2.43.0"},"actions":["code-edit","test"]}`)) {
		t.Fatalf("capabilities = %s", capabilities)
	}

	// Freeze updated_at at a recognizable instant so any further pool-info
	// write is observable. The liveness write (TouchAgentRuntimeLastSeen)
	// deliberately never touches updated_at, so a change here can only come
	// from UpdateAgentRuntimePoolInfo.
	frozen := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET updated_at = $1 WHERE id = $2`, frozen, runtimeID); err != nil {
		t.Fatalf("freeze updated_at: %v", err)
	}

	// Same triple again: no write.
	heartbeat(poolInfo)
	if _, _, _, updatedAt := readPoolInfo(t, runtimeID); !updatedAt.Equal(frozen) {
		t.Fatalf("updated_at = %v, want frozen %v — unchanged heartbeat must not write pool info", updatedAt, frozen)
	}

	// A legacy beat (no pool fields at all): no write either.
	heartbeat(map[string]any{})
	if _, _, _, updatedAt := readPoolInfo(t, runtimeID); !updatedAt.Equal(frozen) {
		t.Fatalf("updated_at = %v after legacy heartbeat, want frozen %v", updatedAt, frozen)
	}

	// Changed labels: one write.
	poolInfo["labels"] = map[string]string{"region": "eu"}
	heartbeat(poolInfo)
	pool, labels, _, updatedAt := readPoolInfo(t, runtimeID)
	if updatedAt.Equal(frozen) {
		t.Fatalf("updated_at still frozen after changed labels — pool info write missing")
	}
	if pool != "gpu" || !jsonbSemanticallyEqual(labels, []byte(`{"region":"eu"}`)) {
		t.Fatalf("pool=%q labels=%s, want gpu / region=eu", pool, labels)
	}
}

// TestHandleDaemonWSHeartbeat_PoolInfo exercises the WS transport: the
// payload triple reaches processHeartbeat and lands on the row.
func TestHandleDaemonWSHeartbeat_PoolInfo(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	runtimeID := registerPoolInfoRuntime(t, nil)

	ack, err := testHandler.HandleDaemonWSHeartbeat(context.Background(),
		daemonws.ClientIdentity{WorkspaceID: testWorkspaceID},
		protocol.DaemonHeartbeatRequestPayload{
			RuntimeID:    runtimeID,
			Pool:         "ws-pool",
			Labels:       map[string]string{"arch": "arm64"},
			Capabilities: json.RawMessage(`{"tools":{"node":"22.1.0"},"actions":["code-edit","test"]}`),
		})
	if err != nil {
		t.Fatalf("HandleDaemonWSHeartbeat: %v", err)
	}
	if ack == nil || ack.Status != "ok" {
		t.Fatalf("ack = %+v, want status ok", ack)
	}

	pool, labels, capabilities, _ := readPoolInfo(t, runtimeID)
	if pool != "ws-pool" {
		t.Fatalf("pool = %q, want ws-pool", pool)
	}
	if !jsonbSemanticallyEqual(labels, []byte(`{"arch":"arm64"}`)) {
		t.Fatalf("labels = %s, want arch=arm64", labels)
	}
	if !jsonbSemanticallyEqual(capabilities, []byte(`{"tools":{"node":"22.1.0"},"actions":["code-edit","test"]}`)) {
		t.Fatalf("capabilities = %s", capabilities)
	}
}
