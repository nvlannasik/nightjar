# Nightjar phase 2 (llm-worker in Go, plus phase-1 follow-ups) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the TypeScript `devops-ai-agent-worker` (llm-worker) with `cmd/worker` in the
`nightjar` monorepo — same SQS contracts, same env vars, both LLM wire formats plus agent-builder,
and the GitOps ops against GitHub — and close two phase-1 gaps (MCP HTTP tracing, `loki_get_stats`).

**Architecture:** `pkg/llm` becomes the one home of the Anthropic-shaped message types, the
OpenAI translation and the two HTTP clients (the agent reuses it in phase 3);
`internal/contracts/sqsllm` aliases its types so the SQS goldens stay the contract.
`internal/worker` holds the consumer (two request queues → one shared response queue) and the
LLM bridge (format switch, agent-builder). The GitOps ops (resolve, GitHub client, handler) live in
`internal/gitops`, shared: the worker serves them over SQS for a GitHub Enterprise in a private
network, and the agent (phase 3) can call them in-process for public GitHub with no worker deployed
(owner, 2026-12-06).
`cmd/worker` wires config, IAM Roles Anywhere credentials and the consumer.

**Tech Stack:** Go 1.27, `net/http`, `log/slog`, aws-sdk-go-v2 SQS, OpenTelemetry (+
`go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp`), `github.com/google/go-github`,
`go.yaml.in/yaml/v3`, `aws_signing_helper` in the image. No SOCKS proxy (owner, 2026-12-06: unused).

**Spec:** `nightjar/docs/2026-12-05-go-rewrite-design.md` (approved 2026-12-05). Source of truth for
behaviour: `devops-ai-agent-worker/src` at 6f33f1b (2026-11-20) and `devops-mcp-server/src` at the
phase-1 commit; "port" means same inputs, same outputs, same error text.

## Global Constraints

- Everything in phase 0–1's constraints still holds: module `github.com/nvlannasik/nightjar`; import
  direction `cmd/*` → `internal/{agent,mcpserver,worker}` → `pkg/*` and `internal/contracts`;
  `internal/worker` never imports `internal/mcpserver` or `internal/agent`; `pkg/` never imports
  `internal/`; **new shared domain `internal/gitops`** may import only `pkg/*` and
  `internal/contracts`, and may be imported by `internal/worker` and `internal/agent` (depguard rule
  added in Task 6); `LLM_SOCKS_PROXY` is no longer read (owner, 2026-12-06); files target ≤ 300 lines, fail > 400; functions ≤ 60 lines / 40 statements;
  gocognit ≤ 20; no `utils` package; `log/slog` JSON.
- **Contracts stay byte-compatible** (spec §3): LLM request `{requestId, messages, tools,
  systemPrompt, traceId?}` → `{requestId, response | error}`; GitOps ops `dry_run | open_pr |
  history | revert_pr | locate` with `incident.checks` and `drift`; `traceparent`/`tracestate`
  message attributes; FIFO `MessageGroupId` = `MessageDeduplicationId` = `requestId`. The response
  queue is shared and routed by `requestId`. The external "agus" worker consumes the same request
  queue format — never change it.
