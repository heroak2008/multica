package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// postRuntimeDrainAction invokes the drain/undrain handlers directly, the
// same way patchRuntimeCustomName drives PATCH (routing is covered by the
// router wiring; the contract under test lives in the handler).
func postRuntimeDrainAction(actorID, runtimeID, action string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, http.MethodPost, "/api/runtimes/"+runtimeID+"/"+action, nil)
	req = withURLParam(req, "runtimeId", runtimeID)
	switch action {
	case "drain":
		testHandler.DrainAgentRuntime(w, req)
	case "undrain":
		testHandler.UndrainAgentRuntime(w, req)
	default:
		panic("unknown action: " + action)
	}
	return w
}

func decodeRuntimeResponse(t *testing.T, w *httptest.ResponseRecorder) AgentRuntimeResponse {
	t.Helper()
	var resp AgentRuntimeResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

// TestDrainAgentRuntime_StateTransitions covers the happy path and the
// idempotency contract: online→draining, repeated drain is a 200 no-op,
// draining→online via undrain, and undrain on a non-draining runtime is a
// 200 no-op that leaves the status alone.
func TestDrainAgentRuntime_StateTransitions(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)

	// online → draining
	w := postRuntimeDrainAction(runtimeOwnerID, runtimeID, "drain")
	if w.Code != http.StatusOK {
		t.Fatalf("drain: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "draining" {
		t.Fatalf("drain response status = %q, want draining", resp.Status)
	}
	if status, _, _ := readRuntimeRow(t, runtimeID); status != "draining" {
		t.Fatalf("persisted status = %q, want draining", status)
	}

	// repeated drain: idempotent 200, still draining
	w = postRuntimeDrainAction(runtimeOwnerID, runtimeID, "drain")
	if w.Code != http.StatusOK {
		t.Fatalf("re-drain: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "draining" {
		t.Fatalf("re-drain response status = %q, want draining", resp.Status)
	}

	// draining → online
	w = postRuntimeDrainAction(runtimeOwnerID, runtimeID, "undrain")
	if w.Code != http.StatusOK {
		t.Fatalf("undrain: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "online" {
		t.Fatalf("undrain response status = %q, want online", resp.Status)
	}

	// repeated undrain on a non-draining runtime: 200 no-op
	w = postRuntimeDrainAction(runtimeOwnerID, runtimeID, "undrain")
	if w.Code != http.StatusOK {
		t.Fatalf("re-undrain: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "online" {
		t.Fatalf("re-undrain response status = %q, want online", resp.Status)
	}
}

// TestDrainAgentRuntime_OfflineRuntimeCanDrain pins the deliberate semantic:
// an offline runtime may be drained, and its row stays draining until an
// operator undrains it — even if the daemon comes back (covered by the
// heartbeat/register guard tests below).
func TestDrainAgentRuntime_OfflineRuntimeCanDrain(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)
	setRuntimeStatus(t, runtimeID, "offline")

	w := postRuntimeDrainAction(runtimeOwnerID, runtimeID, "drain")
	if w.Code != http.StatusOK {
		t.Fatalf("drain offline runtime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "draining" {
		t.Fatalf("status = %q, want draining", resp.Status)
	}

	// undrain always lands on 'online'; the sweeper re-corrects a genuinely
	// dead daemon to offline within one stale window.
	w = postRuntimeDrainAction(runtimeOwnerID, runtimeID, "undrain")
	if w.Code != http.StatusOK {
		t.Fatalf("undrain: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if resp := decodeRuntimeResponse(t, w); resp.Status != "online" {
		t.Fatalf("undrain from offline-drain: status = %q, want online", resp.Status)
	}
}

// TestDrainAgentRuntime_Authorization mirrors the PATCH gate: a plain member
// cannot drain someone else's runtime (403), the workspace owner can (admin
// override via canEditRuntime), and an unknown runtime id is a 404.
func TestDrainAgentRuntime_Authorization(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, _, plainMemberID := runtimeVisibilityFixture(t)

	w := postRuntimeDrainAction(plainMemberID, runtimeID, "drain")
	if w.Code != http.StatusForbidden {
		t.Fatalf("drain as plain member: expected 403, got %d: %s", w.Code, w.Body.String())
	}
	w = postRuntimeDrainAction(plainMemberID, runtimeID, "undrain")
	if w.Code != http.StatusForbidden {
		t.Fatalf("undrain as plain member: expected 403, got %d: %s", w.Code, w.Body.String())
	}
	if status, _, _ := readRuntimeRow(t, runtimeID); status != "online" {
		t.Fatalf("forbidden drain changed status to %q", status)
	}

	// Workspace owner (testUserID) holds the admin override.
	w = postRuntimeDrainAction(testUserID, runtimeID, "drain")
	if w.Code != http.StatusOK {
		t.Fatalf("drain as workspace owner: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	w = postRuntimeDrainAction(testUserID, "00000000-0000-0000-0000-000000000000", "drain")
	if w.Code != http.StatusNotFound {
		t.Fatalf("drain missing runtime: expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

// TestRecordHeartbeat_DrainingRuntimeStaysDraining is the core W3 guard: a
// heartbeat for a draining runtime refreshes last_seen_at but must NOT flip
// the row back to online.
func TestRecordHeartbeat_DrainingRuntimeStaysDraining(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := createRuntimeLocalSkillTestRuntime(t, testUserID)

	orig := testHandler.LivenessStore
	testHandler.LivenessStore = NewNoopLivenessStore()
	t.Cleanup(func() { testHandler.LivenessStore = orig })

	setRuntimeStatus(t, runtimeID, "draining")
	setRuntimeLastSeenAt(t, runtimeID, time.Now().Add(-time.Hour))
	rt := loadRuntime(t, runtimeID)

	if err := testHandler.recordHeartbeat(context.Background(), rt); err != nil {
		t.Fatalf("recordHeartbeat: %v", err)
	}

	status, lastSeen, _ := readRuntimeRow(t, runtimeID)
	if status != "draining" {
		t.Fatalf("heartbeat flipped draining runtime to %q", status)
	}
	if time.Since(lastSeen) > 30*time.Second {
		t.Fatalf("last_seen_at not refreshed: %s ago", time.Since(lastSeen))
	}
}

// TestRecordHeartbeat_DrainRaceNotOverwritten covers the interleave where the
// runtime row is drained AFTER the handler's SELECT snapshot: the Touch
// predicate (status='online') misses, the fallback MarkAgentRuntimeOnline
// fires, and its drain guard is the only thing keeping the row draining.
func TestRecordHeartbeat_DrainRaceNotOverwritten(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := createRuntimeLocalSkillTestRuntime(t, testUserID)

	orig := testHandler.LivenessStore
	testHandler.LivenessStore = NewNoopLivenessStore()
	t.Cleanup(func() { testHandler.LivenessStore = orig })

	// Snapshot while online, then drain before the heartbeat write lands.
	rt := loadRuntime(t, runtimeID)
	if rt.Status != "online" {
		t.Fatalf("setup: runtime should be online, got %q", rt.Status)
	}
	setRuntimeStatus(t, runtimeID, "draining")

	if err := testHandler.recordHeartbeat(context.Background(), rt); err != nil {
		t.Fatalf("recordHeartbeat: %v", err)
	}

	status, lastSeen, _ := readRuntimeRow(t, runtimeID)
	if status != "draining" {
		t.Fatalf("drain raced heartbeat but lost: status = %q", status)
	}
	if time.Since(lastSeen) > 30*time.Second {
		t.Fatalf("last_seen_at not refreshed: %s ago", time.Since(lastSeen))
	}
}

// TestDaemonRegister_DoesNotOverwriteDraining guards the register upsert: a
// daemon re-registering (reconnect) refreshes liveness but keeps an
// operator-set drain.
func TestDaemonRegister_DoesNotOverwriteDraining(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	daemonID := fmt.Sprintf("drain-register-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_runtime WHERE daemon_id = $1`, daemonID)
	})

	first := registerRuntimeOnDaemon(t, daemonID, "claude")
	runtimeID := first["id"].(string)

	setRuntimeStatus(t, runtimeID, "draining")

	again := registerRuntimeOnDaemon(t, daemonID, "claude")
	if again["status"] != "draining" {
		t.Fatalf("register response status = %v, want draining", again["status"])
	}
	var status string
	var lastSeen time.Time
	if err := testPool.QueryRow(ctx, `SELECT status, last_seen_at FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&status, &lastSeen); err != nil {
		t.Fatalf("read runtime row: %v", err)
	}
	if status != "draining" {
		t.Fatalf("re-register overwrote draining status: %q", status)
	}
	if time.Since(lastSeen) > 30*time.Second {
		t.Fatalf("re-register did not refresh last_seen_at: %s ago", time.Since(lastSeen))
	}
}

// TestListAgentRuntimesWithOccupancy_BusyDerivation pins the read-side busy
// rule: occupancy counts dispatched + running tasks bound to the runtime
// (queued tasks do not consume a slot), and is_busy flips exactly at
// occupancy >= max_concurrency.
func TestListAgentRuntimesWithOccupancy_BusyDerivation(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	runtimeID, _, _ := runtimeVisibilityFixture(t)
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET max_concurrency = 2 WHERE id = $1`, runtimeID); err != nil {
		t.Fatalf("set max_concurrency: %v", err)
	}
	agentID := createHandlerTestAgent(t, fmt.Sprintf("occupancy-agent-%d", time.Now().UnixNano()), []byte(`{}`))
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent WHERE id = $1`, agentID)
	})

	wsUUID, err := pgUUID(testWorkspaceID)
	if err != nil {
		t.Fatalf("parse workspace id: %v", err)
	}
	rtUUID, err := pgUUID(runtimeID)
	if err != nil {
		t.Fatalf("parse runtime id: %v", err)
	}

	occupancyOf := func() db.ListAgentRuntimesWithOccupancyRow {
		t.Helper()
		rows, err := testHandler.Queries.ListAgentRuntimesWithOccupancy(ctx, wsUUID)
		if err != nil {
			t.Fatalf("ListAgentRuntimesWithOccupancy: %v", err)
		}
		for _, row := range rows {
			if row.ID == rtUUID {
				return row
			}
		}
		t.Fatalf("runtime %s missing from occupancy listing", runtimeID)
		return db.ListAgentRuntimesWithOccupancyRow{}
	}

	insertTask := func(status string) string {
		t.Helper()
		var id string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority)
			VALUES ($1, $2, $3, 0)
			RETURNING id
		`, agentID, runtimeID, status).Scan(&id); err != nil {
			t.Fatalf("insert %s task: %v", status, err)
		}
		t.Cleanup(func() {
			testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id)
		})
		return id
	}

	// No tasks: empty slot count, not busy.
	if row := occupancyOf(); row.CurrentOccupancy != 0 || row.IsBusy {
		t.Fatalf("no tasks: occupancy=%d busy=%v, want 0/false", row.CurrentOccupancy, row.IsBusy)
	}

	// A queued task holds no slot.
	insertTask("queued")
	if row := occupancyOf(); row.CurrentOccupancy != 0 || row.IsBusy {
		t.Fatalf("queued task: occupancy=%d busy=%v, want 0/false", row.CurrentOccupancy, row.IsBusy)
	}

	// dispatched counts: 1 < 2 → not busy.
	insertTask("dispatched")
	if row := occupancyOf(); row.CurrentOccupancy != 1 || row.IsBusy {
		t.Fatalf("1 dispatched: occupancy=%d busy=%v, want 1/false", row.CurrentOccupancy, row.IsBusy)
	}

	// Boundary: occupancy == max_concurrency → busy.
	insertTask("running")
	if row := occupancyOf(); row.CurrentOccupancy != 2 || !row.IsBusy {
		t.Fatalf("at max_concurrency: occupancy=%d busy=%v, want 2/true", row.CurrentOccupancy, row.IsBusy)
	}

	// Above the ceiling stays busy (over-commit can happen via legacy paths).
	insertTask("running")
	if row := occupancyOf(); row.CurrentOccupancy != 3 || !row.IsBusy {
		t.Fatalf("above max_concurrency: occupancy=%d busy=%v, want 3/true", row.CurrentOccupancy, row.IsBusy)
	}

	// Draining rows still surface with their occupancy so the W5 matcher can
	// reject them explicitly.
	setRuntimeStatus(t, runtimeID, "draining")
	if row := occupancyOf(); row.Status != "draining" || row.CurrentOccupancy != 3 {
		t.Fatalf("draining row: status=%q occupancy=%d, want draining/3", row.Status, row.CurrentOccupancy)
	}
}
