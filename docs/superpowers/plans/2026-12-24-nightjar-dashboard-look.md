# Nightjar Dashboard Look Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The live pages of the dashboard (sign-in, Overview, incidents, postmortems, digests, users, account) wear the look of the spec, and the agent's API says what that look needs to know.

**Architecture:** The contract grows by four things computed in Go. In the dashboard the six stylesheets of the design come in as they are, `src/ui` is rebuilt as small components that print their class names, and the pages move over one after the other. What a page fetches, caches and refuses does not change.

**Tech Stack:** as phase 4, plus `@base-ui/react` 1.10.0, `cmdk` 1.1.1, `lucide-react` 1.96.0, `@fontsource-variable/inter` 5.3.2, `@fontsource-variable/jetbrains-mono` 5.3.1. `@radix-ui/react-slot` goes.

**Spec:** `docs/superpowers/specs/2026-12-24-nightjar-dashboard-look-design.md` (the look), which amends `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md`.

**The design** is a folder the dispatch names, called **D** below: `D/styles/*.css` (the stylesheets), `D/pages/<Page>.html` (every page as finished markup with those class names, made-up data), `D/shots/<Page>-1440.png` and `-390.png` (how it has to look), `D/brand.ts` (the paths of the bird and the wordmark). Where a step says "as `D/pages/Overview.html`", that markup and its classes are the requirement and the spec's §4 says what fills it.

## Decisions this plan makes

| # | Decision | Why |
|---|---|---|
| L1 | The stylesheets are plain CSS with one prefix (`nj-`). Tailwind and its utilities leave the app with the last page that uses them. | The design is written as parts, not as utilities; two systems side by side would drift. |
| L2 | The phone's bar is printed by `PageHead`, not by the shell. | It needs the page's title and the way back; both are known there. |
| L3 | An incident's title is made from the alert's name and the namespace, in one function, `titleOf`. | There is no headline in the data yet (spec §5). One function to change when there is. |
| L4 | The incident page shows the analysis section by section with the parser it has. | The parser is pinned by 40 tests over model text; the look changes its markup, not its reading. |
| L5 | Between the tasks the pages that have not moved look broken. Nothing is deployed before the last task. | Images are pinned by commit; the live site stays on `bb85d09`. |

## Global Constraints

- **Contract first.** `nightjar/api/openapi.yaml` is the authority. The dashboard vendors it (`api/openapi.yaml`, `api/SOURCE`) and generates `src/api/schema.d.ts` with `npm run api`. Every new field is required in the schema; what can be missing is nullable.
- **The class names are the ones in `D/styles`.** No invented class, no utility class, no colour, size or shadow written outside `src/styles`. A part the design lacks is added to the stylesheet it belongs to, built from the tokens. The only inline styles are computed ones: a width in percent, a custom property (`--w`, `--n`), a position in a chart.
- **Behaviour is kept.** Every existing test's claim about data, wording of a refusal, focus, addresses, caching and roles holds after the move. A test is changed only where the markup it queries changed, and the report lists each claim that was dropped with the reason. Never weaken an assertion to make it pass.
- **Unknown is not zero.** A figure with no base shows a dash and says why; a read that failed says so; old data says how old it is.
- **Words:** sentence case, no emoji, no exclamation mark. A button says what happens. Text written by a model or a log is rendered as text, never as HTML.
- **Accessibility:** every control is a real button or link with a name; the state is in words, not only in colour; focus is visible and returns to where it was; contrast holds in both themes; the browser run's axe checks pass.
- **Sizes:** a source file stays under 300 lines and a function under 60. No `dangerouslySetInnerHTML`, no `any`.
- **Versions** are exact in `package.json`. No runtime dependency beyond the five named above.
- **The machine is a node of the live cluster.** Dashboard commands run under `taskset -c 0,1`, nightjar's under `taskset -c 2,3` with `go test -p 2`. Never run a write against the cluster.
- **No secrets, e-mail addresses, model names or private host names** in code, tests, commits or docs. Fixtures use `shop`, `orders-api`, `node-b`, `alice`.

## Review Focus

