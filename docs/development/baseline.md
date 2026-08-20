# P0 开发基线（Baseline）

> 生成时间：2026-08-18（UTC+8）｜执行人：Code Agent
> 对应设计文档：`docs/architecture/workbench-implementation-plan.md` §3
> 结论：**基线通过（Gate 放行）**。全部可执行项验证为绿；两项需真机/浏览器的
> 项目在本环境无法执行，已标注补跑方式。

## 1. 环境

| 组件 | 版本 | 说明 |
|---|---|---|
| OS | Ubuntu 26.04 LTS (amd64)，2 vCPU | 资源受限，见 §4 注意事项 |
| Go | 1.26.6（/opt/toolchains/go，aliyun 镜像安装） | 与 go.mod 一致；CI 为 1.26 latest patch |
| Node | 22.23.2（/opt/toolchains/node） | `.nvmrc`=22 |
| pnpm | 10.28.2（corepack） | 与 package.json `packageManager` 一致 |
| PostgreSQL | 18.4 + pgvector（apt 本地安装） | **与 CI 的 pgvector/pgvector:pg17 有版本差**，见 §5 风险 |
| Docker | 不可用 | `scripts/ensure-postgres.sh` 被手动步骤替代（见 §2.3） |

环境变量（所有命令前置）：

```bash
export PATH=/opt/toolchains/node/bin:/opt/toolchains/go/bin:$PATH
export GOPATH=/opt/toolchains/gopath GOPROXY=https://goproxy.cn,direct
export DATABASE_URL='postgres://multica:multica@localhost:5432/multica?sslmode=disable'
```

## 2. 基线项目与结果

### 2.1 本地构建 — ✅ PASS

```bash
make build
# 产出：server/bin/{server,multica,migrate}
```

### 2.2 Go 单元/集成测试 — ✅ PASS（需非 root 运行）

```bash
# 错误方式：以 root 直接跑会有 5 个用例失败（全是 root 环境伪失败，见 §4）
# 正确方式（本仓库实际约定）：
useradd -m builder && chmod 711 /root   # 让非 root 用户可进入工作区
su builder -c "cd server && IS_SANDBOX=1 DATABASE_URL=... \
  go test -race -count=1 ./internal/daemon/ ./internal/daemon/execenv/"
```

结果：

- 全量套件（`bash scripts/test-go.sh --race`）：53 个包 PASS；
  `internal/daemon`、`internal/daemon/execenv` 两包在 root 下失败（见 §4.1）。
- 上述两包以非 root + `IS_SANDBOX=1` 重跑：**PASS**（42.1s / 21.0s）。
- 结论：Go 测试基线绿。失败与代码无关，是 root 用户语义差异。

### 2.3 数据库迁移 — ✅ PASS

本环境无 docker，绕过 `scripts/ensure-postgres.sh` 的手动等效步骤：

```bash
apt-get install -y postgresql-18 postgresql-18-pgvector && service postgresql start
su postgres -c "psql -c \"CREATE USER multica WITH PASSWORD 'multica' SUPERUSER;\" \
  -c 'CREATE DATABASE multica OWNER multica;'"
su postgres -c "psql -d multica -c 'CREATE EXTENSION vector;' -c 'CREATE EXTENSION pg_trgm;'"
cp .env.example .env
cd server && go run ./cmd/migrate up        # 342 个迁移全部应用成功
```

回滚抽查（设计文档要求"抽 3 个近期迁移跑 down+up"；本仓库 `migrate down`
语义为**全量回滚**，故在 scratch 库 `multica_rbk` 上做了更强的全周期验证）：

```bash
# scratch 库：full up → full down → full up
# 结果：全部成功，rc=0（日志 /tmp/rollback-test.log）
```

迁移幂等性：对已应用库重复 `migrate up` 输出 `skip ... (already applied)`，无报错。

### 2.4 前端类型检查 — ✅ PASS

```bash
pnpm install   # 注意：Electron postinstall 需 ELECTRON_MIRROR，见 §4.2
pnpm typecheck # rc=0
```

### 2.5 前端单元测试（Vitest）— ✅ PASS

```bash
pnpm test
```

| 包 | 结果 |
|---|---|
| @multica/web | 28 files / 234 tests 全过 |
| @multica/desktop | 52 files / 499 tests 全过 |
| @multica/core | 128 files / 1457 tests 全过 |
| @multica/views | 363 files / 4283 tests：首轮 13 个超时失败（5s testTimeout，
2 vCPU 资源不足），单独以 `--testTimeout=30000` 重跑两文件 101 tests 全过 |

重跑命令：

