# Nightjar phase 4: the dashboard — design

Date: 2026-12-20. Parent spec: `docs/2026-12-05-go-rewrite-design.md` (§4 Dashboard shape, §9 phase 4, §10, §11).
Status: draft for the owner's approval.

## 1. Intent

The TypeScript agent served a read-only incident dashboard from inside its own process: about 20
server-rendered pages (14.6k lines, `devops-ai-agent/src/dashboard/`) and two React Flow maps, behind
one shared password, published at `agent.annasik.cloud/`. The Go agent that replaced it on
2026-12-20 serves no dashboard, so that URL answers 503 today.

Phase 4 brings the dashboard back as its own application, `nightjar-dashboard` (Vite + React +
TypeScript), that reads every piece of data through an API the Go agent exposes. The parent spec
chose this shape because the dashboard will become a CRUD application: the data and its rules must
have one owner, the agent, and never be written twice.

The owner has added a requirement the parent spec had deferred: **people sign in as themselves,
with a role.** That is what lets the dashboard stay public and later write.

## 2. Goals, non-goals, anti-goals

**Goals**
- Every page of today's TS dashboard renders in `nightjar-dashboard` from the agent's API (the
  checklist in §9 is the definition of done).
- The look is Atlas, as today, rebuilt on Tailwind + shadcn (owner, 2026-12-20).
- Users with roles: `admin`, `developer`, `read_only` (owner). Sign-in is local username + password;
  every account is created by an admin. OAuth comes later (§5.3, "Later: OAuth").
- The API is resource-shaped so CRUD later is new verbs on existing resources, not a new API.
- The API and the proxy are ready for streaming, so a later in-dashboard chat with the agent needs
  no rework (§5.6).

**Non-goals (phase 4)**
- New product features beyond users and roles. The chat, write actions on incidents and approving
  remediations from the dashboard come later.
- The Go bench runner and replay `tools`/export/candidates. They are a separate sub-project after the
  dashboard (phase 5 needs the runner); `/bench` here only renders recorded history.
- OAuth/OIDC sign-in (owner, 2026-12-21: username + password first; later either in-app OIDC or the
  oauth2-proxy the cluster already runs).
- Self-service sign-up, password reset by email (the agent has no mail sender), MFA for local accounts.

**Anti-goals** (failure even if it works)
- Data rules in two places: no SQL, no role checks that only exist in React, no business logic in the
  dashboard container.
- A public page or API reachable without a session, other than sign-in itself and the static bundle.
- A dashboard that costs the Pis noticeably: the dashboard container must stay in single-digit MiB.
- Losing the hard-won UI rules of today's dashboard (`src/dashboard/CLAUDE.md`) by rewriting from
  memory instead of from them.

## 3. Constraints

- **Hardware:** k3s on three Raspberry Pis (arm64). Images build for amd64 + arm64.
- **Agent:** the Go agent (`cmd/agent`, `internal/agent/app`) runs one replica (owner's call), shares
  Postgres (CNPG) and Valkey, applies migrations 001–027 at boot; the next migration is `028`.
- **Network:** `agent.annasik.cloud` goes through Cloudflare's tunnel to ingress-nginx. `/alert` and
  `/health` stay in-cluster; `/vm/` keeps its own Ingress (gitops `ingress-vm.yaml`).
- **Repos and contracts:** Go monorepo `nightjar` (public); new repo `nightjar-dashboard`; umbrella
  chart `devops-ai-helm-charts` (validation in `_validate.tpl`, render checks in `lint.yml`); GitOps
  `gitops-devops-ai-manifest` (public — never an email or personal detail in file content).
- **`DASHBOARD_PASSWORD` stays in the Secret.** The mcp-server's `authTokenSecret` reads the key
  `devops-agent-secret`/`DASHBOARD_PASSWORD` (gitops base release); deleting it as an unused
  dashboard setting would take the MCP token with it.
- **Today's URL paths stay valid.** The agent posts `DASHBOARD_PUBLIC_URL` links (postmortems,
  incidents) into Slack; the dashboard's routes keep `/incidents/:id`, `/postmortems/:id`, `/nodes/…`,
  `/memory/…`, `/harness/…` and the rest so old links land on the same page.
- **Go stack rules** (parent spec §7): standard library first, layout by domain, files ≤300 lines
  target / 400 hard, funlen 60/40, gocognit 20, depguard (`pkg/` never imports `internal/`).

## 4. Approaches considered

**Look** — chosen by the owner after mockups (artifact "Nightjar Dashboard Directions"):

