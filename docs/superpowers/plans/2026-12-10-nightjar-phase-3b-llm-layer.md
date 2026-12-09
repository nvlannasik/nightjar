# Nightjar phase 3b (agent LLM layer) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give the Go agent the TS agent's LLM layer: per-backend clients (Claude, OpenAI-compatible,
private-llm over SQS), the `LLM_BACKEND_N_*` registry, the up-only router with its health memory and
credit descent, failure classification and the Slack failure text, identifier masking, pricing, and
the `llm_usage` store. Every piece is a TS-faithful port with its tests.

**Architecture:** Wire formats stay in `pkg/llm`, which the llm-worker also uses. That package gains
only wire features: the agent's Claude request shape, reasoning echo, and a typed HTTP error. Agent
policy lives in `internal/agent/llm`: the `Client` interface, the router, failure, masking, the
registry, pricing and the factory. The three backends live in `internal/agent/llm/backend` and return
`pkg/llm.Response`. `internal/agent/usage` holds the Postgres store. Nothing is wired into a binary
yet (3f).

**Tech Stack:** Go 1.27; `net/http` with our own structs for both LLM APIs (the phase-2 ruling, not
the SDKs spec §7 names; it stays one copy of the wire code); `pkg/sqsrpc` for private-llm;
`jackc/pgx/v5` for usage; tests use `httptest`, a fake `aws.SQSAPI`, and CI Postgres 16.

**Spec:** `nightjar/docs/2026-12-05-go-rewrite-design.md`; roadmap
`nightjar/docs/superpowers/plans/2026-12-09-nightjar-phase-3-roadmap.md`; carries in
`nightjar/docs/MEMORY_BANK.md` "2026-12-10". Behaviour source: `devops-ai-agent/src/agent/llm/*`,
`src/agent/usage/`, `src/utils/trace/index.ts` (route context), and the LLM gotchas in
`devops-ai-agent/CLAUDE.md` (router, masking, sanitize, max_tokens, cost, failure).

## Global Constraints

- Phase 0–3a constraints hold:
  - module `github.com/nvlannasik/nightjar`;
  - imports run `cmd/*` → `internal/*` → `pkg/*` and `internal/contracts`;
  - `pkg/` never imports `internal/` (depguard);
  - files target ≤ 300 lines and fail > 400; funlen 60/40; gocognit ≤ 20; slog JSON;
  - commit and push to main as soon as a task is green; CI (`-race`, Postgres 16) must be green before
    a task is reported.
- **`pkg/llm` is shared with the llm-worker.** Every existing golden in `pkg/llm`,
  `internal/contracts/*` and `internal/worker/*` stays byte-identical. New behaviour switches on only
  through new `Options` fields, or when a message carries a field the worker never sets.
- **Env vars keep their names, defaults and meanings:**
  - `LLM_PROVIDER`: `claude` (default) | `openai-compatible` | `private-llm` | `router`. Any other value
    fails boot with the TS text.
  - `LLM_BACKEND_<N>_{NAME,KIND,MODEL,BASE_URL,KEY,CONTEXT_TOKENS,MAX_TOKENS,REQUEST_QUEUE,PRICE_INPUT,PRICE_OUTPUT,PRICE_CACHE_READ}`
    for N = 1..20, contiguous.
  - `LLM_ROUTE_HEAVY` (required with the router) and `LLM_ROUTE_LIGHT`.
  - `LLM_ROUTER_FAILURE_THRESHOLD` = 2, `LLM_ROUTER_COOLOFF_SECONDS` = 120, `LLM_ROUTER_DESCEND` =
    `credit` | `never`.
  - `LLM_MASK_IDENTIFIERS` (on unless `false`), `LLM_EFFORT`, `MAX_TOKENS` = 8096, `ANTHROPIC_API_KEY`,
    `CLAUDE_MODEL`, `OPENAI_COMPATIBLE_*`, `SQS_REQUEST_QUEUE_NAME`, `SQS_RESPONSE_QUEUE_NAME`,
    `SQS_LLM_TIMEOUT_SECONDS` = 240.
  - Task 1 of 3a already loads the non-indexed ones into `config.LLM`.
