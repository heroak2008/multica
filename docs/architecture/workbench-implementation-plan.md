# Multica → AI 研发作业桌面：实施设计文档

> 版本：v1.2｜状态：已通过 Code Agent 验收（验收记录见 §13）
> 本文是 Code Agent 的唯一施工依据。所有引用均指向仓库当前真实代码（已于 2026-08-18 逐一核对，
> 40/40 通过）；如后续发生漂移，以代码为准并回写本文。

## 0. 背景与决策摘要

Multica 现状（已核查）：

- 执行单元是 `agent_task_queue` 表（无独立 task 表），领取用
  `FOR UPDATE SKIP LOCKED`（`server/pkg/db/queries/agent.sql:655-693`）；
- Agent 与 Runtime 静态 1:1 绑定：`agent.runtime_id NOT NULL`
  （`server/migrations/004_agent_runtime_loop.up.sql:17-73`），
  领取限定 runtime（`server/internal/service/task.go:3037`）；
- Daemon 已是主动拉取模式：`runBatchPoller`（`server/internal/daemon/daemon.go:4698`）
  → `ClaimTasksWSFirst`（`server/internal/daemon/wsrpc.go:315`），
  WS RPC 优先、HTTP `POST /api/daemon/tasks/claim` 回退；
- 心跳 15s（WS `daemon:heartbeat` 或 HTTP），sweeper 负责离线标记/GC
  （`server/cmd/server/runtime_sweeper.go:134`）；
- 租约仅有 prepare 阶段：`prepare_lease_expires_at`（迁移 124）+
  `ReclaimStaleDispatchedTaskForRuntime`（`agent.sql:738`）；
- Provider 抽象 `agent.Backend`（`server/pkg/agent/agent.go:18`），
  统一入口 `agent.ResolveBackend`（`server/pkg/agent/builtin_runtimes.go:154`），22 个协议族；
- Worktree 隔离已实现：`server/internal/daemon/repocache/cache.go`（分支
  `agent/{name}/{short-task-id}`，:833）与 `execenv/local_worktree.go`；
- Issue 无 kind；自定义状态已映射 7 个 canonical category
  （`server/internal/issuestatus/issuestatus.go`）；
- GitHub/VCS/Slack/Lark 等集成为点实现，无统一 Connector 抽象；
  webhook 有 durable 队列 `webhook_delivery`（带租约与重放）；
- 前端无 desk 概念；视图过滤体系成熟
  （`packages/core/issues/stores/view-store.ts:172`）；
  实时转录控制台已存在（`packages/views/common/task-transcript/agent-transcript-dialog.tsx`）；
- Redis 仅用于 WS fanout/限流/缓存，不是任务队列；任务队列就是 Postgres。

关键设计决策（不可推翻，除非有书面理由）：

| # | 决策 | 理由 |
|---|---|---|
| D1 | 不新建 work_item 表，Issue 加 `kind` 升格为 Work Item | 避免双写一致性；满足"旧 Issue 可继续执行" |
| D2 | Runtime Pool = 解绑 + selector 覆盖层，旧静态绑定保留 | 向后兼容；领取协议原子性已验证，不重写 |
| D3 | 调度能力放 `agent_runtime.capabilities JSONB`，与协议 capability（`pkg/protocol/messages.go:5-28`）严格隔离 | 现有常量是协议特性协商，语义不同 |
| D4 | 队列仍为 Postgres，不引入 Kafka/Redis 队列 | 现状 SKIP LOCKED 已正确；MVP 不需要外部 broker |
| D5 | Server Agent 只选一种 provider 闭环（建议 codex app-server 传输） | 需求 §12.4：不要先支持所有 Agent |
| D6 | Connector v1 进程外部署，通过 webhook+REST 交互 | 需求 §18 第一步；隔离风险 |
| D7 | Delivery 状态轨由单一推进器写入，禁止各 handler 散落写 | 状态一致性 |
| D8 | 新表一律无 FK/无 CASCADE，索引一律 CONCURRENTLY 且单文件 | AGENTS.md 硬规则；先例 `agent_invocation_target`（`pkg/db/generated/models.go:64`） |

## 1. 项目级铁律（写入 AGENTS.md 增补段）