- **Env vars keep their names, defaults and meanings** (from `src/config.ts`): `AWS_REGION`
  (`ap-southeast-1`), `LLM_API_FORMAT` (`openai` | `anthropic` | `agent-builder`, default `openai`),
  `LLM_BASE_URL` (required), `LLM_MODEL` (required), `LLM_API_KEY` (`none`), `LLM_MAX_TOKENS`
  (`8096`), `LLM_TEMPERATURE`, `LLM_TOP_P`, `LLM_SEED`, `LLM_REASONING_EFFORT` (`low|medium|high`),
  `LLM_USE_MAX_COMPLETION_TOKENS` (`=== "true"`), `SQS_REQUEST_QUEUE_NAME`
  (`llm-request.fifo`), `SQS_RESPONSE_QUEUE_NAME` (`llm-response.fifo`), `SQS_REQUEST_DLQ_NAME`
  (`llm-request-dlq.fifo`), `SQS_GITOPS_REQUEST_QUEUE_NAME` (`gitops-request.fifo`),
  `SQS_MAX_CONCURRENCY` (`10`), `SQS_MAX_MESSAGES` (`5`), `SQS_MAX_RECEIVE_COUNT` (`3`),
  `SQS_POLL_WAIT_SECONDS` (`10`), `SQS_VISIBILITY_TIMEOUT_SECONDS` (`300`), `GITHUB_API_URL`
  (`https://api.github.com`), `GITHUB_TOKEN`, `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`,
  `GITHUB_APP_PRIVATE_KEY`, `GITHUB_APP_PRIVATE_KEY_FILE`, `GITOPS_REPO`, `GITOPS_BRANCH` (`main`),
  `GITOPS_PATH_PREFIX` (``), the entrypoint's `AWS_AUTH_MODE` (`iam-anywhere` default | `irsa` |
  `env` | `instance-profile`), `AWS_TRUST_ANCHOR_ARN`, `AWS_ROLESANYWHERE_PROFILE_ARN`,
  `AWS_ROLE_ARN`, `CERT_PATH` (`/certs/tls.crt`), `CERT_KEY_PATH` (`/certs/tls.key`),
  `AWS_CONFIG_FILE` (`/tmp/aws/config`), and the OTel trio. GitOps is enabled only when
  (`GITHUB_TOKEN` or `GITHUB_APP_ID`) and `GITOPS_REPO` are set.
- `toOpenAIMessages` translates blocks to native `tool_calls` / `role:"tool"` — never
  `JSON.stringify`/`json.Marshal` of a block into message text (workspace CLAUDE.md). The
  `anthropic` format sends the agent's blocks with no translation layer.
- Images multi-arch; this phase publishes `nvlannasik/nightjar-worker` (with `aws_signing_helper`).
  Expected outputs in tests come from the TypeScript code (a scratch generator runs the TS functions
  on the same fixtures; never committed, never written into the frozen TS repos).
- **Ruling (deviates from spec §7 "LLM: anthropic-sdk-go, openai-go"):** the LLM wire uses
  `net/http` with typed request/response structs in `pkg/llm`. The TS `anthropic` path posts the
  agent's blocks verbatim and the private backends need exact control of `seed`,
  `reasoning_effort` and `max_tokens`/`max_completion_tokens`; two SDKs would re-shape both.
  Owner may overturn.

## Review Focus

1. **A tool call flattened into text.** A `tool_use`/`tool_result` history sent to an OpenAI-format
   backend must arrive as `tool_calls` / `role:"tool"` messages; a small model that sees JSON text
   echoes it into Slack. Pinned in Task 3 (`TestToOpenAINeverStringifiesBlocks`).
2. **A poison or repeatedly failing message** (unparseable, no `requestId`, or failing past
   `SQS_MAX_RECEIVE_COUNT`) goes to the DLQ and is deleted — never redelivered forever, never
   dropped silently. Pinned in Task 9 (`TestPoisonGoesToDLQAndIsDeleted`, `TestRedriveAfterMaxReceives`).
3. **An LLM call slower than the visibility timeout** must keep its message invisible (the
   visibility extender) so a second consumer never runs it twice; the extender stops when the call
   ends. Pinned in Task 9 (`TestVisibilityExtendedWhileRunning`).
4. **A pre-merge check row that breaks the PR body** (`|`, newlines, an unknown status, more than
   10 rows) must render as TS renders it: re-validated, escaped, capped. Pinned in Task 8
   (`TestChecksSectionSanitises`).
5. **A credential in a log line, error or span** (`GITHUB_TOKEN`, the App private key, `LLM_API_KEY`,
   a PromQL/LogQL query string in an outbound URL) never leaves the process. Pinned in Task 1
   (`TestClientSpanURLHasNoQuery`) and Task 7 (`TestTokenNeverInErrorText`).

---

## File map