- **Texts are verbatim TS:** registry errors, router log meaning, `AllBackendsFailedError` message,
  `userFacingError` lines, the private-llm error texts. The classifier must keep classifying the Go
  error texts (`OpenAI API 402: …`, `context deadline exceeded`, …) into the same kinds TS assigns to
  its SDK's texts.
- **The masking hash is the TS hash:** `<kind>-` + the first 6 hex characters of sha256(value). The
  same value gives the same token in both implementations.
- Expected values come from the TS code run on the same fixtures: a scratch tsx script under the
  session scratchpad, never committed and never written into the TS repo. Only the generated golden
  is committed.
- arm64 fuses `a - x*y` into an FMA where amd64 does not. Cost arithmetic that must equal JS wraps its
  products in `float64()` (see `nightjar/docs/MEMORY_BANK.md` "Working notes").

## Review Focus

1. **Two investigations calling the router at once.** The health memory, the cool-off map and the
   sticky `escalated` flag are shared, and nothing may race or leak one run's escalation into another.
   Pinned in Task 5 (`TestRouterConcurrentRuns`, under `-race`).
2. **A Claude turn with thinking blocks replayed on the next request.** The request must carry them
   byte-identical (`signature` included) and in order, or Claude 400s at round 2. Pinned in Task 2
   (`TestClaudeReplaysThinkingWhole`).
3. **A masked token restored only in top-level text.** Tokens inside nested `tool_use` input (maps in
   arrays in maps) must come back as the real value, and a token the model invents stays as written.
   Pinned in Task 6 (`TestMaskRestoresNestedToolInput`).
4. **Two private-llm backends on one response queue.** One dispatcher serves both, and each reply
   reaches the backend that asked. Pinned in Task 3 (`TestTwoPrivateBackendsShareDispatcher`).
5. **A backend's key or private host in a Slack failure line.** Error and summary text never carries
   the API key, the base URL or the queue URL. Pinned in Task 5 (`TestFailureTextCarriesNoSecrets`).

---

### Task 1: `pkg/llm` wire additions (shared with the worker)

**Files:** Modify `pkg/llm/{options,openai,anthropic}.go`; tests beside them, plus `pkg/llm/testdata/` goldens.

**Interfaces:**
- Produces:
  - `type HTTPError struct { Label string; Status int; Body string }`, whose `Error()` text is exactly
    today's `label status: body`. postJSON returns it for every non-2xx.
  - New `Options` fields, all zero for the worker:
    - `PromptCache bool`: the system prompt is sent as one `{type:text, cache_control:{type:ephemeral}}`
      block, and the last tool carries `cache_control`.
    - `Effort string`: when non-empty, sends `output_config:{effort}`.
    - `KeepThinking bool`: the response keeps `response.content` whole and in order, including
      `thinking`, `redacted_thinking` and empty-text blocks, as TS's `response.content as ContentBlock[]`
      does.
    - `AnthropicRetries int`: TS's SDK default is 2.
  - The OpenAI path:
    - echoes `reasoning_content` on an assistant turn from the first block that carries `Reasoning`,
      with no key when there is none;
    - parses `message.reasoning_content` into the text block's `Reasoning`;
    - keeps a text block when only reasoning came back.

- [ ] **Step 1:** Generate goldens with the TS agent:
  - `toOpenAIMessages` over fixtures that include reasoning;
  - the OpenAI response parse with `reasoning_content`;
  - `ClaudeClient`'s request body, captured through a fake `fetch`, with effort set and unset, tools
    and no tools;
  - a Claude response with `thinking` + `redacted_thinking` + `tool_use`.

  Write `TestOpenAIReasoningEchoMatchesTS`, `TestOpenAIParsesReasoningContent`,
  `TestAnthropicAgentBodyMatchesTS`, `TestClaudeKeepsThinkingWhole` and `TestHTTPErrorTextUnchanged`.
  Every existing golden test must still pass untouched.