```markdown
# Workbench Extension Rules (non-negotiable)

1. 不重写 Issue/Agent/agent_task_queue/Daemon 核心；优先加列、加表、加接口实现。
2. DB 变更走 server/migrations/NNN_name.{up,down}.sql；版本 key 是完整文件名
   （internal/migrations/migrations.go:95）。新文件前缀 ≥343，开工前执行
   `ls server/migrations | grep '^NNN_'` 确认未占用。
3. 新表禁止 FOREIGN KEY / ON DELETE CASCADE；一致性在 service 层用事务维护。
   新索引一律 CREATE [UNIQUE] INDEX CONCURRENTLY，每个并发索引单独一个迁移文件。
4. 迁移 runner 无单迁移事务包装（cmd/migrate/main.go:530 裸 Exec）：
   DDL 必须幂等（IF NOT EXISTS）或可安全重入；down 迁移必须真实可执行。
5. 任务领取必须复用 FOR UPDATE SKIP LOCKED 模式；禁止第二条并发领取路径。
6. 有 runtime_selector 的任务走 pool 匹配；无 selector 维持 agent.runtime_id
   静态绑定旧语义（service/task.go:3037）。
7. 调度 capability 与协议 capability 隔离（D3）。
8. 新 Server↔Daemon 控制消息走现有 WS RPC envelope
   （handler/daemon_rpc.go:45 注册新 method），配 capability 双侧协商 + HTTP 回退；
   不新造协议。
9. 高风险动作（L3/L4）必须过 Policy 检查点；长期密钥禁止入日志/Prompt/DB 明文/Git。
10. 每任务交付含：迁移、测试、验收命令、回滚说明；旧路径回归必须通过
    （make test / pnpm typecheck / pnpm test）。
11. 前端边界：Zustand stores 只进 packages/core/；packages/views 禁止 next/*；
    路由走 NavigationAdapter。
12. 测试不得解析或执行用户机器上的真实 agent CLI：一律传测试创建的
    fake/missing 可执行路径；真实 agent 冒烟测试必须挂 `agentintegration`
    build tag 且检查 `MULTICA_RUN_REAL_AGENT_SMOKE=1`（CLAUDE.md Testing 规则）。
13. 新增/变更的 API 端点：前端解析必须走 `parseWithFallback` + zod schema
    （packages/core/api/schema.ts），并附 malformed-response 测试
    （CLAUDE.md API Compatibility 规则）。
14. W4/W6/S6 中的 feature flag 与双路径是需求文档明确要求的向后兼容措施
    （需求 §13 规则 9），属于 CLAUDE.md "no compat shims unless explicitly
    requested" 的显式例外；稳定后必须按仓库惯例删除旧路径，不得长期并存。
```

## 2. 阶段总览与依赖

```text
P0 基线确认（Gate）
P1 Runtime Pool       W1→W10   串行；W4/W6 各独立 PR
P2 Server CodeAgent   S1→S9    依赖 W1 迁移落定；可与 P3 并行
P3 Work Item 统一     I1→I8    依赖 W1（避免迁移编号冲突）
P4 连接器             C1→C5    依赖 I2/I4/I5
P5 Role Desks         D1→D4    依赖 P3；D2 可提前到 I1 后启动
P6 Policy/Evidence    G1→G5    G1 在 S3 后接入；G3 依赖 I4
```

## 3. P0 基线（Gate）

**P0-1 建立基线**

- 命令：`make dev`（或分步构建）、`make test`、`pnpm typecheck`、`pnpm test`、
  `make check`；迁移抽查：`server/cmd/migrate` up 后抽 3 个近期迁移跑 down+up；
  daemon 启动：`server/cmd/multica/cmd_daemon.go`（start/status）；
  最小 agent 执行回归：创建 Issue→指派 agent→观察 `task:queued→dispatched→running→completed` WS 事件序列。
- 产出：`docs/development/baseline.md`（每条命令、结果、失败项、环境版本）。
- 验收：全部通过；任何失败先修基线，禁止进入 P1。

## 4. P1 Runtime Pool（W1–W10）

### W1 Runtime/Task 调度字段

- **迁移**（4 个文件，编号 ≥343 顺推）：
  - `343_runtime_pool_columns.up.sql`：
    ```sql
    ALTER TABLE agent_runtime
      ADD COLUMN IF NOT EXISTS pool TEXT NOT NULL DEFAULT 'default',
      ADD COLUMN IF NOT EXISTS labels JSONB NOT NULL DEFAULT '{}',
      ADD COLUMN IF NOT EXISTS capabilities JSONB NOT NULL DEFAULT '{}',
      ADD COLUMN IF NOT EXISTS max_concurrency INT NOT NULL DEFAULT 2;
    ALTER TABLE agent_task_queue
      ADD COLUMN IF NOT EXISTS runtime_selector JSONB,
      ADD COLUMN IF NOT EXISTS pool TEXT;
    ```
  - `344_runtime_pool_lookup_index.up.sql`：
    `CREATE INDEX CONCURRENTLY IF NOT EXISTS ... ON agent_runtime(workspace_id, pool, status);`
  - `345_task_pool_queue_index.up.sql`：部分索引
    `ON agent_task_queue(pool, status, priority DESC, created_at) WHERE status='queued' AND runtime_id IS NULL;`
  - down 文件逐条 DROP。
