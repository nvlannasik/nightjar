# Nightjar: Headlines, Causes and Asking Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every incident has a sentence a person would say and a cause it shares with others, and a developer can ask the agent from the page they are on.

**Architecture:** One small model call after an analysis is stored fills two nullable columns; readers join them. A question from the dashboard enters the Slack app through a door beside the mention handler and is from then on the same turn.

**Tech Stack:** as phase 4. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-24-nightjar-headlines-causes-asking-design.md`

## Global Constraints

- **Contract first:** `api/openapi.yaml` is the authority; every new field is required in the schema, what can be missing is nullable.
- **The investigation does not change:** no prompt, skill, gate or replay case of it is touched; the replay harness passes unchanged.
- **Nothing reads a headline or a cause but people.** Not recall, not a proposal, not a prompt except the one that writes them.
- **Best effort:** a failed or slow call costs a headline, never an incident, a card or a turn.
- Migrations are never edited once they are on main. 029 only adds.
- Files under 300 lines, functions under 60. No secrets, e-mail addresses, model names or private host names in code, tests, commits or docs; fixtures use `shop`, `orders-api`, `node-b`, `alice`.
- The machine is a node of the live cluster: `taskset -c 2,3`, `go test -p 2`, dashboard commands `taskset -c 0,1`. Never a write against the cluster, never a post to Slack.

## Review Focus

1. **A model that answers with prose, fences, a list, two headlines, 500 characters, or nothing.** The incident keeps its alert's name and the log says why.
2. **A name nobody saw** in a headline or a label. Refused.
3. **Two incidents summarised at the same moment** with the same new cause. One row in `causes`.
4. **A question with `<!channel>`, a link or 4,000 characters** from the dashboard. Text in the thread, no ping.
5. **A question while the agent is answering in Slack, or while it stops.** In order, or refused in words, never lost silently.

---

### Task 1: The headline and the cause (`nightjar`)

**Files:** Create `migrations/029_headlines_and_causes.sql`, `internal/agent/summary/{summary,prompt,parse,ground,store}.go`, `cmd/agent/summarize.go`; modify `internal/agent/intake/{investigate,…}.go` (the last step after the store), `internal/agent/app/deps.go`, `cmd/agent/main.go`.

**Interfaces — produces:**

```go
// package summary
type Summary struct { Headline string; CauseID *int64; CauseLabel string }   // empty and nil: left out
type Summarizer struct { … }                                                 // LLM, usage, store
func New(client llm.Client, rec *trace.Recorder, u *usage.Store, s *Store) *Summarizer
func (s *Summarizer) Summarize(ctx, incidentID int64) error                  // reads the row, one call, writes
func (s *Store) Recent(ctx, days, limit int) ([]Cause, error)
func (s *Store) Save(ctx, incidentID int64, sum Summary) error               // one transaction; a label becomes a row once
func (s *Store) Missing(ctx, days int) ([]int64, error)
```

- [ ] **Step 1: Failing tests** of `parse` and `ground` (Review Focus 1 and 2) as a table; of `Save` on Postgres (Review Focus 3, a second save replaces, an incident that is gone); of `Summarize` with a fake client: a child incident and one without an analysis make no call, a low confidence gives no cause, the causes offered are those of the last 30 days, the call runs on the light lane and is accounted under the thread.
- [ ] **Step 2: Build it.** The migration, the package, the step after the proposal in `afterStore` (its own time limit of 60 s, `stepEnded` like the others), the subcommand `summarize` with `--days` and `--dry-run`.
- [ ] **Step 3: The replay harness passes unchanged; everything green; commit; push.**

### Task 2: The API says them (`nightjar`)

**Files:** `api/openapi.yaml` and generated code, `internal/agent/incidents/{list,detail,progress}.go`, `internal/agent/overview/{overview,queries}.go`, `internal/agent/api/{incidents,incident,overview,params}.go`.

**Interfaces — produces (contract):** `CauseRef {id, label}`; `IncidentRow.headline`, `.cause`; `IncidentDetail.headline`, `.cause`, `.cause_others` (how many other incidents of the last 30 days share it, null without one); `listIncidents` parameter `cause` (integer); `Overview.causes: [{id, label, incidents, alerts, last_seen}]`, `Overview.without_cause`.

- [ ] **Step 1: Failing tests:** a child shows its parent's cause; the filter by cause includes children; the Overview's counts add up to its total; at most five causes, by incidents, then by last seen; `q` finds a headline.
- [ ] **Step 2: Build, green, commit, push.**

### Task 3: Asking (`nightjar`)

**Files:** `api/openapi.yaml` and generated code, create `internal/agent/slackapp/ask.go`, `internal/agent/api/ask.go`; modify `internal/agent/api/{deps,roles}.go`, `internal/agent/app/deps.go`.

**Interfaces — produces:** `POST /threads/{ts}/messages` (spec §3), role developer; `func (a *App) Ask(ctx, channel, thread, by, text string) (Asked, error)` with `Queued`, `Busy`, `Unknown`, `Stopping`.

- [ ] **Step 1: Failing tests:** the question is posted escaped under the person's name before the turn starts; the turn is `mentionTurn` with the thread's alert restated; `learn` and the other commands are plain text; one open question per thread; ten in ten minutes per person; a second one waits for nothing and is told; a failed turn posts the error line as after a mention and frees the thread; the drain; every role; a thread the agent does not know.
- [ ] **Step 2: Build, green, commit, push.**

### Task 4: The pages say them (`nightjar-dashboard`)

**Files:** the contract; `src/lib/titles.ts` (`titleOf` takes the headline first), the Overview's column, the filter's chip and suggestion, the incident's pane.

- [ ] Tests first; the spec's §2 "The pages"; the fixtures `real` (without) and the drawn one (with).

### Task 5: The field (`nightjar-dashboard`)

**Files:** create `src/pages/incident/Ask.tsx` (used by the conversation page too), `src/api/queries.ts`.

- [ ] Tests first: for a developer and an admin only; the text stays when it is refused; "The agent is reading. The answer comes here and in the Slack thread."; the answer appears without a reload and is announced once; it stops asking after five minutes and says so; a reader sees no field.

### Task 6: Review, deploy, backfill, close

- [ ] The final review of both ranges; one fix wave. GitOps: the agent first (migration 029 runs at its start), then the dashboard. `summarize --dry-run`, then `summarize`, in the pod. The first real headline read beside its analysis. `docs/MEMORY_BANK.md`.