```
nightjar/
├── pkg/llm/{types,openai,anthropic,options}.go     # shared with the agent in phase 3
├── internal/contracts/sqsllm/sqsllm.go             # becomes aliases of pkg/llm types
├── internal/worker/
│   ├── consumer.go  router.go  dlq.go  visibility.go
│   └── llm/{bridge,agentbuilder,agentbuilder_parse}.go
├── internal/gitops/{resolve,resolve_keys,locate,github,githubapp,handler,prbody,history,revert}.go
├── cmd/worker/{main,awsauth}.go
├── build/Dockerfile                                # target worker adds aws_signing_helper
└── internal/mcpserver/…                            # Task 1 (tracing), Task 2 (loki stats)
```

---

## Phase-1 follow-ups

### Task 1: OpenTelemetry for the MCP server's HTTP mode

**Files:**
- Modify: `pkg/telemetry/otel.go` (resource defaults), `pkg/logger/slog.go` (trace ids in
  `FromContext`), `internal/mcpserver/transport/http.go` (server spans),
  `internal/mcpserver/httpclient.go` and `internal/mcpserver/tools/k8s/client.go` (client spans),
  `cmd/mcp-server/main.go` (version in the boot log).
- Create: `pkg/telemetry/redact.go` + tests.

**Interfaces:**
- Produces: `telemetry.HTTPHandler(h http.Handler, operation string) http.Handler` (server spans,
  W3C extraction); `telemetry.Transport(rt http.RoundTripper) http.RoundTripper` (client spans with
  the URL query cut, as TS `UrlQueryRedactor`); both no-ops when tracing is off. Task 9 reuses
  `Transport` for LLM and GitHub calls.

- [ ] **Step 1: Write the failing tests**

```go
func TestServerSpanPerMCPRequest(t *testing.T)   // in-memory exporter: POST /mcp → one SERVER span, parent from an incoming traceparent; GET /health → no span (TS ignored health)
func TestClientSpanURLHasNoQuery(t *testing.T)   // client span for GET /api/v1/query?query=rate(x[5m]) → url attributes carry no "query=" (TS tracing/redact.ts cases ported)
func TestLogLineCarriesTraceIDs(t *testing.T)     // logger.FromContext(ctx with a sampled span) JSON has trace_id and span_id as TS winston instrumentation printed them
func TestResourceDefaultsLikeTS(t *testing.T)    // unset SERVICE_VERSION → "dev"; DEPLOYMENT_ENV unset → NODE_ENV → "dev"
func TestK8sTransportChainKeepsNoRetry(t *testing.T) // tracing transport wraps, Retry-After is still stripped (one request on 500+Retry-After)
```

- [ ] **Step 2: Run** `go test ./pkg/... ./internal/mcpserver/...` — Expected: FAIL.
- [ ] **Step 3: Implement** with `otelhttp`; span names, attributes and the health exclusion
  follow `devops-mcp-server/src/tracing/{preload,redact,untraced}.ts`.
