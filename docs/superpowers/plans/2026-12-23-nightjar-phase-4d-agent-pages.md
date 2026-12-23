# Nightjar Phase 4d: Agent Pages and People Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The dashboard shows what the agent itself is: what it remembers, what it is told, what its harness decided, how it scored, and who may use it. With these pages every page of the TypeScript dashboard has its Go-backed replacement, and phase 4 is done.

**Architecture:** Thirteen read endpoints join `api/openapi.yaml`. Alert memory and the harness read Postgres; conversations read Valkey; context, prompt, skills and people read the running process; the benchmark reads a history file built into the image. The SPA renders them with the components of 4b.

**Tech Stack:** as 4b.

**Spec:** `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md` (§5.2, §5.3 roles, §6 item 4, §8, §9). Approved 2026-12-21; the owner asked for the whole phase to be finished on 2026-12-22.

**The porting source** is the frozen TypeScript dashboard, `../devops-ai-agent/src/dashboard/` (read-only; called **TS** below): `memory-views.ts`, `context.ts`, `agent-views.ts`, `harness-views.ts`, `bench.ts`, `bench-views.ts`, `people-views.ts`, the matching loaders in `queries.ts` (`memoryKeys`, `memoryKey`, `threadIncidents`, `harness`, `harnessGate`, `trace`, `feedback`, `replayCandidates`, `people`) and routes in `server.ts`. Where a step says "as TS `x`", that function's behaviour and copy are the requirement, and its tests are ported with it. Its `CLAUDE.md` holds the reasons.

## Decisions this plan makes

| # | Decision | Why |
|---|---|---|
| F1 | A conversation's tool results leave the agent as a size and a first line of at most 160 characters, and a tool call's input as at most 300. The cut is in Go. | TS cut while rendering; now the data crosses the network, and a result is raw cluster output. |
| F2 | A thread that holds no conversation any more is a 200 with `held: false`, and still names its incident. | TS shows a page for it, with the incident and the trace. |
| F3 | `/traces/{ts}` returns the stored events whole, to `developer` only, and refuses with 413 `trace_too_large` past 16 MB of payload, measured before it is read. | It is the export source for replay. One trace can hold hundreds of 512 KB results, and the agent has 512 Mi. |
| F4 | The access policy (who may approve, who may mention, who is paged) is computed in Go, by the functions the Slack handlers use. | It is a claim about the system; TS had it in the view beside a comment asking to keep the two in step. |
| F5 | The benchmark history moves to `nightjar/bench/results/history.jsonl`, embedded by a package `bench`. The arithmetic (by case, by configuration, thrown attempts) is Go. | The Go bench runner, the next sub-project, will append to that file; one owner for its rules. |
| F6 | Recall on an alert key's page is the agent's own recall, called on the API's pool. | As TS: a second implementation would drift on the one page that claims "this is what the model reads". |
| F7 | The rail gains the Agent group for `developer` and up (Alert memory, Conversations, Context, Harness, Benchmark) and People beside Users for `admin`. | The spec's roles table. |

## Global Constraints

The Global Constraints of the 4b plan (`2026-12-22-nightjar-phase-4b-monitor-pages.md`) apply unchanged, with these additions:

- **Roles:** `developer` for every operation of this plan except `getPeople`, which is `admin`.
- **Reads only.** Nothing here writes to Postgres, Valkey, Slack or a file. Valkey is walked with SCAN, never KEYS, and at most 100 threads are listed.
- **No secret in an answer.** People and context name their configuration fields one at a time. A Slack error is its code (`missing_scope`), never a token.
- Valkey and Slack reads have their own deadline of 3 s, inside the request's 10 s. A read that fails is said (503, or a named field where the rest of the page still stands), never shown as empty.

## Review Focus

1. **A key with no namespace.** `/memory/alert?name=X` (no `ns`) is the NULL-namespace key; `ns=` with an empty value is not. Lists, links and SQL (`IS NOT DISTINCT FROM`) keep them apart. Pinned in Tasks 1 and 4.
2. **Raw cluster output.** The second line of a tool result never reaches a browser on the conversation page. Pinned in Task 1, on the response body.
3. **Valkey down, or in-memory mode.** The conversations page says which, and never "No conversation is held". Pinned in Tasks 1 and 4.
4. **A `developer` opens `/people`, a `read_only` user opens `/harness`.** Forbidden page, no request loop, no rail entry. Pinned in Task 7.
5. **A gate name or skill name from the URL** that does not exist, or holds a slash or an escape: a not-found page, no query. Pinned in Tasks 2 and 3.

