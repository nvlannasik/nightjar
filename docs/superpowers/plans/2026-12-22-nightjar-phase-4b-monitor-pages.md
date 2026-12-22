# Nightjar Phase 4b: Monitor Pages Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The dashboard shows the agent's real data: Overview, Incidents (list and detail), Postmortems and Daily digests, read from the Go agent's API by role.

**Architecture:** Eight read endpoints join `api/openapi.yaml`. Their SQL goes into the package that owns each table, on the API's own pool; handlers in `internal/agent/api` map rows to the contract. The SPA renders them with components ported from the TypeScript dashboard: raw text and figures come from the API, presentation stays in TypeScript.

**Tech Stack:** Go 1.27, pgx v5, oapi-codegen strict server; React 19, React Router 8, TanStack Query 5, Tailwind 4 + the Atlas stylesheet, Vitest.

**Spec:** `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md` (§5.2, §5.4, §6 item 2, §7, §9). The spec was approved on 2026-12-21; the owner asked for 4b to be planned and finished on 2026-12-22.

**The porting source** is the frozen TypeScript dashboard, `../devops-ai-agent/src/dashboard/` (read-only; called **TS** below). Where a step says "as TS `x`", that function's behaviour and copy are the requirement, and its tests are ported with it. Its `CLAUDE.md` holds the reason behind each UI rule.

## Decisions this plan makes