- [ ] **Step 4: Run** `go test ./... && golangci-lint run ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `feat(mcpserver): tracing in HTTP mode, trace ids in logs, TS resource defaults`.

### Task 2: `loki_get_stats` returns the stats

**Files:** Modify `internal/mcpserver/tools/loki/tools.go`, its tests,
`internal/mcpserver/parity/parity_test.go` (drop the `textOnlyDeviations` entry), `docs/MEMORY_BANK.md`.

- [ ] **Step 1: Write the failing test** `TestStatsReturnsFlatBody` — mock `/loki/api/v1/index/stats`
  answering `{"streams":2,"chunks":5,"entries":40,"bytes":1234}` → result is that object, key order
  kept, `isError` false. (Deliberate deviation: TS always failed here; record it in MEMORY_BANK's
  deviation list.)
- [ ] **Step 2–4: Run → implement (pass the flat body through `Normalize`) → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `fix(mcpserver): loki_get_stats returns the flat stats body`.

---

## Phase 2 — llm-worker

### Task 3: `pkg/llm` — message types, OpenAI translation, two HTTP clients

**Files:**
- Create: `pkg/llm/{types,openai,anthropic,options}.go` + tests.
- Modify: `internal/contracts/sqsllm/sqsllm.go` (types become aliases: `type Message = llm.Message`,
  `type ContentBlock = llm.ContentBlock`, `type Content = llm.Content`, `type ToolDefinition =
  llm.ToolDefinition`, `type TokenUsage = llm.TokenUsage`, `type LLMResponse = llm.Response`;
  `Request`/`Response` stay there); the existing sqsllm goldens must pass unchanged.

**Interfaces:**
- Produces: `llm.Message`, `llm.ContentBlock` (keeps the always-`input`-on-tool_use and no-HTML-escape
  marshalling from phase 0), `llm.Content`, `llm.ToolDefinition`, `llm.TokenUsage`, `llm.Response`
  (`content`, `stopReason`, `usage?`); `llm.Options{Model string; MaxTokens int; Temperature, TopP
  *float64; Seed *int; ReasoningEffort string; UseMaxCompletionTokens bool}`;
  `llm.ToOpenAIMessages(system string, msgs []Message) []OpenAIMessage`;
  `llm.OpenAIChat(ctx, hc *http.Client, baseURL, apiKey string, o Options, system string, msgs []Message, tools []ToolDefinition) (Response, error)`;
  `llm.AnthropicMessages(ctx, hc, baseURL, apiKey string, o Options, system string, msgs []Message, tools []ToolDefinition) (Response, error)`;
  `llm.MessagesEndpoint(baseURL string) string`; `llm.IsEmptyTokenExhaustion(Response) bool`.

- [ ] **Step 1: Write the failing tests** — port `src/llm.test.ts`, `src/anthropic.test.ts`,
  `src/anthropic.request.test.ts` case for case; plus:

```go
func TestToOpenAINeverStringifiesBlocks(t *testing.T) // tool_use → assistant.tool_calls[{id,type:"function",function{name,arguments}}]; tool_result → {role:"tool",tool_call_id,content}; no message content contains `"type":"tool_use"`
func TestOpenAIRequestBodyLikeTS(t *testing.T)       // httptest captures the body for each Options combination (seed, reasoning_effort, max_completion_tokens on/off) → equal (as JSON values) to the TS-generated body
func TestAnthropicSendsBlocksVerbatim(t *testing.T)  // /v1/messages body: system + messages are the agent's blocks unchanged; endpoint per MessagesEndpoint cases
func TestResponseMappingLikeTS(t *testing.T)         // OpenAI finish_reason/tool_calls and Anthropic stop_reason/usage → llm.Response equal to TS fromOpenAI/fromAnthropicResponse output
```

- [ ] **Step 2: Run** `go test ./pkg/llm/ ./internal/contracts/...` — Expected: FAIL (contracts goldens still PASS).
- [ ] **Step 3: Implement**; the HTTP client is a parameter (the worker passes one with tracing).
- [ ] **Step 4: Run** `go test ./... && golangci-lint run ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `feat(pkg): llm message types, OpenAI translation, openai and anthropic clients`.

### Task 4: agent-builder format

**Files:** Create `internal/worker/llm/{agentbuilder,agentbuilder_parse}.go` + tests.

**Interfaces:**
- Consumes: `llm.*` (Task 3).
- Produces: `ToAgentBuilderPrompt(system string, msgs []llm.Message, tools []llm.ToolDefinition) string`;
  `ExtractText(data any) string`; `ParseReply(text string) (llm.Response, bool)`;
  `AgentBuilderCall(ctx, hc, runURL, apiKey string, system string, msgs []llm.Message, tools []llm.ToolDefinition) (llm.Response, error)`
  (`x-api-key` header; `LLM_BASE_URL` is the full run endpoint; no `usage`).

- [ ] **Step 1: Write the failing tests** — port `src/agent-builder.test.ts` case for case; the
  prompt text and parsed responses are TS-generated expected strings (fence stripping, tool-call
  repair, `toArgs` returning `{}`).
