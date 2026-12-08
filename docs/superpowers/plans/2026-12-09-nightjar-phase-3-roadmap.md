# Nightjar phase 3 (agent in Go) — roadmap

Phase 3 replaces `devops-ai-agent` (TypeScript, ≈ 22.5k lines of agent code + 194 test files) with
`cmd/agent`. It is too large for one plan, so it is split into six sub-plans. Each one ends in code
that is tested on its own (unit tests, TS-derived goldens, the offline replay cases); only the last
one touches the cluster.

**Spec:** `nightjar/docs/2026-12-05-go-rewrite-design.md` — phase 3 is done when "every replay case
passes; Slack, Alertmanager, vm-agent and digest work in the cluster".

## What phase 3 does NOT port

- **The server-rendered dashboard** (`src/dashboard/`, 13.1k lines of HTML rendering). The spec
  replaces it with `api/openapi.yaml` served by the Go agent (sub-plan 3f) and the React
  `nightjar-dashboard` (phase 4). The agent ports the dashboard's *data* (the loaders), not its pages.
- `DASHBOARD_PASSWORD` login (replaced by the user/member login, later).
- Valkey contents across the cutover (spec 11a). Key names stay the same.

## Sub-plans, in order

| # | Sub-plan | TS it replaces (lines) | Ends with |
|---|---|---|---|
| 3a | **Foundations** — config, Postgres + the 27 migrations unchanged, Valkey, conversation memory, thread lock, in-flight/resume, MCP clients (HTTP + SQS bridge), cluster registry/router/PromQL scoping | config, db, memory, threadlock, inflight, mcp, cluster (≈ 2.2k) | packages with TS-ported tests; migrations proven against a real Postgres in CI |
| 3b | **LLM layer** — backend registry (`LLM_BACKEND_N_*`), router (up-only failover, `descend`), failure classification, identifier masking, sanitize, pricing/usage, the SQS LLM client (shared response queue routed by requestId), `reasoning` on `ContentBlock`, `max_tokens` auto-detect | agent/llm, usage (≈ 1.6k) | a router that passes the TS router/failure/mask tests |
| 3c | **Investigation core** — context budget + compaction, skills loader (+ the shipped `prompts/`), the loop (runner, control, answer gates), the guards, sub-agent delegation, trace recorder, **replay harness** | loop, context, skills, prompts, guards, subagent, trace, replay (≈ 4.5k) | **every replay case passes** offline (the spec's phase gate) |
| 3d | **Incidents, alerts, Slack** — incident memory (Postgres), correlation, dedup/flap/recurrence, alert webhook, Slack socket-mode app (mentions, RCA blocks, cards UI), postmortem, feedback, changes timeline, onboarding, digest | incidents, correlation, dedup, app, utils/slack, postmortem, feedback, changes, onboarding, digest (≈ 7k) | handlers tested with fake Slack/Alertmanager; Block Kit output equal to TS's |
| 3e | **Remediation** — proposal + the gate chain, approval flow, executor, verification, GitOps PR flow (in-process `internal/gitops` **or** the worker over SQS — one config choice), VM actions | remediation, gitops, vm (≈ 6k) | every gate's TS tests ported; `refusalFor` chain equal on recorded proposals |
| 3f | **API, bench, cutover** — vm-agent HTTP API + host watch, `api/openapi.yaml` + handlers for the dashboard's data, bench runner, `cmd/agent` wiring, image, **cutover** | app/vm-routes, host-watch, dashboard loaders, bench (≈ 3k) | the Go agent live in dev |

3b–3e depend on 3a; 3c depends on 3b; 3d and 3e depend on 3c. 3d and 3e can overlap.

## Cutover strategy (decided now, executed in 3f)

- **One cutover, at the end.** The Slack socket connection, the Alertmanager webhook, the
  `/vm/*` API and the scheduled jobs all live in one process; a half-Go agent cannot run beside the
  TS one on the same Slack app (Slack spreads events across connections, it does not mirror them).
- **Rollback is an image swap.** The Go agent runs the same `migrations/001…027` and adds none in
  phase 3, so a database written by either implementation is readable by the other.
- **Before cutover:** every replay case passes; the TS bench's last results are the reference for
  the one bench run after phase 4 (spec §10, owner 2026-12-05).
- **Open for the owner before 3f:** the dashboard. The Go agent serves no HTML. Either accept no
  dashboard between the agent cutover and phase 4 (dev cluster, downtime accepted), or build phase 4
  against the 3f API before cutting over.

## Rules every sub-plan inherits

- Phase 0–2 global constraints (module, import direction incl. depguard, file ≤ 400 / target 300,
  funlen 60/40, gocognit 20, slog JSON, no `utils`).
- **Every env var keeps its name, default and meaning** (spec §3; the agent's are in
  `devops-ai-agent/src/config/index.ts` and `src/agent/llm/registry.ts`).
- **Behaviour is ported with its tests** (spec §10): a guard without its tests is not done; expected
  values come from running the TS code on the same fixtures (a scratch generator, never committed).
- Every "gotcha" in `devops-ai-agent/CLAUDE.md` and `MEMORY_BANK.md` is either kept as behaviour with
  its test, or dropped with a written reason in `nightjar/docs/MEMORY_BANK.md` (spec 11a).
- Carry-overs from phases 1–2: `ContentBlock` gains an omitempty `reasoning` field (3b); GitOps runs
  in-process for public GitHub or via the worker for a private GitHub Enterprise (3e); the
  `k8s_find_by_name` hint sentence and the Loki `noLogLines` marker stay exact (3c guards).
