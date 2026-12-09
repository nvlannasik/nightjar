# Nightjar phase 3c (agent investigation core) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Port the TS agent's investigation core to Go: prompts and skills, context budget,
the text guards, the trace recorder, the loop (control, answer gates, runner), sub-agent
delegation, and the replay harness. The phase gate is that every recorded replay case passes offline
against the Go loop.

**Architecture:** Layout follows spec §6.1.
- `internal/agent/investigation/{prompts,skills,budget,loop,subagent}`: the run. The spec's
  `context/` is named `budget/`, because a package called `context` would shadow the stdlib in every
  file that imports both.
- `internal/agent/guards`: one file per pure text guard.
- `internal/agent/trace`: the recorder and the `agent_events` store.
- `internal/agent/replay`: the harness.
- `nightjar/prompts/` and `nightjar/replay/cases/`: copied byte-for-byte from the TS repo and
  embedded, like `migrations/`.

The loop has to make the same LLM calls in the same order, and the same tool calls, as TS. The replay
fakes serve recorded LLM turns in order per thread, and tool results by the memo key.

**Tech Stack:** Go 1.27, stdlib `embed`, `regexp`, `encoding/json`, pgx (trace store). Earlier
sub-plans supply `internal/agent/llm` (Client, router, masking), `pkg/mcpclient.Tools`,
`internal/agent/cluster.Router`, `internal/agent/investigation/memory` and `internal/agent/usage`.

**Spec:** `nightjar/docs/2026-12-05-go-rewrite-design.md`; roadmap
`nightjar/docs/superpowers/plans/2026-12-09-nightjar-phase-3-roadmap.md`; carries in
`nightjar/docs/MEMORY_BANK.md` (sections "2026-12-10" and "Agent LLM layer (phase 3b)"). Behaviour
source: `devops-ai-agent/src/agent/{loop,context,skills,subagent,trace,grounding,injection,runbook,rca-completeness,confidence,template-echo,fabricated-note,scope,intent,prompts}`,
`src/agent/remediation/unsafe-advice.ts`, `src/agent/index.ts` (`investigate()` only),
`src/replay/`, `prompts/`, `replay/` and the gotchas in `devops-ai-agent/CLAUDE.md`.

## Global Constraints

- **Phase 0–3b constraints hold:**
  - module `github.com/nvlannasik/nightjar`; imports run `cmd/*` → `internal/*` → `pkg/*` and
    `internal/contracts`; `pkg/` never imports `internal/`;
  - files target ≤ 300 lines and fail above 400; funlen 60/40; gocognit ≤ 20; slog JSON;
  - commit and push to main as soon as a task is green. Lint and `go test ./...` pass locally
    before every push, and CI (`-race`, Postgres 16, `CI=true`) passes before a task is reported.
- **Prompt content is byte-identical TS.**
  - `prompts/system.md` and `prompts/skills/*.md` are copied unchanged into `nightjar/prompts/`,
    embedded, and pinned by sha256 like `migrations/`.
  - Every notice, marker and stamp the loop injects (`TOOL_BUDGET_NOTICE`, `ITERATION_CEILING_NOTICE`,
    `TIME_BUDGET_NOTICE`, `DELEGATE_BUDGET_NOTICE`, `DELEGATE_MARKER`, `LOG_GAP_NOTICE`,
    `[EVIDENCE READ AT]`, mode tags, `buildMentionMarker`, `DELEGATION_SECTION`, …) is copied
    verbatim.
  - The system prompt is identical across skill sets (the prompt-cache rule). Skills ride in the
    first user message.
- **Decision lengths count UTF-16 code units, as JS `.length` does.** This covers token estimates,
  compaction cuts and every char cap. One helper owns it. A cut never splits a rune: where JS would
  cut between a surrogate pair, Go cuts before it (a recorded divergence). A different length
  changes a decision, and a different decision is a replay divergence.