```bash
cd packages/views && pnpm exec vitest run \
  issues/components/issue-detail.test.tsx modals/create-issue.test.tsx \
  --testTimeout=30000 --maxWorkers=2
```

### 2.6 Daemon 启动 — ⚠️ 未执行（需交互环境）

`make daemon` 依赖 CLI 已存储的 auth/session（`multica auth login` 交互流程）
与运行中的 server。本沙箱无浏览器/交互能力，未执行。
补跑方式：开发机上 `make dev` 后执行 `multica daemon start` / `multica daemon status`。

### 2.7 最小 Agent 执行回归 — ⚠️ 未执行（需真实 Agent 账号）

按 CLAUDE.md 测试规则，真实 agent 冒烟必须显式授权：

```bash
(cd server && MULTICA_RUN_REAL_AGENT_SMOKE=1 \
  go test -tags=agentintegration ./pkg/agent -run '<test-name>' -count=1 -v)
```

会消耗真实账号配额，未在本环境执行。端到端「创建 Issue→指派 agent→
观察 task:queued→dispatched→running→completed」需 2.6 完成后人工验证。

### 2.8 WebSocket 连通 / Playwright e2e — ⚠️ 未执行

`pnpm exec playwright test` 需要浏览器二进制（`playwright install`，
本环境未安装且 2 vCPU 不适合）。WS 连通已被 Go 测试中的 hub/handler
测试间接覆盖（`internal/realtime`、`internal/daemonws` 包均 PASS）。
开发机上通过 `make check`（含 e2e）补跑。

## 3. 基线结论

| 项目 | 状态 |
|---|---|
| 本地构建 | ✅ |
| Go 测试 | ✅（非 root + IS_SANDBOX=1） |
| 数据库迁移 up / 全量回滚 / 幂等 | ✅ |
| 前端 typecheck | ✅ |
| 前端 Vitest | ✅（资源不足引起的超时重跑后全绿） |
| Daemon 启动 | ⚠️ 需开发机补跑 |
| 最小 Agent 执行回归 | ⚠️ 需授权账号补跑 |
| WS 连通 / e2e | ⚠️ 需开发机 `make check` 补跑 |

**Gate 判定：放行进入 P1。** 三项 ⚠️ 均为环境限制而非代码问题，已在
设计文档 §13 验收记录中登记，需在首个开发机环境补齐。

## 4. 注意事项（后续执行任务必读）

### 4.1 root 用户导致的 Go 测试伪失败

以 root 运行 `go test` 时以下用例失败，**不要当作代码问题修**：

- `TestValidateLocalPath/rejects_a_symlink_pointing_at_the_user_home`
  （root 的 home `/root` 命中"受保护系统根"而非 home 检查分支）
- `TestRunTask_*`（3 个）（Claude Code 拒绝 root 下 bypassPermissions；
  容器内设 `IS_SANDBOX=1`）
- `TestMigrateHermesTaskMemoriesFailureKeepsSource`
  （测试靠 chmod 000 制造不可读文件，root 可读一切）

规避：非 root 用户 + `IS_SANDBOX=1` 运行。

### 4.2 Electron 下载

`pnpm install` 的 electron postinstall 从 GitHub Releases 下载 ~110MB，
网络受限环境必须：

```bash
export ELECTRON_MIRROR=https://npmmirror.com/mirrors/electron/
```

### 4.3 2 vCPU 资源约束

- 不要并行跑 Go race 测试与 `pnpm test`（vitest 大面积 5s 超时伪失败）。
- views 包大型 jsdom 测试文件（issue-detail、create-issue）在低核数机器上
  建议 `--testTimeout=30000`。

### 4.4 数据库

- 新迁移开发前确认编号：`ls server/migrations | grep -E '^3[4-9][0-9]_'`
  （当前最大 342，343 起可用）。
- `migrate down` 是全量回滚，无单步模式；回滚验证请在 scratch 库进行。
- 迁移 runner 无单迁移事务包装，DDL 必须幂等（`IF NOT EXISTS`）。

## 5. 风险登记

1. **PostgreSQL 18.4 vs CI pg17**：本基线在 pg18 上全绿，但 CI/生产目标是
   pg17；进入 P1 后首个迁移 PR 必须在 pg17（官方 compose）上复验。
2. **⚠️ 三项未执行**（daemon 启动、真实 agent 冒烟、e2e）需在开发机补齐，
   补齐前 P1 中涉及 daemon 行为变更的任务（W2/W8）应保持额外人工验证。
3. `pnpm-lock.yaml` 未变更；工具链安装在 /opt/toolchains，不污染仓库。