- [ ] **Step 2–4: Run → implement from `src/agent-builder.ts` → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(worker): agent-builder format`.

### Task 5: LLM bridge — one request in, one reply out

**Files:** Create `internal/worker/llm/bridge.go` + tests.

**Interfaces:**
- Consumes: `llm.*`, Task 4, `sqsllm.Request`/`Response`, `telemetry.Transport` (Task 1).
- Produces: `type Bridge struct{…}`; `NewBridge(cfg Config, hc *http.Client) (*Bridge, error)`
  (`assertApiFormat` semantics: an unknown `LLM_API_FORMAT` fails at start);
  `(*Bridge) Handle(ctx, req sqsllm.Request) sqsllm.Response` (never panics; an LLM error becomes
  `{requestId, error}` with the TS text); `type Config` with the `LLM_*` fields.

- [ ] **Step 1: Write the failing tests**

```go
func TestHandleEachFormat(t *testing.T)          // openai / anthropic / agent-builder against httptest backends → sqsllm.Response equal to TS-generated replies for the same request
func TestEmptyTokenExhaustionLikeTS(t *testing.T) // the retry/notice TS applies when IsEmptyTokenExhaustion (src/llm.ts:69-87) — same request count and reply
func TestLLMErrorIsReplyNotPanic(t *testing.T)   // backend 500 → {requestId, error:"<TS text>"}; key never appears in the error
func TestUnknownFormatFailsAtStart(t *testing.T)
```

- [ ] **Step 2–4: Run → implement (src/llm.ts callLLM/requestOnce, without the SOCKS fetch) → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(worker): LLM bridge with the three formats`.

### Task 6: GitOps — resolve and locate

**Files:** Create `internal/gitops/{resolve,resolve_keys,locate}.go` + tests; modify `.golangci.yml`
(depguard: `internal/gitops` → only `pkg/*`, `internal/contracts`; probe that it cannot import
`internal/worker`, as phase 0 probed the other rules).

**Interfaces:**
- Consumes: `sqsgitops.*` (phase 0).
- Produces: `type Tree interface { List(ctx, prefix string) ([]string, error); Read(ctx, path, ref string) (string, error) }`
  (implemented by Task 7); `Resolve(ctx, t Tree, hr sqsgitops.HelmRef, pathPrefix string) (Resolved, error)`;
  `FindKey(doc, valuesKey, running string) (sqsgitops.GitKey, bool)`;
  `Locate(ctx, t Tree, req sqsgitops.Request) (sqsgitops.Payload, error)` (≤ 50 targets, one listing
  per prefix, fresh reads, ambiguity as a note, `drift` at the declared line).

- [ ] **Step 1: Write the failing tests** — port `src/gitops/resolve.test.ts` (378 lines) case for
  case with an in-memory `Tree`; expected values (paths, lines, keys, drift, notes) TS-generated.
- [ ] **Step 2–4: Run → implement from `src/gitops/resolve.ts` with `go.yaml.in/yaml/v3` nodes for
  line numbers; edits are line-level text edits as TS does, never a re-serialised document → run**
  `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(gitops): resolve and locate (shared by worker and agent)`.

### Task 7: GitHub client (PAT or GitHub App)

**Files:** Create `internal/gitops/{github,githubapp}.go` + tests.

**Interfaces:**
- Consumes: `Tree` (Task 6), `telemetry.Transport`.
- Produces: `type GitHubConfig struct{ APIURL, Token, AppID, InstallationID, PrivateKey, Repo, Branch string }`
  (`PrivateKey` already read from `GITHUB_APP_PRIVATE_KEY_FILE` when set);
  `NewGitHub(cfg GitHubConfig, hc *http.Client) (*GitHub, error)` implementing `Tree` plus
  `CommitsForPaths(ctx, paths []string, since time.Time) ([]sqsgitops.Commit, error)`,
  `OpenPR(ctx, branch, title, body string, files map[string]string) (url string, err error)`,
  `HeadSHA(ctx, path string) (string, error)`; App auth: RS256 JWT signed with the stdlib, installation
  token cached until 1 minute before expiry; `GITHUB_API_URL` ≠ api.github.com → GitHub Enterprise URLs.

- [ ] **Step 1: Write the failing tests** — port `src/gitops/github-client.test.ts` and
  `github-app.test.ts`; plus:

```go
func TestTokenNeverInErrorText(t *testing.T)  // a 401/500 from the API → error text without the PAT, the installation token or the private key; same for slog output
func TestAppJWTClaims(t *testing.T)            // iat −60 s, exp +10 min, iss = GITHUB_APP_ID, RS256 verifies with the public key
func TestEnterpriseBaseURL(t *testing.T)       // GITHUB_API_URL=https://ghe.example/api/v3 → every request goes there
```