- **The gate names and outcomes are a contract.**
  - `GATE_NAMES` and the outcome strings (`nudge`, `accepted`, `restored`, `kept-earlier`, `forced`,
    `dropped`, `refused`, …) equal TS exactly.
  - The `agent_events` payloads a run writes have the TS shape. The TS dashboard reads them during a
    rollback, and replay reads both TS-recorded and Go-recorded traces.
- **`RunMode` is passed in and never inferred** (`alert` | `investigation` | `conversation`,
  default `alert`).
- **Carries from 3a/3b (MEMORY_BANK):**
  - import `llm.TextToolCalls`, `llm.NamesToolOnly` and `llm.SerializedBlocks`; never copy them;
  - call `usage.Record` with `go`, once per LLM round;
  - wrap every run in `llm.WithRoute`;
  - the correlation id is the Slack thread id (`logger.WithCorrelationID`);
  - the investigation deadline exceeds backend timeouts;
  - trim history only with `memory.TrimToWindow`;
  - the context budget comes from `llm.RouterRegistry` + `Spec.ContextTokens/MaxTokens` +
    `cfg.LLM.MaxTokens`;
  - add a shared JS-whitespace helper before a fourth copy appears;
  - a delegate runs on its lead's cluster: the inherited ctx from `cluster.WithCluster`.
- **Out of scope:**
  - The proposal phase and the `remediation-*` gates are 3e's. The replay harness reports their
    expectations as `pending 3e`, and 3e's gate turns them on.
  - Slack posting, alerts and incidents are 3d's.
- Expected values come from the TS code run on the same fixtures: a scratch generator under the
  session scratchpad, never committed. The TS tests are ported case for case.

## Review Focus

1. **A `tool_use` left without its `tool_result` on any exit path.** The exits are the deadline,
   the iteration ceiling, the tool budget, a delegate refusal, the namespace scope lock, a placeholder
   refusal, the fan-out cap and a tool error. Any one of them is a 400 on the next call. Pinned in
   Task 8 (`TestEveryExitKeepsToolPairs`).
2. **Non-ASCII text where TS measures UTF-16.** Emoji, CJK and accented names in tool results and
   RCAs must produce the same budget and compaction decisions as TS. Pinned in Task 2
   (`TestBudgetCountsUTF16`, `TestCompactCutsLikeJS`).
3. **Parallel delegates sharing one run's state.** The tool memo, trace recorder, thread skills,
   route escalation flag and usage writes must be race-free, and a delegate's result must never land
   in another delegate's history. Pinned in Task 9 (`TestParallelDelegatesRaceFree`, under `-race`).
4. **A trace payload Postgres `jsonb` rejects** (NUL, invalid UTF-8). It must be cleaned before
   insert so the whole batch is not lost. Pinned in Task 5 (`TestRecorderCleansJSONBHostileText`).
5. **The deadline arriving during a tool round.** The run spends one tool-free turn on the evidence
   it has (`TIME_BUDGET_NOTICE`) and never returns the apology when tool rounds ran. Pinned in
   Task 8 (`TestDeadlineMidRoundAnswersFromEvidence`).

---

### Task 1: Prompts and skills

**Files:**
- Create `prompts/` (byte-identical copy plus `embed.go` and a sha256 pin test).
- Create `internal/agent/investigation/skills/{frontmatter,registry,select,thread}.go`.
- Create `internal/agent/investigation/prompts/{system,marker}.go`.
- Tests beside each.

**Interfaces:**
- Produces:
  - `skills.Load(fsys fs.FS) (*Registry, error)`. Boot fails on any malformed file, with the TS
    texts.
  - `Skill{Name, Description string; When *regexp.Regexp /* nil = always */; Body string}`, with
    `IsShape()`.
  - `(*Registry).Select(trigger string) Selection`, with `MaxMatchedSkills` = 3 and
    `SkillMaxChars` = 8000; a mode-tag skill bypasses the cap.
  - `ModeTag(mode string) string`.
  - Thread skills: `SelectForThread`, `DecayThreadSkills(keep int)` with `CarriedSkills` = 2,
    `MaxThreadSkills` = 5, and `ResolveSkillNames`.
  - `prompts.Static(subagents bool) string`, which composes `system.md` with `DELEGATION_SECTION`.
  - `prompts.TimeContext(now time.Time) string`.
  - `prompts.MentionMarker(text string, alert *ThreadAlert) string`.