1. **Real incidents, not the drawn ones.** 49 of 50 rows are critical, almost none has a remediation, most cleared by themselves, the first line of an analysis is up to 600 characters. The Overview must read well with no proposal, no check, no price and one severity. Pinned in Tasks 4 and 5.
2. **A proposal that expires while the page is open.** The amber block must not invite an approval the agent will refuse. Pinned in Tasks 1 and 4.
3. **A read that fails or grows old** on a page whose top is one sentence: "All quiet" may only be said about data that was read. Pinned in Task 4.
4. **A long name without a break** (an image digest, a CamelCase alert, a namespace of 63 characters) in a row, a track, a night headline and a phone. Pinned in Tasks 2 and 6.
5. **The keyboard**: the finder, a user's menu, the filter's suggestions, the incident list with its preview. Pinned in Tasks 3, 5 and 8.

---

### Task 1: What the look needs from the API (`nightjar`)

**Files:**
- Modify: `api/openapi.yaml`, `internal/agent/api/gen/*` (generated), `internal/agent/api/{overview,incidents,incident,hosts_view,params}.go`, `internal/agent/overview/{overview,queries}.go`, `internal/agent/incidents/{list,detail,model}.go`, `internal/agent/hosts/{history,card,source}.go`
- Create: `internal/agent/incidents/progress.go`
- Modify (carries): `pkg/redact/secrets.go`, `internal/mcpserver/redact.go`, `cmd/agent/main.go`
- Test: beside each

**Interfaces — produces (contract):**

```yaml
Progress:        # required [stage, until]
  stage: {type: string, enum: [needs_you, applying, checking, not_held, held, no_fix, merged, fixed_by_agent, fixed_by_person, after_fix, cleared]}
  until: {type: string, format: date-time, nullable: true}
IncidentRow.progress, IncidentDetail.progress: Progress      # required
listIncidents: {name: q, in: query, schema: {type: string, maxLength: 100}}
SeriesPoint:     # required, added to at and count
  critical, warning, lower, resolved, checked, held: integer
  mttr_ms: number, nullable
  tokens: integer (int64)
  cost_usd: number, nullable
HostCard.lowest_7d: {type: array, items: {type: integer, nullable: true}}   # Mi, oldest first; 28 values, or empty when the host has no points
```

```go
// package incidents
type Progress struct { Stage string; Until *time.Time }
// progressSQL is the one expression that computes the stage; List and Detail both select it.
```

