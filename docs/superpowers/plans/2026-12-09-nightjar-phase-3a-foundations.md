# Nightjar phase 3a (agent foundations) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the Go agent's foundations — config, Postgres + migrations, Valkey state (conversation
memory, thread lock, in-flight/resume), MCP clients and the cluster router — each a TS-faithful port
with its tests, so sub-plans 3b–3f build on tested ground.

**Architecture:** Shared infrastructure goes in `pkg/` (`db`, `cache`, `mcpclient`); agent-only state
and routing go in `internal/agent/…` at the spec's layout. Nothing here is wired into a binary yet;
`cmd/agent` arrives in 3f.

**Tech Stack:** Go 1.27, `jackc/pgx/v5`, `valkey-io/valkey-go` (or `go-redis` if valkey-go lacks a
needed command — say why), `modelcontextprotocol/go-sdk` (client), aws-sdk-go-v2 SQS;
tests: `alicebob/miniredis/v2` for Valkey, a Postgres service container in CI for the DB.

**Spec:** `nightjar/docs/2026-12-05-go-rewrite-design.md`; roadmap
`nightjar/docs/superpowers/plans/2026-12-09-nightjar-phase-3-roadmap.md`. Behaviour source:
`devops-ai-agent/src` at cb8ec30.

## Global Constraints

- Phase 0–2 constraints hold: module `github.com/nvlannasik/nightjar`; `cmd/*` → `internal/*` → `pkg/*`
  and `internal/contracts`; `internal/agent` never imports `internal/mcpserver`/`internal/worker`
  (add depguard rule `agent-isolated` in Task 1); `pkg/` never imports `internal/`; files target ≤ 300,
  fail > 400; funlen 60/40; gocognit ≤ 20; slog JSON.
- **Env vars keep their names, defaults and meanings** — the full list is in
  `devops-ai-agent/src/config/index.ts` (Task 1 ports all of it; `LLM_BACKEND_N_*` waits for 3b).
- **Postgres schema is shared with the TS agent:** `migrations/001…027` copied byte for byte; the
  runner uses the same `schema_migrations(version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ)` table,
  the same advisory lock key `4927312`, lexical order, file name as `version`. No new migration.
- **Valkey key names stay** (`conv:`, `rca:`, `skills:`, `cluster:`, `vm:`, `threadlock:`,
  `inflight:`, `resume:`) with the TS TTLs (conversation 86400 s, in-flight 900 s, resume 1800 s,
  thread lease 60 s renewed every 20 s).
- No Valkey or no Postgres configured = the TS fallbacks (memory in-process, single-pod behaviour),
  never a crash.
- Expected values come from the TS code run on the same fixtures (scratch generator, never committed).

## Review Focus

1. **A migration that runs twice or out of order** when two agent pods start together. The advisory
   lock serialises them; a Go pod must see the TS pod's applied rows and apply nothing. Pinned in
   Task 2 (`TestTwoRunnersApplyOnce`, `TestRecognisesTSAppliedRows`).
2. **A thread lease released by the wrong pod** (compare-then-delete) or never renewed during a
   long turn. Pinned in Task 4 (`TestReleaseOnlyOwnToken`, `TestRenewKeepsLeaseAlive`).
3. **History trimmed through a tool_use/tool_result pair** (an Anthropic 400). Pinned in Task 3
   (`TestTrimKeepsPairs`, port of the pairing-aware `trimToWindow`).
4. **An SQS MCP call retried** — a write tool would run twice. The bridge client never retries and
   drops late replies. Pinned in Task 6 (`TestBridgeClientNeverRetries`, `TestLateReplyDropped`).
5. **A PromQL/LogQL query for a bound cluster without `cluster="<name>"`** (every metric read for
   that cluster turns empty) or a selector that already names `cluster` rewritten. Pinned in Task 7
   (all `scope.test.ts` cases + the 408-query corpus if present in the TS repo).

---

## Tasks

### Task 1: Agent config

**Files:** Create `internal/agent/config/{config,load}.go` + tests; modify `.golangci.yml` (depguard
`agent-isolated`).

