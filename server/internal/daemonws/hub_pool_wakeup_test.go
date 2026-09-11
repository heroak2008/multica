package daemonws

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// poolWakeupFixture spins one hub plus one WS connection per requested
// identity, so tests can assert exactly which daemons a pool wakeup reaches.
// Each identity gets its OWN httptest server (all feeding the same hub): the
// upgrade handler runs concurrently with the dial loop, so reusing one server
// would leave the conn[i] ↔ identities[i] pairing to scheduling order. One
// server per identity makes the pairing structural.
type poolWakeupFixture struct {
	hub     *Hub
	conns   []*websocket.Conn
	servers []*httptest.Server
}

func newPoolWakeupFixture(t *testing.T, identities ...ClientIdentity) *poolWakeupFixture {
	t.Helper()
	f := &poolWakeupFixture{hub: NewHub()}
	for i := range identities {
		identity := identities[i]
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.hub.HandleWebSocket(w, r, identity)
		}))
		f.servers = append(f.servers, server)
		t.Cleanup(server.Close)

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("dial connection %d: %v", i, err)
		}
		f.conns = append(f.conns, conn)
		t.Cleanup(func() { conn.Close() })
	}

	// Dial returns once the 101 handshake completes, but the server-side
	// handler may not have registered the client yet — until it does, the
	// notify paths see empty runtime/pool indexes and silently deliver
	// nothing, which surfaces as a read timeout instead of a delivery
	// assertion (same race hub_test.go guards against). Wait for every
	// identity's runtimes to be registered before handing control back.
	deadline := time.Now().Add(2 * time.Second)
	for i := range identities {
		for _, id := range identities[i].RuntimeIDs {
			for f.hub.RuntimeConnectionCount(id) == 0 {
				if time.Now().After(deadline) {
					t.Fatalf("connection %d (runtime %s) was not registered", i, id)
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}
	return f
}

// poolCapableIdentity builds a connection identity whose runtimes live in pool
// and whose daemon negotiated pool-sched-v1 — the shape a W2+ daemon produces.
func poolCapableIdentity(workspaceID string, pool string, runtimeIDs ...string) ClientIdentity {
	pools := make(map[string]string, len(runtimeIDs))
	for _, id := range runtimeIDs {
		pools[id] = pool
	}
	return ClientIdentity{
		WorkspaceID:  workspaceID,
		WorkspaceIDs: []string{workspaceID},
		RuntimeIDs:   runtimeIDs,
		RuntimePools: pools,
		Capabilities: "rpc-v1," + protocol.DaemonCapabilityPoolSchedV1,
	}
}

// readPoolWakeup reads one frame and asserts it is a task_available wakeup.
// Returns the decoded payload.
func readPoolWakeup(t *testing.T, conn *websocket.Conn) protocol.TaskAvailablePayload {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	var msg protocol.Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	if msg.Type != protocol.EventDaemonTaskAvailable {
		t.Fatalf("message type = %q, want %q", msg.Type, protocol.EventDaemonTaskAvailable)
	}
	var payload protocol.TaskAvailablePayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	return payload
}

// expectNoWakeup asserts the connection receives nothing within the window.
func expectNoWakeup(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("expected no wakeup frame, got one")
	}
}

// TestNotifyPoolTaskAvailable_TargetsMatchingPoolOnly pins the W8 targeting
// contract: within one workspace, only connections whose runtimes live in the
// task's pool AND that negotiated pool-sched-v1 receive the wakeup. A daemon
// in another pool, and an old daemon in the right pool, stay asleep.
func TestNotifyPoolTaskAvailable_TargetsMatchingPoolOnly(t *testing.T) {
	M.Reset()
	defer M.Reset()

	oldDaemonIdentity := poolCapableIdentity("ws-1", "gpu", "runtime-gpu-old")
	oldDaemonIdentity.Capabilities = "rpc-v1"

	f := newPoolWakeupFixture(t,
		poolCapableIdentity("ws-1", "gpu", "runtime-gpu-1"),
		poolCapableIdentity("ws-1", "cpu", "runtime-cpu-1"),
		// Same pool but an old daemon: cannot claim pool tasks, must not be woken.
		oldDaemonIdentity,
	)

	f.hub.NotifyPoolTaskAvailable("ws-1", "gpu", "task-1")

	payload := readPoolWakeup(t, f.conns[0])
	if payload.Pool != "gpu" || payload.TaskID != "task-1" {
		t.Fatalf("payload = %+v, want pool=gpu task=task-1", payload)
	}
	if payload.WorkspaceID != "ws-1" {
		t.Fatalf("payload.WorkspaceID = %q, want ws-1", payload.WorkspaceID)
	}
	if payload.RuntimeID != "" {
		t.Fatalf("pool wakeup must carry no runtime binding, got %q", payload.RuntimeID)
	}

	expectNoWakeup(t, f.conns[1])
	expectNoWakeup(t, f.conns[2])
}

// TestNotifyPoolTaskAvailable_ScopesByWorkspace pins the tenant guard: pool
// names are not unique per workspace, so a wakeup for (ws-1, default) must not
// reach a ws-2 daemon whose runtimes also live in "default".
func TestNotifyPoolTaskAvailable_ScopesByWorkspace(t *testing.T) {
	M.Reset()
	defer M.Reset()

	f := newPoolWakeupFixture(t,
		poolCapableIdentity("ws-1", "default", "runtime-a"),
		poolCapableIdentity("ws-2", "default", "runtime-b"),
	)

	f.hub.NotifyPoolTaskAvailable("ws-1", "default", "task-1")

	readPoolWakeup(t, f.conns[0])
	expectNoWakeup(t, f.conns[1])
}

// TestNotifyPoolTaskAvailable_FallsBackToWorkspaceBroadcast pins the fallback
// rule: when no pool-targeted connection is eligible (pool daemons offline, or
// connected before the hub learned their pools) the wakeup fans out across the
// workspace so the task still reaches a claimer without waiting a full poll
// interval. The frame content is identical — only the audience widens.
func TestNotifyPoolTaskAvailable_FallsBackToWorkspaceBroadcast(t *testing.T) {
	M.Reset()
	defer M.Reset()

	// ws-1 connection with no pool data at all (pre-W8 wiring / hub never
	// learned pools): not pool-targetable, but inside the workspace.
	noPoolIdentity := ClientIdentity{
		WorkspaceID:  "ws-1",
		WorkspaceIDs: []string{"ws-1"},
		RuntimeIDs:   []string{"runtime-legacy"},
		Capabilities: protocol.DaemonCapabilityPoolSchedV1,
	}

	f := newPoolWakeupFixture(t,
		noPoolIdentity,
		// A ws-2 daemon in the right pool: must stay asleep (wrong workspace).
		poolCapableIdentity("ws-2", "gpu", "runtime-other-tenant"),
	)

	f.hub.NotifyPoolTaskAvailable("ws-1", "gpu", "task-fb")

	payload := readPoolWakeup(t, f.conns[0])
	if payload.Pool != "gpu" || payload.TaskID != "task-fb" {
		t.Fatalf("fallback payload = %+v, want pool=gpu task=task-fb", payload)
	}
	expectNoWakeup(t, f.conns[1])
}

// TestNotifyPoolTaskAvailable_LegacyWakeupUnchanged locks the W8 red line: a
// runtime-scoped wakeup (legacy statically bound task) keeps delivering through
// the runtime index exactly as before — it ignores pools entirely and never
// takes the pool branch, even for a connection that carries pool data.
func TestNotifyPoolTaskAvailable_LegacyWakeupUnchanged(t *testing.T) {
	M.Reset()
	defer M.Reset()

	f := newPoolWakeupFixture(t,
		poolCapableIdentity("ws-1", "gpu", "runtime-1"),
		poolCapableIdentity("ws-1", "cpu", "runtime-2"),
	)

	f.hub.NotifyTaskAvailable("runtime-2", "task-legacy")

	payload := readPoolWakeup(t, f.conns[1])
	if payload.RuntimeID != "runtime-2" || payload.TaskID != "task-legacy" {
		t.Fatalf("payload = %+v, want runtime-2/task-legacy", payload)
	}
	if payload.Pool != "" {
		t.Fatalf("legacy wakeup must not carry a pool, got %q", payload.Pool)
	}
	if payload.WorkspaceID != "" {
		t.Fatalf("legacy wakeup must not carry a workspace, got %q", payload.WorkspaceID)
	}
	// The gpu-pool daemon is a different connection: not watching runtime-2.
	expectNoWakeup(t, f.conns[0])
}

// TestDeliverDaemonRuntime_PoolFrameRetargets pins the relay half: a pool frame
// replayed from the Redis relay is re-targeted by pool on the node holding the
// daemon socket, instead of being dropped for its empty runtime_id.
func TestDeliverDaemonRuntime_PoolFrameRetargets(t *testing.T) {
	M.Reset()
	defer M.Reset()

	f := newPoolWakeupFixture(t,
		poolCapableIdentity("ws-1", "gpu", "runtime-gpu-1"),
		poolCapableIdentity("ws-1", "cpu", "runtime-cpu-1"),
	)

	frame, err := poolTaskAvailableFrame("ws-1", "gpu", "task-relay")
	if err != nil {
		t.Fatalf("poolTaskAvailableFrame: %v", err)
	}
	f.hub.DeliverDaemonRuntime("gpu", frame, "event-pool-1")

	payload := readPoolWakeup(t, f.conns[0])
	if payload.Pool != "gpu" || payload.TaskID != "task-relay" {
		t.Fatalf("payload = %+v, want pool=gpu task=task-relay", payload)
	}
	expectNoWakeup(t, f.conns[1])
}

// TestRelayNotifierPublishesPoolTaskAvailable pins the notifier contract: the
// pool wakeup reaches the local hub AND the relay, keyed by pool so pool
// wakeups stay ordered relative to each other.
func TestRelayNotifierPublishesPoolTaskAvailable(t *testing.T) {
	M.Reset()
	defer M.Reset()

	hub := NewHub()
	gpuClient := attachDaemonPoolTestClient(hub, "ws-1", "gpu", protocol.DaemonCapabilityPoolSchedV1, "runtime-gpu-1")
	relay := &localFirstDaemonRelayPublisher{t: t, client: gpuClient}
	notifier := NewRelayNotifier(hub, relay)

	notifier.NotifyPoolTaskAvailable("ws-1", "gpu", "task-pool-1")

	if !relay.called {
		t.Fatal("expected relay publish to be invoked")
	}
	if relay.scopeType != "daemon_runtime" {
		t.Fatalf("relay scopeType = %q, want daemon_runtime", relay.scopeType)
	}
	if relay.scopeID != "gpu" {
		t.Fatalf("relay scopeID = %q, want pool shard key gpu", relay.scopeID)
	}
	var msg protocol.Message
	if err := json.Unmarshal(relay.frame, &msg); err != nil {
		t.Fatalf("unmarshal relay frame: %v", err)
	}
	var payload protocol.TaskAvailablePayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		t.Fatalf("unmarshal relay payload: %v", err)
	}
	if payload.Pool != "gpu" || payload.TaskID != "task-pool-1" || payload.WorkspaceID != "ws-1" {
		t.Fatalf("relay payload = %+v, want pool=gpu task=task-pool-1 ws=ws-1", payload)
	}
}

// attachDaemonPoolTestClient is the pool-aware twin of
// attachDaemonTestClient: it indexes a synthetic client by runtime, workspace,
// and pool so notifyPoolFrame can find it without a real socket.
func attachDaemonPoolTestClient(hub *Hub, workspaceID, pool, capabilities string, runtimeIDs ...string) *client {
	pools := make(map[string]string, len(runtimeIDs))
	for _, id := range runtimeIDs {
		pools[id] = pool
	}
	c := &client{
		send:     make(chan []byte, 2),
		runtimes: map[string]struct{}{},
		pools:    pools,
		identity: ClientIdentity{
			WorkspaceIDs: []string{workspaceID},
			RuntimeIDs:   runtimeIDs,
			RuntimePools: pools,
			Capabilities: capabilities,
		},
	}

	hub.mu.Lock()
	hub.clients[c] = true
	for _, id := range runtimeIDs {
		hub.byRuntime[id] = map[*client]bool{c: true}
	}
	hub.byWorkspace[workspaceID] = map[*client]bool{c: true}
	hub.byPool[pool] = map[*client]bool{c: true}
	hub.mu.Unlock()

	return c
}