- **sqlc**：`server/sqlc.yaml` 无变更；生成代码随查询任务（W6）一起更新。
- **验收**：up/down 各执行两次无报错；`make test` 通过；
  旧任务（selector NULL）领取行为逐字节不变（对 `ClaimAgentTask` 加回归测试）。
- **回滚**：down 迁移；新列均有默认值，旧二进制无感知。

### W2 Daemon 上报 pool/labels/capabilities

- **改动点**：
  - `server/internal/daemon/config.go`：新增 `Pool string`、`Labels map[string]string`、
    `Capabilities ToolsCap` 配置项（env/flag 双通道，风格跟随现有配置）；
  - 注册/心跳 payload 扩展：`server/internal/handler/daemon.go:1038`（HTTP heartbeat）、
    `:1161`（WS heartbeat）、register 路径；落库到 W1 新列；
  - 协议能力常量新增 `DaemonCapabilityPoolSchedV1 = "pool-sched-v1"`
    （`server/pkg/protocol/messages.go` 常量区追加，不改现有值）；
  - tools 探测复用 `multica daemon probe-runtimes`（`cmd_daemon.go`）的探测逻辑，
    抽取为 `internal/daemon` 内可复用函数。
- **兼容**：无 `pool-sched-v1` 的 daemon → 服务端忽略新字段；旧 daemon 连新服务端不报错。
- **验收**：handler 单测（含缺字段/旧字段混合）；心跳频率不变（15s）；
  双端能力矩阵测试（新/旧 daemon × 新/旧 server）。

### W3 Runtime 健康状态扩展

- **改动**：`agent_runtime.status` CHECK 扩展为
  `('online','busy','draining','offline')`（迁移：drop+recreate CHECK，沿用
  `337_issue_status_open_check.up.sql` 的改 CHECK 先例风格）；
  `busy` 由服务端派生（当前占用 ≥ max_concurrency），daemon 不上报；
  `draining` 由管理 API `POST /api/runtimes/{id}/drain|undrain` 设置
  （挂在 `router.go:1845` runtimes 路由组）；
  sweeper（`runtime_sweeper.go:134`）行为不变，仅识别新状态。
- **验收**：draining runtime 不被 `ClaimPoolTask` 选中但存量任务跑完；
  前端 `packages/core/runtimes/derive-health.ts:15` 扩展映射。

### W4 Task Lease 正式化（高风险，独立 PR）

- **Context**：现状只有 prepare 租约（迁移 124）；dispatched→running 之后无租约。
- **迁移**：`agent_task_queue` 加
  `lease_expires_at TIMESTAMPTZ`、`lease_owner_runtime_id UUID`（无 FK）。
- **服务端**：
  - claim 时写 lease（默认 120s）；
  - 新 endpoint `POST /api/daemon/tasks/{taskId}/lease/extend`
    （daemon 路由组 `router.go:1196-1241` 内，复用 daemon-token 中间件）；
  - sweeper 新增分支：租约过期且非终态 → 重排队（attempt+1，走
    `MaybeRetryFailedTask` 的 max_attempts 上限，`service/task.go:4411`），
    重排队时清空 runtime_id/lease；
  - 全部用 feature flag `MULTICA_LEASE_V2` 包裹。
- **Daemon**：执行循环中每 30s 续约（跟随 `StartTask` 后的既有上报循环，
  `internal/daemon/client.go` 加 `ExtendLease`，对齐 `ExtendTaskPrepareLease` 模式）。
- **验收**（逐条对应需求 §14）：
  1. 双 runtime 并发 claim 同一任务：恰一个成功（`SKIP LOCKED` 集成测试）；
  2. 租约过期 → 任务回队列且可被另一 runtime 领走；
  3. 续约刷新 `lease_expires_at`；
  4. completed/failed/cancelled 任务不可被 claim（终态守卫）；
  5. flag 关闭时旧路径回归；
  6. claim/续约/过期的竞态测试（t.Parallel + 真实 DB）。
- **回滚**：关 flag；列保留无害。

### W5 Runtime 匹配器（纯函数包）

- **新包** `server/internal/scheduler/`：
  ```go
  type RuntimeSelector struct {
      Pool     string            `json:"pool"`
      Requires SelectorRequire   `json:"requires"`
      Prefers  []string          `json:"prefers"`
  }
  type SelectorRequire struct {
      Labels   map[string]string `json:"labels"`
      Tools    map[string]string `json:"tools"`   // 版本约束 ">=21"
      Actions  []string          `json:"actions"` // code-edit/test/pr-create
  }
  func Match(sel RuntimeSelector, cands []RuntimeCandidate) []ScoredCandidate
  ```