**Interfaces:**
- Produces: `type Config struct{…}` grouped as the TS `config` object (slack, db, redis, mcp, sqs,
  dashboard, digest, …); `Load() (Config, error)` — env only, TS defaults, the same validation errors;
  `(Config) Strict() bool` (any of `MCP_LOCAL_CLUSTER`/`MCP_HTTP_CLUSTERS`/`MCP_SQS_CLUSTERS` set).

- [ ] **Step 1:** Port `src/config/index.ts` defaults and validation as table tests
  (`TestDefaultsLikeTS` — every variable unset → the TS value; `TestValidationLikeTS`); expected
  values from running the TS config module with a clean env and with each override.
- [ ] **Step 2–4: RED → implement → GREEN**, `golangci-lint run ./...` clean; probe the new depguard
  rule with a temp file (rejected), then delete it.
- [ ] **Step 5: Commit** `feat(agent): config with the TS env names and defaults`.

### Task 2: Postgres and migrations

**Files:** Create `pkg/db/{pool,migrate}.go` + tests; `migrations/` (copy of
`devops-ai-agent/migrations/*.sql`, byte-identical); modify `.github/workflows/ci.yml` (Postgres 16
service for the test job, `NIGHTJAR_TEST_DATABASE_URL`).

**Interfaces:**
- Produces: `db.NewPool(ctx, cfg db.Config) (*pgxpool.Pool, error)` (max 5 conns, the TS
  connection/statement timeouts and `DB_SSL_MODE` meaning); `db.Migrate(ctx, pool, dir fs.FS) error`;
  `db.Pending(files []string, applied map[string]bool) []string`.

