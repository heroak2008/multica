package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func leaseExtenderTestDaemon(serverURL string) *Daemon {
	return &Daemon{
		client: NewClient(serverURL),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// shrinkTaskLeaseRefresh lowers the renewal cadence for the duration of a
// test. The refresh/timeout pair are vars (like the prepare-lease pair) for
// exactly this purpose.
func shrinkTaskLeaseRefresh(t *testing.T, d time.Duration) {
	t.Helper()
	prev := taskLeaseRefresh
	taskLeaseRefresh = d
	t.Cleanup(func() { taskLeaseRefresh = prev })
}

func waitForCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d lease extension calls, got %d", want, calls.Load())
}

// TestStartTaskLeaseExtenderRenewsImmediately: the first renewal fires before
// the first tick, so a lease that lapsed during a long pre-run wait is revived
// before the sweeper can reap the task. The request carries the owning
// runtime id the server checks against lease_owner_runtime_id.
func TestStartTaskLeaseExtenderRenewsImmediately(t *testing.T) {
	var calls atomic.Int32
	var gotPath, gotRuntime atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotPath.Store(r.URL.Path)
		var body struct {
			RuntimeID string `json:"runtime_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotRuntime.Store(body.RuntimeID)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_id":"task-1","lease_expires_at":"2126-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	// Push the periodic tick far out: this test isolates the immediate
	// renewal from the cadence.
	shrinkTaskLeaseRefresh(t, time.Hour)

	d := leaseExtenderTestDaemon(srv.URL)
	stop := d.startTaskLeaseExtender(context.Background(),
		Task{ID: "task-1", RuntimeID: "rt-1", LeaseExpiresAt: "2126-01-01T00:00:00Z"}, d.logger)
	waitForCalls(t, &calls, 1)
	stop()

	if p, _ := gotPath.Load().(string); p != "/api/daemon/tasks/task-1/lease/extend" {
		t.Fatalf("renewal path = %q, want /api/daemon/tasks/task-1/lease/extend", p)
	}
	if rt, _ := gotRuntime.Load().(string); rt != "rt-1" {
		t.Fatalf("renewal runtime_id = %q, want rt-1", rt)
	}
}

// TestStartTaskLeaseExtenderStopsOnRejection: 404 (flag off / task gone) and
// 409 (not the owner / task terminal) are permanent for this claim generation
// — the loop stops instead of renewing a lost task forever, and nothing
// panics.
func TestStartTaskLeaseExtenderStopsOnRejection(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusConflict} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
			}))
			defer srv.Close()

			shrinkTaskLeaseRefresh(t, 2*time.Millisecond)

			d := leaseExtenderTestDaemon(srv.URL)
			stop := d.startTaskLeaseExtender(context.Background(),
				Task{ID: "task-1", RuntimeID: "rt-1", LeaseExpiresAt: "2126-01-01T00:00:00Z"}, d.logger)
			waitForCalls(t, &calls, 1)
			// Give the loop several would-be ticks to prove it exited after
			// the rejection instead of hammering the server.
			time.Sleep(50 * time.Millisecond)
			if got := calls.Load(); got != 1 {
				t.Fatalf("renewal loop made %d calls after %d rejection, want exactly 1", got, code)
			}
			stop()
		})
	}
}

// TestStartTaskLeaseExtenderRetriesTransient: a 5xx is not a verdict — the
// loop keeps renewing at the next tick; the lease TTL absorbs the loss.
func TestStartTaskLeaseExtenderRetriesTransient(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_id":"task-1","lease_expires_at":"2126-01-01T00:00:00Z"}`))
	}))
	defer srv.Close()

	shrinkTaskLeaseRefresh(t, 2*time.Millisecond)

	d := leaseExtenderTestDaemon(srv.URL)
	stop := d.startTaskLeaseExtender(context.Background(),
		Task{ID: "task-1", RuntimeID: "rt-1", LeaseExpiresAt: "2126-01-01T00:00:00Z"}, d.logger)
	defer stop()
	waitForCalls(t, &calls, 3)
}

// TestTaskLeaseRenewalArmedNegotiation pins the daemon side of the claim
// negotiation: a claim response WITHOUT lease_expires_at (flag-off or legacy
// server) must not arm the renewal loop; one with the field must. Decoding
// goes through the real wire shape so a renamed JSON key would fail here.
func TestTaskLeaseRenewalArmedNegotiation(t *testing.T) {
	var legacyTask Task
	if err := json.Unmarshal([]byte(`{"id":"t1","runtime_id":"r1","status":"dispatched"}`), &legacyTask); err != nil {
		t.Fatalf("decode legacy claim task: %v", err)
	}
	if taskLeaseRenewalArmed(legacyTask) {
		t.Fatal("renewal armed for a claim response without lease_expires_at")
	}

	var leasedTask Task
	if err := json.Unmarshal([]byte(`{"id":"t1","runtime_id":"r1","lease_expires_at":"2126-01-01T00:00:00Z"}`), &leasedTask); err != nil {
		t.Fatalf("decode leased claim task: %v", err)
	}
	if !taskLeaseRenewalArmed(leasedTask) {
		t.Fatal("renewal not armed despite lease_expires_at in claim response")
	}
	if leasedTask.LeaseExpiresAt != "2126-01-01T00:00:00Z" {
		t.Fatalf("lease_expires_at decoded as %q", leasedTask.LeaseExpiresAt)
	}
}
