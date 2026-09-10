"use client";

import {
  DEFAULT_RUNTIME_POOL,
  runtimePoolOrDefault,
} from "@multica/core/runtimes";
import type { AgentRuntime } from "@multica/core/types";
import { useT } from "../../i18n";

// Pool tag for a machine row or runtime row (W9). The default pool is the
// unmarked baseline — rendering a "default" chip on every row of an
// all-default workspace would be pure noise, so it stays hidden unless the
// caller explicitly asks for it (the pool-grouped detail readout does).
export function PoolBadge({
  pool,
  showDefault = false,
  className = "",
}: {
  pool: string | undefined;
  showDefault?: boolean;
  className?: string;
}) {
  const { t } = useT("runtimes");
  const normalized = runtimePoolOrDefault({ pool });
  if (normalized === DEFAULT_RUNTIME_POOL && !showDefault) return null;
  return (
    <span
      title={t(($) => $.list.pool_badge_aria, { pool: normalized })}
      className={`inline-flex shrink-0 items-center rounded bg-info/10 px-1 text-[10px] font-medium text-info ${className}`}
    >
      {normalized === DEFAULT_RUNTIME_POOL
        ? t(($) => $.detail.pool.default_name)
        : normalized}
    </span>
  );
}

// Convenience wrapper: badge a runtime row by its own pool.
export function RuntimePoolBadge({
  runtime,
  showDefault = false,
}: {
  runtime: AgentRuntime;
  showDefault?: boolean;
}) {
  return <PoolBadge pool={runtime.pool} showDefault={showDefault} />;
}
