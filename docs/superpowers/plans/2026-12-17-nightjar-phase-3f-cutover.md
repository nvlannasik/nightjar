# Nightjar phase 3f (wiring and cutover) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Wire the 3a–3e packages into `cmd/agent`, add the `/vm/*` API, host-watch and `/health`, ship the `nightjar-agent` image, and cut the dev cluster's agent over from TypeScript to Go. That meets the spec's phase-3 criterion: "every replay case passes; Slack, Alertmanager, vm-agent and digest work in the cluster".

**Architecture:**
- `cmd/agent/main.go` stays thin: load config, then build the dependencies, then run.
- An `internal/agent/app` package does the composition in testable steps:
  - `Build(ctx, cfg, ext) (*Agent, error)`;
  - `(*Agent).Run(ctx)`;
  - `(*Agent).Shutdown(ctx)`, which follows the ordered shutdown.
- Each step consumes the constructors the earlier sub-plans built.
- New HTTP surfaces sit in their own packages:
  - `internal/agent/vm/http` for `/vm/*`;
  - `internal/agent/vm/watch` for host-watch;
  - `internal/agent/app/http.go` for `/alert` (the intake webhook) and `/health`.
- **Out of scope (owner decision, 2026-12-17):** the dashboard data API (`api/openapi.yaml` plus the loaders), the Go bench runner, and replay `tools` mode, export and candidates. They move to phase 4 with the React dashboard. The Go agent serves no HTML, and the dashboard gap between cutover and phase 4 is accepted (owner, 2026-12-09).

**Tech Stack:** Go 1.27, `net/http`, pgx, Valkey, `pkg/{sqsrpc,slackx,aws,telemetry,logger}`, and the 3a–3e packages. The image is distroless/base-debian12, the same as the worker, because `aws_signing_helper` needs glibc. It is deployed through the umbrella chart `devops-ai-stack` and the GitOps repo.

**Spec:**
- `nightjar/docs/2026-12-05-go-rewrite-design.md`, in particular §9 (cutover) and §11 (deployment).
- Roadmap `nightjar/docs/superpowers/plans/2026-12-09-nightjar-phase-3-roadmap.md`, its cutover strategy.
- Carries in `nightjar/docs/MEMORY_BANK.md`: the "→ 3f" lines of 3a, 3b, 3c, 3d and 3e. The 3e section holds the wiring and shutdown checklist this plan follows.
- Behaviour source in `devops-ai-agent/`:
  - `index.ts`;
  - `src/app/{index,vm-routes,host-watch}.ts`;
  - `src/agent/vm/silence.ts`;
  - the `healthCheck` and `initialize` methods of `src/agent/index.ts`.

## Global Constraints

- **Phase 0–3e constraints still hold:**
  - imports flow `cmd/*` → `internal/*` → `pkg/*`, enforced by depguard;
  - files are ≤ 300 lines target, 400 hard limit;
  - funlen 60/40, gocognit 20, slog JSON;
  - commit and push to main as soon as a task is green;
  - CI must pass `-race`, Postgres 16 and `CI=true` before a task is reported.
- **Env vars keep their names, defaults and meanings.** The chart and GitOps already set every variable the TS agent reads, and `internal/agent/config` loads them. The one 3e addition is `GITOPS_MODE`, defaulting to `worker`. No other new variable unless a task names it.
- **Postgres and Valkey are shared with the TS agent during a rollout.**
  - The Go agent runs the same migrations, 001–027, unchanged.
  - Rollback is an image swap back to the TS tag.
- **Every 3a–3e carry for 3f is binding.** These include:
  - one shared `sqsrpc.Dispatcher`, used by both the private-llm backends and the GitOps client;
  - `Investigator.Init` after MCP connects;
  - `Recorder.Drain` at shutdown;
  - `gitops.New` with `HistorySource`/`LocateSource` only when the client is non-nil;
  - `vm.WithTools` as the outermost wrapper, and the SAME tools passed to the loop and the remediator;
  - `remediation.Deps.ToolTimeout`, fed from `cfg.MCP.ToolTimeout`;
  - `WorkerDeps.InvestigationTimeout`;
  - `approval.Flow` as Proposer and OnAction;
  - `approval.Recaller`;
  - `intake.NewReformatter`;
  - `CutNotifier.Forget = r.Forget`;
  - the 3d build order and the 3e shutdown order.