---

### Task 1: What the agent remembers

**Files (`nightjar`):**
- Modify: `api/openapi.yaml` (all thirteen operations), `internal/agent/api/gen/*`, `internal/agent/api/{routes,roles,deps,server}.go`, `internal/agent/app/build.go`
- Create: `internal/agent/incidents/memory_keys.go`, `internal/agent/api/{memory,threads}.go`
- Test: beside each

**Interfaces — produces:**

```go
// package incidents
type KeyFilter struct { Alertname, Namespace *string; Page int }
type KeyRow struct { Alertname string; Namespace *string; RCAs, Learned, Remediations, Recovered, Worse int; LastSeen time.Time }
type KeyPage struct { Rows []KeyRow; Total int; HasMore bool }
func (s *Store) MemoryKeys(ctx context.Context, f KeyFilter) (KeyPage, error)          // top-level incidents only, PageSize a page
type KeyDetail struct { Learned []LearnedRow; RCAs []RCARow; Remediations []KeyRemediation } // 20 each, newest first
func (s *Store) MemoryKey(ctx context.Context, alertname string, namespace *string) (KeyDetail, error)
type ThreadIncident struct { ID int64; Alertname string; Severity *string; Resolved bool }
func (s *Store) ThreadIncidents(ctx context.Context, threads []string) (map[string]ThreadIncident, error)
```