- [ ] **Step 2–4: Run → implement with `google/go-github` (httptest server as the API) → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(gitops): GitHub client with PAT or App auth`.

### Task 8: GitOps ops — dry_run, open_pr, history, revert_pr, locate

**Files:** Create `internal/gitops/{handler,prbody,history,revert}.go` + tests.

**Interfaces:**
- Consumes: Tasks 6–7, `sqsgitops.*`.
- Produces: `type Handler struct{…}`; `NewHandler(gh *GitHub, defaultPrefix string) *Handler`;
  `(*Handler) Handle(ctx, req sqsgitops.Request) sqsgitops.Reply` — the one entry point for both
  paths (worker over SQS, agent in-process) — `{ok,…}` payloads, refusals with
  `drift`, errors as `{requestId, error}`; history never via a stale cache for `revert_pr`;
  `ParseRequest(body string) (sqsgitops.Request, string, error)` with `src/gitops/message.ts` rules
  (≤ 50 locate targets, poison on a missing `changes`).

- [ ] **Step 1: Write the failing tests** — port `src/gitops/handler.test.ts` (362 lines) and
  `message.test.ts` case for case; PR titles, bodies and diffs are TS-generated strings; plus:

```go
func TestChecksSectionSanitises(t *testing.T) // incident.checks with "|", "\n", status "bogus", 12 rows → TS's table: escaped, flattened, unknown dropped, 10 rows
func TestRevertRefusesUnclean(t *testing.T)    // HEAD ≠ sha for a touched file → refusal text as TS
```

- [ ] **Step 2–4: Run → implement from `src/gitops/{handler,message}.ts` → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(gitops): ops dry_run, open_pr, history, revert_pr, locate`.

### Task 9: Consumer and router

**Files:** Create `internal/worker/{consumer,router,dlq,visibility}.go` + tests.

**Interfaces:**
- Consumes: `aws.SQSAPI`, `aws.ResolveQueueURL`, `telemetry.StartSQSConsumer`, Task 5 `Bridge`,
  `gitops.Handler` and `gitops.ParseRequest` (Task 8).
- Produces: `ParseLLMRequest(body string) (sqsllm.Request, requestID string, err error)` (the rules
  and texts of `src/message.ts`); `type SQSConfig struct{ Region, RequestQueue, ResponseQueue, DLQ,
  GitOpsQueue string; MaxConcurrency, MaxMessages, MaxReceiveCount, PollWaitSeconds,
  VisibilityTimeoutSeconds int }`; `Run(ctx, cfg SQSConfig, sqs aws.SQSAPI, llm *Bridge, gitops *gitops.Handler) error`
  (`gitops` nil = that queue is not polled — the worker can run LLM-only or GitOps-only by config); queues resolved at start, RedrivePolicy ensured
  best-effort; CONSUMER spans `llm request` / `gitops request` with `gitops.op`.

- [ ] **Step 1: Write the failing tests** — port `src/message.test.ts` and the queue behaviour of
  `src/worker.ts`/`src/sqs.ts` with a fake `SQSAPI` recording calls in order; plus:

```go
func TestPoisonGoesToDLQAndIsDeleted(t *testing.T)   // unparseable body / no requestId → SendMessage to the DLQ (synthetic id as TS) then DeleteMessage; nothing on the response queue
func TestRedriveAfterMaxReceives(t *testing.T)       // ApproximateReceiveCount ≥ SQS_MAX_RECEIVE_COUNT and still failing → DLQ with MessageDeduplicationId "dlq-<requestId>", deleted
func TestVisibilityExtendedWhileRunning(t *testing.T) // a Handle blocked past the extender period → ChangeMessageVisibility called; stops after the reply
func TestReplyFIFOParams(t *testing.T)               // SendMessage to the response queue: MessageGroupId = MessageDeduplicationId = requestId; traceparent attribute when tracing is on
func TestConcurrencyCapAndDrain(t *testing.T)        // never more than SQS_MAX_CONCURRENCY in flight; MaxNumberOfMessages = min(SQS_MAX_MESSAGES, free, 10); cancel waits for in-flight replies
```