- [ ] **Step 1:** Port these TS tests:
  - `skills/{frontmatter,index,routing,coverage,control-plane,real}.test.ts`;
  - `prompts/*.test.ts`;
  - the skill parts of `agent/skills-wiring.test.ts`.

  From `real.test.ts`, port every case except the two about the remediation section and
  `PROPOSABLE_ACTIONS`, which are carried to 3e. Keep the Loki-label and PromQL-metric allowlists as
  tests over the embedded prompts.

  Add `TestPromptsByteIdentical` (sha256 of every file against TS) and
  `TestSystemPromptConstantAcrossSkills`.
- [ ] **Step 2–4:** RED → implement → GREEN. JS regex `when` patterns are case-insensitive.
  Translate them to RE2 at load and fail boot on one RE2 cannot express, naming the file.
- [ ] **Step 5:** Commit `feat(agent): shipped prompts and the skills registry`.

### Task 2: Context budget and assembly

**Files:** Create `internal/agent/investigation/budget/{budget,compact,resolve,assemble,utf16}.go` + tests.

**Interfaces:**
- Consumes: `memory.TrimToWindow` (3a); `llm.Registry`/`Spec`, `backend.Backend.MaxTokens()` (3b); Task 1 skills.
- Produces:
  - `Len16(s string) int` (UTF-16 units) and `Cut16(s string, n int) string` (rune-safe). Every char
    cap in 3c uses these.
  - Budget constants: `CharsPerToken` = 3, `BudgetSafetyMargin` = 1024, `DefaultContextTokens` by
    kind.
  - `EstimateTokens`, `EstimateMessage`, `FitToBudget(...) FitResult`. Skills drop before history.
  - `MaxToolResultChars` = 8000 and `CompactToolResult(s) string`. Only consecutive runs collapse.
  - `ResolveBudget(reg *llm.Registry, singleKind string, fallbackMax int) Budget`. The window is the
    smallest backend's.
  - `SanitizeContentBlocks`, `InjectSkills`, and `AssembleRequest(...) AssembledRequest`.

- [ ] **Step 1:** Port `context/*.test.ts` case for case. Add `TestBudgetCountsUTF16` and
  `TestCompactCutsLikeJS`: emoji, CJK and accented fixtures; expected decisions and output from TS;
  a JS cut that lands inside a surrogate pair is the documented divergence.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): context budget, compaction and request assembly`.

### Task 3: Text guards I — grounding, injection, runbook, unsafe advice

**Files:** Create `internal/agent/guards/{grounding,injection,runbook,unsafe_advice,jsspace}.go` + tests.

**Interfaces:**
- Produces:
  - `CitedNames`, `ObservedText(history, trigger)`, `GroundingGaps(answer, history, trigger) []string`.
  - `InjectionHits(content string, toolNames []string) []string`, `FlagInjection(...)`,
    `InjectionNotice`, `ServerHints` (the exact `k8s_find_by_name` sentence).
  - `ScanCommand`, `ReadOnlyCommand`, `StripMutatingCommands(answer) (text string, dropped []string)`,
    `WithoutRunbook`.
  - The unsafe-advice rules: `UnsafeAdvice(answer string, cp ControlPlaneFacts) []Violation`,
    `MarkUnsafeAdvice`, and the footer text.
  - `jsspace.go`: the shared JS `\s` set. Move `cluster.isJSSpace` and `llm.jsSpace` onto it; this is
    the 3b carry.

- [ ] **Step 1:** Port these TS tests case for case:
  - `grounding/index.test.ts`;
  - `injection/index.test.ts`;
  - `runbook/index.test.ts` (300 lines; its 20 h production false-positive fixtures included);
  - `remediation/unsafe-advice.test.ts`.

  Add a TS-generated golden of `StripMutatingCommands` over every fenced block in the embedded prompts.
- [ ] **Step 2–4:** RED → implement → GREEN. JS lookarounds become hand-written checks, as in 3b's
  `mask.go`.
- [ ] **Step 5:** Commit `feat(agent): grounding, injection, runbook and unsafe-advice guards`.

### Task 4: Text guards II — RCA shape, confidence, echo, fabricated notes, scope, intent

**Files:** Create `internal/agent/guards/{rca_completeness,confidence,template_echo,fabricated_note,scope,intent}.go` + tests.

**Interfaces:**
- Produces:
  - `RcaGaps`, `RcaGapNotice`;
  - `ParseConfidence`, `CapConfidence(answer, sawLogLines)`, `CapForUnboundCluster`;
  - `StripTemplateEcho`;
  - `StripFabricatedNote`, `HistoryContent`, `NotExecutedNotice`;
  - `NamespacesOf`, `OutOfScope`;
  - `WantsInvestigation`, `WantsTour`, `MentionBudget(text, rounds)`.

- [ ] **Step 1:** Port `rca-completeness`, `confidence` (both files), `template-echo`,
  `fabricated-note`, `scope` and `intent` tests case for case.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): RCA-shape, confidence, echo and intent guards`.

