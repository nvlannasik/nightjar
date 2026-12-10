# Nightjar — memory bank

Facts and decisions that the code and git history do not say on their own. Newest first.

## 2026-12-10 — agent sub-plan 3c (investigation core) done, not wired

`internal/agent/investigation/{prompts,skills,budget,loop,subagent}`, `trace`, `replay`; the replay gate passes 6/6 against TS goldens.
- **Deviation from spec §11a:** `prompts/system.md` and `prompts/skills/*.md` are embedded in the binary and sha-pinned, not read at start.
  They are versioned with the code (a change is a commit plus an image, like everything else under GitOps) and the replay goldens
  depend on their exact bytes. "Editable by replacing the file" is not kept.
- **Range:** nightjar fce9281..48dfd03.
- **Replay gate:** a case must finish, consume every recorded turn and tool call, and match the TS answer sha256 and
  the exact ordered gate list (goldens from devops-ai-agent cb8ec30). After a deliberate TS-side change, regenerate the goldens.
- **Deliberate differences from TS:**
  - tool_use input keys are re-serialised sorted (`map[string]any`);
  - `Cut16` never splits a surrogate pair;
  - a hallucinated delegate call is refused when `SUBAGENT_ENABLED` is off and at depth 1 (TS ran it);
  - a parallel round's refusals, memo claims and gates run in call order, as TS;
  - `Investigate` recovers a panic, closes open tool_use pairs with error results, and returns an error;
  - the skills' `[^\n]{0,N}` `when` windows count runes, not UTF-16 units.

Carried forward:
- **3d:**
  - Call `Investigate` from alerts and mentions, and plug the incident-row cluster into `Deps.ThreadClusterFallback`.
  - `ThreadCluster` is exported for applyMentionCluster/askForCluster.
  - Export one `extractSection` and delete both copies (TODO(3d) in guards/section.go and skills/real_test.go).
  - `MentionBudget` returns `(n, ok)`; test the bool.
  - `DelegationHint` is ready for the alert path.
  - The `UserFacingError` tests must compare exact strings.
  - Use `jsstr.{CaseFoldASCII,LowerASCII,Truncate}`; never copy them.