- [ ] **Step 1: Failing tests for the stage.** `internal/agent/incidents/progress_test.go`, on Postgres: one row per stage of the spec's table, read through both `List` and `Detail`, each expecting the stage and `Until`. Also: a proposal 16 minutes old is `no_fix`; the LAST remediation decides (an earlier `failed` with a later `proposed` is `needs_you`); a resolved incident with a `recovered` check on an earlier remediation is `fixed_by_agent`; an incident with a parent is `merged` whatever else it has.
- [ ] **Step 2: Run them; they fail to compile.**
- [ ] **Step 3: Write `progressSQL`** as a `LEFT JOIN LATERAL` over the last remediation (by `created_at DESC, id DESC`) and its check. The approval window is the constant the remediation package already has (`ExpiryMinutes`), not a second copy of 15.
- [ ] **Step 4: The filter `q`.** Case-insensitive contains, over `alertname`, `namespace` and `root_cause`, with `%`, `_` and `\` in the text escaped. Tests: `100%` finds a literal percent sign and nothing else; an empty or blank `q` filters nothing; a 101-character `q` is a 422.
- [ ] **Step 5: The series.** Severity: `critical` is `critical`; `warning` is `warning` or `high`; everything else, NULL included, is `lower` (case-insensitive). `resolved` and `mttr_ms` are about the incidents of that bucket (its `created_at`), measured from `alert_started_at` like the total. `checked` counts checks with a verdict other than `inconclusive` created in the bucket, `held` the `recovered` ones. Tokens are input plus output of the calls in the bucket; the cost sums the priced backends and is null when the bucket has no priced call. Test: the buckets' sums equal the window's totals, and an empty bucket is zeros and nulls.
- [ ] **Step 6: `lowest_7d`** for every host of a list in one query (not one per host), the same buckets as `HostHistory.lowest`.
- [ ] **Step 7: Carries.** `plainValue` takes an absolute path only with two segments or more (`/hunter2` is hidden, `/etc/app/config.yaml` is shown). `flagTakes` takes only the shape of a flag, `-x` or `--long-name`, so a log line that starts with `- ` is not one. `cmd/agent` with an argument it does not know prints one line to stderr and exits 2 before it opens anything; test with `health`, `--help` and `users`.
- [ ] **Step 8: Everything green** (`go build ./... && go vet ./... && golangci-lint run && go test -p 2 ./...` with the test database), commit in three commits (contract and progress; series, `q` and hosts; carries), push.

### Task 1b: A decision from the dashboard (`nightjar`)

Added on 2026-12-24, after the owner allowed it (spec §4 and §5.5).

**Files:**
- Modify: `api/openapi.yaml`, `internal/agent/api/gen/*` (generated), `internal/agent/api/{deps,roles,incident,people}.go`, `internal/agent/remediation/{execute,execute_gitops,store_card,remediator}.go`, `internal/agent/remediation/approval/{flow,actions}.go`, `internal/agent/slackapp/app.go`, `internal/agent/app/deps.go`, `internal/agent/people/access.go`
- Create: `internal/agent/api/decision.go`, `internal/agent/remediation/approval/decide.go`, `internal/agent/remediation/by.go`
- Test: beside each

**Interfaces — produces (contract):**

```yaml
/remediations/{id}/decision:
  post: {operationId: decideRemediation, body: {decision: approve | reject}}     # admin
    202 {status: executing}  |  200 {status: rejected}
    404 not_found | 409 expired | 409 already_decided | 422 | 503 unavailable
PeoplePolicy.dashboard_admins: integer     # active admins, who may approve on the dashboard; required
```

```go
// package remediation
func DashboardUser(username string) string            // "dashboard:alice", what approved_by holds
func Mention(by string) string                        // "<@U123>", or "alice (dashboard)"
func (r *Remediator) Claim(ctx, id, by) (ClaimResult, error)
func (r *Remediator) Run(ctx, id, by, claim) ExecResult     // Execute is Claim, then Run
func (s *Store) Place(ctx, id) (channel, ts, thread string, err error)   // the card's, else the incident's thread
// package approval
func (f *Flow) Decide(ctx, id int64, by string, approve bool) (Decision, error)
```

- [ ] **Step 1: Failing tests of `Decide`**, on Postgres with a fake tool client and a fake poster: approve claims before it returns and runs the tool once, after; the card goes to the progress text and then to the result; the note, the backup of a deleted object and the check follow as after a click; the second of two decisions is `AlreadyDecided` and the tool ran once, also when the first one was a click in Slack; past the window `Expired`, no tool call, and the card says so (the expiry sweep never sees that row again); reject flips the row, changes the card, runs nothing; a card that was never recorded falls back to the incident's thread; a failed card update stops nothing.
- [ ] **Step 2: The shutdown.** The run is tracked like a click's (`App.Wait`) and gets the drain's context; a decision that arrives while the agent drains is refused before the claim.
- [ ] **Step 3: Failing tests of the operation:** each role, no session, no CSRF token, an unknown id, a body that is neither, each refusal's code, an agent without a remediation flow. `minRole` says admin.
- [ ] **Step 4: Names.** `approved_by` with the prefix is a person `{id: "dashboard:alice", name: "alice"}` in every answer and is never looked up in Slack; every text that said `<@id>` uses `Mention`; the texts for Slack ids stay byte for byte (the golden tests).
- [ ] **Step 5: The People answer** counts the active admins; a decider of the dashboard is listed under its name.
- [ ] **Step 6: Green, commit, push.**

### Task 2: The parts (`nightjar-dashboard`)

**Files:**
- Create: `src/styles/{tokens,base,parts,scene,layout,prose}.css` (copied from `D/styles`), `src/styles/index.css` (the fonts and the six, in that order), `src/ui/{icon,brand,button,field,dialog,menu,tip,seg,status,block,rows,table,figures,events,scene,page}.tsx`, `src/lib/{progress,titles,words}.ts`
- Modify: `package.json`, `api/openapi.yaml`, `api/SOURCE`, `src/api/schema.d.ts`, `nginx/snippets/security.conf`, `test/forwarding.test.sh:81`, `.github/workflows/ci.yml` (the gate keeps "no inline script" and drops "no inline style")
- Test: `src/ui/*.test.tsx`, `src/lib/*.test.ts`

The old `src/ui/{blocks,stats,select,input,label,tone,…}.tsx` stay until their last user is gone.

**Interfaces — produces:**

```ts
// icon.tsx      56 names -> lucide icons, the map is D/icons.json; aria-hidden; data-size when not 18
export function Icon(p: { name: IconName; size?: 15 | 18 | 22 | 30; turn?: boolean }): JSX.Element
// brand.tsx
export function Bird(p: { width: number; asleep?: boolean; className?: string }): JSX.Element
export function Eye(p: { size?: number; onBlock?: boolean }): JSX.Element
export function Wordmark(p: { height?: number }): JSX.Element
// button.tsx
export function Button(p: ComponentProps<"button"> & { kind?: "primary" | "secondary" | "quiet"; icon?: IconName; busy?: boolean })
export function LinkButton(p: { to?: string; href?: string; kind?: …; icon?: IconName; children: ReactNode })   // href opens a new tab with rel="noreferrer noopener"
export function IconButton(p: ComponentProps<"button"> & { icon: IconName; label: string; framed?: boolean })
// field.tsx
export function Field(p: { label: string; optional?: boolean; help?: ReactNode; error?: ReactNode; children: (a: { id: string; "aria-describedby"?: string; "aria-invalid"?: true }) => ReactNode })
export function Input(p: ComponentProps<"input">)
export function RadioCards<T extends string>(p: { legend: string; name: string; value: T; onChange: (v: T) => void; options: { value: T; label: string; help: string }[] })
// dialog.tsx, menu.tsx, tip.tsx     Base UI
export function Dialog(p: { open: boolean; onOpenChange: (o: boolean) => void; title: string; lede?: ReactNode; children: ReactNode })
export function Menu(p: { label: string; items: ({ label: string; icon?: IconName; onSelect: () => void; disabled?: boolean } | "line")[] })   // its own trigger: the "more" IconButton
export function Tip(p: { content: ReactNode; children: ReactElement })
// seg.tsx
export function Seg(p: { label: string; items: { label: string; to: string; current: boolean; count?: string }[] })
export function SegButtons<T extends string>(p: { label: string; value: T; options: { value: T; label: string }[]; onChange: (v: T) => void })
// status.tsx
export type Step = "done" | "needs" | "working" | "failed" | "held" | "none" | "todo";
export function Sev(p: { severity: string | null })            // three bars; its name is the severity in words, "Unrated" for null
export function Track(p: { steps: [Step, Step, Step, Step]; label: string })
export function State(p: { kind: "needs" | "working" | "held" | "cleared" | "none" | "failed"; children: ReactNode })
// block.tsx
export function Block(p: { kind: "needs" | "working" | "held" | "failed"; title: string; meta?: ReactNode; what: ReactNode; why?: ReactNode; actions?: ReactNode; small?: boolean })
// scene.tsx
export function Scene(p: { title: ReactNode; above?: ReactNode; lede?: ReactNode; actions?: ReactNode; foot?: ReactNode; children?: ReactNode })   // flat without children
export type Unit = { key: string; blocks: ("critical" | "warning" | "lower" | "plain")[]; tip: ReactNode; label: string; to?: string };
export function Perch(p: { units: Unit[]; label: string; bird?: "awake" | "asleep"; low?: boolean })
export function Way(p: { steps: { step: Step; title: ReactNode; note?: ReactNode }[] })
// page.tsx
export function PageHead(p: { crumbs: [string] | [{ label: string; to: string }, string]; live?: ReactNode; children?: ReactNode })   // prints the phone's bar too
export function Live(p: { at: number; failed: boolean })
export function Page, Section(p: { title: string; id?: string; note?: ReactNode; more?: ReactNode; children }), Columns, Split(p: { side: "right" | "left" | "preview" }), Aside(p: { label: string })
// rows.tsx, figures.tsx, events.tsx, table.tsx
export function Rows, Row(p: { to: string; lead?: ReactNode; title: ReactNode; sub?: ReactNode; end?: ReactNode; current?: boolean; children?: ReactNode })
export function Lines, Line, Kv(p: { rows: [string, ReactNode][] }), Links
export function FactStrip(p: { facts: { name: string; value: string; change?: string; way?: "better" | "worse"; line?: (number | null)[]; tone?: "twilight" | "leaf" }[] }), Facts, Spark, Bar(p: { of: number; value: number })
export function Events(p: { items: { at: string | null; time: string; kind: "alert" | "agent" | "person" | "needs" | "held"; title: ReactNode; text?: ReactNode }[] }), Chain
export function Table, …   // role and data-label as today; `act` marks the cell with the controls
// lib/progress.ts
export function progressView(p: Progress, now: Date): { steps: [Step, Step, Step, Step]; words: string; kind: "needs" | "working" | "held" | "cleared" | "none" | "failed" }
// lib/titles.ts
export function titleOf(i: { alertname: string; namespace: string | null }): string     // "KubernetesApiServerDown", null -> "Kubernetes api server down"; "HighErrorRate", "shop" -> "High error rate in shop"
export function firstSentence(text: string, max?: number): string                        // of an analysis, markup taken off, cut at a word with "…"
export function describeFix(r: { action: string; params: Record<string, unknown> }): { what: string; target: string | null }
// lib/words.ts
export const count = (n: number): string      // "One" … "Ten", then digits
export function openSentence(open: number, waiting: number): string
```

- [ ] **Step 1: Vendor the contract** of Task 1's last commit; `npm run api`; the four type errors in fixtures are fixed by adding the new fields to them.
- [ ] **Step 2: Failing tests for `lib/`.** `progressView`: one case per stage, with the words of the table below; `until` in the past reads "Checking, overdue"; a stage the page does not know reads its own text and no colour. `titleOf`: acronyms stay whole (`PVCAlmostFull` is "PVC almost full", `APIServerDown` "API server down"), the empty name is "Unnamed alert". `firstSentence`: takes `*bold*`, `` `code` ``, `_it_` and `<url|label>` off; never cuts inside a word; at most 160 characters. `describeFix`: restart, scale, image, resources, env, undo, cordon, uncordon, drain, delete an orphan, a Flux reconcile; anything else is the action's name in words. `openSentence(0, 0)` is "All quiet. Nothing is open."; `(1, 0)` "One incident is open."; `(3, 1)` "Three incidents are open. One is waiting for you."; `(3, 2)` "Three incidents are open. Two are waiting for you."; `(1, 1)` "One incident is open and waiting for you."

  | stage | steps | words |
  |---|---|---|
  | needs_you | done done needs todo | Needs you |
  | applying | done done working todo | Applying the fix |
  | checking | done done working todo | Checking, 3 min left; "Waiting for the pull request" when `until` is null |
  | not_held | done done failed todo | The fix did not hold |
  | held | done done done held | The fix held |
  | no_fix | done done none todo | No fix proposed |
  | merged | done done none none | Handled in another incident |
  | fixed_by_agent | done done done held | Fixed by the agent |
  | fixed_by_person | done done done held | Fixed by on-call |
  | after_fix | done done done done | Cleared after a fix |
  | cleared | done done none done | Cleared by itself |

- [ ] **Step 3: Write `lib/`,** run, green.
- [ ] **Step 4: The styles, the fonts and the dependencies.** `src/styles/index.css` is imported by nothing yet but the tests' setup and Task 3's `main.tsx`.
- [ ] **Step 5: The parts,** test first, one file at a time. Each test asserts the class names and the roles of the matching piece of `D/pages`, and the behaviour: `Dialog` closes with Escape and gives the focus back, `Menu` opens with Enter, moves with the arrows and closes on select, `Tip` is described by and shown on focus, `Button busy` keeps its name and is not pressed twice, `Perch` prints one control per unit with a name ("Dec 9, 14 incidents") and none for a unit without `to`, `Way` says each step's state in words for a screen reader, `Table` keeps `role` and `data-label`.
- [ ] **Step 6: `npm run typecheck && npm run lint && npm test && npm run build`** green; commit; push.

### Task 3: The shell and the gate

**Files:** Create `src/app/{Rail,Tabs,Finder}.tsx`, `src/app/{nav,finder}.ts`, `src/pages/More.tsx`; modify `src/app/{Shell,router,theme}.tsx?`, `src/auth/SignIn.tsx`, `src/pages/{Account,Forbidden,NotFound}.tsx`, `src/main.tsx`, `index.html`; delete `src/app/icons.tsx` when its last user is gone.

**Interfaces — consumes** Task 2. **Produces:** `openFinder(): void`, the route `/more`, `NAV: { label; min: Role; items: { to; label; icon }[] }[]`.

- [ ] **Step 1: Failing tests.** The rail shows the groups the role may open, the current page, and the open count ("3", "999+", a quiet "?" when it could not be read, nothing at zero). The tabs are Overview, Incidents, Digests and More, and More is current on every page that has no tab of its own. Ctrl K and ⌘K open the finder from anywhere but a text field that has an open suggestion list; it lists the pages of the role, the open incidents and, from the third character on, incidents by `q` (debounced 250 ms, the last answer wins); Enter goes there; it closes on navigation; "Dark theme", "Light theme", "Follow the device" and "Sign out" are commands. A failed read says so in the list.
- [ ] **Step 2: Build it** as `D/pages/{Overview,More,SignIn,SignInAgain,CannotOpen,Account,NoAccess,NotFound}.html`. `main.tsx` imports `src/styles/index.css` and no longer the old stylesheets. Everything the shell does today stays: the skip link, the page's name said once to a screen reader, a shared 403 that ends with the page, the sign-out that says when it failed, `?next=` with its hash. The two `theme-color` values become the night, `#0e1526`, in both schemes, since that is what the phone's bar touches.
- [ ] **Step 3: Sign-in** keeps its throttling words and "Your session ended". A 401 that arrives after signing out does not say it (`me` is already null). `client.ts` takes an error code only when it is a string.
- [ ] **Step 4: Green, commit, push.**

### Task 4: The Overview

**Files:** rewrite `src/pages/Overview.tsx`, `src/pages/overview/*`; tests beside them.

- [ ] **Step 1: Failing tests** over fixtures of three kinds: the drawn one (a proposal, a check, prices); the real one (30 days, 49 critical and 1 warning, no remediation, no check, no price, nothing open); nothing at all (a fresh database). Claims: the sentence of `openSentence` counts `state=open` rows and the `needs_you` ones; the bird sleeps at zero; "All quiet" is not said while the open list is loading or could not be read ("The open incidents could not be read."); the note under the branch names the window's peak ("Dec 9: 14 incidents, the most in a day") and is left out when the peak is 1; a column's link carries its day as `from` and `to`; hours use the reader's own zone and days UTC, as `bucketLabel` does.
- [ ] **Step 2: The decision block** takes the oldest `needs_you` row, reads its detail, and shows `describeFix`, the first sentence of the cause, and when it was proposed. Its button is "Review the fix", the way to the incident, where the decision is made. When `until` passes while the page is open the block goes, without waiting for the next read. More than one: "Two more wait for you", a link to the open list.
- [ ] **Step 3: The facts.** Resolved in percent of the window with points against the window before; mean time to resolve; checks that recovered of those that concluded ("none tried" with a dash when there is none, "1 made it worse" when there is one); the cost of the priced backends, or the tokens when none is priced. Each with its line from the series; a null is a gap, and a line of fewer than two points is not drawn.
- [ ] **Step 4: The columns and the table.** "What keeps coming back": the alert as its title, its name and namespace under it, a bar on one scale, the count, when last, a link to that filter. "Recently resolved": the five newest resolved with how each ended. "What each model used" keeps every figure of today's table.
- [ ] **Step 5: Green, commit, push.**

### Task 5: The incident list

**Files:** rewrite `src/pages/Incidents.tsx`, `src/pages/incidents/{IncidentTable→IncidentRows,FilterForm→FilterBar,Pager}.tsx`, extend `filters.ts` with `q`; create `src/pages/incidents/{Preview.tsx,suggest.ts}`.

- [ ] **Step 1: Failing tests.** `filters.ts`: `q` in the address and the query, every old address still lands. `suggest.ts` (`suggest(text, now): { label: string; patch: Partial<Filters> }[]`): "crit" offers severity critical; "shop" offers namespace shop, alert shop and "contains shop"; "2026-12-09" offers that day; "yesterday", "last 7 days". The bar: a chip per active filter, removed with its button or with Backspace in the empty field; Enter takes the highlighted suggestion; Escape closes the list and keeps the text.
- [ ] **Step 2: The rows,** grouped by the reader's day ("Today", "Yesterday", "Sunday, December 20"), each with severity, title, alert and namespace (and cluster, where there is more than one), track, words and time. A row whose words are new after a refetch wears `nj-changed` once; the first answer and a changed filter mark nothing. Loading a next page withholds the figures of the old answer, as today.
- [ ] **Step 3: The preview** (from 1200px, not rendered below): the first row, then the row under the pointer or the focus after 120 ms; it reads the detail once per incident and shows its title, its first sentence, the decision block when one applies, its events, and the two ways on. While it loads it keeps its place.
- [ ] **Step 4: Green, commit, push.**

### Task 6: One incident

**Files:** rewrite `src/pages/Incident.tsx`, `src/pages/incident/*`, `src/text/RcaView.tsx`; `lifecycle.ts` becomes `way.ts`.

**Interfaces — produces:** `wayOf(d: IncidentDetail, now: Date): { step: Step; title: string; note: string }[]`, `eventsOf(d, now): EventItem[]`, `checkView` as it is today.

- [ ] **Step 1: Failing tests.** `wayOf`: fired (or recorded, and it says so), cause found with the confidence, one step per remediation in the order they were proposed ("Fix 1 did not hold"), the check that is due, resolved; at most six steps, the oldest fixes folded into "2 earlier fixes". `eventsOf`: changes and commits, the alert, the cause, each fix with who decided and its check, each reply, the end, in time order, with the day where it is not the incident's own.
- [ ] **Step 2: The page** as `D/pages/Incident.html`: the night with severity, alert, namespace, cluster, how long it is or was open, the title, the first sentence of the TL;DR and the way; the block for `needs_you`, `applying`/`checking`, `not_held` and `held`; the analysis as sections of `nj-doc`, with the TL;DR's full text first; what happened; for developers what the harness did. The pane: started, namespace, cluster, confidence, how many calls and tokens, cost by backend, who confirmed; the alerts that fired with it; the thread, the trace, the draft.
- [ ] **Step 2b: The decision** (spec §4, Task 1b): for an admin the block's buttons are Reject and Approve; Approve opens a dialog with what will run, the cluster and target, why, and the exact parameters. For every other role the block leads to the Slack thread.
- [ ] **Step 3: Everything the page showed is still there**: a remediation's parameters and result, the withheld manifest's note, "Not read: …" under the changes, a merged alert's own words, the 404 of an incident that is not there, hashes that scroll to a section.
- [ ] **Step 4: Green, commit, push.**

### Task 7: Postmortems, a draft, digests

**Files:** `src/pages/{Postmortems,Postmortem,Digests}.tsx`, `src/text/{markdown,digest}.tsx`; tests beside them.

- [ ] **Step 1: Tests move first,** claim by claim (see Global Constraints).
- [ ] **Step 2: Build** as `D/pages/{Postmortems,Postmortem,Digests}.html`. A draft's contents are its `h2` headings; Copy Markdown and Download stay. Digests: the days in the left pane with their first line, the day in `#digest-<day>` or the newest beside it, one day at a time.
- [ ] **Step 3: Green, commit, push.**

### Task 8: Users, and the end of the old look

**Files:** `src/pages/Users.tsx`; delete `src/styles/{atlas,content,tables,text,charts,incident,shell,tailwind}.css`, the Space Grotesk files, `src/charts/*`, `src/ui/{blocks,stats,select,input,label,tone,…}` and every other file with no user left, `@radix-ui/react-slot`, `class-variance-authority`, `clsx`, `tailwind-merge`, `tailwindcss`, `@tailwindcss/vite`; `scripts/shots.cjs`.

- [ ] **Step 1: Users** as `D/pages/{Users,UserNew}.html`: the menu of each row (change role, new password, disable or enable; not for yourself), the dialog with the three role cards and a proposed first password that can be copied. The API's refusals stay in words beside the field they are about.
- [ ] **Step 2: Delete the old look.** `grep -rn` for each deleted class name in `src` finds nothing; `npm ls` has no Tailwind and no Radix.
- [ ] **Step 3: The browser run** (`scripts/shots.cjs`) follows the new markup and keeps every check it makes; it gains: no element wider than the window at 390, 820, 1440 and 1920 in both themes; the finder from the keyboard; the preview at 1440 and its absence at 1024; the way hanging down at 390; reduced motion leaves no running animation.
- [ ] **Step 4: Green, commit, push.** `README.md` says what `src/styles` and `src/ui` are and the rule for adding a part.

### Task 9: Review, deploy, close

- [ ] The final review of both ranges; one fix wave; a scoped re-review.
- [ ] Every page over the private copy of real rows, 390, 1440, light and dark, as each of the three roles, by the controller.
- [ ] GitOps: the agent's image first, waited for, then the dashboard's. Checks through the LAN ingress.
- [ ] `docs/MEMORY_BANK.md`; the brand README's type section; the ledger's rulings to the owner; the workspace deleted.