- [ ] **Step 2–4: Run → implement → run** `go test ./... && golangci-lint run ./...` — PASS.
- [ ] **Step 5: Commit** `feat(worker): SQS consumer, DLQ and router`.

### Task 10: `cmd/worker`, AWS credentials and the image

**Files:**
- Create: `cmd/worker/{main,awsauth}.go` + tests.
- Modify: `build/Dockerfile` (stage `aws-tools` fetching the pinned `aws_signing_helper` the TS image
  uses; final stage for `TARGET=worker` copies it), `.github/workflows/ci.yml` (image job builds and
  pushes `nvlannasik/nightjar-worker` beside `nightjar-mcp`, same tags), `docs/MEMORY_BANK.md`.

**Interfaces:**
- Consumes: everything above; `pkg/config`, `pkg/logger`, `telemetry.Init`.
- Produces: `run(ctx, env func(string) string) error`; `writeAWSConfig(env) (path string, err error)`
  — for `AWS_AUTH_MODE=iam-anywhere` writes the same `credential_process` profile `entrypoint.sh`
  writes (to `AWS_CONFIG_FILE`, default `/tmp/aws/config`) and sets `AWS_CONFIG_FILE` for the SDK;
  fails with the script's messages when an ARN or the certificate is missing; other modes write nothing.

- [ ] **Step 1: Write the failing tests**

```go
func TestAWSConfigLikeEntrypoint(t *testing.T)   // iam-anywhere env → file content equals what entrypoint.sh writes (TS-generated by running the script with a temp dir)
func TestAWSConfigMissingCert(t *testing.T)       // "Certificate not found at <path>" error, exit non-zero
func TestGitOpsOffWithoutRepo(t *testing.T)        // no GITOPS_REPO → gitops queue not polled, one info line as TS
func TestStartupLogsLikeTS(t *testing.T)           // queue URLs, DLQ, RedrivePolicy lines verbatim
```

- [ ] **Step 2–4: Run → implement → run** `go test ./... && golangci-lint run ./...` — PASS; CI
  `image` publishes `nightjar-worker:{latest,sha-<short>}` for both architectures.
- [ ] **Step 5: Commit** `feat(worker): cmd/worker, Roles Anywhere config, worker image`.

### Task 11: Cutover (owner-gated)

The worker has been switched off in dev since 2026-11-27 (`devops-llm-worker.enabled: false`,
`gitops.enabled: false`), and the request queue is also consumed by the external "agus" worker, so a
second consumer on it would take its messages. **Do not deploy without the owner's choice:**

- **A — image only:** stop after Task 10; record in MEMORY_BANK that the Go worker is published,
  unverified live, and how to enable it.
- **B — live round trip on a separate queue pair:** in GitOps enable the subchart with image
  `nvlannasik/nightjar-worker:sha-<short>`, `SQS_REQUEST_QUEUE_NAME`/`SQS_RESPONSE_QUEUE_NAME`/DLQ set
  to new names (created by the worker at start), `LLM_*` pointing at a backend the owner names, and
  add one agent backend of kind `private-llm` on that queue pair; verify one agent request round trip
  (agent log: request sent, reply routed by `requestId`) and `kubectl top`; GitOps stays disabled.

- [ ] **Step 1:** Ask the owner A or B (and for B: the backend and the queue names). 
- [ ] **Step 2:** Execute the chosen option; record the result and resource numbers in `docs/MEMORY_BANK.md`.
- [ ] **Step 3: Commit** `docs: worker phase result` (nightjar) and, for B, `deploy: llm-worker from nightjar-worker` (gitops).

---

## Note for the phase-3 (agent) plan

GitOps runs in either place (owner, 2026-12-06): a GitHub Enterprise in a private network → the agent
sends the ops to the worker over SQS (today's path); public GitHub → the agent calls
`internal/gitops.Handler` in-process and no worker needs deploying. The agent plan adds that choice
to its config (one variable, the same `GITHUB_*`/`GITOPS_*` names on the agent) and keeps the
`sqsgitops` request/reply as the single shape for both paths.