- **3e:**
  - The proposal phase, the `remediation-*` gates, and replay's pending items: `proposal` on 5 cases, `remediation-*` on
    5. Turn them on in the replay test.
  - `ImageGapRepo`/`ImageGapNotice`/`StripOffer` sit in `loop` (move them, don't change them).
  - Carried TS tests: the real.test.ts remediation-section cases, image-grounding, kind-gate, scale-guard,
    resource-fault, and ungroundedTargetRefusal/offerMismatchRefusal.
  - Wrap the raw LLM client with `trace.InstrumentLLM` for proposal, reformat and postmortem calls.
- **3f:**
  - In `cmd/agent`: call `Investigator.Init(ctx)` after MCP connects, and `Recorder.Drain()` at shutdown (after the last
    Start, before the store closes).
  - Build the masked router passed as `Deps.LLM`.
  - Usage writes are not drained at shutdown (TS same).
  - Replay `tools` mode and `export`/`candidates` stay in TS until 3f; `run.go` reads `os.Getenv` only for the router.
- **Deferred minors** (not blocking):
  - HypothesisOf on an array is not TS's `String()` join;
  - the replay package takes ~96 s under `-race`;
  - the mutation tests don't assert their marker;
  - imagegap's `(?i)` folds ſ/K;
  - re-ownership with 2+ memo waiters is chosen by scheduling;
  - an await-path panic after a claim leaves its memo entry unsettled;
  - NaN/Inf trace payloads;
  - the StaleEvidenceNotice 8.64e12 bound;
  - runner.go is 304 lines.

## 2026-12-10 — agent sub-plan 3a (foundations) done, not wired

Packages: `internal/agent/{config,investigation/memory,slack (thread lease),alerts (in-flight, resume),cluster,mcpsqs}`,
`pkg/{db,cache,mcpclient,sqsrpc}`, `migrations/` (TS 001–027 byte for byte). Nothing runs until `cmd/agent` (3f).

**Deliberate differences from TS**
- In-flight hand-off is `SET … XX KEEPTTL`: on a key that vanished, TS's KEEPTTL recreated it with no TTL.
- A resume job's nil labels are stored as `{}` (a TS pod reads `job.labels.alertname`).
- The thread-lease renewer runs on a detached ctx; the lease lives until release, as in TS.
- MCP over HTTP: reconnect is keyed on the session that failed; the lock honours ctx; each dial is capped at 10 s;
  a closed client fails at once. Retry-once-after-reconnect is TS parity, write tools included.
- `pkg/sqsrpc` is ONE generic dispatcher (raw bodies, routed by requestId). TS has three copies (MCP, LLM,
  GitOps); 3b and 3e reuse this one. A failed response-queue lookup is retried (TS cached the rejection).
  A failed send is tombstoned, and the timeout starts before the send.
- `ContentBlock` keeps `thinking`/`signature`/`data`, so a Claude thread survives a Go write of `conv:`.
- `NewPool`: PG* env fallbacks are dropped (no plaintext retry under verify-full). `ConnectTimeout` bounds the
  dial only — pgxpool has no acquire timeout.
- Scope parity: 388 entries (97 queries from prompts/ + scope.test.ts + edge cases) equal to TS. It is not the
  408 production queries.

**Carried forward — each belongs in that sub-plan's plan**
- **3b:**
  - LLM_ROUTE_HEAVY/LIGHT (chart `_env.tpl:63-64`) with `LLM_BACKEND_N_*`.
  - The Anthropic client parses `thinking` blocks.
  - `sqsrpc` gets a label/wording hook (its texts still say "MCP"/"bridge").
- **3c:**
  - Import `memory.TrimToWindow`; never write a second trim.
  - `memory.Append` callers serialise per thread.
  - Wiring cases from TS `cluster/wiring.test.ts`:
    - a mention binds the thread, and a follow-up keeps it;
    - a bound thread keeps its cluster unless the message switches;
    - an unbound thread is asked for its cluster, and naming one resumes the question;
    - a bound thread asked about another cluster is told how to switch;
    - a mention naming a registered VM binds it, and a cluster name unbinds it;
    - each cluster has its own model.
- **3d:**
  - `slack.Lock.Run`'s ctx is cancelled at the END of the 40 s drain, not at SIGTERM.
  - `Run` returning `ctx.Err()` means the turn was cut: send RESTART_NOTICE or `ResumeQueue.Save`, and post no
    error of its own.
  - The investigation timeout must not sit on `Run`'s ctx.
  - Port the in-pod FIFO (TS ThreadQueue).
  - Warn when a RENEW returns 0.
  - Wiring cases:
    - an unlabelled alert is capped Low;
    - the change timeline is per cluster;
    - an unlabelled resolve closes the NULL-cluster incident;
    - resolveIncident with cluster=stg;
    - recallRemediations, strict and single-cluster;
    - serviceGraphFor, both cases;
    - the dashboard reads the cluster it is asked for (3f if it is API);
    - an alert about a registered VM is a VM incident.
- **3e:** wiring cases:
  - history resolves the overlay under the alert's cluster;
  - an off-local unresolved prefix gives no git source;
  - the stg model build sends no locate without pathPrefix.
- **3f:**
  - Every dashboard DB acquire needs a ctx deadline.
  - Replay a live `agent_events` query sample through both scopeQuery implementations.
  - Shutdown order: stop intake → drain → Router.Close → Dispatcher.Shutdown → cache.Close → pool.Close.
  - Wire the HTTP/SQS clients into `cluster.NewMCP`'s `bridgeFor`.
- **Final review, deferred** (not needed before 3b):
  - `connectSession` can leak a goroutine while a server accepts but never answers.
  - The resume claim is GET-then-DEL (GETDEL would close the window; TS does the same).
  - `ensureStarted` holds the lock across the queue lookup.
  - One SQS timing test has a 40 ms margin.

## 2026-12-06 — mcp-server cutover (phase 1 done)

The dev cluster's MCP server runs the Go image since 2026-12-06 13:57 UTC.

- **What changed in GitOps** (`gitops-devops-ai-manifest` 290c637): `devops-mcp-server.image.repository`
  → `nvlannasik/nightjar-mcp` (base), tag pinned to `sha-73a1d00` in the dev overlay. Nothing else:
  the chart (0.8.3) runs the image's entrypoint, probes `GET /health`, and sets env vars the Go
  server reads under the same names. **Rollback:** repository back to `nvlannasik/devops-mcp-server`,
  tag `latest`, reconcile.
- **Pin the tag.** CI republishes `nightjar-mcp:latest` on every push to main; with
  `pullPolicy: Always` an unpinned pod would pick up untested phase-2 code on any restart. Bump the
  pin with an explicit GitOps commit.
- **Verified after rollout:** `/health` → `{"status":"ok","tools":67}`; every upstream reachable;
  bearer auth on; 0 restarts; one `k8s_drain` with `dry_run=true` on worker2-raspi through the
  in-cluster server — the eviction body was accepted by the real apiserver (21 dry-run evictions,
  3 Longhorn pods `blocked` by their PDBs), node left schedulable.
- **Resources (idle, `kubectl top`):** TypeScript 7m CPU / 100Mi → Go 4m CPU / 9Mi.
- **Parity:** 56/56 read tools against the live TS server (`go test -tags parity ./internal/mcpserver/parity`,
  needs `TS_MCP_URL`, `GO_MCP_URL`, `MCP_AUTH_TOKEN`); every tool also has expected outputs
  generated by the TS handlers through mock upstreams.

## Deliberate differences from the TypeScript server

Parity with TS was the rule; these depart from it on purpose (details in
`internal/mcpserver/tools/k8s/write/testdata/README.md`):

1. **Node cordon/uncordon/drain patch** is `application/strategic-merge-patch+json`. TS sent the
   same body as a JSON Patch, which the apiserver always rejects (400 — checked with a server-side
   dry run), so **in TS these three tools never worked; in Go they do.** The owner accepted node
   ops going live (2026-12-06).
2. **Orphan backup keeps `automountServiceAccountToken` and `immutable`** (TS dropped them, so a
   restore re-enabled token mounts / made a ConfigMap mutable), and keeps spec/data fields
   client-node's models don't know.
3. **Orphan DELETE carries `preconditions{uid, resourceVersion}`** from the safety re-read: an
   object that changed between the check and the delete is refused ("changed since it was checked").
4. **No retries against the apiserver** — client-go would resend a write up to 10 times on a 5xx
   with `Retry-After` (exactly what the apiserver answers when etcd is down). TS never retried either;
   this keeps it that way on purpose (`k8s/client.go`).

5. **`k8s_get_resource` never returns a Secret's values** (owner, 2026-12-06): one core Secret comes
   back as metadata, type and key names; the `last-applied-configuration` annotation is masked
   (kubectl apply keeps the whole Secret, values included, in it). TS returned the full object.
   The tool's catalog description says so.

6. **`loki_get_stats` returns Loki's flat stats body** (`{streams,chunks,entries,bytes}`). TS read
   `res.data.data` from it, so **in TS the tool always failed; in Go it works** (2026-12-07).

Also: `tools/list` is reordered to the catalog (TS) order — go-sdk sorts by name.

## Known gaps (not needed for HTTP mode; do before relying on them)

- **SQS bridge (`TRANSPORT=sqs`) has only run in unit tests.** Before any cluster uses it: test
  `RunBridge` wiring (receipt handle + request-queue URL on delete, FIFO send params, visibility),
  cap `requestId` length (`FitResponse` loops forever when the envelope alone exceeds 240 KiB),
  reject `MCP_SQS_CONCURRENCY < 1`, add a per-call SQS deadline.
- **`k8s_find_unused_resources` lists operator-owned Services** (e.g. CNPG `postgresql-ro`) as orphan
  candidates, as TS did; the delete tool's live ownership check refuses them.

## Working notes

- arm64 (the cluster's nodes) fuses `a - x*y` into one FMA instruction; amd64 CI does not. Printed
  floats that must equal JS output wrap products in `float64()` (see `capacity/quantity.go`). A
  disassembly of the arm64 binary at 73a1d00 found 4 fused ops, all exact.
- Expected tool outputs come from the TS handlers run through mock upstreams (a scratch generator,
  never committed). After TS is retired, the committed `*.expected.json` files are the contract.

## llm-worker (phase 2) — `cmd/worker`, image `nvlannasik/nightjar-worker`
- Replaces `devops-ai-agent-worker`; same env vars (chart unchanged). `LLM_SOCKS_PROXY` is no longer read. NOT deployed yet: Task 11 is owner-gated.
- Runs in the private network, outbound-only: SQS LLM queue -> private LLM (`internal/worker/llm`), and the GitOps queue -> GitHub (`internal/gitops`). GitOps is on only with (`GITHUB_TOKEN` or `GITHUB_APP_ID`) and `GITOPS_REPO`; the same `internal/gitops` can also run in the agent.
- AWS credentials (`pkg/aws.NewSQSClient`): `AWS_AUTH_MODE=iam-anywhere` (default) execs `/usr/local/bin/aws_signing_helper credential-process ...` directly via processcreds' command builder. No credential_process file: the SDK would run it through `sh -c` and the image has no shell. `irsa|env|instance-profile` use the SDK default chain. SQS calls are bounded like the TS client (5 s connect, pollWait+15 s, 3 attempts).
- Image: worker target is `distroless/base-debian12` (the signing helper is glibc; static has no libc); mcp-server stays on static. LLM http timeout 600 s, GitHub 30 s.

### Enabling the Go llm-worker (built, image only; not deployed)
- **GitOps values** (`gitops-devops-ai-manifest`, `devops-llm-worker` block): `image.repository: nvlannasik/nightjar-worker`; pin `image.tag` to a `sha-<short>`, not latest. `requestQueue` = a NEW `.fifo` name, never `private-llm-request.fifo` (agus's queue; the chart refuses it via `externalWorker: true`). Set `llm.apiFormat`/`llm.baseUrl`/`llm.model` (the base has `llm: {}`), `llm.maxTokens`, optional `existingSecret`. Leave `llm.socksProxy` empty (ignored). `gitops.enabled: false` unless GitOps is wanted (the base's `github-token-secret` secretKeyRef must then exist). Optional `env.OTEL_SERVICE_NAME` (default service name is `llm-worker`).
- **Check the rendered `LLM_*` numbers before rollout:** Go fails boot on a bad number, and Helm renders large ints like `1e+06`.
- **Agent side:** a `private-llm` backend on the new queue without `externalWorker`, `maxTokens` >= the worker's, routed so something exercises it.
- **AWS:** the Roles Anywhere role needs GetQueueUrl, CreateQueue, SetQueueAttributes, ReceiveMessage, DeleteMessage, ChangeMessageVisibility on the new queue; GetQueueAttributes on the DLQ; SendMessage on the response queue and the DLQ (or pre-create the queue).
- **First-start proof:** `AWS auth mode: iam-anywhere, cert expires: ...`, then the Request/Response/DLQ and RedrivePolicy lines (the first proof that the glibc `aws_signing_helper` runs on distroless/base-debian12); then one round trip in the agent log. Rollback: `enabled: false`.
- **Before GitOps against a GitHub Enterprise:** error text no longer carries the GitHub host (done). Still open: a malformed GitOps message gets no reply; replies > 256 KiB; no GitOps-only mode in `cmd/worker` (`worker.Run` supports a nil bridge, `cmd` always builds it).
- **mcp-server dev pin:** bumping it to the current sha is safe (final review). After a bump, check one investigation's `/mcp` calls and a Jaeger trace with `devops-mcp-server` child spans and no `?query=`.

## Agent LLM layer (phase 3b)
**3b done 2026-12-10** (nightjar 240e97c..1c6bd28). Nothing is wired into a binary yet. The packages:
- `pkg/llm` (agent wire options);
- `internal/agent/llm`: registry, router, health, failure, mask, scrub, factory;
- `internal/agent/llm/backend`: claude, openai, private;
- `internal/agent/usage`;
- `pkg/db/dbtest`, which DB tests use. Under `CI` it fails rather than skipping.

Carried forward:
- **3c:**
  - Import `TextToolCalls`, `NamesToolOnly` and `SerializedBlocks` from `internal/agent/llm`. Never copy the regexes.
  - Call `usage.Record` with `go`, once per LLM round.
  - Wrap every investigation in `llm.WithRoute`.
  - The correlation id must be the Slack thread id (it becomes the private-llm `traceId`).
  - The investigation deadline must exceed backend timeouts (SQS 240 s), or a hung backend is never counted against health.
  - The context budget reads `RouterRegistry` + `Spec.Kind/ContextTokens/MaxTokens` + `cfg.LLM.MaxTokens`.
  - Add a shared JS-whitespace helper before a fourth copy appears (there are copies in llm/jsnum.go, cluster/scope.go and mcpserver/redact.go).
- **3d:** make the `UserFacingError` tests exact strings before they post to Slack.
- **3e/3f:** run ONE `sqsrpc.Dispatcher` on `SQS_RESPONSE_QUEUE_NAME`, shared by every private-llm backend AND the GitOps client. `cmd/agent` owns its `Shutdown`. Wire `NewClient(cfg, BuildDeps{HTTP, Dispatcher, Getenv: os.Getenv})`.
- **Deferred minors** (not needed before 3c):
  - the Claude `AnthropicRetries=2` path is untested;
  - the 500-rune body cut happens before scrub (a straddling key keeps its prefix in logs);
  - the private-llm logs "request" before the send;
  - `deep()` turns ints in typed containers into float64.
- Router parity quirk (TS, kept): with `descend=credit`, when every heavy backend is cooling off for a non-credit reason and a light lane exists, a heavy call asks no backend (`Usable` counts the descent lane, so heavy ones are skipped and the descent rule is blocked).
- TS `sanitizeForWire` (lone UTF-16 surrogates -> U+FFFD) is deliberately not ported: a Go string cannot hold one. The JSON decoder turns `\ud83d` into U+FFFD and the encoder repairs invalid UTF-8 (a byte-cut emoji); pinned by `TestNoLoneSurrogateReachesTheWire`.
- The worker's Anthropic request body key order is now system, tools, messages (values unchanged; TS worker had messages before tools).
- Under `KeepThinking` the agent normalises Claude's stop_reason to end_turn/tool_use/max_tokens where TS passed the raw value. Nothing in TS reads pause_turn/refusal/stop_sequence; on `refusal` TS kept calling until the iteration ceiling, Go settles.
- `KeepReasoning` (agent only) gates parsing `reasoning_content`; the worker's reasoning-only length reply must stay `content:[]` so `IsEmptyTokenExhaustion` retries.
- The Go worker now echoes `reasoning_content` from incoming history on the OpenAI path (the TS worker never did); allowed by the 3b plan.
- Deliberate divergence from TS: `terminalRe` matches `\b401\b|\b403\b` (TS has bare `401|403`, so a UUID requestId in a timeout text benches a backend for 30 min ~1.5% of the time). TS is frozen and keeps the bug.
- `NewClient` takes SQS settings, MAX_TOKENS and effort from `cfg` only (deps: HTTP, Dispatcher, Getenv) and returns a boot error for a private-llm backend with no Dispatcher. `usage.Record`/`LinkToIncident` are synchronous but bounded (5 s, detached from cancellation); 3c calls `Record` with `go`.