- 硬约束：pool 相等、labels 子集、tools 版本满足（semver 简化比较）、
  actions 全覆盖、`status ∈ {online,busy}`（排除 draining/offline）、
  `current < max_concurrency`；
- 软评分 v1：`+ 空闲度(1-占用比)`、`+ workdir 亲和`（历史 task.work_dir 同 repo 命中，
  数据来自 `agent_task_queue.work_dir`）、`- 已排队数`；权重常量置顶可配。
- **验收**：表驱动单测覆盖每条硬约束边界 + 评分稳定性（同分按 created_at 兜底，确定性）。

### W6 Pool Claim 查询（高风险，独立 PR）

- **前置迁移（施工中发现）**：现有 CHECK `agent_task_queue_active_requires_runtime`
  （迁移 251，`(runtime_id IS NOT NULL) OR (completed_at IS NOT NULL)` NOT VALID）
  禁止 queued 任务 runtime_id 为空，与 pool 任务"领取前无 runtime"冲突。
  必须新增迁移放宽为 `... OR (pool IS NOT NULL)`（drop+recreate，沿用 341 的
  NOT VALID 先例风格），并配 fails-closed down（存在 pool 任务时拒绝回滚）。
- **sqlc**：`server/pkg/db/queries/agent.sql` 追加 `ClaimPoolTask`：
  `WHERE pool=$1 AND runtime_id IS NULL AND status='queued'` +
  selector 硬约束（labels 子集用 `agent_runtime.labels @> $2::jsonb` 预过滤，
  精细约束在 W5 内存匹配）+
  `ORDER BY priority DESC, created_at ASC LIMIT 1 FOR UPDATE SKIP LOCKED`，
  领取同事务写 `runtime_id`、lease 字段、`status='dispatched'`。
- **Service**：`TaskService.ClaimTaskForRuntime`（`task.go:3037`）内分流：
  daemon 声明 `pool-sched-v1` → 先 `ClaimPoolTask`（遍历 W5 排序结果），
  无命中回退旧 `ClaimAgentTask`（:2927），保证绑定 agent 的任务不饿死。
- **验收**：selector 不满足必不领；双 daemon 并发安全；旧绑定任务仍只能被
  原 runtime 领走；`idx_one_pending_task_per_issue_agent`（迁移 037）去重语义不受影响。
- **回滚**：daemon 配置关 pool claim 即回旧路径。

### W7 调度器接口收敛

```go
// server/internal/scheduler/scheduler.go
type TaskScheduler interface {
    Enqueue(ctx context.Context, t EnqueueRequest) error
    Claim(ctx context.Context, r ClaimRequest) (ClaimResult, error)
    Release(ctx context.Context, leaseID string) error
}
```
默认实现包装现有 TaskService 方法；`TaskService` 对外入口改走接口。
Non-goal：不引入外部队列；不做公平调度。

### W8 Daemon 拉取扩展 + 定向唤醒

- `runBatchPoller`（`daemon.go:4698`）增加 pool claim 分支（WS RPC `tasks.claim`
  复用同一 method，请求体加 pool 字段；无 `pool-sched-v1` 不加字段）；
- `Hub.NotifyTaskAvailable`（`internal/daemonws/hub.go:315`）payload 加 pool，
  仅唤醒该 pool 的 daemon 连接。
- **验收**：enqueue→claim 延迟不劣于现状（基准对比记录进 PR 描述）；
  跨 pool 不误唤醒（hub 单测）。

### W9 Runtime Pool UI

- **Views**：`packages/views/runtimes/components/`：列表按 pool 分组；
  详情页展示 labels/capabilities/并发占用/当前租约任务/drain 按钮。
- **Core**：`packages/core/runtimes/queries.ts` 扩展；
  新 WS 事件 `runtime:updated`（`pkg/protocol/events.go` 注册 →
  `packages/core/realtime/use-realtime-sync.ts` 订阅 → invalidate runtime keys）。
- **路由**：复用 `runtimes/page.tsx`、`runtimes/[id]/page.tsx`，无新顶层路由。
- **验收**：`pnpm typecheck`；drain 操作端到端可见；无 `next/*` 入 views。

### W10 故障恢复演练