| # | Decision | Why |
|---|---|---|
| D1 | The API filters by `state` (`open`/`resolved`) and by `from`/`to` as RFC 3339 instants, half-open. The page's own URL keeps TS's names (`resolved`, `from`/`to` as dates). The SPA turns a date into the reader's local midnight, and `to` includes the chosen day. | Old links keep working. TS read dates as UTC and left the `to` day out, which is wrong for a reader in WIB. |
| D2 | No `q` parameter, although the spec's table lists one. | Today's page has no such control, and the spec's non-goals exclude new features. |
| D3 | `severity=unknown` matches rows whose severity is NULL. | The Overview counts NULL as `unknown` and links to it; in TS that link led to an empty list. |
| D4 | A remediation's `params.backupManifest` never leaves the agent; the API says `has_backup`. | It is a deleted object's whole manifest (a ConfigMap's data included), and `read_only` users now read this page. |
| D5 | The harness endpoint leaves out `start`/`end` events and returns a tool result's size and first line only. | As TS's panel. A start payload is ~20 KB and a result can be 512 KB. |
| D6 | The series returns each bucket's start as an instant, in UTC buckets. The client labels hours in the reader's zone and days by their UTC date. | One cached answer serves every reader. |
| D7 | Reads that must agree with each other (a page and its count; every figure on the Overview) run as one `pgx.Batch` in one `REPEATABLE READ, READ ONLY` transaction. | One connection of the pool's three instead of ten waits, and one snapshot. TS papered over the missing snapshot with a floor that reported 30 incidents on page 4 of 23. |
| D8 | Slack names: at most 3 s per request, cached 1 h, a failure cached 5 min. The id is always returned. | A missing scope or a slow Slack must not slow a page. |
| D9 | `/incidents/:id/postmortem.md` redirects to the draft's page. The download is made in the browser from the markdown the page holds. | nginx forwards only `/api/v1/`. |

## Global Constraints

**Go**
- Imports flow `cmd/*` → `internal/*` → `pkg/*`. SQL lives in the package that owns the table, never in `internal/agent/api`.
- Files ≤300 lines target, 400 hard; funlen 60/40; gocognit 20; slog JSON.
- Every statement on the dashboard's path has a `LIMIT` and bound parameters, and every value from a URL is validated before it reaches SQL.
- Generated code is committed and fresh. `routes.go` and `roles.go` list every operation.
- No migration in 4b. Never edit `migrations/*.sql`: 028 is live.
- A read that fails is a 503 `unavailable` and a log line, never an empty 200. A list is `[]`, never `null`.
- All dashboard reads use the API's own pool (`a.apiPool`), never the agent's.

**Roles:** `read_only` for all of 4b except `GET /incidents/{id}/harness`, which is `developer`.

**Dashboard**
- No `dangerouslySetInnerHTML`. Model and cluster text becomes React text nodes; parsers return data or elements, never HTML strings.
- The CSP stays `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'`. React's `style` prop is allowed (it writes through the CSSOM); a `<style>` element or a `style="…"` string in markup is not.
- No new runtime dependency.
- A link built from data is rendered only for `http:`/`https:`, with `rel="noreferrer noopener" target="_blank"`.
- UI rules from TS `CLAUDE.md`: severity never by colour alone; firing by weight, resolved dim; sentence case; every figure that names a set links to it; each table declares its phone form; an unread source is shown as unread; nothing a reader must read is in the display face.
- Identifiers (namespaces, models, actions, ids) carry `translate="no"`.
- New `.ts`/`.tsx` files ≤300 lines; stylesheet chunks ≤500.
- Fixtures are invented. No real user, address, hostname or incident text goes into this public repo.
- Tests assert behaviour through roles and text, not class names, except where a class or `data-` attribute is what the stylesheet keys on.

**Live system:** nobody runs a write against the cluster or the live database. Docs are in English. Commit and push to `main` when a task is green.

## Review Focus

1. **Postgres is slow or down.** The page says it could not read, keeps the last data it had with a note, and never shows zeros or "No incidents". Pinned in Task 1 (`TestStoreFailureIs503`), Task 4 (`QueryView`) and Task 6.
2. **An RCA that ignores the template, or holds text that looks like markup.** All of its text is shown, as text. Pinned in Task 5.
3. **Old links and bookmarks:** `/incidents?resolved=false`, `?page=999`, `/?range=90d`, `/incidents/42/postmortem.md`, an incident id that does not exist. Each lands on a page that explains itself. Pinned in Tasks 6–9.
4. **A `read_only` user opens an incident.** The harness is never requested (a 403 would replace the whole page with Forbidden), and its panel and its table-of-contents entry are absent. Pinned in Task 8.
5. **Rows with NULLs and rows written by the TypeScript agent:** no namespace, severity, cluster or thread; `changes` and `params` in the TS shape. They render with a dash and never crash. Pinned in Tasks 2 and 8.

---

### Task 1: The contract, and the incident list

**Files (`nightjar`):**
- Modify: `api/openapi.yaml`, `internal/agent/api/gen/*` (regenerated), `internal/agent/api/{routes,roles,deps,server}.go`, `internal/agent/app/build.go`
- Create: `internal/agent/incidents/list.go`, `internal/agent/api/{incidents,params,cache}.go`
- Test: `internal/agent/incidents/list_test.go`, `internal/agent/api/{incidents,params,cache,roles}_test.go`

**Interfaces — produces:**

```go
// package incidents
const (
	PageSize = 10
	CountCap = 5000 // the list's total stops here
	OpenCap  = 999  // the rail badge's
)
type Filter struct {
	From, To                                         *time.Time // created_at >= From AND < To
	Alertname, Namespace, Severity, Verdict, Cluster *string
	Resolved                                         *bool
	Page                                             int // 1-based
}
type Row struct {
	ID                                       int64
	Alertname                                string
	Namespace, Cluster, Severity, RootCause  *string // Cluster: NULL reads as the registry's local one
	CreatedAt                                time.Time
	ResolvedAt                               *time.Time
}
type Page struct {
	Rows            []Row
	Total           int
	Capped, HasMore bool
}
func (s *Store) List(ctx context.Context, f Filter) (Page, error)
func (s *Store) CountOpen(ctx context.Context) (n int, capped bool, err error)

// package api
type IncidentReader interface { List(…); CountOpen(…) } // *incidents.Store; Task 2 extends it
// Deps gains: Incidents IncidentReader; Clusters []string (the registry's names in strict mode, else nil)
func newTTLCache[K comparable, V any](ttl time.Duration, now func() time.Time) *ttlCache[K, V]
func (c *ttlCache[K, V]) get(ctx context.Context, key K, load func(context.Context) (V, error)) (V, error)
```

**The contract** (all eight operations and every schema go in now, so the dashboard can start; each operation also lists the `401`, `403`, `404`, `422` and `503` it can answer, as `#/components/responses/Error`). This is its shape, not its YAML:

```text
/overview:                  get: getOverview           query range: [24h, 7d, 30d], default 30d   → Overview
/incidents:                 get: listIncidents         query from, to (date-time), alertname, namespace, severity,
                                                       state [open, resolved], verdict [recovered, unchanged, worse, inconclusive],
                                                       cluster, page (integer, default 1)         → IncidentPage
/incidents/open-count:      get: countOpenIncidents                                               → OpenCount
/incidents/{id}:            get: getIncident                                                      → IncidentDetail
/incidents/{id}/harness:    get: getIncidentHarness                                               → {items: [HarnessEvent]}
/incidents/{id}/postmortem: get: getPostmortem                                                    → Postmortem
/postmortems:               get: listPostmortems                                                  → {items: [PostmortemSummary]}
/digests:                   get: listDigests                                                      → {items: [Digest]}

# "?" = nullable. Every property is required, so an absent value is an explicit null.
OpenCount:         {count: int, capped: bool}
IncidentRow:       {id: int64, alertname, namespace?, cluster?, severity?, root_cause?, created_at: date-time, resolved_at?: date-time}
IncidentPage:      {items: [IncidentRow], total: int, capped: bool, has_more: bool, clusters: [string]}  # clusters: [] when single-cluster
Person:            {id, name?}
TokenLine:         {backend, model, calls: int, input: int64, output: int64, cache_read: int64, cache_creation: int64, cost_usd?: double}  # null = not priced
Overview:
  range: enum [24h, 7d, 30d]
  bucket: enum [hour, day]
  series: [{at: date-time, count: int}]
  total: int
  resolved: int
  mttr_ms?: double                                   # null when nothing resolved
  severity: [{severity, count: int}]                 # NULL counted as "unknown", largest first
  remediations: {succeeded: int, failed: int}
  verdicts: {recovered: int, unchanged: int, worse: int, inconclusive: int, pending: int}
  feedback: {total: int, resolved: int}
  recurring: [{alertname, namespace?, count: int, last_seen: date-time}]
  tokens: {calls: int, input: int64, output: int64, cache_read: int64, cache_creation: int64, by_backend: [TokenLine]}
  previous: {total: int, open: int, mttr_ms?: double, feedback_total: int}
IncidentDetail:
  id: int64, alertname, namespace?, cluster?, severity?, confidence?, created_at, resolved_at?
  rca: string                                        # Slack mrkdwn as the model wrote it; "" when none
  slack?: {channel, thread_ts}
  parent_id?: int64
  trace_url?: string
  has_postmortem: bool
  changes?: {changes: [{at, kind, workload, revision?, diff: [{field, from, to}]}], commits: [{sha, at, author, message, url}], unread: [string]}
  remediations: [{id: int64, action, params: object, has_backup: bool, status, approved_by?: Person, result?, created_at, executed_at?,
                  check?: {status, verdict?, detail?, checked_at?, due_at?}}]
  feedback: [{from?: Person, confirmed_root_cause?, action_taken?, outcome?, created_at}]
  children: [{id: int64, alertname, subjects: [string], created_at, resolved_at?}]
  usage: [TokenLine]
HarnessEvent:      {id: int64, run, kind, name?, outcome?, detail?, size?: int, first_line?, ms?: double, created_at}  # run: "main" or "sub-1"
PostmortemSummary: {incident_id: int64, alertname, namespace?, severity?, created_at, requested_by?: Person, backend?, revisions: int}
Postmortem:        {incident_id: int64, created_at, requested_by?: Person, backend?, markdown}
Digest:            {day: string, text, posted_at: date-time}   # day: YYYY-MM-DD; text: Slack mrkdwn
```

- [ ] **Step 1: Write the contract and regenerate.** Shared shapes are named schemas; a nullable object is `nullable: true` with `allOf: [{$ref}]`, and the generated Go type must be a pointer. The changes' `at` is a plain `string` (stored as the collector wrote it). The operations of Tasks 2 and 3 answer 501 `not_implemented` for now.
- [ ] **Step 2: Extend the closed tables and their tests.** `routes.go` lists `/incidents/open-count` before `/incidents/{id}`: `resolve` takes the first match. The endpoint × role test gains all eight operations (401 without a session, 403 for `read_only` on the harness).
- [ ] **Step 3: Write the failing store tests** (`dbtest.NewDB` + `db.Migrate`), as TS `queries.test.ts` where a case exists:
  - `TestListFilters`: one case per filter. An incident with three remediations, two of them `worse`, appears once under `verdict=worse`. `severity=unknown` returns the NULL-severity row. `cluster=dev` with local `dev` returns the NULL-cluster row and not the `stg` one. `from`/`to`: a row exactly at `to` is out, one exactly at `from` is in.
  - `TestListPaging`: 23 rows. Page 1: 10 rows, `HasMore`, total 23. Page 3: 3 rows, no more. Page 4: 0 rows and total **23**, not 30.
  - `TestListOrderIsStable`: rows sharing one `created_at` keep one order across pages (`ORDER BY created_at DESC, id DESC`).
  - `TestCountOpen`: counts unresolved rows of any age; `capped` only past the cap.
  - `TestListNoPool`: a nil pool gives an empty page and no error.
- [ ] **Step 4: Implement `list.go`.** One predicate constant shared by the page and its count, as TS `INCIDENT_WHERE`, with D3's severity (`COALESCE(severity, 'unknown') = $n`). D7's transaction. The page fetches `PageSize+1`; the count subquery stops at `CountCap+1`, and `Capped` means more than the cap (total is then the cap). `CountOpen` the same with `OpenCap`.
- [ ] **Step 5: Write the failing API tests.**
  - `TestListIncidentsValidates` → 422 `invalid_filter`: `page=0`, `page=1000001`, `state=x`, `verdict=x`, `cluster=A b`, a text filter with a NUL, invalid UTF-8, or over 256 bytes.
  - `TestListIncidentsMapsFilters`: every parameter reaches `Filter`; `state=open` → `Resolved=false`; none given → all nil, page 1.
  - `TestListIncidentsShape`: `items` is `[]` when empty; `clusters` echoes `Deps.Clusters`, `[]` when nil.
  - `TestOpenCountCached`: two calls inside 60 s load once; past 60 s, twice; a failed load is not cached.
  - `TestCacheSingleLoad`: 20 concurrent `get`s of one key load once; a waiter whose ctx ends returns its ctx error while the load goes on; when the loader fails, the next waiter loads.
  - `TestStoreFailureIs503`: 503 `unavailable`, logged once, and no driver text in the body.
- [ ] **Step 6: Implement** `params.go`, `cache.go` and `incidents.go`, and wire `Incidents` and `Clusters` in `buildAccounts` over `a.apiPool`. There, also set `dc.ConnectTimeout` and `dc.StatementTimeout` to 5 s (a carry from 4a: a hung Postgres held API requests for up to 2 minutes).
- [ ] **Step 7:** Run `gofmt`, `golangci-lint run`, `go test ./...` with `NIGHTJAR_TEST_DATABASE_URL` set. Commit `feat(api): the 4b contract and the incident list`, push, and wait for CI green.

---

### Task 2: One incident, and what the harness did

**Files (`nightjar`):**
- Create: `internal/agent/incidents/detail.go`, `internal/agent/remediation/store_read.go`, `internal/agent/usage/read.go`, `internal/agent/trace/read.go`, `internal/agent/people/directory.go`, `internal/agent/api/incident.go`
- Modify: `internal/agent/postmortem/store.go`, `internal/agent/api/deps.go`, `internal/agent/app/build.go`
- Test: one `_test.go` beside each

**Interfaces — consumes:** Task 1's contract, `IncidentReader`, `newTTLCache`; `llm.CostUSD`, `llm.BackendPrices`, `slackx.Reader.UserInfo`, `config.Dashboard.TracingUIURL`.
**Produces:**

```go
// package incidents
type Detail struct {
	Row
	Confidence, Channel, ThreadTs *string
	RCA                           string
	ParentID                      *int64
	Changes                       json.RawMessage // nil when NULL
}
type Child struct { ID int64; Alertname string; Subjects []string; CreatedAt time.Time; ResolvedAt *time.Time }
type FeedbackRow struct { SlackUser, ConfirmedRootCause, ActionTaken, Outcome *string; CreatedAt time.Time }
func (s *Store) Detail(ctx context.Context, id int64) (*Detail, error) // nil, nil = no such incident
func (s *Store) Children(ctx context.Context, parentID int64) ([]Child, error)       // LIMIT 50
func (s *Store) FeedbackOf(ctx context.Context, incidentID int64) ([]FeedbackRow, error) // LIMIT 50

// package remediation
type Record struct {
	ID int64; Action, Status string; Params map[string]any; HasBackup bool
	ApprovedBy, Result *string; CreatedAt time.Time; ExecutedAt *time.Time
	Check *CheckRecord // nil: none was ever scheduled
}
type CheckRecord struct { Status string; Verdict, Detail *string; CheckedAt, DueAt *time.Time }
func (s *Store) ForIncident(ctx context.Context, incidentID int64) ([]Record, error) // LIMIT 50

// package usage
type Line struct { Backend, Model string; Calls int; Input, Output, CacheRead, CacheCreation int64 }
func (s *Store) ForIncident(ctx context.Context, incidentID int64, threadTs string) ([]Line, error) // LIMIT 20

// package trace
type Event struct {
	ID int64; Run, Kind string; Name, Outcome, Detail, FirstLine *string; Size *int; Ms *float64; CreatedAt time.Time
}
func (s *Store) Timeline(ctx context.Context, threadTs string) ([]Event, error) // LIMIT 2000, no start/end
func (s *Store) OtelTraceID(ctx context.Context, threadTs string) (string, error) // "" = none

// package postmortem
func (s *Store) HasDraft(ctx context.Context, incidentID int64) (bool, error) // Exists now calls it

// package people — 4d's People page extends it
func New(r slackx.Reader) *Directory
func (d *Directory) Names(ctx context.Context, ids []string) map[string]string // an unnamed id is absent

// api.Deps gains: Remediations, Usage, Trace, Postmortems, Names (interfaces over the above),
// Prices map[string]llm.Price, TracingURL string
```

- [ ] **Step 1: Write the failing store tests**, seeding one incident with everything and one with nothing:
  - `TestDetailNulls`: only the NOT NULL columns set → nil pointers, empty `RCA`, nil `Changes`.
  - `TestForIncident` (remediation): a proposed row has no check; an approved one has its check; `params.backupManifest` is absent from `Params` and `HasBackup` is true (D4).
  - `TestForIncident` (usage): rows matched by incident id OR thread, grouped by backend and model, NULLs as `unknown`.
  - `TestTimeline`: the thread and its `/sub-N` delegates in id order, `start`/`end` left out, `Run` = `main` or `sub-1`. A 3-line result gives its size in characters and its first line only, cut to 160 characters. A result-less error row has a nil size. A thread `17.1` does not match `17.10`.
  - `TestOtelTraceID`: the newest top-level `start` row that has one; a delegate's is ignored.
- [ ] **Step 2: Implement the reads** from TS `queries.ts` `detail()`, `children()`, `timeline()` (use the stored `ms` column of migration 027).
- [ ] **Step 3: Write and implement the directory** (D8). Tests: the name is the real name, then the display name, then the handle. Only ids matching `^[UW][A-Z0-9]{2,}$` are looked up, each once per call. A second call inside 1 h makes no request; a failed id is retried after 5 min, not before. A Slack that never answers returns within 3 s with the names it has.
- [ ] **Step 4: Write the failing handler tests.**
  - `TestGetIncident`: the full mapping. `slack` is null unless channel and thread are both set. `cost_usd` comes from `Prices`, null for an unpriced backend.
  - `TestGetIncidentTraceURL`: `<TracingURL>/trace/<id>` only for 32 lower-case hex digits and a configured URL (trailing slashes trimmed); else null.
  - `TestGetIncidentChangesShapes`: a timeline stored by the TS agent, one stored by the Go agent, NULL (→ null), and JSON that does not decode (→ empty lists with `unread: ["the stored change timeline could not be read"]`, and a warning in the log). Take the two real shapes from `internal/agent/changes/testdata`.
  - `TestGetIncidentMissing` → 404 `not_found`; `TestGetIncidentPartFails`: any one read failing → 503.
  - `TestGetIncidentHarness`: a missing incident is 404; one without a thread is `[]`.
- [ ] **Step 5: Implement `incident.go`** (the reads run one after another: one connection per request) and wire the new `Deps` in `buildAccounts`.
- [ ] **Step 6:** Lint, test, commit `feat(api): incident detail and harness`, push, CI green.

---

### Task 3: Overview, postmortems and digests

**Files (`nightjar`):**
- Create: `internal/agent/overview/{overview,queries}.go`, `internal/agent/api/{overview,archive}.go`
- Modify: `internal/agent/postmortem/store.go` (or a new `list.go` beside it), `internal/agent/digest/store.go`, `internal/agent/api/deps.go`, `internal/agent/app/build.go`
- Test: one `_test.go` beside each

**Interfaces — consumes:** `usage.Line`, `newTTLCache`, `Names`, `Prices`.
**Produces:**

```go
// package overview
type Range string // "24h", "7d", "30d"
type Overview struct { /* the contract's Overview in Go: pointers for its nullable fields, usage.Line for tokens */ }
func New(pool *pgxpool.Pool) *Store
func (s *Store) Load(ctx context.Context, r Range) (Overview, error)

// package postmortem
type Summary struct { IncidentID int64; Alertname string; Namespace, Severity, RequestedBy, Backend *string; CreatedAt time.Time; Revisions int }
func (s *Store) List(ctx context.Context) ([]Summary, error) // the newest draft per incident, newest first, LIMIT 100

// package digest
type Posted struct { Day, Text string; PostedAt time.Time }
func (s *Store) Archive(ctx context.Context) ([]Posted, error) // LIMIT 30, only days with a text

// api.Deps gains: Overview, Digests; its Postmortems interface grows List and Latest
```

- [ ] **Step 1: Write the failing overview tests** (cases from TS `queries.test.ts`):
  - `TestLoadEmpty`: no rows → 25, 8 and 31 buckets for 24h, 7d, 30d, all zero; `mttr_ms` nil; every slice non-nil.
  - `TestLoadSeries`: incidents on two of the days → the days between are zero buckets; buckets start at 00:00 UTC whatever the session's time zone (`date_trunc(field, ts, 'UTC')`); the series' sum equals `Total`.
  - `TestLoadPrevious`: the previous window is half-open and shares no row with the current one.
  - `TestLoadVerdicts`: a check without a verdict counts in `Pending` only.
  - `TestLoadUsage`: 22 backend/model pairs → `by_backend` has 20 lines and the totals cover all 22; a NULL backend is `unknown`.
  - `TestLoadRecurring`: 10 rows, most frequent first, a NULL namespace kept apart from any named one.
- [ ] **Step 2: Implement `Load`** as D7's batch, from TS `overview()`. Counts by a fixed value (`status`, `verdict`, `outcome`) are `count(*) FILTER (…)` over one row instead of a `GROUP BY` the caller picks apart.
- [ ] **Step 3: Write failing tests for `List` and `Archive`, then implement them:** three drafts of one incident → one row, the newest, `Revisions` 3; a day whose post failed (NULL text) is absent.
- [ ] **Step 4: Write the failing handler tests, then the handlers.** An unknown `range` is 422 `invalid_filter`. The overview is cached 60 s per range. A missing draft is 404 `not_found`. Person names come from `Names`. `cost_usd` per line.
- [ ] **Step 5: No operation answers 501 any more:** delete the stub helper and its code.
- [ ] **Step 6:** Lint, test, commit `feat(api): overview, postmortems and digests`, push, CI green, and confirm the image `nvlannasik/nightjar-agent:sha-<short>` exists for amd64 and arm64.

---

### Task 4: Dashboard foundations

**Files (`nightjar-dashboard`):**
- Modify: `api/{openapi.yaml,SOURCE}` (Task 1's commit), `src/api/schema.d.ts`, `src/ui/table.tsx`, `src/app/{router,icons}.tsx`, `src/main.tsx`, `scripts/shots.cjs`
- Create: `src/lib/{format,useNow}.ts`, `src/ui/{time,tone,blocks,stats,query}.tsx`, `src/api/queries.ts`, `src/test/fixtures.ts`, `src/styles/{content,tables}.css`, `scripts/serve-dist.mjs`
- Test: beside each module

**Interfaces — produces:**

```ts
// lib/format.ts — as TS html.ts and parts.ts; dates are ISO strings
fmtDate(iso|null), fmtAgo(iso|null, now), fmtDuration(ms|null), fmtLatency(ms|null), fmtPct(n, d), fmtInt(n), fmtCompact(n), fmtUsd(n)
useNow(everyMs = 60_000): Date                         // so "3m ago" ages while a page stays open
// ui
<When at={iso|null} now={Date} />                      // <time dateTime title>relative</time>, or —
tone(s): "" | "critical" | "warning" | "info" | "ok"   // TS's TONE map
<ToneBadge label tone? />  <SeverityBadge severity />  <StateBadge resolvedAt />  <Dash />
<PageHead eyebrow title lede? tools? />  <Panel title id? trailing?>…</Panel>  <CardHead title trailing? />
<Empty headline next icon? />  <Breakable name />       // <wbr> at CamelCase humps
<Seg label items={{ label, to, current, count? }[]} />
<StatList items={Stat[]} variant?="facts"|"pair" />  <Delta current previous better unit? vs? />
<Table phone="stack"|"pairs"|"cards"|"scroll">         // TS's narrow forms; "stack" stays the default
<QueryView query={UseQueryResult<T>} notFound?={ReactNode}>{(data: T) => …}</QueryView>
// api/queries.ts
REFRESH_MS = 60_000
useOverview(range)  useIncidents(params, { live })  useOpenCount()  useIncident(id)  useHarness(id, enabled)
usePostmortems()  usePostmortem(id)  useDigests()
```

- [ ] **Step 1: Vendor the contract** and regenerate the types.
- [ ] **Step 2: Port the formatters and atoms with their tests** from TS `html.test.ts` and the matching cases of `views.test.ts`. Pinned: a zero or null previous gives no delta; `medium` and `low` are `info`; `inconclusive` has no tone; `fmtCompact(999950)` is `1M`.
- [ ] **Step 3: Write `QueryView`, test first:**
  - pending → `Loading…` in a `role="status"`;
  - error and no data → "Could not load this." with `describe(error)` and a Try again button that refetches;
  - error with older data → the children stay, under a `role="status"` note "Could not refresh. Showing data from <n>m ago.";
  - a 404 renders `notFound` when the caller gave one.
- [ ] **Step 4: The invented fixtures**, typed by the schema and shared by tests and screenshots: a 30-day overview with quiet days and a spike; a page of ten incidents covering every severity, both states, a NULL namespace and a long CamelCase name; one full incident (a template RCA, changes and commits, one remediation per verdict state, feedback, two children, priced and unpriced usage) and one empty incident; a harness timeline with a delegate; three postmortems and a draft; two digests.
- [ ] **Step 5: Port the styles** these components need from TS `styles/{content,charts,panels,tables,responsive}.ts` into `content.css` and `tables.css`: cards, stat shelves, badges, empty states, segmented control, page head, the table phone forms. Copy a rule only when a component uses it, keep TS's selectors and tokens, and cut a comment to its reason.
- [ ] **Step 6: Page plumbing.** Each page sets its `<title>` (`Incidents · Nightjar`); `<ScrollRestoration />` starts a new page at its top (check that it adds no inline script).
- [ ] **Step 7: `scripts/serve-dist.mjs`** serves `dist/` with the exact CSP read from `nginx/snippets/security.conf`, falls back to `index.html`, and either answers `/api/v1` from the fixtures or proxies it to `API=<url>`. `shots.cjs` runs against it and fails on any console error, page error, CSP refusal or horizontal overflow.
- [ ] **Step 8:** `npm run typecheck && npm run lint && npm test && npm run build`, the screenshot run, commit, push, CI green.

---

### Task 5: Reading what the model wrote

**Files (`nightjar-dashboard`):**
- Create: `src/text/{mrkdwn.tsx,rca.ts,Rca.tsx,markdown.tsx,digest.tsx}`, `src/styles/text.css`
- Test: `src/text/{mrkdwn,rca,markdown,digest}.test.tsx`

**Interfaces — produces:**

```ts
inlineMrkdwn(text: string): React.ReactNode            // *bold*, _italic_, `code`
incidentSummary(rootCause: string): React.ReactNode    // step 1 of the causal chain, as TS
<Linkified text />                                     // http(s) URLs in a line become links
parseRca(text: string): Rca | null                     // TS's types and rules, unchanged
<Rca text />
<Markdown source />                                    // the subset of TS markdown.ts, headings from <h3>
parseDigest(text: string): { title: string|null; summary: string|null; sections: DigestSection[] }
<DigestBody digest />
```

- [ ] **Step 1: Port the tests first:** `rca.test.ts`, `markdown.test.ts`, `digest-views.test.ts`. An assertion on an HTML string becomes one on the rendered DOM (role, text, element); no case is dropped without a line in the report saying why. The markdown test renders the shipped prompt and skills: read them from fixtures made of the same constructs, not from the agent's repo.
- [ ] **Step 2: Port the parsers.** `parseRca`'s grammar moves unchanged. The renderers return elements: TS's escape-then-replace becomes split-then-map, with code spans taken out before emphasis.
- [ ] **Step 3: Pin what the security rule was about.**
  - `<img src=x onerror=alert(1)>`, `</section>`, `&lt;b&gt;` and `[x](javascript:alert(1))` inside a heading, a table cell, a fence, a field and a refused (non-template) RCA all appear as literal text, and the DOM holds no `img` and no `a` with a non-http scheme.
  - A body that is not the template renders every character of its text.
  - An unclosed fence and a 200 KB RCA both render; the parse of the latter takes under 200 ms.
- [ ] **Step 4: Port the styles** (`.rca*`, `.prose*`, `.md`, `.digest*`) into `text.css`.
- [ ] **Step 5:** Typecheck, lint, test, build, commit, push, CI green.

---

### Task 6: Charts and the Overview

**Files (`nightjar-dashboard`):**
- Create: `src/charts/{geometry.ts,LineChart.tsx,DonutChart.tsx,ShareBar.tsx}`, `src/pages/Overview.tsx` (parts under `src/pages/overview/` when it passes 300 lines), `src/pages/incidents/IncidentTable.tsx`, `src/styles/charts.css`
- Modify: `src/app/router.tsx`; delete `src/pages/Home.tsx`
- Test: `src/charts/geometry.test.ts`, `src/charts/charts.test.tsx`, `src/pages/Overview.test.tsx`

**Interfaces — consumes:** Task 4's atoms and `useOverview`, `useIncidents`; Task 5's `incidentSummary`. **Produces:** `<IncidentTable rows now showCluster? empty />` (phone form `cards`).

- [ ] **Step 1: Port `chart.test.ts`** onto `geometry.ts` (heights, polyline, peak, current, thinning, donut arcs and gaps, share widths), then implement it. The three charts are thin components over it. Positions go through the `style` prop as custom properties; one `h` per point feeds both the dot and the line.
- [ ] **Step 2: Write the failing page tests** from the overview cases of `views.test.ts`, plus:
  - the shelf: Open links to `/incidents?resolved=false`, Resolved to `?resolved=true`; Remediation verified is recovered over checks that reached a verdict; a pending check is in neither;
  - `mttr_ms: null` shows a dash and no delta;
  - severity legend rows link to `/incidents?severity=<value>`, `unknown` included; Made it worse links only above zero;
  - `?range=90d` shows 30 days and marks it current; the range control drops the parameter for the default;
  - day labels are UTC dates, hour labels the reader's zone (test under `TZ=Asia/Jakarta`);
  - `cost_usd: null` reads "not priced", a line without tokens "not reported"; the total names "priced backends";
  - the recent-incidents table is page 1 of the unfiltered list and shares its cache entry with `/incidents`;
  - a 503 shows the load error; a failed refetch keeps the figures under the note.
- [ ] **Step 3: Build the page** as TS `overviewPage`: title row (the live note, the range), the four-tile shelf with Open leading, the chart card, the three panels, recent incidents, tokens by backend. It refetches every `REFRESH_MS` while the tab is visible.
- [ ] **Step 4: Screenshots** at 1280, 1024, 768 and 390, light and dark, compared by eye with the TS reference images the controller supplies. Differences that are not a decision in this plan are fixed.
- [ ] **Step 5:** Typecheck, lint, test, build, commit, push, CI green.

---

### Task 7: The incident list

**Files (`nightjar-dashboard`):**
- Create: `src/pages/Incidents.tsx`, `src/pages/incidents/{filters.ts,FilterForm.tsx,Pager.tsx}`
- Modify: `src/app/{router,Shell,icons}.tsx`, `src/styles/tables.css`
- Test: `src/pages/incidents/filters.test.ts`, `src/pages/Incidents.test.tsx`, `src/app/router.test.tsx`

**Interfaces — produces:** `parseFilters(params: URLSearchParams): Filters`, `toSearch(f: Filters): string` (page 1 and empty values left out), `toApi(f: Filters): ListQuery`, `pageWindow(current, last)`.

- [ ] **Step 1: Port `filters.test.ts`** and TS's `pageWindow` cases, plus D1: in `Asia/Jakarta`, `from=2026-12-20&to=2026-12-20` asks for `2026-12-19T17:00:00Z` to `2026-12-20T17:00:00Z`; an impossible date is dropped; `resolved=FALSE` reads as firing and `resolved=maybe` as no filter.
- [ ] **Step 2: Write the failing page tests** from the list cases of `views.test.ts`, plus:
  - Apply writes the URL and returns to page 1; Clear empties it; Back restores the form's fields;
  - a verdict from the URL shows as a chip whose × removes only it;
  - `?severity=high` (not among the options) keeps its value in the select;
  - `?page=999` says "Nothing on page 999." with the total and a link to page 1;
  - the cluster switch appears only when `clusters` is not empty;
  - only unfiltered page 1 refetches by itself; while another page loads, the rows shown stay and are marked `aria-busy`.
- [ ] **Step 3: Build the page** as TS `listPage`: one card holding the filter form, the chips, the table and the pager.
- [ ] **Step 4: The rail** gains Incidents under Overview, with the badge of `useOpenCount()`: none for zero, for an error or while loading; `999+` when capped; accessible as "3 firing now".
- [ ] **Step 5:** Screenshots as in Task 6 (the 390 px form is TS's `cards`), then typecheck, lint, test, build, commit, push, CI green.

---

### Task 8: The incident page

**Files (`nightjar-dashboard`):**
- Create: `src/pages/Incident.tsx`, `src/pages/incident/{lifecycle.ts,Lifecycle.tsx,Remediations.tsx,Changes.tsx,Related.tsx,Feedback.tsx,Usage.tsx,Harness.tsx}`, `src/styles/incident.css`
- Modify: `src/app/router.tsx`
- Test: `src/pages/incident/lifecycle.test.ts`, `src/pages/Incident.test.tsx`

**Interfaces — consumes:** Task 4's atoms, Task 5's `<Rca>` and `<Linkified>`, `useIncident`, `useHarness`, `useMe`/`atLeast`. **Produces:** `lifecycle(d: IncidentDetail, now: Date): Step[]` with `Step = { label; state: "done"|"wait"|"warn"|"none"; value; sub }`.

- [ ] **Step 1: Write `lifecycle` test first**, from TS's cases: none proposed; proposed and not applied; applied with a pending check; each verdict (only `recovered` is `done`, the others `warn`); an abandoned check; replied; still firing.
- [ ] **Step 2: Write the failing page tests** from the detail cases of `views.test.ts`, plus:
  - Review Focus 4: a `read_only` user's page makes no request to `/harness` and has no harness panel or entry; a developer's has both; a harness that fails to load shows the error inside its own panel only;
  - Review Focus 5: the empty fixture renders every section's empty state;
  - the verdict cell's states: a verdict, waiting for the PR, not applied, checking with "next check in …", overdue, none; the row takes the verdict's tone, and no tone while a check is unfinished;
  - a commit or result URL with a `javascript:` scheme is text;
  - a remediation with `has_backup` says "The deleted object's manifest is kept in the Slack thread and the database.";
  - "Not read: …" under Recent changes when `unread` is not empty;
  - the table of contents lists only the panels present, and following an entry leaves the path and the data alone;
  - an unknown id shows "No such incident." with a link to the list; `/incidents/abc` does the same without a request.
- [ ] **Step 3: Build the page** as TS `detailPage`: title and actions, lifecycle, the `.detail` grid with the facts and contents beside the RCA, changes and related alerts, then remediation, feedback, usage and harness.
- [ ] **Step 4:** Screenshots as in Task 6 for the full and the empty fixture, then typecheck, lint, test, build, commit, push, CI green.

---

### Task 9: Postmortems and daily digests

**Files (`nightjar-dashboard`):**
- Create: `src/pages/{Postmortems,Postmortem,Digests}.tsx`, `src/lib/download.ts`
- Modify: `src/app/{router,Shell,icons}.tsx`
- Test: `src/pages/{Postmortems,Postmortem,Digests}.test.tsx`

**Interfaces — consumes:** Task 4's atoms and hooks, Task 5's `<Markdown>`, `parseDigest`, `<DigestBody>`.

- [ ] **Step 1: Write the failing tests** from the postmortem and digest cases of TS's tests, plus:
  - Download Markdown saves `postmortem-<id>.md` with the draft's exact markdown (a Blob URL, revoked after use);
  - `/incidents/42/postmortem.md` lands on `/incidents/42/postmortem` (D9);
  - no draft → "No postmortem draft yet" and how to ask for one in Slack;
  - `requested_by: null` reads "unknown"; a person without a name shows the id;
  - only the newest digest is open; a folded day still shows its summary; `2026-12-22` reads "Tue 22 Dec 2026" in every zone; `/digests#digest-2026-12-20` opens that day.
- [ ] **Step 2: Build the three pages** as TS `postmortemsPage`, `postmortemPage` and `digestsPage`. The rail's Monitor group becomes Overview, Incidents, Postmortems, Daily digests.
- [ ] **Step 3:** Screenshots as in Task 6, then typecheck, lint, test, build, commit, push, CI green, and confirm the image `nvlannasik/nightjar-dashboard:sha-<short>` for both architectures.

---

### Task 10: Final review, deploy, live checks (the controller's)

- [ ] **Step 1: Look at it with real data before anyone else does.** Run the agent's API against a local copy of the live data (accounts, sessions and throttle tables left out of the copy) behind `serve-dist.mjs`, and open every page as `read_only` and as `developer`, in light, dark and at 390 px.
- [ ] **Step 2: The final whole-branch review** over both repos, and its single fix wave.
- [ ] **Step 3: Deploy** from `gitops-devops-ai-manifest`: the two `sha-` tags in one commit (`apps/dev/applications/devops-ai-stack/release.yaml`), Flux reconciled, both rollouts watched to Ready with 0 restarts.
- [ ] **Step 4: Live checks:** the eight endpoints answer 401 without a session; the owner's browser shows every page; `/api/v1/incidents/{id}/harness` is 403 for a `read_only` user when one exists; no CSP refusal of our own; `/vm/heartbeat` still 401; memory and CPU of both pods before and after; the agent's log has no new warning.
- [ ] **Step 5:** The 4b section of `docs/MEMORY_BANK.md`, the rulings listed to the owner, the workspace deleted.