- [ ] **Step 2:** Run `go test ./pkg/llm/...`. Expected: the new tests FAIL, the old ones pass.
- [ ] **Step 3:** Implement. Lone surrogates (TS `sanitizeForWire`) are NOT ported. Go cannot hold
  them in a valid string: the JSON decoder turns `\ud83d` into U+FFFD, and the encoder replaces
  invalid UTF-8. Pin that with `TestNoLoneSurrogateReachesTheWire`: a TS-escaped lone surrogate in,
  and a byte-cut emoji in, both come out as valid JSON with U+FFFD. Write one line in
  `docs/MEMORY_BANK.md` saying the gotcha is dropped and why.
- [ ] **Step 4:** Run `go test ./...` and `golangci-lint run ./...`. Expected: all pass, and worker and
  contract goldens are unchanged.
- [ ] **Step 5:** Commit `feat(llm): agent wire features — prompt cache, effort, thinking, reasoning echo, typed HTTP errors`.

### Task 2: Claude and OpenAI-compatible backends

**Files:** Create `internal/agent/llm/backend/{backend,claude,openai}.go` + tests.

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `type Backend interface { Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (wire.Response, error); MaxTokens() int; Model() string }`,
    where `wire` is `pkg/llm`.
  - `NewClaude(o ClaudeOptions) *Claude`, with `{APIKey, Model, MaxTokens, Effort, BaseURL, HTTP *http.Client}`.
    It sets `PromptCache` and `KeepThinking`. `BaseURL` defaults to `https://api.anthropic.com`.
  - `NewOpenAI(o OpenAIOptions) *OpenAI`, with `{BaseURL, APIKey, Model, MaxTokens, HTTP}`:
    - it sends `max_tokens` first;
    - on an `HTTPError` with Status 400 whose body names `max_completion_tokens`, it switches this
      instance to `max_completion_tokens` (race-safe, remembered) and retries ONCE;
    - any other error is returned unchanged.

- [ ] **Step 1:** Port `clients-options.test.ts` and the OpenAI cases of `openai-compatible.test.ts`
  (`wantsMaxCompletionTokens` both cases, switch once, never switch, unrelated failure propagates)
  against `httptest`.

  Add `TestClaudeReplaysThinkingWhole`: a response with thinking is appended to history and sent
  again, and the second request body carries the blocks byte-identical. Add
  `TestOpenAISwitchIsRaceFree`: concurrent calls, one switch.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): Claude and OpenAI-compatible LLM backends`.

### Task 3: private-llm backend over the shared SQS dispatcher

**Files:** Modify `pkg/sqsrpc/{dispatcher,loop}.go` and `internal/agent/mcpsqs/client.go`. Create
`internal/agent/llm/backend/private.go` + tests.

**Interfaces:**
- Consumes: `pkg/sqsrpc.Dispatcher` (3a), `internal/contracts/sqsllm.Request`, `config.LLMSQS`.
- Produces:
  - sqsrpc returns typed errors, so each caller words its own text: `ErrTimeout`,
    `*RemoteError{Msg string}`, `ErrEmptyEnvelope` and `ErrShutdown`, matchable with `errors.Is` and
    `errors.As`. mcpsqs maps them to its current texts, and its tests stay unchanged.
  - `NewPrivate(d *sqsrpc.Dispatcher, requestQueue string, timeout time.Duration, maxTokens int) *Private`
    implements `Backend`. ONE dispatcher on `SQS_RESPONSE_QUEUE_NAME` is shared by every private-llm
    backend, where TS ran one loop per client. The body is `sqsllm.Request`, and `traceId` is taken
    from the ctx's correlation id. The TS texts are kept:
    - `SQS LLM timeout after <ms>ms for requestId=<id>`
    - `LLM worker error: <error>`
    - `LLM worker returned an empty envelope for requestId=<id>`
  - `Model()` is "" because a private-llm has no configured model.

- [ ] **Step 1:** Port `sqs.test.ts`; its `releaseVisibilitySeconds` and `parseResponseBody` cases are
  already pinned in sqsrpc, so just point at them. Add:
  - `TestPrivateRequestBodyEqualsTS`, a golden from the TS SQSLLMClient's sent body;
  - `TestPrivateErrorTextsEqualTS`;
  - `TestTwoPrivateBackendsShareDispatcher`;
  - `TestMCPBridgeTextsUnchanged`.
- [ ] **Step 2–4:** RED → implement → GREEN (`-race` in CI).
- [ ] **Step 5:** Commit `feat(agent): private-llm backend on the shared SQS dispatcher`.

### Task 4: Backend registry and pricing

**Files:** Create `internal/agent/llm/{registry,pricing}.go` + tests.

**Interfaces:**
- Consumes: Tasks 2–3.
- Produces:
  - `ParseRegistry(getenv func(string) string) (Registry, error)`, where `Registry{Backends []Spec; Heavy, Light []string}`
    and `Spec{Name, Kind, Model, BaseURL, APIKey, RequestQueue string; ContextTokens, MaxTokens int}`.
    Every TS check is kept with its text verbatim:
    - indices are contiguous;
    - KIND must be valid;
    - names are unique;
    - each kind's required fields are present;
    - `positiveInt`;
    - heavy is required;
    - routes reference known backends;
    - no backend repeats within one lane, though one may sit in both;
    - with two or more private-llm backends, each has its own `.fifo` queue.
  - `RouterRegistry(provider string, getenv) (*Registry, error)` returns nil unless the provider is
    `router`.
  - `BuildBackends(specs []Spec, deps BuildDeps) map[string]backend.Backend`, where
    `BuildDeps{HTTP *http.Client; Dispatcher *sqsrpc.Dispatcher; SQS config.LLMSQS; DefaultMaxTokens int; Effort string}`.
    A private-llm with no queue uses `SQS_REQUEST_QUEUE_NAME`.
  - `BackendPrices(getenv) map[string]Price` and `CostUSD(p *Price, input, output, cacheRead int) (float64, bool)`.
    The bool is false when there is no price. A price is ignored when malformed or half-set.
    `InputIncludesCache` is true unless the kind is `claude`.

- [ ] **Step 1:** Port `registry.test.ts` (251 lines) and `pricing.test.ts` case for case. Errors are
  compared as strings. Costs are compared against TS-computed numbers in a golden, including
  `TestCostMatchesJSOnArm64Shapes`.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): LLM backend registry and pricing`.