### Task 5: Trace recorder and store

**Files:** Create `internal/agent/trace/{names,recorder,store,instrument,clean}.go` + tests.

**Interfaces:**
- Consumes: `pkg/db` + `pkg/db/dbtest` (CI Postgres), `migrations/011` (`agent_events`), `llm.Client`, `mcpclient.Tools`, `pkg/telemetry`.
- Produces:
  - `GateNames` (the TS list, closed), `RefusalGate(name)`.
  - `Recorder` (per-thread buffers; `Start`, `LLM`, `Tool`, `Gate(thread, name, outcome, detail)`,
    `ResolveNudge`, `Finish(ctx, thread)`). It is race-safe, and `Finish` writes once, in chunks of
    `InsertChunk` = 500.
  - `Store` with `RunRetentionDays` = 30 and `GateRetentionDays` = 180.
  - `CleanDeep`, which strips `\x00` and invalid UTF-8 and caps a result at `MaxResultChars` =
    512 KiB in UTF-16 units.
  - `InstrumentLLM(llm.Client, *Recorder) llm.Client` and `InstrumentMCP(mcpclient.Tools, *Recorder) mcpclient.Tools`.
    These are the only recording sites; spans sit at the same seams with metadata-only attributes
    (the TS `ALLOWED_ATTRIBUTES`).

- [ ] **Step 1:** Port `trace/*.test.ts`. Payload shapes are pinned against a TS-recorded event
  (taken from a `replay/cases/*/trace.json`).

  Add:
  - `TestRecorderCleansJSONBHostileText` (DB);
  - `TestRecorderConcurrentThreads` (`-race`);
  - `TestSpansCarryOnlyAllowedAttributes`.
- [ ] **Step 2–4:** RED → implement → GREEN (CI runs the DB cases).
- [ ] **Step 5:** Commit `feat(agent): trace recorder and agent_events store`.

### Task 6: Loop control, run state and the log-gap rule

**Files:** Create `internal/agent/investigation/loop/{control,notices,memo,evidence,runstate,loggap}.go` + tests.

**Interfaces:**
- Consumes: Tasks 1–5; `llm`, `cluster`.
- Produces:
  - Constants and texts: `MaxIterations` = 10, `MaxLogFanout` = 2, every notice, `RunModes`,
    `ModeTag`, `KeysOnMode`.
  - `ForcedFinalAnswer(state)` (the depth check comes before all three ceilings), `NeedsEvidence`,
    `FabricatesEvidence`, `DeclinesAlert`, `AlertDeclinedFallback`, `NoToolRoundLeft`.
  - The tool memo: `ToolCallKey(name, input)` (the replay match key — byte-equal to TS),
    `WindowOf`, `MemoCovers`; `PlaceholderIn`, `PlaceholderRefusal`, `RepeatNotice`.
  - `EvidenceStamp(now)`, `StaleEvidenceNotice(history, now)`, `EvidenceTexts`, `ExtractText`,
    `ReportProgress`.
  - `InvestigateOptions`, `RunMeta`, `RunState`, `RunCtx`, `NewRunState` (with TS field meanings;
    `HeldBy` is `""`|`"tools"`|`"rca"`).
  - `LogTools`, `ReturnedLogLines` (the `"noLogLines":true` contract), `MemoSawLogLines`,
    `NudgeLostRca`, `DemandsLogs` (skips shape skills), `LogGapAction`.

