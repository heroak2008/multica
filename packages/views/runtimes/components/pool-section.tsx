"use client";

import { useState } from "react";
import { CircleCheck, Loader2, Pencil, Plus, X } from "lucide-react";
import { toast } from "sonner";
import {
  DEFAULT_RUNTIME_POOL,
  RUNTIME_KIND_CLI,
  RUNTIME_KIND_REST_AGENT,
  RUNTIME_KIND_SERVER,
  runtimeActionEntries,
  runtimeBusinessLabelEntries,
  runtimeKindOrDefault,
  runtimeLabelEntries,
  runtimeOccupancy,
  runtimePoolOrDefault,
  runtimeToolEntries,
} from "@multica/core/runtimes";
import {
  useDrainRuntime,
  useUndrainRuntime,
  useUpdateRuntimeBusinessLabels,
} from "@multica/core/runtimes/mutations";
import type { AgentRuntime } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { useT } from "../../i18n";

// W9 pool card for the runtime detail page. The machine half (labels, tools,
// actions) is read-only scheduling metadata the daemon advertised (W2); W11
// adds the runtime-kind badge and the server-owned business attributes,
// which are the one editable layer in this card besides drain/undrain.
export function PoolSection({
  runtime,
  wsId,
  canEdit,
}: {
  runtime: AgentRuntime;
  wsId: string;
  /**
   * Owner-or-admin, mirroring the server's canEditRuntime gate. The UI hides
   * rather than disables: a member who cannot edit also cannot change the
   * drain state or the business attributes, and the hint tooltip explains
   * who can.
   */
  canEdit: boolean;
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
        <span className="flex min-w-0 items-center gap-2 text-caption font-semibold">
          {t(($) => $.detail.pool.title)}
          <RuntimeKindBadge runtime={runtime} />
        </span>
        {canEdit && (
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

        {/* W11 machine-attribute layer: daemon-advertised, read-only. */}
        <div>
          <div className="flex items-center gap-2 text-micro uppercase tracking-wide text-muted-foreground">
            {t(($) => $.detail.pool.machine_labels)}
            <Tooltip>
              <TooltipTrigger
                render={
                  <span className="shrink-0 rounded bg-muted px-1 text-micro font-medium normal-case tracking-normal text-muted-foreground">
                    {t(($) => $.detail.pool.machine_labels_readonly)}
                  </span>
                }
              />
              <TooltipContent>
                {t(($) => $.detail.pool.machine_labels_hint)}
              </TooltipContent>
            </Tooltip>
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

        <BusinessLabelsGroup runtime={runtime} wsId={wsId} canEdit={canEdit} />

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

// RuntimeKindBadge shows the execution-channel type (W11) next to the pool
// card title. The kind is a server-driven enum: the three known kinds get
// localized labels, and an unrecognized future kind renders verbatim through
// the default branch so a newer backend never breaks an older client.
function RuntimeKindBadge({ runtime }: { runtime: AgentRuntime }) {
  const { t } = useT("runtimes");
  const kind = runtimeKindOrDefault(runtime);
  let label: string;
  switch (kind) {
    case RUNTIME_KIND_CLI:
      label = t(($) => $.detail.pool.kind_cli);
      break;
    case RUNTIME_KIND_SERVER:
      label = t(($) => $.detail.pool.kind_server);
      break;
    case RUNTIME_KIND_REST_AGENT:
      label = t(($) => $.detail.pool.kind_rest_agent);
      break;
    default:
      label = kind;
  }
  return (
    <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-micro font-medium text-muted-foreground">
      {label}
    </span>
  );
}

// BusinessLabelsGroup is the W11 server-owned attribute layer: chips when
// set, an "add" entry when empty, and an inline key/value editor for the
// owner-or-admin. The save PATCHes the whole document — an empty map clears
// the layer server-side.
function BusinessLabelsGroup({
  runtime,
  wsId,
  canEdit,
}: {
  runtime: AgentRuntime;
  wsId: string;
  canEdit: boolean;
}) {
  const { t } = useT("runtimes");
  const updateBusinessLabels = useUpdateRuntimeBusinessLabels(wsId);
  const entries = runtimeBusinessLabelEntries(runtime);

  const [editing, setEditing] = useState(false);
  const [rows, setRows] = useState<Array<{ key: string; value: string }>>([]);

  const startEdit = () => {
    setRows(entries.map(([key, value]) => ({ key, value })));
    setEditing(true);
  };

  const save = () => {
    // Fully-empty scratch rows are dropped; the server trims keys/values and
    // rejects what remains invalid (empty key, over-long, null), so no
    // client-side validation duplicates those bounds here.
    const next: Record<string, string> = {};
    for (const row of rows) {
      const key = row.key.trim();
      const value = row.value.trim();
      if (key === "" && value === "") continue;
      // Later duplicates win, matching the server's trim-collision rule.
      next[key] = value;
    }
    updateBusinessLabels.mutate(
      { runtimeId: runtime.id, businessLabels: next },
      {
        onSuccess: () => {
          toast.success(t(($) => $.detail.pool.business_labels_toast_updated));
          setEditing(false);
        },
        onError: (error) =>
          toast.error(
            error instanceof Error && error.message
              ? error.message
              : t(($) => $.detail.pool.business_labels_toast_failed),
          ),
      },
    );
  };

  return (
    <div>
      <div className="flex items-center justify-between gap-2">
        <div className="text-micro uppercase tracking-wide text-muted-foreground">
          {t(($) => $.detail.pool.business_labels)}
        </div>
        {canEdit && !editing && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="h-6 px-1.5 text-micro"
            onClick={startEdit}
          >
            <Pencil aria-hidden="true" className="h-3 w-3" />
            {t(($) => $.detail.pool.edit_business_labels)}
          </Button>
        )}
      </div>

      {editing ? (
        <div className="mt-1.5 space-y-1.5">
          {rows.map((row, index) => (
            <div key={index} className="flex items-center gap-1.5">
              <Input
                value={row.key}
                placeholder={t(($) => $.detail.pool.business_label_key_placeholder)}
                className="h-7 min-w-0 flex-1 font-mono text-caption"
                onChange={(e) =>
                  setRows((prev) =>
                    prev.map((r, i) => (i === index ? { ...r, key: e.target.value } : r)),
                  )
                }
              />
              <Input
                value={row.value}
                placeholder={t(($) => $.detail.pool.business_label_value_placeholder)}
                className="h-7 min-w-0 flex-1 font-mono text-caption"
                onChange={(e) =>
                  setRows((prev) =>
                    prev.map((r, i) => (i === index ? { ...r, value: e.target.value } : r)),
                  )
                }
              />
              <Button
                type="button"
                size="icon"
                variant="ghost"
                className="h-7 w-7 shrink-0"
                aria-label={t(($) => $.detail.pool.remove_business_label_row)}
                onClick={() => setRows((prev) => prev.filter((_, i) => i !== index))}
              >
                <X aria-hidden="true" className="h-3.5 w-3.5" />
              </Button>
            </div>
          ))}
          <div className="flex items-center justify-between gap-2 pt-0.5">
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-6 px-1.5 text-micro"
              onClick={() => setRows((prev) => [...prev, { key: "", value: "" }])}
            >
              <Plus aria-hidden="true" className="h-3 w-3" />
              {t(($) => $.detail.pool.add_business_label_row)}
            </Button>
            <div className="flex items-center gap-1.5">
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-6 px-2 text-micro"
                disabled={updateBusinessLabels.isPending}
                onClick={() => setEditing(false)}
              >
                {t(($) => $.detail.pool.business_labels_cancel)}
              </Button>
              <Button
                type="button"
                size="sm"
                className="h-6 px-2 text-micro"
                disabled={updateBusinessLabels.isPending}
                onClick={save}
              >
                {updateBusinessLabels.isPending && (
                  <Loader2 aria-hidden="true" className="h-3 w-3 animate-spin" />
                )}
                {t(($) => $.detail.pool.business_labels_save)}
              </Button>
            </div>
          </div>
        </div>
      ) : entries.length === 0 ? (
        canEdit ? (
          <button
            type="button"
            className="mt-1 text-caption text-muted-foreground underline-offset-2 hover:underline"
            onClick={startEdit}
          >
            {t(($) => $.detail.pool.add_business_labels)}
          </button>
        ) : (
          <p className="mt-1 text-caption text-muted-foreground">
            {t(($) => $.detail.pool.no_business_labels)}
          </p>
        )
      ) : (
        <div className="mt-1 flex flex-wrap gap-1">
          {entries.map(([key, value]) => (
            <span
              key={key}
              className="rounded bg-info/10 px-1.5 py-0.5 font-mono text-micro text-info"
            >
              {key}={value}
            </span>
          ))}
        </div>
      )}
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