### Task 5: Failure classification, health memory and the router

**Files:** Create `internal/agent/llm/{client,route,failure,health,router}.go` + tests.

**Interfaces:**
- Consumes: Tasks 2 and 4.
- Produces:
  - `type Client interface { Chat(ctx context.Context, msgs []wire.Message, tools []wire.ToolDefinition, system string) (Response, error) }`.
    `Response` embeds `wire.Response` and adds `Backend, Route, Model, Descended string`. Single-provider
    mode leaves those empty.
  - `WithRoute(ctx, route string) context.Context` and `RouteOf(ctx) *RouteContext`, where
    `RouteContext{Route string; escalated atomic.Bool}` with `Escalated()` and `escalate()`. The flag is
    sticky per investigation, and delegates sharing the ctx see it.
  - `ClassifyFailure(reason string) FailureKind` with the TS regexes, and `OneLine(err error, max int) string`.
  - `AllBackendsFailedError{Route string; Failures []BackendFailure}`, whose `Error()` is the TS text.
  - `UserFacingError(err error, work FailedWork) string`, with the TS texts verbatim.
  - `IsTerminalFailure(reason string) bool`.
  - `NewHealth(threshold int, cooloff time.Duration, now func() time.Time) *Health`, mutex-guarded:
    `Succeeded`, `Failed(name, terminal)` (terminal means a 15× cool-off), `Usable`. It is never empty.
  - `NewRouter(backends map[string]backend.Backend, heavy, light []string, models map[string]string, h *Health, descend string) (*Router, error)`
    implements `Client`. The TS behaviour is kept whole:
    - the chain is chosen from the route ctx; light escalates, heavy never descends except when every
      heavy failure is `credit` or `auth` (`descend=credit`);
    - the chain is deduplicated;
    - the failure detectors are `SERIALIZED_BLOCKS`, `TEXT_TOOL_CALLS`, `ECHOED_STAMP`, `namesToolOnly`
      and empty text;
    - the last usable backend in a lane is re-asked once on a malformed answer, never on a thrown error;
    - each backend keeps a record of its last failure;
    - attribution comes back on the `Response`.

