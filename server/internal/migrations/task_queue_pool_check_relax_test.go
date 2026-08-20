package migrations

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestTaskQueuePoolCheckRelax pins migration 349's contract on a shadow copy
// of agent_task_queue: the relaxed CHECK admits a queued pool task (the row
// shape W6's ClaimPoolTask exists to dispatch — runtime_id NULL until a
// runtime claims it), keeps rejecting the legacy shape migration 251 was
// written for (no runtime, no pool, not terminal), and the down direction
// fails closed while an unclaimed pool task still exists.
func TestTaskQueuePoolCheckRelax(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to Postgres: %v", err)
	}
	defer pool.Close()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire Postgres connection: %v", err)
	}
	defer conn.Release()

	// Shadow tables with the exact shapes the migration targets, so the 349
	// files run unmodified against a disposable copy. Only the columns the
	// CHECK, the guard, and the manifest trigger's column read are needed.
	if _, err := conn.Exec(ctx, `
		CREATE TEMP TABLE agent_task_queue (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			agent_id UUID NOT NULL,
			issue_id UUID,
			runtime_id UUID,
			pool TEXT,
			status TEXT NOT NULL DEFAULT 'queued',
			completed_at TIMESTAMPTZ
		)
	`); err != nil {
		t.Fatalf("create temporary agent_task_queue: %v", err)
	}
	// plugin_execution_manifest is shadowed too: the down guard counts NULL
	// runtime_id rows in it, and the real table is shared with the rest of
	// the suite (parallel packages leave rows behind), so reading it here
	// would make this test order-dependent.
	if _, err := conn.Exec(ctx, `
		CREATE TEMP TABLE plugin_execution_manifest (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			runtime_id UUID NOT NULL
		)
	`); err != nil {
		t.Fatalf("create temporary plugin_execution_manifest: %v", err)
	}
	// Pre-349 state: the strict CHECK, NOT VALID as 251 created it.
	if _, err := conn.Exec(ctx, `
		ALTER TABLE agent_task_queue
		ADD CONSTRAINT agent_task_queue_active_requires_runtime
		CHECK (runtime_id IS NOT NULL OR completed_at IS NOT NULL)
		NOT VALID
	`); err != nil {
		t.Fatalf("seed pre-349 constraint: %v", err)
	}

	// Before the relaxation, a queued pool task cannot even be inserted —
	// this is the blocker W6 exists to remove.
	if _, err := conn.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, pool, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'default', 'queued')
	`); !isCheckViolation(err) {
		t.Fatalf("pre-349 insert of pool task: got %v, want check violation", err)
	}

	applyMigrationFile(t, ctx, conn.Conn(), "349_task_queue_pool_check_relax.up.sql")

	// A queued pool task with no runtime is now insertable — exactly the row
	// ClaimPoolTask dispatches from.
	if _, err := conn.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, pool, status)
		VALUES ('00000000-0000-0000-0000-000000000001', 'default', 'queued')
	`); err != nil {
		t.Fatalf("post-349 insert of pool task: %v", err)
	}

	// The legacy shape is still rejected: pool IS NULL must not become a
	// liveness basis, or 251's invariant (a non-terminal row never silently
	// loses its runtime) would stop holding for every pre-pool path.
	if _, err := conn.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, status)
		VALUES ('00000000-0000-0000-0000-000000000002', 'queued')
	`); !isCheckViolation(err) {
		t.Fatalf("post-349 insert of legacy-shaped row: got %v, want check violation", err)
	}

	// The manifest's runtime_id became nullable — a queued pool task pins its
	// manifest before any runtime exists, so the recorded runtime is honestly
	// NULL until claim. The lookup pins the temp table's pg_class oid because
	// information_schema.columns returns a row per same-named table (the real
	// plugin_execution_manifest is still visible in the same session).
	var manifestNullableBefore bool
	if err := conn.QueryRow(ctx, `
		SELECT NOT a.attnotnull
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relname = 'plugin_execution_manifest'
		  AND c.relkind = 'r'
		  AND a.attname = 'runtime_id'
		  AND pg_table_is_visible(c.oid)
		  AND c.oid = 'plugin_execution_manifest'::regclass
	`).Scan(&manifestNullableBefore); err != nil {
		t.Fatalf("load manifest runtime_id nullability: %v", err)
	}
	if !manifestNullableBefore {
		t.Fatal("plugin_execution_manifest.runtime_id stayed NOT NULL after the up migration")
	}

	// Down fails closed while an unclaimed pool task exists: rewriting it
	// (dropping pool, or faking a runtime) would discard scheduling intent or
	// fake a binding the scheduler never made. The whole file must abort as
	// one unit, exactly as the runner's single Exec applies it.
	downSQL := readMigrationFile(t, "349_task_queue_pool_check_relax.down.sql")
	if _, err := conn.Exec(ctx, downSQL); err == nil {
		t.Fatal("down migration succeeded with an unclaimed pool task present; it must fail closed")
	} else if !strings.Contains(err.Error(), "cannot roll back 349") {
		t.Fatalf("down migration failed for the wrong reason: %v", err)
	}
	var constraintStillRelaxed string
	if err := conn.QueryRow(ctx, `
		SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid = 'agent_task_queue'::regclass
		  AND conname = 'agent_task_queue_active_requires_runtime'
	`).Scan(&constraintStillRelaxed); err != nil {
		t.Fatalf("load constraint after refused rollback: %v", err)
	}
	if !strings.Contains(constraintStillRelaxed, "pool IS NOT NULL") {
		t.Fatalf("refused rollback left the constraint rolled back: %s", constraintStillRelaxed)
	}

	// Once the operator settles the pool task (here: it got claimed, so the
	// row carries the runtime), the rollback goes through and the strict
	// CHECK is back in force.
	if _, err := conn.Exec(ctx, `
		UPDATE agent_task_queue
		SET runtime_id = '00000000-0000-0000-0000-0000000000aa', status = 'dispatched'
		WHERE pool IS NOT NULL AND runtime_id IS NULL
	`); err != nil {
		t.Fatalf("settle pool task: %v", err)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "349_task_queue_pool_check_relax.down.sql")
	if _, err := conn.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, pool, status)
		VALUES ('00000000-0000-0000-0000-000000000003', 'default', 'queued')
	`); !isCheckViolation(err) {
		t.Fatalf("insert pool task after rollback: got %v, want check violation", err)
	}

	// The manifest's NOT NULL is restored with the same rollback, provided no
	// manifest row kept a NULL runtime (the second guard clause above).
	var manifestNotNullRestored bool
	if err := conn.QueryRow(ctx, `
		SELECT a.attnotnull
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relname = 'plugin_execution_manifest'
		  AND c.relkind = 'r'
		  AND a.attname = 'runtime_id'
		  AND pg_table_is_visible(c.oid)
		  AND c.oid = 'plugin_execution_manifest'::regclass
	`).Scan(&manifestNotNullRestored); err != nil {
		t.Fatalf("load manifest runtime_id nullability after rollback: %v", err)
	}
	if !manifestNotNullRestored {
		t.Fatal("plugin_execution_manifest.runtime_id was not restored to NOT NULL by the down migration")
	}
}