- 场景（全部自动化或半自动脚本化，入 `server/internal/daemon/` 测试或 e2e 目录）：
  1. 执行中 kill daemon → sweeper offline → 租约过期 → 重排队 →
     另一 runtime 领走并以 `PriorSessionID` 恢复（`internal/daemon/types.go:100`）；
  2. daemon 假死（停心跳不停进程）→ 恢复后不重复执行（幂等 complete）；
  3. `waiting_local_directory`（迁移 109）任务不受 pool 调度影响；
  4. 重试耗尽 `max_attempts` 后定格 failed，不无限循环。

## 5. P2 Server CodeAgent（S1–S9）

### S1 会话化接口

`server/pkg/agent/` 新增（不改 `Backend.Execute` 签名）：

```go
type SessionExecutor interface {
    Backend
    Send(ctx context.Context, sessionID string, input Input) error
    Stop(ctx context.Context, sessionID string) error
    Status(ctx context.Context, sessionID string) (SessionStatus, error)
}
```

验收：`go build ./...`、`go vet ./...` 通过；22 个现有适配器零改动。

### S2 契约测试安全网

为 `claude.go`、`codex.go` 各写表驱动契约测试
（启动→stream Message→terminal Result，含 `Result.ResumeRejected`，
`pkg/agent/agent.go:202-231`），用 mock 进程/fixture，不起真实 CLI
（遵守铁律 12：传测试创建的 fake/missing 可执行路径）。

### S3 ServerAgentExecutor

- 新文件 `server/pkg/agent/serveragent.go`：管理常驻 agent 进程
  （stdio/socket 传输参考 `codex.go` app-server 模式）；
- `ResolveBackend`（`builtin_runtimes.go:154`）按 `runtime_profile.protocol_family`
  新增值路由；`SupportedTypes`（`agent.go:296-319`）同步加白名单；
- 生命周期：register→heartbeat→claim session→isolated workspace→execute→
  stream→complete→cleanup→wait。
- Non-goal：第二 provider；自动伸缩。

### S4 execution_session 表

```sql
CREATE TABLE IF NOT EXISTS execution_session (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    task_id UUID NOT NULL,
    runtime_id UUID,
    agent_id UUID,
    status TEXT NOT NULL DEFAULT 'starting'
      CHECK (status IN ('starting','running','waiting_human','succeeded','failed','cancelled')),
    workspace_path TEXT NOT NULL DEFAULT '',
    provider_session_id TEXT,
    lease_id UUID,
    started_at TIMESTAMPTZ,
    last_heartbeat_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 索引（各自单文件，CONCURRENTLY）：(task_id)、(runtime_id,status)、(workspace_id,status)
```

无 FK；与 `agent_task_queue.session_id`（provider session 字符串列，现状）的映射：
execution_session.task_id 唯一（应用层保证 + 唯一索引）。

### S5 日志/事件流复用

Server Agent 转录走既有 `POST /api/daemon/tasks/{id}/messages` → `task_message`
→ WS `task:message` → 前端 `["task-messages", taskId]` cache。仅给
`task_message` 加 `session_id UUID` 可空列。不新造流通道。

### S6 即时取消/暂停

- 现状取消靠 daemon 5s 轮询（`daemon.go:570`）。新增 WS RPC method
  `tasks.cancel`（`server/internal/handler/daemon_rpc.go:45` 注册）：
  用户取消（`router.go:1894`）时若目标 daemon 在线 → 即时 RPC 推送；
  离线 → 维持轮询兜底。capability `instant-cancel-v1` 双侧协商。
- 验收：在线取消延迟 <1s（测试断言）；离线回退正确；
  `AckTaskCancelled`（`client.go:388`）流程不变。

### S7 Session 级隔离

并发 session 各自独立：workdir（复用 worktree 体系，`repocache/cache.go:1360`）、
env（`internal/daemon/execenv/` 按 session 构造，禁止写共享文件）、
provider session 上下文互不复用（除非显式 resume）。
验收：同 runtime 双 session 并行，env/workdir 交叉污染测试。

### S8 超时与重连

复用现有 watchdog（`executeAndDrain`，`daemon.go:7573+`）与 sweeper 超时
（dispatched>300s / running>9000s，`runtime_sweeper.go:53-82`）；
Server Agent 进程崩溃 → daemon 检测 → `FailTask`（新 failure_reason
`server_agent_crash`，需加入 `retryableReasons`，`task.go:4275-4282`）→
自动重试。测试：断进程/断网/重连三场景。

### S9 端到端验收

链路：Issue 指派 agent（带 runtime_selector）→ pool claim → Server Agent 执行 →
转录实时可见 → complete/cancel/timeout 三态 → `make check` 通过。
产出：`docs/development/server-agent-e2e.md` 记录手工验收步骤与截图/日志。

## 6. P3 Work Item 统一（I1–I8）

### I1 Issue.kind + 类型注册表

