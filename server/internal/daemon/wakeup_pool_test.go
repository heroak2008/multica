package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// TestReadTaskWakeupMessagesAcceptsPoolFrame (W8) pins the daemon-side
// contract for pool-targeted wakeups: the frame carries pool/workspace_id and
// NO runtime_id, and the daemon must treat it exactly like the catch-all
// nudge it already receives on WS (re)connect — signal a wakeup with an empty
// runtime scope, which the batch poller turns into one claim across the whole
// runtime set. The daemon ignores the pool fields: the server-side claim path
// decides pool-vs-legacy, so the hint never needs to carry routing data the
// daemon would act on.
func TestReadTaskWakeupMessagesAcceptsPoolFrame(t *testing.T) {
	overrideTaskWakeupTimings(t, time.Second, 100*time.Millisecond, taskWakeupBackoffResetAfter)

	clientReceived := make(chan struct{})
	poolFrame := mustProtocolFrame(t, protocol.Message{
		Type: protocol.EventDaemonTaskAvailable,
		Payload: marshalRaw(protocol.TaskAvailablePayload{
			TaskID:      "task-pool-1",
			Pool:        "gpu",
			WorkspaceID: "ws-1",
			// RuntimeID deliberately empty: a pool task has no runtime binding.
		}),
	})

	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if !writeWSMessage(t, conn, websocket.TextMessage, poolFrame) {
			return
		}
		waitForClientWakeup(t, clientReceived)
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial(taskWakeupTestWSURL(srv.URL), nil)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}
	defer conn.Close()

	d := New(Config{}, slog.Default())
	taskWakeups := make(chan taskWakeup, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- d.readTaskWakeupMessages(conn, taskWakeups)
	}()

	select {
	case wakeup := <-taskWakeups:
		if wakeup.runtimeID != "" {
			t.Fatalf("pool wakeup must surface an empty runtime scope, got %q", wakeup.runtimeID)
		}
		close(clientReceived)
	case err := <-errCh:
		t.Fatalf("readTaskWakeupMessages returned before pool frame: %v", err)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pool wakeup")
	}
}