- **Live operations.**
  - Tests never write to the real cluster, Slack or GitHub; they use fakes only.
  - The cutover task (Task 9) is the only one that touches the cluster. It works through GitOps (commit, push, Flux reconcile).
  - The agent's replica count is the owner's call, currently 1. Do not change it.

## Review Focus

1. **SIGTERM while an investigation, an approved write and a poll tick are all in flight.**
   - Every piece either finishes within the shutdown deadline or leaves a recoverable state:
     - a resume job for the investigation;
     - an `executing` row the sweeper resolves for the write;
     - a check row still due for the tick.
   - Clients close only after the work using them has stopped.
   - Pinned in Task 5 (`TestShutdownOrderNeverClosesUnderLiveWork`).
2. **A required dependency missing at boot**, for example no Postgres, no Valkey, a GitOps worker with no dispatcher, or a Slack token unset.
   - The agent fails boot with a message naming the missing piece, or runs the documented TS fallback.
   - It never starts half-wired and panics on the first alert.
   - Pinned in Task 4 (`TestBuildRefusesHalfWiring`).
3. **The vm-agent API facing the internet** (public `/vm/` through Cloudflare).
   - A wrong token is rejected in constant time.
   - An oversized or malformed body is refused without a crash.
   - One VM cannot claim or finish another VM's action.
   - Pinned in Task 2 (`TestVMAPIAuthAndIsolation`).
4. **A remediation write cut by a SIGKILL past the grace period.**
   - The row stuck in `executing` is resolved by the sweeper after a bound, with a thread note.
   - It is never re-run and never left forever.
   - Pinned in Task 1 (`TestStuckExecutingIsSweptOnce`).
5. **The cutover itself.**
   - The Go agent answers a real alert, a mention and a heartbeat in dev.
   - A rollback to the TS image restores service with no DB change.
   - Pinned by the Task 9 verification checklist.

---

### Task 1: Carried 3d/3e fixes the wiring depends on

**Files:** Modify `internal/agent/intake/router.go`, `internal/agent/intake/correlate.go` and `internal/agent/intake/resolve.go`, `internal/agent/digest/collect.go`, and `internal/agent/remediation/poller.go` and `internal/agent/remediation/store.go`. Add tests.

**Interfaces:**
- `intake.New` validates its documented required dependencies and panics with the missing name, as `slackapp.New` does.
- `followUp` and `postResolved` log a warn line when they start after `Draining()`.
- The digest's `Deps.Incidents` and `Deps.Tools` are nil-safe: a missing source is listed under ❔ *Not read*.
- `remediation.Store.SweepExecuting(ctx, olderThan time.Duration) ([]Swept, error)` is one `UPDATE … WHERE status='executing' AND executed_at < now() - $1 RETURNING …`. It marks each row `failed` with the result `outcome unknown — the agent restarted while this ran; check the target before retrying`.
- `RunDueChecks` returns the swept rows, and `approval.Flow`'s tick posts them into the card's thread with the TS-style note.
- The `olderThan` bound is 15 min. That is longer than any write bound: 45 s for a tool, 120 s for GitOps.

- [ ] **Step 1:** Write the tests:
  - `TestIntakeNewRefusesMissingDeps`;
  - `TestLateFollowUpIsLogged`;
  - `TestDigestNilSourcesAreNotRead`;
  - `TestStuckExecutingIsSweptOnce` (DB): two sweepers, one row, swept once, never re-executed, and one thread note.
- [ ] **Step 2:** RED, then implement, then GREEN.
- [ ] **Step 3:** Commit `fix(agent): wiring guards and the stuck-execution sweeper`.

### Task 2: The vm-agent HTTP API

**Files:** Create `internal/agent/vm/http/{routes,auth}.go` and tests.

**Interfaces:**
- **Consumes:**
  - `vm.Store`: `Heartbeat`, `Claim`, `Finish`;
  - `config.VM.Tokens` (name → token);
  - an `OnResult func(ctx, host string, id int64, remediationID *int64, result map[string]any)` hook, which Task 4 wires to post the VM's report into the card thread, as TS `postVmResult` does.