- `issue` 加 `kind TEXT NOT NULL DEFAULT 'issue'`；
- 新表 `work_item_kind(workspace_id, key, label, icon, default_status_category, position, created_at)`
  （无 FK；seed：issue/bug/requirement/user_story/tech_debt/incident/code_governance）；
- API：`GET/POST /api/workspaces/{id}/work-item-kinds`；
  `packages/core/types/issue.ts:56` 加 `kind`。
- 兼容：旧行 kind='issue'，行为不变；前端未知 kind 降级按 'issue' 渲染。

### I2 external_reference 表

```sql
CREATE TABLE IF NOT EXISTS external_reference (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    issue_id UUID NOT NULL,
    system TEXT NOT NULL,
    object_type TEXT NOT NULL,
    external_id TEXT NOT NULL,
    external_url TEXT,
    field_ownership JSONB NOT NULL DEFAULT '{}',
    source_version TEXT,
    sync_direction TEXT NOT NULL DEFAULT 'pull',
    last_synced_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 单文件迁移：CREATE UNIQUE INDEX CONCURRENTLY ... (system, object_type, external_id);
-- 单文件迁移：CREATE INDEX CONCURRENTLY ... (issue_id);
-- 单文件迁移：CREATE INDEX CONCURRENTLY ... (workspace_id, system);
```

删除 issue 时 service 层同事务删引用（对齐"应用层清理"铁律）。
验收：重复同步 upsert 不产生重复行；删除级联有测试。

### I3 issue_relation 表

`(id, workspace_id, source_issue_id, relation_type, target_type, target_id, metadata JSONB, created_at, created_by)`；
relation_type 应用层枚举校验：`blocks|blocked_by|relates_to|derived_from|implements|fixed_by|verified_by|caused_by|deployed_as|reviewed_by`；
target_type ∈ `issue|external|pull_request|deployment`。
REST：`GET/POST/DELETE /api/issues/{id}/relations`。
Non-goal：仅 blocks 做简单环检测（DFS，深度限 32）；不做传递闭包查询。

### I4 Delivery 状态轨

- `issue` 加 `delivery_status TEXT NOT NULL DEFAULT 'no_change'`，
  枚举：`no_change|branch_created|changes_ready|commit_created|pr_opened|ci_running|ci_passed|review_required|merged|deployed|validated`；
- 新包 `server/internal/delivery/`：单一推进器
  `Advance(ctx, issueID, event DeliveryEvent)`，状态机表驱动（当前状态→允许事件→下一状态）；
- 事件源接线：task complete 回传 `branch_name` → branch_created；
  `pull_request:linked/updated`（`events.go:159-163`）→ pr_opened/merged；
  ghsnapshot CI 状态 → ci_running/ci_passed。
- 铁律：任何 handler 不得直接 UPDATE delivery_status，必须走推进器。

### I5 UpsertFromExternal（映射与幂等）

`server/internal/workitems/`：
`UpsertFromExternal(ctx, CanonicalItem) (Issue, ExternalRef, error)`：
按 `(system, object_type, external_id)` 查 I2 表 → 命中按 field_ownership
白名单更新字段；未命中创建 issue + reference。单事务；可重入；
`origin_type/origin_id`（现有列）填充为 system/external_id 便于旧查询。

### I6 外部状态映射

外部状态→本地 `issue_status` 的映射表放 connector 配置（YAML），不进 DB；
经 `issuestatus.Resolve()`（`issuestatus.go:206`）落到 canonical category。
未知状态 → 记录并落 backlog category，不报错。

### I7 查询 API 扩展

`GET /api/issues` 加 `kind`、`external_system`、`delivery_status` 过滤；
响应带 `external_references` 摘要数组与 `delivery_status`。
验收：EXPLAIN 命中索引；不传新参数时响应结构向后兼容（旧前端不炸）。

### I8 迁移与回滚演练

重复执行迁移幂等；造 1000 条旧 issue 验证默认值回填；
回滚（down）后旧功能全绿。

## 7. P4 连接器（C1–C5）

### C1 Connector 接口 + 进程外形态

```go
// server/internal/connectors/connector.go（接口定义，供进程内适配器与进程外 shim 共用）
type Connector interface {
    Pull(ctx context.Context, cursor Cursor) ([]ExternalItem, error)
    Get(ctx context.Context, id string) (ExternalItem, error)
    Create(ctx context.Context, item CanonicalWorkItem) (ExternalRef, error)
    Update(ctx context.Context, ref ExternalRef, patch Patch) error
    HandleWebhook(ctx context.Context, ev WebhookEvent) error
}
```

