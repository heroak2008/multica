"use client";

import { CircleCheck, Loader2 } from "lucide-react";
import { toast } from "sonner";
import {
  DEFAULT_RUNTIME_POOL,
  runtimeActionEntries,
  runtimeLabelEntries,
  runtimeOccupancy,
  runtimePoolOrDefault,
  runtimeToolEntries,
} from "@multica/core/runtimes";
import { useDrainRuntime, useUndrainRuntime } from "@multica/core/runtimes/mutations";
import type { AgentRuntime } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { useT } from "../../i18n";

// W9 pool card for the runtime detail page. Everything in here is read-only
// scheduling metadata the daemon advertised (W2) plus the occupancy the list
// read joined in (W3) — the only action is drain/undrain.
export function PoolSection({
  runtime,
  wsId,
  canDrain,
}: {
  runtime: AgentRuntime;
  wsId: string;
  /**
   * Owner-or-admin, mirroring the server's canEditRuntime gate. The UI hides
   * rather than disables: a member who cannot drain also cannot change it,
   * and the hint tooltip explains who can.
   */
  canDrain: boolean;
}) {
  const { t } = useT("runtimes");
  const drain = useDrainRuntime(wsId);
  const undrain = useUndrainRuntime(wsId);

  const pool = runtimePoolOrDefault(runtime);
  const labels = runtimeLabelEntries(runtime);
  const tools = runtimeToolEntries(runtime);
  const actions = runtimeActionEntries(runtime);
  const occupancy = runtimeOccupancy(runtime);
  const hasMax = typeof runtime.max_concurrency === "number" && runtime.max_concurrency > 0;

  const draining = runtime.status === "draining";
  const pending = drain.isPending || undrain.isPending;

  const runDrain = () => {
    drain.mutate(runtime.id, {
      onError: (error) =>
        toast.error(
          error instanceof Error && error.message
            ? error.message
            : t(($) => $.detail.pool.drain_toast_failed),
        ),
    });
  };

  const runUndrain = () => {
    undrain.mutate(runtime.id, {
      onError: (error) =>
        toast.error(
          error instanceof Error && error.message
            ? error.message
            : t(($) => $.detail.pool.undrain_toast_failed),
        ),
    });
  };

  return (
    <div className="rounded-lg border">
      <div className="flex items-center justify-between gap-2 border-b px-4 py-2.5">
        <span className="text-caption font-semibold">
          {t(($) => $.detail.pool.title)}
        </span>
        {canDrain && (
          <DrainButton
            draining={draining}
            pending={pending}
            onDrain={runDrain}
            onUndrain={runUndrain}
          />
        )}
      </div>
      <div className="space-y-4 p-4">
        <div>
          <div className="text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.name)}
          </div>
          <div className="mt-1 flex min-w-0 items-center gap-2">
            <span className="truncate font-mono text-body">{pool}</span>
            {pool === DEFAULT_RUNTIME_POOL && (
              <span className="shrink-0 rounded bg-info/10 px-1 text-micro font-medium text-info">
                {t(($) => $.detail.pool.default_name)}
              </span>
            )}
          </div>
        </div>

        <div>
          <div className="text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.concurrency)}
          </div>
          <div className="mt-1 text-body tabular-nums">
            {occupancy.known && hasMax
              ? t(($) => $.detail.pool.concurrency_value, {
                  current: occupancy.current,
                  max: runtime.max_concurrency,
                })
              : occupancy.known
                ? t(($) => $.detail.pool.concurrency_max_unknown, {
                    current: occupancy.current,
                  })
                : t(($) => $.detail.pool.concurrency_unknown)}
          </div>
        </div>

        <div>
          <div className="text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.labels)}
          </div>
          {labels.length === 0 ? (
            <p className="mt-1 text-caption text-muted-foreground">
              {t(($) => $.detail.pool.no_labels)}
            </p>
          ) : (
            <dl className="mt-1 flex flex-col gap-1">
              {labels.map(([key, value]) => (
                <div key={key} className="flex min-w-0 items-baseline gap-2">
                  <dt className="shrink-0 font-mono text-caption text-muted-foreground">
                    {key}
                  </dt>
                  <dd className="min-w-0 truncate font-mono text-caption">{value}</dd>
                </div>
              ))}
            </dl>
          )}
        </div>

        <div>
          <div className="text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.tools)}
          </div>
          {tools.length === 0 ? (
            <p className="mt-1 text-caption text-muted-foreground">
              {t(($) => $.detail.pool.no_tools)}
            </p>
          ) : (
            <ul className="mt-1 flex flex-col gap-1">
              {tools.map((tool) => (
                <li key={tool.name} className="flex min-w-0 items-baseline gap-2">
                  <span className="min-w-0 truncate font-mono text-caption">
                    {tool.name}
                  </span>
                  {tool.version ? (
                    <span className="shrink-0 font-mono text-caption text-muted-foreground">
                      {tool.version}
                    </span>
                  ) : (
                    <Tooltip>
                      <TooltipTrigger
                        render={
                          <span className="inline-flex shrink-0 items-center gap-1 text-caption text-muted-foreground">
                            <CircleCheck
                              aria-hidden="true"
                              className="h-3 w-3 text-success"
                            />
                            {t(($) => $.detail.pool.tool_version_unknown)}
                          </span>
                        }
                      />
                      <TooltipContent>
                        {t(($) => $.detail.pool.tool_version_unknown)}
                      </TooltipContent>
                    </Tooltip>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>

        <div>
          <div className="text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.actions)}
          </div>
          {actions.length === 0 ? (
            <p className="mt-1 text-caption text-muted-foreground">
              {t(($) => $.detail.pool.no_actions)}
            </p>
          ) : (
            <div className="mt-1 flex flex-wrap gap-1">
              {actions.map((action) => (
                <span
                  key={action}
                  className="rounded bg-muted px-1.5 py-0.5 font-mono text-micro text-muted-foreground"
                >
                  {action}
                </span>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

// The drain affordance. Draining is low-risk and reversible (undrain is one
// click, the runtime keeps finishing in-flight work), so the repo's pattern
// for non-destructive toggles applies: act immediately, no confirm dialog.
// The destructive Delete keeps its own dialog one card below.
function DrainButton({
  draining,
  pending,
  onDrain,
  onUndrain,
}: {
  draining: boolean;
  pending: boolean;
  onDrain: () => void;
  onUndrain: () => void;
}) {
  const { t } = useT("runtimes");
  const label = draining
    ? t(($) => $.detail.pool.undrain_button)
    : t(($) => $.detail.pool.drain_button);
  const pendingLabel = draining
    ? t(($) => $.detail.pool.undrain_pending)
    : t(($) => $.detail.pool.drain_pending);

  const button = (
    <Button
      type="button"
      size="sm"
      variant="outline"
      disabled={pending}
      onClick={draining ? onUndrain : onDrain}
    >
      {pending && <Loader2 aria-hidden="true" className="h-3.5 w-3.5 animate-spin" />}
      {pending ? pendingLabel : label}
    </Button>
  );

  // The tooltip doubles as the permission explainer for members who cannot
  // see the button at all — but they never hover it, so it only documents
  // what the action does for the people who can.
  return (
    <Tooltip>
      <TooltipTrigger render={button} />
      <TooltipContent>{t(($) => $.detail.pool.drain_permission_hint)}</TooltipContent>
    </Tooltip>
  );
}