- **Produces:** `vmhttp.Routes(store, tokens, onResult) http.Handler`, serving:
  - `POST /vm/heartbeat` (204);
  - `POST /vm/actions/claim` (200 with JSON, or 204);
  - `POST /vm/actions/{id}/result` (204, or the TS status codes).
- Behaviour copies TS `vm-routes.ts` exactly:
  - **Auth:** Bearer token compared in constant time over sha256 digests; the token's NAME is the caller, never the body.
  - **Payload limits:**
    - the snapshot is capped at 64 KiB of JSON and dropped when larger;
    - the place names `cluster` and `node` must match `^[a-z0-9][a-z0-9.-]{0,62}$`, else they read as nil;
    - units are filtered to strings;
    - the status must be one of `succeeded|failed|refused`.
  - **Errors:** a 401 has no body; a store error is a 500 with a warn log.
  - **Body size:** a request body limit, following the agent's TS `express.json()` default of 100 kB.

- [ ] **Step 1:** Port the TS `vm-routes.test.ts` cases, using `httptest` and a fake store.
- [ ] **Step 2:** Add `TestVMAPIAuthAndIsolation` (Review Focus 3):
  - a wrong, missing or malformed token gets a 401 with no body;
  - VM A's token cannot finish VM B's action, because `Finish` is scoped to the host;
  - an oversized body is refused;
  - a malformed JSON body gets TS's status;
  - a snapshot over 64 KiB is dropped and the heartbeat still succeeds.
- [ ] **Step 3:** RED, then implement, then GREEN. Commit `feat(agent): vm-agent http api`.

### Task 3: Host-watch

**Files:** Create `internal/agent/vm/watch/{watch,silence}.go` and tests.

**Interfaces:**
- **Ports:**
  - TS `app/host-watch.ts`, the tick and its claims;
  - TS `src/agent/vm/silence.ts`, the texts: etcd quorum read from the hosts' own snapshots, hosts silent within 2 min of each other pointing at shared infrastructure, every host silent pointing at the path to `/vm/`.
- **Run rules:**
  - Every minute, under `slack.Guard`.
  - Off when `HOST_WATCH_ENABLED=false`, when there is no Postgres, no `VM_AGENT_TOKENS` or no `SLACK_ALERT_CHANNEL`. Each case logs TS's exact line.
  - No silence is called for the first threshold + 1 min after the process starts.
  - Recoveries are processed before silences.
  - A failed post gives the claims back (`UnclaimSilent`).
- **Produces:** `watch.New(store, poster, cfg).Run(ctx)`.

- [ ] **Step 1:** Port `silence.test.ts` with TS goldens: every text, the quorum cases, and all hosts silent. Use exact counts and a raw comparison. Add `TestHostWatchClaimsOnceAndGivesBackOnFailedPost` against a DB fake.
- [ ] **Step 2:** RED, then implement, then GREEN. Commit `feat(agent): host-watch`.

### Task 4: `internal/agent/app` — build and HTTP

**Files:** Create `internal/agent/app/{build,deps,http,health,loops}.go` and tests.

**Interfaces:**
- **Produces:** `app.Build(ctx, cfg config.Config, ext External) (*Agent, error)`.
  - `External` is what the binary injects: the AWS SQS client factory, the HTTP clients, the Slack client and `os.Getenv`. Tests pass fakes.
  - Build order follows the 3d checklist plus 3e's.