- [ ] **Step 1: Tests** — port `migrate.test.ts`; plus, against the CI Postgres (skipped locally when
  the URL is unset): `TestMigrateFromEmpty` (all 27 applied, schema equals a TS-migrated dump of
  `\d` for every table), `TestRecognisesTSAppliedRows`, `TestTwoRunnersApplyOnce` (two goroutines,
  each file applied once), `TestMigrationsAreByteIdentical` (sha256 of each file vs the TS repo's).
- [ ] **Step 2–4: RED → implement (embed `migrations/` with `//go:embed`) → GREEN** in CI.
- [ ] **Step 5: Commit** `feat(pkg): postgres pool and the shared migrations`.

### Task 3: Valkey and conversation memory

**Files:** Create `pkg/cache/cache.go` + test; `internal/agent/investigation/memory/{memory,trim}.go` + tests.

**Interfaces:**
- Produces: `cache.New(ctx, cfg cache.Config) (Client, error)` returning nil when `REDIS_HOST` is
  unset (TS `initRedis`); a small `Client` interface (Get/Set with TTL/KeepTTL, SetNX PX, Del, TTL,
  Eval) the other packages depend on; `memory.New(c cache.Client) *Conversation` with the methods of
  TS `ConversationMemory` (history get/append/clear, rca flag, skills, cluster and vm bindings,
  thread summaries for the dashboard); `memory.TrimToWindow(msgs []llm.Message, max int) []llm.Message`.

- [ ] **Step 1:** Port `memory/index.test.ts` and the `trimToWindow` tests (`context/` in TS) with
  miniredis; add `TestTrimKeepsPairs`, `TestNoCacheFallsBackInProcess`, and a key/TTL test that the
  stored keys and TTLs equal the TS ones.
- [ ] **Step 2–4: RED → implement → GREEN.**
- [ ] **Step 5: Commit** `feat(agent): valkey client and conversation memory`.

### Task 4: Thread lock, in-flight registry, resume queue

**Files:** Create `internal/agent/slack/threadlock.go`, `internal/agent/alerts/{inflight,resume}.go` + tests.

**Interfaces:**
- Produces: `threadlock.New(c cache.Client, o Options) *Lock` + `Run(ctx, threadTs string, fn func(context.Context) error) error`
  (SET NX PX 60 s, renew every 20 s with the TS Lua, release by compare-then-delete, 15-min wait cap,
  no Valkey/error → run anyway); `alerts.InFlight` (register/correlate/hand-off resolve, KEEPTTL);
  `alerts.ResumeQueue` (put/claim by DEL, 30 min).

- [ ] **Step 1:** Port `threadlock/index.test.ts`, `inflight/index.test.ts` (incl. its fake-redis
  cases) with miniredis; add `TestReleaseOnlyOwnToken`, `TestRenewKeepsLeaseAlive` (fake clock),
  `TestWaitCapRunsAnyway`.
- [ ] **Step 2–4: RED → implement → GREEN** (`-race` in CI).
- [ ] **Step 5: Commit** `feat(agent): thread lock, in-flight registry and resume queue`.

### Task 5: MCP HTTP client

**Files:** Create `pkg/mcpclient/{types,http}.go` + tests.

**Interfaces:**
- Produces: `type Tools interface { ListTools(ctx) ([]llm.ToolDefinition, error); CallTool(ctx, name string, args map[string]any) (string, error); Ping(ctx) error }`
  (TS `McpTools`); `NewHTTP(url, token string, o HTTPOptions) *HTTPClient` — streamable HTTP via the
  go-sdk client with the bearer token, `MCP_TOOL_TIMEOUT_SECONDS`, retry ONCE after a reconnect (TS
  `MCPClient`), a remote cluster that is down at boot retried every 5 min without blocking.

- [ ] **Step 1:** Port `client-remote.test.ts` and `types.test.ts`; test against an in-process Go MCP
  server built from `internal/mcpserver/transport` with fake tools (`TestCallToolTextAndError` — an
  `isError` result comes back as the `Error: …` text the TS client returned).
- [ ] **Step 2–4: RED → implement → GREEN.**
- [ ] **Step 5: Commit** `feat(pkg): MCP HTTP client`.

### Task 6: MCP SQS bridge client

**Files:** Create `pkg/mcpclient/{sqs,dispatcher}.go` + tests.

**Interfaces:**
- Consumes: `internal/contracts/sqsmcp`, `pkg/aws`, `pkg/telemetry.InjectSQS`.
- Produces: `NewSQSDispatcher(sqs aws.SQSAPI, responseQueue string, o …) *Dispatcher` (one per
  process, shared `devops-mcp-response.fifo`, routes by requestId); `NewSQSClient(d *Dispatcher, requestQueue string, deadline time.Duration) *SQSClient`
  implementing `Tools` (keeps the last tool list when `list_tools` fails; never retries; a reply after
  the deadline is dropped and logged).

- [ ] **Step 1:** Port `sqs-client.test.ts` with a fake `SQSAPI`; add `TestBridgeClientNeverRetries`,
  `TestLateReplyDropped`, `TestRequestBodyEqualsTS` (golden from the TS client for list_tools and
  call_tool, incl. `deadline` and `traceId`).
- [ ] **Step 2–4: RED → implement → GREEN** (`-race` in CI).
- [ ] **Step 5: Commit** `feat(pkg): MCP SQS bridge client`.

### Task 7: Cluster registry, binding, router and query scoping

**Files:** Create `internal/agent/cluster/{registry,binding,router,scope}.go` + tests.

**Interfaces:**
- Consumes: Tasks 1, 5, 6.
- Produces: `cluster.NewRegistry(cfg config.MCP) Registry` (names, local, HTTP and SQS bridges);
  `WithCluster(ctx, name *string) context.Context` / `Current(ctx) (name string, bound bool, set bool)`
  (TS AsyncLocalStorage → context); `ParseMention`, `AlertCluster`, `Note`, `VMNote`, replies (texts
  verbatim); `cluster.Router` implementing `mcpclient.Tools` — `k8s_*`/`flux_*` to the current
  cluster, everything else to the central server, no current cluster = no Kubernetes tools, every
  PromQL/LogQL argument rewritten by `ScopeQuery(query, cluster, lang)`.

- [ ] **Step 1:** Port `binding.test.ts`, `index.test.ts`, `router.test.ts`, `scope.test.ts`,
  `wiring.test.ts` case for case; if the TS repo holds the 408-query validation corpus, run all of it
  through `ScopeQuery` against the TS output.
- [ ] **Step 2–4: RED → implement → GREEN.**
- [ ] **Step 5: Commit** `feat(agent): cluster registry, router and query scoping`.