| | Trade-off | |
|---|---|---|
| Port Atlas's CSS as is | most faithful, fastest; carries ~200 KB of legacy CSS into React | not chosen |
| **Atlas rebuilt on Tailwind + shadcn** | same look, tokens aliased to Atlas variables as the React Flow maps already do; every page re-composed | **chosen** |
| Console (three-column on-call workspace) | dense, CRUD-ready; less friendly on a phone | not chosen |
| Briefing (daily narrative home) | close to the digest; weak for filtering many incidents | not chosen |

**Sign-in** — the owner chose local accounts as the default with OAuth as an option, accounts created
by an admin only (over Sign in with Slack only, or GitHub/Google only), and then scoped phase 4 to
local accounts alone; OAuth follows later.

**Architecture** — chosen by the owner:

| | Trade-off | |
|---|---|---|
| **A. SPA in its own repo, served by nginx that proxies `/api/v1/*` to the agent** | matches the parent spec (own repo and Deployment); releases apart from the agent; ~5 MiB; one more chart component and one Go codegen dependency | **chosen** |
| B. The agent embeds and serves the SPA | no extra Deployment; every UI change is an agent release; contradicts the parent spec | not chosen |
| C. Next.js with a Node server (SSR/BFF) | server rendering; a 100–150 MiB runtime on a Pi, a second home for auth and data rules, SSR buys nothing behind a login | not chosen |

## 5. Design

### 5.1 Components and request flow

```
browser ──https──▶ Cloudflare ──▶ ingress-nginx  agent.annasik.cloud
                                       ├─ /vm/        → agent :3000 (unchanged, own Ingress)
                                       └─ /           → nightjar-dashboard :8080
                                                          ├─ /            static SPA (index.html, hashed assets)
                                                          └─ /api/v1/*    proxy → agent Service :3000
agent (Go): /api/v1/* handlers ─ sessions, roles ─ Postgres, Valkey, MCP, LLM
```

- `nightjar-dashboard` image: `nginxinc/nginx-unprivileged` (or equivalent distroless-style static
  server), runs as non-root, read-only root filesystem. nginx forwards **only** `/api/v1/` to the agent
  — `/alert`, `/health`, `/vm/` are not reachable through it. SPA routes fall back to `index.html`.
- The agent serves `/api/v1/*` on its existing port 3000 (no new port). The dashboard is the only
  caller; `/api/v1/` is not routed by any Ingress directly.
- Same origin for page and API, so the session cookie needs no CORS and an `EventSource` sends it.

### 5.2 The API (`nightjar/api/openapi.yaml`)

- **Contract first, generated on both sides.** Go: `oapi-codegen` generates types and a
  `net/http` strict-server interface into `internal/agent/api/gen` (build-time only; the generated
  code is committed and CI fails when it is stale). TS: `openapi-typescript` generates types and the
  dashboard calls the API through `openapi-fetch`. A contract change breaks the side that has not
  followed, like the other cross-repo contracts.
- **Resource-shaped**, `/api/v1/...`, JSON, `snake_case` fields; collections take filter query
  parameters and return `{items, total, has_more}` with today's fixed page size of 10 for incidents
  (`PAGE_SIZE`, `COUNT_CAP = 5000` carried over). Errors are `{error: {code, message}}`; 401 for no
  session, 403 for a role that may not, 404, 422 for invalid input, 503 for a dependency that cannot be
  read. A source that could not be read is **reported in the payload** (`unread: ["…"]`) rather than
  returned as empty — the agent-wide rule "unknown ≠ none".
- **Every database acquire carries a ctx deadline** (carried from 3f); every MCP read has the per-cluster
  deadlines today's pages use (12 s per cluster, 25 s for the nodes page, 10 s for an inventory).
- **Code layout:** `internal/agent/api` (router, middleware, the generated interface's implementation
  split by domain: `incidents`, `hosts`, `memory`, `agentinfo`, `bench`, `users`, `auth`), reusing the
  existing domain packages (`incidents`, `vm`, `onboarding`, `cluster`, `remediation`, `trace`,
  `digest`, `postmortem`). SQL that today lives in `src/dashboard/queries.ts` is ported into the owning
  domain packages, not into `api`.
- **Streaming convention (reserved now, used later):** an event stream is `GET …/events` answering
  `text/event-stream` (SSE), authenticated by the same session, one JSON object per `data:` line.
  No phase-4 endpoint streams; the convention and the nginx settings exist so a chat can be added.

**Resources, mapped from today's pages** (role = minimum role; `admin` ⊃ `developer` ⊃ `read_only`):