- [ ] **Step 1:** Port `loop/*.test.ts`, `agent/log-gap.test.ts`, `agent/placeholder.test.ts`,
  `agent/progress.test.ts` and `agent/tool-memo.test.ts` (unit parts), plus the control parts of
  `final-answer.test.ts`. Add a TS-generated golden of `ToolCallKey` over every tool call in the six
  replay traces.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): loop control, run state and log-gap rule`.

### Task 7: Answer gates and finalize

**Files:** Create `internal/agent/investigation/loop/{gates,gates_rca,finalize}.go` + tests.

**Interfaces:**
- Consumes: Tasks 3–6.
- Produces:
  - `GateHost` (what the gates need from the runner).
  - `SettleAnswer(ctx, h GateHost, rc *RunCtx, s *RunState, resp llm.Response) (answer string, done bool, err error)`.
    It is the TS gate chain in TS order: scope-decline, then evidence/fabrication, log-gap, image-gap,
    rca-completeness, grounding, and unsafe advice last. Each gate keeps its own hold slot and its
    nudge-resolution rules.
  - `FinalizeAnswer(rc, s, rec, text) string`: confidence caps, runbook strip, template echo,
    `[OFFER]` strip, unsafe-advice marks.

- [ ] **Step 1:** Port `loop/answer-gates` tests. From `agent/*.test.ts`, port the gate-level cases:
  fabrication, image-gap, image-grounding (minus the remediation parts, carried to 3e), no-evidence,
  and the hold/restore cases of `final-answer`. Use scripted `llm.Client`/`Tools` fakes and assert
  recorded gate outcomes.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): answer gates and finalize`.

### Task 8: The runner and `Investigate`

**Files:** Create `internal/agent/investigation/loop/{runner,toolround,execute,investigate}.go` + tests.

**Interfaces:**
- Consumes: Tasks 1–7; `memory.Conversation`, `cluster.Router`/`Registry`, `usage.Store`, `llm.Client`.
- Produces:
  - `Deps{LLM llm.Client; MCP mcpclient.Tools; Memory *memory.Conversation; Skills *skills.Registry; Recorder *trace.Recorder; Usage *usage.Store; Budget budget.Budget; Clusters cluster.Registry; Config config.Config; Now func() time.Time}`.
  - `New(d Deps) *Investigator` and `(*Investigator).Investigate(ctx, threadID, userMessage string, o InvestigateOptions) (string, error)`.
    Investigate ports TS `investigate()` plus `InvestigationRunner.run`:
    - the cluster note (bound, unbound or unlabelled, from `ctx` or memory);
    - the VM note;
    - correlation id = threadID;
    - `llm.WithRoute`;
    - `Recorder.Finish` deferred;
    - the iteration loop and the tool round (memo, namespace scope lock, log fan-out cap,
      placeholder refusal, injection framing, compaction at ingest, evidence stamp);
    - the thread skills (rehydrate, decay, persist);
    - `go usage.Record` per round;
    - every exit returns an answer, never an apology.

- [ ] **Step 1:** Port the remaining `agent/*.test.ts` loop cases: tool-memo, progress,
  memory-view, skills-wiring and final-answer. These are the ones not ported in Tasks 6–7, minus the
  delegation ones, which go to Task 9.

  Add:
  - `TestEveryExitKeepsToolPairs`, a table over every exit path;
  - `TestDeadlineMidRoundAnswersFromEvidence`;
  - `TestRunCallsMatchTSOrder`: one replay trace's LLM/tool sequence equals the order Go issues.
- [ ] **Step 2–4:** RED → implement → GREEN (`-race`).
- [ ] **Step 5:** Commit `feat(agent): investigation runner`.

### Task 9: Sub-agent delegation

**Files:** Create `internal/agent/investigation/subagent/delegate.go`, `internal/agent/investigation/loop/delegates.go` + tests.

**Interfaces:**
- Consumes: Task 8.
- Produces:
  - `subagent.DelegateTool` = `delegate_investigation` and `DelegateMarker`.
  - `ChildDeadlineReserve` = 60 s and `ChildDeadline(parent)`.
  - `SubThreadID(thread, n)`, giving `<thread>/sub-N`.
  - `DelegateToolDef(cfg)`, `WithDelegateTool`, `OffersDelegation(run)` (infinite tool budget
    only), `CapFanout`, `HypothesisOf`, `DelegationHint`.
  - The runner's `runDelegates`:
    - delegates run in parallel; depth is fixed at 1;
    - a delegate's run is `Investigate` again (never a second loop) under the lead's ctx (cluster,
      route, correlation `thread/sub-N`);
    - every refusal is a synthesized `tool_result`;
    - each delegate's tool memo is read for log lines (`MemoSawLogLines`) before it is dropped.
  - `SUBAGENT_ENABLED` off means the tool is unregistered, not refused.

- [ ] **Step 1:** Port `subagent/index.test.ts` and the delegate cases of `final-answer.test.ts`
  (`DELEGATE_BUDGET_NOTICE` for depth > 0). Add `TestParallelDelegatesRaceFree` (`-race`) and
  `TestDelegateRunsOnLeadCluster`.
- [ ] **Step 2–4:** RED → implement → GREEN.
- [ ] **Step 5:** Commit `feat(agent): sub-agent delegation`.

### Task 10: Replay harness — the phase gate

**Files:**
- Create `replay/cases/` (byte-identical copy plus `embed.go`).
- Create `internal/agent/replay/{trace,fakes,run,score}.go`, with tests `internal/agent/replay/cases_test.go`.

**Interfaces:**
- Consumes: Tasks 5 and 8.
- Produces:
  - `ReadCase(fs.FS, name) (Case, error)` and `SelectRun`.
  - `ReplayLLM`, which serves turns in order per `phase|thread`; a missing turn means `diverged` at
    that point.
  - `ReplayMCP`, keyed by `phase|thread|ToolCallKey`. The last recorded result repeats. An
    unrecorded call is marked diverged and answered with `Error: not recorded in this trace (<name>)`.
  - `Replay(ctx, Case) Result` (gates mode only; `tools` mode, with a live model, is 3f's), which runs `Investigator.Investigate` with the recorded options.
    Delegate budgets come from the recorded sub-run.
  - `Score(Result, Expect)`: `answer.must`/`mustNot` are case-insensitive regexes; gates are
    `name:outcome`; `allowDiverge`.
    - The proposal and `remediation-*` gate expectations are `pending 3e`: reported, not failed.

- [ ] **Step 1:** Port `replay/*.test.ts` (trace selection, fakes, score, redact is NOT needed —
  export stays TS until 3f) and add `TestEveryReplayCasePasses`, one subtest per case under
  `replay/cases/`.
- [ ] **Step 2–4:** RED → implement → GREEN. A divergence is a loop or gate bug in Tasks 6–9. Fix
  it there with a regression test, never in the harness.
- [ ] **Step 5:** Commit `feat(agent): replay harness — every case passes`.

---

Carried out of 3c:
- **3d:** call `Investigate` from alerts and mentions; `[FOLLOW-UP]` marker wiring; posting.
- **3e:** proposal phase; `remediation-*` gates and the real.test.ts remediation cases;
  kind-gate, scale-guard and resource-fault tests.
- **3f:** `replay:export`/`candidates` (TS until then).