**The contract** (shape, not YAML; `?` = nullable; every property required; shared shapes are named schemas; `Person` is 4b's):

```text
/memory/alerts:           get: listMemoryKeys     query alertname, namespace, page   → {items: [MemoryKey], total: int, has_more: bool}
/memory/alerts/key:       get: getMemoryKey       query name (required), ns           → MemoryKeyDetail
/memory/threads:          get: listThreads                                            → {items: [ThreadSummary], in_memory: bool}
/memory/threads/{ts}:     get: getThread                                              → Thread
/agent/context:           get: getAgentContext                                        → AgentContext
/agent/prompt:            get: getAgentPrompt                                         → {body, lines, chars, tokens: int}
/agent/skills/{name}:     get: getAgentSkill                                          → Skill
/harness:                 get: getHarness                                             → Harness
/harness/gates/{name}:    get: getHarnessGate                                         → HarnessGate
/traces/{ts}:             get: getTrace                                               → Trace
/replay/candidates:       get: listReplayCandidates  query days (1–90, default 30)    → {days: int, items: [ReplayCandidate]}
/bench/history:           get: getBenchHistory                                        → BenchHistory
/people:                  get: getPeople                                              → People

MemoryKey:        {alertname, namespace?, rcas, learned, remediations, recovered, worse: int, last_seen: date-time}
MemoryKeyDetail:  {alertname, namespace?, recall?: {incidents: string, remediations: string},      # null: recall could not be read
                   learned: [{incident_id: int64, by?: Person, confirmed_root_cause?, action_taken?, outcome?, created_at}],
                   rcas: [{incident_id: int64, created_at, severity?, confidence?, root_cause?}],
                   remediations: [{incident_id: int64, summary, status, verdict?, created_at}]}
ThreadIncident:   {id: int64, alertname, severity?, resolved: bool}
ThreadSummary:    {thread_ts, messages: int, ttl_seconds?: int, rca_sent: bool, skills: [string], incident?: ThreadIncident}
Thread:           {thread_ts, held: bool, incident?: ThreadIncident, ttl_seconds?: int, rca_sent: bool, skills: [string],
                   messages: [{role: [user, agent, tool], texts: [string], calls: [{name, input}], results: [{size: int, first_line}], other: [string]}]}
SkillSummary:     {name, description, when, always: bool, chars: int}
Skill:            SkillSummary's fields + {body, max_chars: int}
AgentContext:     {core: {lines, chars, tokens: int, sections: [string]}, skills: [SkillSummary], skill_max_chars: int,
                   backends: [{name, model, window, reserve, core, tools, available: int}], effective: {backend, available: int}, tools_error?}
Harness:          {runs_7d, runs_30d: int, gates: [{name, outcome, d7, d30: int}], llm: [{backend, calls: int, p50_ms, p95_ms: int}]}
HarnessGate:      {name, daily: [{day, count: int}], events: [{thread_ts, outcome, detail, created_at, incident_id?: int64}]}
Trace:            {thread_ts, events: [{thread_ts, seq: int, kind, name?, outcome?, payload: object, created_at}], feedback: [{confirmed_root_cause?, action_taken?, outcome?}]}
ReplayCandidate:  {incident_id: int64, thread_ts, alertname, namespace?, created_at, confirmed, rejected, not_fixed: bool, gates: [string]}
BenchRun:         {at, sha?, provider?, backends?, max_tokens?: int, cases, attempts: int, pass_1, pass_k, pass_hat_k: double,
                   axes: [{name, passed, seen: int}], marks: map of case → string, failures: [{case, attempt: int, reasons: [string], thrown: bool}], filter?}
BenchHistory:     {runs: [BenchRun], by_case: [{id, passed, attempts, runs, excluded: int}],
                   by_config: [{backends, provider?, runs, passed, attempts, clean_runs: int, last_at}]}
People:           {policy: {approve: Rule, mention: Rule, paged: Rule}, names_error?,
                   members: [{id, name?, handle?, title?, deactivated, on_call, approver, allowed, listed: bool, approved, rejected: int, last_approval?}]}
Rule:             {open: bool, count: int, via_on_call: bool, setting}   # setting: the environment variable that closes it
```

- [ ] **Step 1: The contract** with all thirteen operations, regenerated; the nine of Tasks 2 and 3 answer 501 for now. Routes, roles and the role test gain them.
- [ ] **Step 2: Write the failing store tests** from TS `queries.test.ts`: a child incident is not a memory; the NULL-namespace key is its own row and its own detail; a remediation counts once it ran (`succeeded`/`failed`) and not while proposed; learned first, then last seen; paging as 4b's list (page past the end reports the true total); two incidents opened in one thread give the first.
- [ ] **Step 3: Implement** them on `db.ReadOnly` where two statements must agree.
- [ ] **Step 4: Write the failing handler tests:**
  - `getMemoryKey`: no `ns` → NULL; `ns=` → 422 `invalid_filter`; a name over 200 bytes → 422; recall failing → `recall: null` and the rest answered; the recall text is what `incidents.RecallIncidents` and `remediation.Recall` return for the same labels.
  - `listThreads`: at most 100, newest first, each with its incident; Valkey failing → 503; without Valkey `in_memory: true` and `ttl_seconds: null`.
  - `getThread`: a held thread's roles as TS `who()`; F1 on the response body, with a three-line result and a 2 KB input; F2; a `ts` not matching `^\d{1,12}\.\d{1,9}$` → 404 without a read.
- [ ] **Step 5: Implement and wire.** The conversation store is the agent's own (`a.mem`), looked up when called.
- [ ] **Step 6:** Lint, test, commit `feat(api): alert memory and conversations`, push, CI green.

---

### Task 2: What the agent is, how it scored, who may use it

**Files (`nightjar`):**
- Create: `bench/{embed.go,results/history.jsonl}`, `internal/agent/bench/history.go`, `internal/agent/api/{agentinfo,bench,people}.go`
- Modify: `internal/agent/people/directory.go`, `internal/agent/remediation/store_read.go` (or a file beside it), the Slack access checks (moved into functions both sides call), `internal/agent/api/deps.go`, `internal/agent/app/build.go`
- Test: beside each

**Interfaces — produces:**

```go
// package bench (nightjar/bench): var History []byte                       // go:embed results/history.jsonl
// package internal/agent/bench
func Parse(raw []byte) []Run                   // newest first; a malformed line is skipped and logged once
func ByCase(runs []Run) []CaseStat             // hardest first; thrown attempts excluded and counted
func ByConfig(runs []Run) []ConfigStat         // whole-suite runs only
// package people
type Profile struct { Name, Handle, Title string; Deactivated bool }
func (d *Directory) Profiles(ctx context.Context, ids []string) (map[string]Profile, string) // the first Slack error code, "" when none
type Policy struct { Approve, Mention, Paged Rule }
func PolicyOf(s config.Slack) Policy           // the Slack handlers' own rules (F4)
// package remediation
func (s *Store) DecisionsByUser(ctx context.Context) ([]Decisions, error)   // last 30 days, TS people()
```

- [ ] **Step 1: Context, prompt and skills, test first.** The prompt is the string this process sends (`prompts.Static`), the skills are the loaded registry, the budget is `budget`'s own (`WindowOf`, `ResolveBudget`, `EstimateTokens`): one test asserts that `effective.available` equals what the investigation loop computes at boot. `sections` are the prompt's `##` headings. An unknown skill name is 404; a name not matching `^[a-z0-9-]{1,128}$` is 404 without a lookup.
- [ ] **Step 2: The benchmark (F5).** Copy the history file byte for byte. Port `bench.test.ts` first: thrown attempts (`attempt threw:`) are excluded from rates and counted; a filtered run is in `by_case` and not in `by_config`; one bad line costs itself. `runs` holds the newest 20 as TS, and the two rankings read the same 20.
- [ ] **Step 3: People, test first:** the three rules (no approver list → the on-call list; no allow list → anyone; allowed ∪ on-call ∪ approvers may mention), used by the Slack handlers after the move with their own tests unchanged; a decider on no list has `listed: false`; a Slack failure gives ids, `names_error` and no missing member; `getPeople` is refused to a `developer`.
- [ ] **Step 4:** Lint, test, commit `feat(api): context, benchmark and people`, push, CI green.

---

### Task 3: What the harness did

**Files (`nightjar`):**
- Create: `internal/agent/trace/{harness,export}.go`, `internal/agent/incidents/replay_candidates.go`, `internal/agent/api/{harness,traces}.go`
- Modify: `internal/agent/api/deps.go`, `internal/agent/app/build.go`
- Test: beside each

**Interfaces — produces:** `trace.Store.Harness`, `.Gate`, `.Export`, `incidents.Store.ReplayCandidates`, with the contract's fields in Go.

- [ ] **Step 1: Write the failing store tests** from TS `queries.test.ts`: only production runs; a delegate's run is not an investigation; the LLM join reads the stored columns of migration 027 and never a payload; 30 daily buckets with zeros, UTC; a gate event names its top-level incident, never a merged child; candidates carry each signal and only threads with a trace.
- [ ] **Step 2: Implement.** Every statement against `agent_events` states in its comment which index serves it.
- [ ] **Step 3: The export (F3), test first:** events in id order, delegates included, at most 2,000; the size is summed in SQL first, and past 16 MB the answer is 413 and no payload is read; an unknown thread is 404 `not_found`; the feedback is the top-level incident's.
- [ ] **Step 4: Handlers:** a gate name outside `trace.GateNames` is 404 without a query; `days` outside 1–90 is 422. The harness is cached 60 s.
- [ ] **Step 5:** No operation answers 501. Lint, test, commit `feat(api): harness, traces and replay candidates`, push, CI green, image for both architectures.

---

### Task 4: Memory pages

**Files (`nightjar-dashboard`):**
- Create: `src/pages/{AlertMemory,AlertKey,Conversations,Conversation}.tsx`, `src/pages/memory/{Turn.tsx,keys.ts}`, `src/styles/memory.css`
- Modify: `api/{openapi.yaml,SOURCE}`, `src/api/{schema.d.ts,queries.ts}`, `src/app/{router,Shell,icons}.tsx`, `src/test/fixtures.ts`
- Test: beside the pages

**Interfaces — consumes:** 4b's atoms, `inlineMrkdwn`, `Pager`, `FilterForm`'s parts. **Produces:** `keyHref(alertname, namespace)`.

- [ ] **Step 1: Vendor the contract**, extend the fixtures.
- [ ] **Step 2: Failing tests** from TS `memory-views.test.ts`, plus: Review Focus 1 and 3; the recall text is shown verbatim in a `<pre>`; a null recall says it could not be read; a long first message folds; a call shows `→` and its name, a result `←`, its size and first line, with text alternatives; "Open the trace" opens `/api/v1/traces/{ts}` in a new tab.
- [ ] **Step 3: Build** `/memory`, `/memory/alert`, `/memory/threads`, `/memory/threads/:ts` as TS. The rail's Agent group appears (F7) with the first two entries.
- [ ] **Step 4:** Screenshots at 1280, 1024, 768 and 390 in both schemes against the TS references; typecheck, lint, test, build, commit, push, CI green.

---

### Task 5: Context, prompt and skills

**Files (`nightjar-dashboard`):**
- Create: `src/pages/{Context,Prompt,Skill}.tsx`, `src/pages/agent/{DocPage.tsx,SkillCard.tsx}`, `src/styles/agent.css`
- Modify: `src/app/{router,Shell,icons}.tsx`, `src/api/queries.ts`, `src/test/fixtures.ts`
- Test: beside the pages

**Interfaces — consumes:** `<Markdown>`, `outlineOf`, `ShareBar`, `StatList`. **Produces:** `<DocPage>`.

- [ ] **Step 1: Failing tests** from the context, prompt and skill cases of TS `views.test.ts` and `context.test.ts`, plus: an outline link lands on its heading and keeps the page; a skill that does not exist says so with a link back; the prompt page says it shows the running process's copy.
- [ ] **Step 2: Build** `/context`, `/prompt` and `/context/:skill` as TS.
- [ ] **Step 3:** Screenshots, typecheck, lint, test, build, commit, push, CI green.

---

### Task 6: Harness and Benchmark

**Files (`nightjar-dashboard`):**
- Create: `src/pages/{Harness,HarnessGate,Benchmark}.tsx`, `src/pages/harness/{gates.ts,Fates.tsx,Latency.tsx}`, `src/pages/bench/{RunCard.tsx,Rates.tsx}`, `src/styles/bench.css`
- Modify: `src/app/{router,Shell,icons}.tsx`, `src/api/queries.ts`, `src/test/fixtures.ts`
- Test: beside the pages

**Interfaces — consumes:** `LineChart`, `Delta`, `StatList`, `Table`.

- [ ] **Step 1: Failing tests** from the harness and benchmark cases of TS `views.test.ts` and `bench.test.ts`: fires exclude nudge fates; the two ceilings and not the tool budget count as "Hit a ceiling"; a suite run older than 14 days is marked stale; failures with one reason are one finding with its attempts; a spot check has no pass rate.
- [ ] **Step 2: Build** `/harness`, `/harness/:gate` and `/bench` as TS. The text about recording a run names nightjar's file, and says that the Go runner is still to come.
- [ ] **Step 3:** Screenshots, typecheck, lint, test, build, commit, push, CI green.

---

### Task 7: People, and the whole dashboard checked against the old one

**Files (`nightjar-dashboard`):**
- Create: `src/pages/People.tsx`, `src/pages/people/initials.ts`, `docs/parity.md`
- Modify: `src/app/{router,Shell,icons}.tsx`, `src/api/queries.ts`, `src/test/fixtures.ts`, `README.md`
- Test: `src/pages/People.test.tsx`, `src/app/roles.test.tsx`

- [ ] **Step 1: Failing tests** from TS `people-views.test.ts`; initials for one-word and non-Latin names; a rule that is open names its setting.
- [ ] **Step 2: Build** `/people` as TS. The rail reaches its final form (F7).
- [ ] **Step 3: Review Focus 4** as one table-driven test over every route × role: drawn, Forbidden, or sign-in; a route a role may not open makes no data request.
- [ ] **Step 4: Parity (`docs/parity.md`):** the spec's §9 list, one row per page: its route, its TS module, what differs on purpose and which decision or ruling says so. Every TS route in `server.ts`'s `matchRoute` is accounted for, including the ones that are gone (`/login`, `/theme/*`, `/healthz`).
- [ ] **Step 5:** Screenshots, typecheck, lint, test, build, commit, push, CI green, image for both architectures.

---

### Task 8: Final review, deploy, live checks (the controller's)

- [ ] **Step 1: Real data first**, as in 4b and 4c, with a local Valkey-free agent and the copied tables.
- [ ] **Step 2: The final whole-branch review** over both repos and its single fix wave.
- [ ] **Step 3: Deploy** both `sha-` tags in one GitOps commit; both rollouts Ready with 0 restarts.
- [ ] **Step 4: Live checks** against the spec's §9 list in the owner's browser; roles with a real `read_only` and `developer` account when they exist; memory and CPU of both pods against the figures of 4a.
- [ ] **Step 5: Close phase 4:** `docs/MEMORY_BANK.md`, the workspace `CLAUDE.md` and `confluence-docs/` where they describe the old dashboard, the rulings listed to the owner, the workspaces deleted.