- [ ] **Step 1:** Port `router.test.ts` (558 lines) and `failure.test.ts` case for case with fake
  backends and an injected clock. Add:
  - `TestClassifiesGoErrorTexts`: one Go error text per kind (`OpenAI API 402: …`, `OpenAI API 401: …`,
    `… 429 …`, `context deadline exceeded`, `OpenAI API: connection error`, `SQS LLM timeout …`,
    `LLM worker error: …`), each expected to land in the same kind TS assigns its SDK's text;
  - `TestRouterConcurrentRuns`;
  - `TestFailureTextCarriesNoSecrets`.
- [ ] **Step 2–4:** RED → implement → GREEN (`-race` in CI).
- [ ] **Step 5:** Commit `feat(agent): LLM router, health memory and failure text`.

### Task 6: Identifier masking and the client factory

**Files:** Create `internal/agent/llm/{mask,factory}.go` + tests, plus `internal/agent/llm/testdata/mask_corpus.json`.

**Interfaces:**
- Consumes: Tasks 2–5, `config.Config` (3a).
- Produces:
  - `MaskText(text string, rev map[string]string) string`, a port of `mask.ts`. JS lookbehinds are
    replaced by hand, and the regexes are ASCII `\b`/`\w` like JS without the `u` flag.
  - `Masking(inner Client) Client` masks a block's `text`, `content`, `reasoning` and `input`
    (deep), as TS `mapBlock` does, and a string message. It never touches the system prompt (the
    prompt cache), the tools, or `thinking`/`signature`/`data`, and it never mutates its input. On the
    way back it restores tokens in the same fields of the response, including nested tool_use inputs,
    and leaves an unknown token as written.
  - `NewClient(cfg config.Config, deps BuildDeps) (Client, error)`, the TS `createLLMClient`:
    - the provider switch is `claude` | `openai-compatible` | `private-llm` | `router`, and an unknown
      provider gets the TS error text;
    - masking is on unless `cfg.MaskIdentifiers` is false;
    - the router path uses `RouterRegistry`, `BuildBackends`, the models map and `NewHealth`, with
      cfg's threshold and cool-off.

- [ ] **Step 1:** Port `mask.test.ts`. Build `mask_corpus.json` by running TS `maskText` over every
  `devops-ai-agent/prompts/system.md` and `prompts/skills/*.md` paragraph, plus the test fixtures,
  plus a live-shaped pod listing written by hand. Then:
  - `TestMaskCorpusEqualsTS` checks the text and token map byte for byte;
  - add `TestMaskRestoresNestedToolInput`;
  - add `TestNewClientProviders`, with each provider, an unknown provider, and masking on and off.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): identifier masking and LLM client factory`.

### Task 7: LLM usage store

**Files:** Create `internal/agent/usage/usage.go` + tests.

**Interfaces:**
- Consumes: `pkg/db` pool (3a), the `llm_usage` table (`migrations/004_llm_usage.sql`, `incident_id` linked as in 024; unchanged).
- Produces: `New(pool *pgxpool.Pool) *Store` (nil pool means a no-op), with two methods:
  - `Record(ctx, Row)`, where `Row{ThreadTs, Backend, Route, Model string; Usage wire.TokenUsage}`.
    Empty strings are stored as SQL NULL, as TS stores null. It is best effort: it logs a warning and
    never returns an error.
  - `LinkToIncident(ctx, incidentID int64, threadTs string)` uses the TS SQL verbatim, including the
    `'/sub-%'` arm and `incident_id IS NULL`.

- [ ] **Step 1:** Port `usage/index.test.ts`. The DB cases run against `NIGHTJAR_TEST_DATABASE_URL`
  after migrating a fresh database with `db.Migrate`, as in pkg/db's tests. The rest are the no-pool
  cases and a failing-insert case (a closed pool) that is swallowed.
- [ ] **Step 2–4:** RED → implement → GREEN (CI runs the DB tests).
- [ ] **Step 5:** Commit `feat(agent): LLM usage store`.

---

Carried to 3c (not in this plan):
- `instrumentLLM`, the trace recorder, the context budget (it reads `Spec.ContextTokens` and
  `MaxTokens()`), and `withRoute` call sites.
- Agent `index.ts`'s use of `SERIALIZED_BLOCKS` on the final answer (export it from Task 5).