v1 部署：独立 binary（`server/cmd/connector-*`），经 webhook 入、REST 出与
Multica 交互；写入统一走 I5。

### C2 Git Connector（复用优先）

复用 GitHub App webhook（`router.go:1163`）与 VCS webhook（:1173）：
PR/Issue 事件 → I5 upsert；PR/CI 事件 → I4 推进器。
field_ownership 默认：`title/description=source`，`execution_status=multica`，
`commit/ci_status=git/ci`，`approval=multica`。

### C3 需求源 Connector（Jira 或 Linear，择一）

镜像模式：周期 Pull（cursor 存 connector 自有表）+ webhook 实时；
需求 → `kind=requirement|user_story` issue；验收标准写 `acceptance_criteria`。
Non-goal：双向同步 v1 只做状态回写（本地 done → 外部 resolved），其余只读。

### C4 字段权威与防循环

更新回写前查 field_ownership；外部回写引发的本地更新打 `origin=sync`
标记（写 `issue.metadata`），I5 检测该标记抑制二次回写；webhook 重放
靠 `webhook_delivery` 去重（现状能力）+ external_reference 唯一索引兜底。

### C5 同步可观测

同步成功率/失败率/延迟指标入 activity + dashboard 模块
（`packages/views/dashboard` 扩展卡片）；失败可重放（复用 webhook_delivery replay）。

## 8. P5 Role Desks（D1–D4）

### D1 Desk 框架

- `packages/views/desks/` 新建：`DeskDefinition = { role, defaultFilters, panels[], actions[] }`；
- 路由：`apps/web/app/[workspaceSlug]/(dashboard)/desks/[role]/page.tsx`；
- 导航：`packages/views/layout/app-sidebar.tsx` workspaceNav 加 "Desks"；
- store（如需）进 `packages/core/desks/`；路由一律 NavigationAdapter。

### D2 Developer Desk

默认过滤 `kind ∈ {requirement,user_story,bug,tech_debt}`；复用
`issue-surface.tsx`（board/list/table 视图全继承）+ `execution-log-section.tsx`；
操作面板：拆解子 issue、指派 agent、**选择 pool/selector 表单**（对接 W6，
字段 `pool` + labels chips + actions 多选，写入 `runtime_selector`）。

### D3 Committer Desk

过滤 `delivery_status ∈ {pr_opened, ci_running, ci_passed, review_required}` +
`kind=code_governance`；面板：PR/CI 快照（ghsnapshot 数据）、变更文件数、
关联 issue relation 图（I3）；操作 v1：受保护评论（要求补测试）、
delivery_status 手动标记 review_required/validated（走 I4 推进器，
写 activity 审计）。正式审批按钮等 P6.G2。

### D4 Agent Operations Desk

数据：runtime 利用率/队列长（P1）、成功率/平均耗时/费用（`task_usage` +
hourly rollup 现状）、失败原因分布（`failure_reason`）、待人工决策
（`waiting_human` 任务，P6 后有数据）。复用 dashboard 卡片体系。

## 9. P6 Policy / Evidence / 审计（G1–G5）

### G1 风险分级与检查点

`server/internal/policy/`：`Classify(action Action) RiskLevel`（表驱动）：
L0 读、L1 改代码/本地测试、L2 建分支/提交/建 PR、L3 测试环境部署、
L4 生产/回滚/DB/基础设施。检查点插入位置：task 动作边界
（PR 创建、部署类命令识别）与 Server Agent 工具调用层；
L3+ → task 置 `waiting_human`（新增状态值，沿用迁移加 CHECK 值的方式）
+ 生成 approval 记录。

### G2 审批

新表 `approval(id, workspace_id, subject_type, subject_id, risk_level, status, required_approvals INT, approvals JSONB, decided_by, decided_at, created_at)`（无 FK）；
L4 需 required_approvals=2（应用层计数）；API：
`POST /api/approvals/{id}/approve|reject`（RequireWorkspaceRole 守卫参考
`middleware/workspace.go:167`）；批准 → task 从 waiting_human 恢复 queued。

### G3 Evidence

新表 `evidence(id, workspace_id, issue_id, task_id, type, ref JSONB, created_at)`；
type ∈ `branch|commit|pull_request|test_report|deployment|approval|validation`；
写入点收敛为 `internal/evidence.Record(...)`，接线：task complete
（branch/commit）、PR 事件、CI 快照、G2 审批决定。
大产物只存 URL（PostgreSQL 只存元数据/索引——需求 §16）。

### G4 凭证边界 v1