- **Build steps:**
  1. **Data stores.**
     - The pool, running migrations at startup, as TS does.
     - The cache: Valkey, or the TS no-Valkey fallback.
  2. **MCP and LLM.**
     - MCP clients (HTTP plus the SQS bridges via `cluster.NewMCP`'s `bridgeFor`), then the cluster router.
     - ONE `sqsrpc.Dispatcher` on `SQS_RESPONSE_QUEUE_NAME`, created when any private-llm backend or GitOps worker mode needs it.
     - The LLM router through `NewClient(cfg, BuildDeps{HTTP, Dispatcher, Getenv})`, then masked, then instrumented once.
  3. **Recording and investigation.**
     - The trace recorder and store.
     - The investigator, with `Init(ctx)` called after MCP connects.
  4. **The remaining components.**
     - The 3d components: incidents, intake, slackapp, digest.
     - The 3e components: `gitops.New`, `vm.WithTools` (outermost, only when tokens are set), `remediation.New`, `approval.Flow`, `Reformatter`, `Recaller`.
     - The vm HTTP API and host-watch.
- **Produces:** `app.Handler()`, serving:
  - `POST /alert`: the intake webhook, with auth and the 100 kB cap from 3d;
  - `GET /health`: TS's shape `{ok, mode, checks}`, and 503 when a dependency check fails;
  - `/vm/*`: only when tokens are set.
- **Produces:** the loops `(*Agent).Run(ctx)`:
  - the Slack socket client;
  - the intake Resumer;
  - `approval.Flow.Poll`, whose tick also runs incident reconcile (post + dedup clear) and `trace.Store.Prune`. That completes TS's verification tick.
  - the digest scheduler;
  - host-watch;
  - the HTTP server on `PORT` (3000).

  Each loop is started only when TS would start it, with TS's log lines.
- **Required dependencies:** `Build` fails with a message naming the missing piece, for example Postgres, Valkey, a Slack token, or GitOps worker mode without a dispatcher, unless TS ran a documented fallback.

- [ ] **Step 1:** Write the tests:
  - `TestBuildRefusesHalfWiring` (Review Focus 2): one case per required dependency, each with the expected message, never a panic.
  - `TestBuildSharesOneDispatcherAndOneToolChain`: the private-llm backend and the GitOps client hold the same dispatcher, and the loop and the remediator hold the same `tools`.
  - `TestHealthShapeAndStatus`: TS's JSON shape for an ok state and a failing state.
  - `TestAlertRouteIsTheIntakeWebhook`.
- [ ] **Step 2:** RED, then implement, then GREEN. Commit `feat(agent): composition, http and loops`.

### Task 5: Shutdown, and `cmd/agent`

**Files:**
- Create `internal/agent/app/shutdown.go` and `cmd/agent/main.go`.
- Modify `.golangci.yml` only if `cmd/agent` needs the same exclusions as the other `cmd/*`.

**Interfaces:**
- `(*Agent).Shutdown(ctx)` follows the 3e SIGTERM order:
  1. set `stopping`; cancel the run, resume and poll contexts; do not wait for the Slack `Run`;
  2. stop the HTTP server;
  3. `WaitRouting` (bounded);
  4. `Drain(40s)`, then `Notify`;
  5. wait on `r.Wait()`, `app.Wait()` and the loops;
  6. `rec.Drain()`;
  7. `Dispatcher.Shutdown()`;
  8. close the MCP clients;
  9. close the cache;
  10. close the pool.
- The whole shutdown runs under ONE deadline, `SHUTDOWN_DEADLINE`, derived as the pod's grace period minus 10 s. Use the chart's `terminationGracePeriodSeconds`, passed through an env var the chart already sets if one exists; otherwise hardcode a constant with a comment. Work still running at the deadline is abandoned. It recovers through the resume queue for investigations and the Task 1 sweeper for writes.
- `cmd/agent/main.go` is wiring only: config, logger, telemetry, `app.Build`, `Run`, then SIGTERM → `Shutdown`. Model it on `cmd/worker`'s main.

- [ ] **Step 1:** Write `TestShutdownOrderNeverClosesUnderLiveWork` (Review Focus 1). Use fakes that record close and finish order.
  - An investigation that is mid-flight gets cut and leaves a resume job.
  - An approved write finishes before the dispatcher or pool closes.
  - A poll tick finishes or abandons cleanly.
  - Nothing closes a client while work that uses it is still running.
  - The deadline is honoured.
- [ ] **Step 2:** RED, then implement, then GREEN. Commit `feat(agent): ordered shutdown and cmd/agent`.

### Task 6: The image

**Files:** Modify `build/Dockerfile` (add an `agent` target) and the CI workflow (publish `nvlannasik/nightjar-agent`).

**Interfaces:**
- The `agent` target is distroless/base-debian12:nonroot plus `aws_signing_helper`, the same layout as the `worker` target, because Roles Anywhere needs glibc. The prompts and replay cases are embedded, so there are no extra files.
- CI builds linux/amd64+arm64 and pushes `:sha-<short>` and `:latest`, the same as mcp-server and worker.

- [ ] **Step 1:** Add the target and the CI job. Check locally with `go build ./cmd/agent`. The image itself builds in CI; there is no local docker.
- [ ] **Step 2:** Commit `build: nightjar-agent image`, push, and confirm the CI image job published both architectures.

### Task 7: Chart

**Files:** In `devops-ai-helm-charts/charts/devops-ai-stack` (its own repo): the agent values, templates and `_validate.tpl` if needed, `Chart.yaml` version, and README/NOTES.

**Interfaces:**
- The Go image needs:
  - the dashboard container/port disabled, since the Go agent serves no HTML; the `dashboard.enabled`-style switch defaults off for the Go image;
  - `GITOPS_MODE` rendered when it is set;
  - `terminationGracePeriodSeconds` sized for the shutdown budget. **Ruling:** 120 s. The drain takes 40 s, an approved MCP write up to 45+15+30 s, and the deadline leaves 10 s. A GitOps PR (up to 165 s) past the deadline is swept by Task 1. The ruling is recorded in the plan; the owner may raise the value.
- Keep the TS defaults so the TS image still renders, for rollback.
- Bump the chart version, then run `helm lint` and `helm template` with both images.

- [ ] **Step 1:** Make the changes. `helm template` must render cleanly for the TS values and for the Go values, and `_validate.tpl` must still catch the cross-service mismatches.
- [ ] **Step 2:** Commit, tag the chart release the way the repo does (check its release workflow), push.

### Task 8: GitOps values for the Go agent (prepared, not merged)

**Files:** In `gitops-devops-ai-manifest`: the `devops-ai-stack` release values for dev, `apps/dev/applications/devops-ai-stack/release.yaml`.

**Interfaces:**
- The agent image repository becomes `nvlannasik/nightjar-agent`, pinned to a `sha-<short>` tag, never `latest`. This follows the mcp-server cutover pattern (owner, 2026-12-06).
- Bump the chart version.
- Add a commented rollback line naming the TS repository and tag.
- Never commit an email or personal details to this public repo.

- [ ] **Step 1:** Prepare the change on a branch, or as a commit staged locally but not pushed. It is merged in Task 9.
- [ ] **Step 2:** Run `kustomize build`, or the repo's own validation, on the dev overlay.

### Task 9: Cutover in dev and live verification

**Files:** None in code. This task operates GitOps and the cluster, read-only except for the GitOps merge. Record the results in `docs/MEMORY_BANK.md`.

**Steps:**
- [ ] **Step 1: Pre-flight.**
  - Confirm CI is green at the pinned sha.
  - Confirm replay passes 6/6 at that sha.
  - Note the current TS tag, which is the rollback target.
- [ ] **Step 2: Merge and roll out.** Merge the Task 8 change and reconcile Flux. Watch the rollout, keeping replicas as they are (owner's call).
- [ ] **Step 3: Live checks.** Run read-only checks and record each result:
  - boot logs: migrations, MCP connected, the investigator `Init`, Slack socket connected, the loops started;
  - `/health` returns 200;
  - Alertmanager: one real or test alert produces an investigation and an RCA card in Slack. Use an existing sample-app fault knob only if the owner allows; otherwise wait for a natural alert;
  - a mention in a thread gets an answer;
  - vm-agent heartbeats arrive from the nodes, and `node_host_snapshot` answers;
  - a remediation card posts on an RCA that offers one. Do NOT click Approve unless the owner asks;
  - the digest posts at `DIGEST_TIME`, or `@agent digest` answers in a thread;
  - a two-table card, `learn` and ✅ (the 3d carry).
- [ ] **Step 4: Rollback drill (documented, not executed unless a check fails).** Revert the GitOps commit and reconcile; the TS image comes back on the same DB.
- [ ] **Step 5: Write up.** Record in `docs/MEMORY_BANK.md` the cutover time, the pinned sha, each check's result, and anything the live run showed that the tests did not.

---

Carried out of 3f to phase 4:
- the dashboard data API (`api/openapi.yaml` plus handlers from the TS loaders, each DB acquire with a ctx deadline);
- the Go bench runner;
- replay `tools` mode, export and candidates;
- a recorded replay case that ends in a card.