| Today's page | Endpoint(s) | Role |
|---|---|---|
| `/` Overview | `GET /overview?range=24h\|7d\|30d` (KPI shelf, series with empty buckets, outcomes, recurring, token usage, backends) | read_only |
| `/incidents` | `GET /incidents?state&severity&namespace&alertname&q&verdict&page` | read_only |
| `/incidents/:id` | `GET /incidents/{id}` (row, RCA text, remediations + checks, feedback, changes, children, LLM usage, lifecycle) | read_only |
| incident page, "What the harness did" panel | `GET /incidents/{id}/harness` (gate and tool events, a tool result's size and first line) | developer |
| nav badge | `GET /incidents/open-count` (60 s cache, capped) | read_only |
| `/postmortems`, `/postmortems/:id(.md)` | `GET /postmortems`, `GET /incidents/{id}/postmortem` | read_only |
| `/digests` | `GET /digests` (stored mrkdwn) | read_only |
| `/nodes`, `/nodes/c/:c`, `/nodes/h/:h` | `GET /hosts`, `GET /clusters/{name}/hosts`, `GET /hosts/{id}` (+7-day history) | read_only |
| `/topology` | `GET /topology` (the model; the graph is built in the client) | read_only |
| `/cluster?cluster=&ns=` | `GET /clusters`, `GET /clusters/{name}/inventory`, `GET /clusters/{name}/model?ns=` | read_only |
| `/memory`, `/memory/alert` | `GET /memory/alerts`, `GET /memory/alerts/key?name=&ns=` (incl. the agent's own recall text) | developer |
| `/memory/threads(/:ts)` | `GET /memory/threads`, `GET /memory/threads/{ts}` | developer |
| `/context`, `/prompt`, `/context/:skill` | `GET /agent/context`, `GET /agent/prompt`, `GET /agent/skills/{name}` | developer |
| `/harness`, `/harness/:gate` | `GET /harness`, `GET /harness/gates/{name}` | developer |
| `/api/trace/:ts` | `GET /traces/{ts}` | developer |
| `/api/replay-candidates` | `GET /replay/candidates?days=` | developer |
| `/bench` | `GET /bench/history` (recorded history, embedded in the agent image) | developer |
| `/people` | `GET /people` (Slack access lists + activity + names) | admin |
| new: Users | `GET/POST /users`, `GET/PATCH /users/{id}`, `POST /users/{id}/password`, `DELETE /users/{id}/sessions` | admin |
| sign-in | `POST /auth/login`, `POST /auth/logout`, `GET /auth/me`, `POST /auth/password` (own) | public / any |

Pure presentation stays in TypeScript and moves into the dashboard nearly as written: the RCA mrkdwn
parser (`rca.ts`), the markdown subset (`markdown.ts`), the digest parser, chart geometry, and the two
graph builders (`topology-graph.ts`, `cluster-graph.ts`) with their tests. The API returns raw text
(RCA, digest, prompt) and models; the client renders them. Shaping that is a claim about the system
(the topology model, the nodes model, the cluster model, recall text) is computed in Go.

### 5.3 Users, roles and sessions

**Roles** (owner, 2026-12-20):

| Role | Pages | Actions now → later |
|---|---|---|
| `read_only` | Monitor: Overview, Incidents + RCA, Hosts, Digests, Postmortems, Topology, Cluster | read |
| `developer` | the above + Agent: Alert memory, Conversations, Context/Prompt/skills, Harness, Benchmark, traces | read → agent CRUD later (confirm an RCA, feedback, possibly approve remediations) |
| `admin` | everything + People + Users | manage users: create, disable, set role, reset password |

The API enforces the role on every endpoint (middleware reading the role from the session, plus a
per-route minimum declared next to the route). The SPA hides what a role cannot open; that is a
convenience, never the check.

**Storage** — migration `028_users.sql`:
- `users(id, username UNIQUE, email UNIQUE NULL, display_name, role, password_hash NULL, disabled_at,
  created_at, created_by, updated_at, last_login_at)`; `role` is a `CHECK` over the three values.
- `sessions(id_hash PRIMARY KEY, user_id, created_at, last_seen_at, expires_at, user_agent, ip)` — the
  cookie holds a random 256-bit id; only its SHA-256 is stored.
- Counters for sign-in throttling in Postgres or Valkey (builder's choice; §8).

**Local accounts.** Password hashed with argon2id (`golang.org/x/crypto/argon2`; parameters sized for
the Pi, ~50–100 ms per hash measured on worker1). Admins set an initial password; the user may change
their own. A disabled user's sessions are deleted at once.

**Sign-in throttling, never lockout** (decided in this design; the key was changed by the 4a final
review, ruling R20). The page is public, so neither a hard lockout nor a delay shared by everyone who
types a username is safe: either lets a stranger keep the only admin out. Failures therefore add a
growing delay (1 s, 2 s, 4 s … capped at 60 s) per **username and client address together**, and a
client address gets at most 20 failures per 10 minutes. The client address is Cloudflare's
`CF-Connecting-IP`, which the dashboard's nginx forwards as `X-Real-IP` after overwriting whatever the
request carried; the agent trusts it because `/api/v1/` is reachable only through that nginx. If the
header is missing, the agent falls back to the username alone and logs once. Responses never say
whether the username exists.

**Recovery.** A forgotten admin password is reset with the agent binary itself:
`kubectl exec deploy/<agent> -- /app users reset-password <username>` prints a one-time password
(distroless has no shell, but exec of the binary works). No other back door.

**First admin.** When `users` is empty at boot, the agent creates one admin from
`NIGHTJAR_ADMIN_USERNAME` + `NIGHTJAR_ADMIN_PASSWORD` (a Secret). Unset with an empty table → the
API's sign-in answers that no account exists and the agent logs how to create one; it never creates
a default password. After the first admin exists, the variables are ignored.

**Later: OAuth** (not in phase 4). Two paths stay open and neither needs anything from phase 4 but the
nullable, unique `users.email`: in-app OIDC (authorization code + PKCE, an identity table in its own
migration, an OAuth login linked only to an account an admin created, by verified email), or the
oauth2-proxy the cluster already runs in front of the dashboard, with the agent trusting its identity
header from that proxy alone and mapping the email to an admin-created account. The owner decides
when OAuth is added.

**Sessions.** Cookie `__Host-nj_session`: HttpOnly, Secure, SameSite=Lax, Path=/; idle timeout 12 h, absolute
lifetime 7 days (builder may tune; §8). Sign-out deletes the row. CSRF: every non-GET request must carry
`X-CSRF-Token` equal to a per-session token returned by `GET /auth/me` (double submit bound to the
session), and the Origin header must be the dashboard's own.

### 5.4 The dashboard application (`nightjar-dashboard`)

- **Stack:** Vite + React + TypeScript (strict), React Router, TanStack Query (cache, refetch on focus;
  the overview and incident list refetch every 60 s when unfiltered, as today's meta-refresh did),
  Tailwind v4 + shadcn components (vendored), React Flow + dagre for the two maps, `openapi-fetch` with
  generated types. Node is build-time only; nothing Node runs in the cluster.
- **Look:** Atlas. The design tokens (`--surface`, `--text`, `--accent`, the `--mark-*` and tone ramps,
  the rail's ink scope, `--fs-*`, `--sp-*`, `--maxw`) are ported from `src/dashboard/styles/*.ts` into
  one CSS file; Tailwind's theme names alias them (as `client/tailwind.css` already does for the maps).
  Space Grotesk for display only, served from the bundle. Light and dark from `prefers-color-scheme`,
  with the Auto/Light/Dark control stored per browser (localStorage; no server state).
- **UI rules carried over** (each is in today's `src/dashboard/CLAUDE.md` with its reason; the builder
  reads that file before building a page): severity never by colour alone (dot + word, spine, legend);
  firing shown by weight, resolved dim; one accent, spent on selection, links, the chart and the lead
  figure; sentence-case labels; every figure that names a set links to it; tables declare their phone
  form (cards / stack / pairs); the line chart draws empty buckets and labels only the peak and the
  current period; an unread source is shown as unread, never empty; the incident page's lifecycle and
  `.detail` grid; nothing a reader must read is set in the display face.
- **Rendering model text safely:** React's escaping replaces today's `esc()`-first rule. No
  `dangerouslySetInnerHTML` anywhere; the RCA, markdown and digest parsers return element trees.
  CSP on the static server: `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'
  data:; connect-src 'self'; frame-ancestors 'none'` (inline styles only if a library requires them,
  stated in the nginx config with the reason).
- **Navigation:** the rail's groups follow the roles: Monitor for everyone, Agent for developer+,
  Admin (People, Users) for admin. A route the role cannot open is not in the rail and shows a 403
  page if typed.

### 5.5 Deployment

- **Images and CI:** `nvlannasik/nightjar-dashboard:sha-<short>` + `:latest`, linux/amd64 + arm64,
  built in the `nightjar-dashboard` repo's CI (typecheck, lint, unit tests, generated-client freshness
  against a pinned `openapi.yaml`, build, image).
- **Chart:** a new subchart in `devops-ai-stack` (Deployment, Service, ConfigMap with the nginx config,
  Ingress for `/`). `_validate.tpl` checks that the dashboard's upstream equals the agent Service and
  port it derives (the same "values that mean nothing alone" rule as the MCP token). The agent subchart
  gains the first-admin env and its Secret reference. Chart version bump; `lint.yml` render checks for the
  new component.
- **GitOps:** the agent's base Ingress `/ → 3001` (dead since the cutover, ruling R14) moves to the
  dashboard Service; `ingress-vm.yaml` is untouched. Pinned image tags, never `latest`.
- **Rollback:** dashboard and agent roll back independently. Rolling the agent back to TS would leave
  the dashboard calling an API TS does not have; the TS rollback recipe gains "point `/` back at the
  agent's 3001".

### 5.6 Chat later, prepared now

A later chat page posts `POST /api/v1/chats/{id}/messages` and listens on
`GET /api/v1/chats/{id}/events` (SSE). The agent runs it through the same path a Slack mention takes —
thread lock, conversation memory, investigation loop, gates, LLM router — with a thread id of its own
(`dash:<id>`). Phase 4 delivers only what that needs to not be rework: the SSE convention in the
contract, nginx `proxy_buffering off` + long read timeout on `/api/v1/**/events`, and sessions/roles
that already apply to every route.

## 6. Work order (sub-projects)

1. **4a — API foundation and sign-in:** `openapi.yaml` skeleton, codegen on both sides, `internal/agent/api`
   router and middleware, users/sessions/roles (migration 028), local login, throttling, first-admin
   bootstrap, the reset-password command, the Users admin page in a minimal dashboard shell (rail, theme, sign-in page), the dashboard
   repo, image, chart component, GitOps — so the deploy path and security exist before any data page.
2. **4b — Monitor pages:** Overview, Incidents list and detail (RCA, lifecycle, remediation verdicts),
   Postmortems, Digests.
3. **4c — Hosts and maps:** Hosts (fleet, cluster, host + history), Topology, Cluster.
4. **4d — Agent pages:** Alert memory, Conversations, Context/Prompt/skills, Harness, Benchmark history,
   traces, replay candidates, People.
5. **Later, separate:** the Go bench runner, replay tools/export/candidates CLI (phase 5 needs the runner).

Each sub-project ends deployed in dev and checked in a browser (light, dark, 390 px).

## 7. Quality gates

- **Contract:** generated code is fresh on both sides (CI), and every endpoint has a Go handler test
  against the generated types.
- **Roles:** one table-driven test per endpoint × role (allowed, 403, and 401 without a session).
- **Auth:** brute force (backoff per username and address and per-address limit, no lockout), CSRF (missing/wrong token, foreign Origin), session
  revocation on disable and sign-out, first-admin bootstrap only on an empty table, the reset command.
- **Parity:** a page-by-page checklist (§9) checked in a real browser against dev data; the pure TS
  modules keep their ported tests; Go loaders ported from `queries.ts` get table tests with the same
  cases (empty buckets, NULL namespace key, `IS NOT DISTINCT FROM`, verdict buckets).
- **Resource report:** memory/CPU of the dashboard pod and the agent before/after (informative).

## 8. Left to the builder

- argon2id parameters (measured on a Pi), exact session timeouts, and where rate-limit counters live
  (Postgres vs Valkey), within §5.3's bounds.
- The nginx image choice and its config details, within §5.1's rules.
- How the Go loaders are split across domain packages, within the layout rules.
- Component structure inside the dashboard repo, following today's one-module-per-page rule.
- Where the bench history file lives in `nightjar` (it moves from `devops-ai-agent/bench/results/`).

## 9. Done when (phase 4)

Every row renders from the API in dev, for the roles stated, in light, dark and at 390 px:
Overview · Incidents (filters, verdict chip, pager) · Incident detail (RCA sections, lifecycle,
remediation verdicts, feedback, changes, related, usage, trace link; "What the harness did" for developer+) · Postmortems + draft · Digests ·
Hosts fleet · Hosts cluster (control-plane budget) · Host (7-day history) · Topology map + tables ·
Cluster (namespace list, map, workloads) · Alert memory + key page · Conversations + thread · Context ·
Prompt · Skill · Harness + gate · Benchmark history · People · Users (create, disable, role, password) ·
sign-in and sign-out (local accounts). `agent.annasik.cloud/` serves the dashboard; `/vm/` still works;
`/alert` and `/health` are not reachable from outside.