`SessionCredentials` 接口契约 + 实现：task 开始从 agent env
（加密存储，`handler/agent.go` 现有体系）按 scope 注入 session env，
结束即弃；每次注入写审计行（沿用 agent env 审计模式：注释见
`handler/agent.go:1346`，实际写入在 `handler/agent_env.go:163/:250`）。
STS/短期签发为后续里程碑，不在本期。

### G5 审计聚合

P1–P6 所有新动作补 activity 写入；`GET /api/issues/{id}/timeline`
合并 activity + evidence + delivery 状态变迁（只读 API，UI 后置）。

## 10. 测试体系

| 层级 | 内容 | 落点 |
|---|---|---|
| 单元 | W5 匹配器、I4 状态机、G1 分级、I5 字段权威、C4 防循环 | 各包表驱动测试 |
| 集成 | Issue→selector→pool claim→执行→branch→PR→delivery；webhook→connector→issue→desk 数据 | server 集成测试基建（真实测试 DB） |
| 并发 | 双 runtime 抢单、租约过期、重复 webhook、重复 complete、Server Agent 重连、同 repo 多 worktree、in_place 串行 | W4/W6/W10/S9 内 |
| 安全 | 越权 workspace、伪造 capability、L4 绕过审批、webhook 重放、租约伪造、secret 不入日志 | G 阶段 + middleware 测试 |
| 回归 | Issue 创建/指派/CLI 执行/Worktree/in_review/日志/重试超时 | 每次 `make test` + `pnpm test` + `make check` |

## 11. 每任务交付模板（Code Agent 必填）

```markdown
## 变更摘要
## 变更文件清单（路径 + 一句话说明）
## 数据库迁移（文件名、up/down、幂等性说明）
## API 变化（请求/响应/错误码/权限）
## 状态机变化（涉及枚举与转换）
## 权限影响
## 测试结果（命令 + 输出摘要）
## 风险与未决项
## 回滚方法（具体命令/flag）
## 后续建议
```

## 12. 设计文档验收清单（Code Agent 对本文档执行）

验收结果（2026-08-18，Code Agent 执行）：

- [x] 逐条核对 §0 引用的文件路径与符号在当前代码中存在且行号偏差 <50 行；
      **40/40 通过**（0 漂移、0 缺失）；2 处精确性修正已回写本文：
      daemon 路由组实际范围 `router.go:1196-1241`（原写 -1243）；
      agent env 审计实际写入点为 `handler/agent_env.go:163/:250`（原只写 handler/agent.go:1346 注释）
- [x] 迁移编号：343–399 全部无占用（`ls server/migrations | grep -E '^3[4-9][0-9]_'` 仅见 340/341/342），
      W1 起按 343 顺推编号可用
- [x] 铁律与 AGENTS.md/CLAUDE.md 核对：无硬冲突；3 处张力已按"仓库规则为准"转化为
      新增铁律 12/13/14（真实 CLI 测试禁令、parseWithFallback 契约、compat shim 例外条款）
- [x] D1–D8 决策均有代码证据（见 §0 引用核对结果与决策表）
- [x] P0 基线已实际执行，结果见 `docs/development/baseline.md`
- [x] 各任务卡"验收"条款均可由具体命令/测试验证（已逐卡复查）
- [x] W4（`MULTICA_LEASE_V2` flag）、W6（daemon 配置关闭 pool claim 回退）、
      S6（capability 协商 + 轮询兜底）均有独立 PR 计划与回退路径
- [x] 前端任务不违反包边界（core 无 react-dom/localStorage/process.env、views 无 next/*；
      W9/D1–D4 已按此约束编写）

## 13. 验收记录

- **验收时间**：2026-08-18（UTC+8）
- **验收人**：Code Agent
- **引用核对**：§0 及全文 40 处 file:line 引用逐一验证，40 OK / 0 DRIFTED / 0 MISSING；
  2 处精确性修正已回写（见 §12 第一条）。
- **规则核对**：CLAUDE.md 的迁移硬规则（无 FK/CASCADE、CONCURRENTLY 单文件）与本文
  铁律 2–4 完全一致；包边界规则与铁律 11 一致；识别出 3 处需显式声明的张力
  （compat 双路径、测试禁真实 CLI、API schema 契约），已固化为铁律 12–14。
- **迁移编号**：343 起可用（当前最大 342）。
- **基线**：见 `docs/development/baseline.md`；本验收环境无 docker，PostgreSQL 以
  本地 apt 安装（18.4 + pgvector）替代官方 compose（pg17），差异已记录在 baseline。
- **遗留风险**：① PostgreSQL 18 vs CI pg17 的版本差；② Electron postinstall 依赖
  外网下载，离线环境需配 npmmirror 镜像；③ e2e（Playwright）与 daemon 真机联动
  未在本环境执行，需在有浏览器的开发机补跑。
