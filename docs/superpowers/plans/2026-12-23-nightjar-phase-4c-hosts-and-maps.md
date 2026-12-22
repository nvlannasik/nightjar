# Nightjar Phase 4c: Hosts and Maps Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The dashboard shows the machines and the system itself: Hosts (fleet, one cluster, one host with its week), the Topology map with its tables, and the Cluster page with its namespace map.

**Architecture:** Seven read endpoints join `api/openapi.yaml`. Hosts come from the VM agents' heartbeats (Postgres) joined with live Kubernetes reads over MCP; Topology comes from the running process's configuration; Cluster comes from the MCP server's inventory and the agent's own cluster model. What is a claim about the system is computed in Go; the two graphs are built and drawn in the browser.

**Tech Stack:** as 4b, plus `@xyflow/react` 12.11.6 and `@dagrejs/dagre` 3.1.1 (the versions the TypeScript maps run on), loaded only by the two map pages.

**Spec:** `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md` (§5.2, §5.4, §6 item 3, §7, §9). Approved 2026-12-21; the owner asked for the whole phase to be finished on 2026-12-22.

**The porting source** is the frozen TypeScript dashboard, `../devops-ai-agent/src/dashboard/` (read-only; called **TS** below): `nodes.ts`, `node-views.ts`, `topology.ts`, `topology-types.ts`, `stores.ts`, `topology-graph.ts`, `topology-list.ts`, `cluster-types.ts`, `cluster-graph.ts`, `cluster-views.ts`, `client/*`, and the routes in `server.ts`. Where a step says "as TS `x`", that function's behaviour and copy are the requirement, and its tests are ported with it. Its `CLAUDE.md` holds the reason behind each map rule, most of them measured in a browser.

## Decisions this plan makes

| # | Decision | Why |
|---|---|---|
| E1 | `/hosts`, `/clusters/{name}/hosts` and `/hosts/{id}` are three views of one model, which the agent reads at most once every 15 s and once at a time. | Each TS page re-read every cluster; one model needs 4 + N MCP calls per cluster, and three pages would triple it. |
| E2 | A route may state its own time budget. Default 10 s; the three hosts routes 26 s; the inventory 11 s. | The spec keeps today's deadlines: 12 s per cluster, 25 s for the hosts read, 10 s for an inventory. The API's 10 s gate would cut them. |
| E3 | An agent without a cluster registry has one cluster, named `local`. | The paths need a name; TS had an unnamed one. A registry agent never uses this name implicitly. |
| E4 | Hosts, Topology and Cluster sit in the rail's Monitor group, after Daily digests. | The spec gives them to `read_only`; TS had them under Agent. |
| E5 | A silent 6-hour bucket of a host's history is `null` in the API and drawn as zero. | "No report" and "no memory left" are different facts; the drawing keeps TS's floor. |
| E6 | The lists of Postgres tables and Redis keys are derived: tables from the embedded migrations, keys from constants the writing packages export. | As TS `stores.ts`: a hand-kept list is wrong after the next migration. |
| E7 | The map code is a separate chunk, loaded when a map page opens. | React Flow and dagre are larger than the rest of the app. |
| E8 | The cluster list is links with the chosen namespace in the URL (`?cluster=&ns=`), as TS. | A selection survives a reload and can be shared. |

## Global Constraints

The Global Constraints of the 4b plan (`2026-12-22-nightjar-phase-4b-monitor-pages.md`) apply unchanged, with these additions:

- **Roles:** `read_only` for all seven operations.
- **MCP reads from the API are reads.** Only `k8s_list_nodes`, `k8s_node_pods`, `k8s_get_resource` (the three leader Leases) and `k8s_cluster_inventory` are called, always under `cluster.WithCluster`. Never a tool marked `[WRITE]`.
- **No configuration secret reaches the API.** Topology names every field it emits, one at a time. A URL passes through the redaction (no user, password, query or fragment). A secret is `set` or `not set`.
- **One cluster that does not answer never blanks the others**, and is named in `unavailable`.
- **New runtime dependencies:** exactly `@xyflow/react` 12.11.6 and `@dagrejs/dagre` 3.1.1, and no other package that is not theirs.
- React Flow writes its styles through the CSSOM, which the CSP allows. Nothing may add a `<style>` element.

## Review Focus

1. **A cluster that hangs.** `/hosts` answers within its budget with that group `reachable: false` and the reason, and every other group complete. Pinned in Task 1.
2. **A secret in a configured URL or argument.** `https://user:pass@host/v1?token=x`, a base URL without its scheme, and a stdio command with a credential never appear in `/topology`. Pinned in Task 2.
3. **Two clusters with a node of one name**, a host that names a cluster the agent does not know, and a pre-version-4 host agent. Each lands in the group TS puts it in. Pinned in Task 1.
4. **A keyboard or screen-reader user on a map page.** The tables under the map carry every fact the map draws, each card links to its row, and an expander is a button with `aria-expanded`. Pinned in Tasks 4 and 5.
5. **An empty or partial inventory:** no namespaces, `scanned.complete: false`, a namespace without workloads, and `ready`/`desired` null. Pinned in Tasks 2 and 5.

---

### Task 1: Hosts in the API

**Files (`nightjar`):**
- Modify: `api/openapi.yaml` (all seven operations), `internal/agent/api/gen/*`, `internal/agent/api/{routes,roles,middleware,cache,deps}.go`, `internal/agent/app/build.go`
- Create: `internal/agent/hosts/{source,model,card,history}.go`, `internal/agent/api/hosts.go`
- Test: beside each; `internal/agent/hosts/testdata/golden.json` (made from TS `buildNodesModel`)

**Interfaces — produces:**

```go
// package hosts
type Source interface {
	Hosts(ctx context.Context) ([]vm.VMHostRow, error)
	RecentActions(ctx context.Context, limit int) ([]vm.VMActionRow, error)
	History(ctx context.Context, host string, hours int) ([]vm.StoredPoint, error)
	Tool(ctx context.Context, cluster, name string, args map[string]any) (string, error) // bound with cluster.WithCluster
}
type Clusters struct { Names []string; Local string } // Names empty: one cluster, "local" (E3)
func Load(ctx context.Context, s Source, c Clusters, perCluster time.Duration) Input // never fails: what could not be read is in Input.Unavailable
func Build(in Input) Model                    // TS buildNodesModel
type History struct { Lowest []Bucket; Moved []Moved; RootDisk *RootDisk; Gaps []string }
func Week(points []vm.StoredPoint, now time.Time) History // TS historyPanel's figures

// package api: routes get a budget (E2); newTTLCache takes its load budget as a third argument
```

**The contract** (shape, not YAML; `?` = nullable; every property required; `tone` is one of `""`, `ok`, `warning`, `critical`):

```text
/hosts:                      get: listHosts            → Fleet
/clusters/{name}/hosts:      get: listClusterHosts     → {group: HostGroup, actions: [HostAction], unavailable: [string]}
/hosts/{id}:                 get: getHost              → {host: HostCard, history?: HostHistory, actions: [HostAction], unavailable: [string]}
/topology:                   get: getTopology          → Topology
/clusters:                   get: listClusters         → {items: [{name, local: bool}]}
/clusters/{name}/inventory:  get: getClusterInventory  → Inventory
/clusters/{name}/model:      get: getClusterModel  query ns → {model?: ClusterModel}

Fleet:       {clusters: [HostGroup], standalone: [HostCard], actions: [HostAction], unavailable: [string],
              summary: {hosts, clusters, standalone, reporting: int, need_look: [string], unreachable: [string]}}
HostGroup:   {name, reachable: bool, note?, holders: [{label, node}], cards: [HostCard]}
HostCard:    {id, name, cluster?, roles: [string], control_plane: bool, holds: [string],
              k8s?: {ready?, pressure: [string], cordoned: bool, taints: [string]},
              pods?: {count, working_set_mi, allocatable_mi, headroom_mi: int, tone},
              agent?: {version?, last_seen_seconds: int, units: [string]},
              host?: {age_seconds: int, stale: bool, total_mi, available_mi, anon_mi, cache_mi: int, swap, all_pods_mi?: int, load: [double],
                      uptime_hours?: double, disk?: {total_gi, available_gi: double, used_pct: int, tone},
                      services: [{unit, mi: int}], processes: [{name, pid: int, mi: int, where}]},
              budget?: {parts: [{key, label, mi: int}], total_mi, allocatable_mi: int},
              last_action?: HostAction, flags: [{text, tone}]}
HostAction:  {id: int64, host, unit, action, status, created_at, finished_at?, exit_code?: int}
HostHistory: {lowest: [{at: date-time, mi?: int}], moved: [{name, start, end, change}],
              root_disk?: {used_percent: double, change_per_day?, days_to_full?: double, forecast?}, gaps: [string]}
Topology:    {inbound: [TopologyNode], outbound: [TopologyNode], provider, registry_error?, tools_error?, active_client?: TopologyNode,
              backends: [{name, kind, model, endpoint, route: [heavy, light, unrouted], via_worker: bool}],
              capabilities: [{name, tools: [{name, write: bool, summary?}]}]}
TopologyNode:{id?, label, detail, meta, configured: bool, icon?, children: [{id?, label, detail}]}
Inventory:   {scanned: {namespaces: int, complete: bool},
              namespaces: [{name, system: bool, workloads: [{kind, name, ready?: int, desired?: int, images: [string],
                            managed_by: {type: [helmrelease, kustomization, helm, unmanaged], name?, namespace?, chart?, path?}, schedule?}],
                            services: [{name, type, ports: [string], serves: [string]}],
                            ingresses: [{name, hosts: [string], backends: [{host, service}]}]}]}
ClusterModel:{snapshot: {at, applied_revision?, repo_revision?}, nodes: [{id, kind, namespace, host?, name?, workload_kind?}],
              edges: [{from, to, kind, certainty, role?, evidence: [{type, ref?, query?, workload?, via?}]}],
              external: [{workload, host, via}], unknowns: [string],
              change_at: map of id → {image?: GitKey, replicas?: GitKey}}   # GitKey: {path, line: int, key, git_value, drift: bool}
```

- [ ] **Step 1: The contract** with all seven operations, regenerated; Task 2's four answer 501 for now. `routes.go`, `roles.go` and the role test gain them. An unknown cluster or host is 404 `not_found`; a name that is not `^[a-z0-9][a-z0-9.-]{0,62}$` is 404 without a read.
- [ ] **Step 2: Route budgets (E2), test first:** `TestRouteBudget`: a hosts route's context has more than 10 s left, `/users` has 10 s; the body limits and the in-flight cap are unchanged. `ttlCache`'s load runs under the budget it was given.
- [ ] **Step 3: The golden file.** A script in the session's scratch space (not committed) runs TS `buildNodesModel` and `historyPanel`'s two functions over about a dozen inputs and writes inputs and outputs: a healthy cluster, an unreachable one, a pre-version-4 host, a host naming an unknown cluster, two clusters with a `worker1` each, a standalone host, a stale snapshot, a control plane with a budget, disk and headroom at each threshold, leases held by a node whose name prefixes another's.
- [ ] **Step 4: Port `Build` and `Week`** until the golden cases pass: numbers rounded as JavaScript rounds (`vm.JSRound`), flags in TS order, sort by attention.
- [ ] **Step 5: Port `Load`, test first with a fake `Source`:**
  - a cluster whose tools never return: its group comes back unreachable after `perCluster`, the others whole, and `Load` itself returns within `perCluster` plus a second;
  - a tool answering `Error: …` text is an unavailable line, not a panic;
  - a failed Lease read costs that badge only;
  - at most 6 `k8s_node_pods` calls run at once per cluster;
  - no goroutine is left after a timed-out read ends.
- [ ] **Step 6: The handlers (E1):** one cached model behind the three operations (15 s, 26 s load budget). `getHost` finds by `id`, or by name for a standalone host, and reads the history outside the cache; a history that cannot be read is null and named in `unavailable`.
- [ ] **Step 7:** Wire `Source` in `app`: rows and history from a `vm.Store` over `a.apiPool`, tools through `a.tools` looked up at call time (the API is built before the MCP clients). Lint, test, commit `feat(api): hosts`, push, CI green.

---

### Task 2: Topology, inventory and the cluster model

**Files (`nightjar`):**
- Create: `internal/agent/topology/{topology,stores,tools,redact}.go`, `internal/agent/api/{topology,clusters}.go`
- Modify: the packages that write Redis keys (exported key lists only), `internal/agent/api/deps.go`, `internal/agent/app/build.go`
- Test: beside each

**Interfaces — produces:**

```go
// package topology
func Build(cfg config.Config, routes *llm.Registry, routesErr error, tools []llm.ToolDefinition) Topology
func Redact(raw string) string           // TS redactUrl
func Families(tools []llm.ToolDefinition) []Capability
func PostgresTables() []Store            // from migrations.FS
func RedisKeys() []Store                 // from the writers' exported lists
// pkg/cache or each writer: type KeySpace struct { Prefix, Holds string }
```

- [ ] **Step 1: Port TS `topology.test.ts` and `stores.test.ts` first**, then `Build`. The text is the Go agent's truth where the two agents differ (Slack is Socket Mode only; an in-process GitOps mode has no queue): each difference from TS is a line in the report.
- [ ] **Step 2: Pin Review Focus 2** as `TestTopologyNeverLeaks`: a config in which every string field holds a distinct marker; the marshalled Topology contains the markers of an explicit allowlist of fields and no other.
- [ ] **Step 3: Pin the derived lists:** every table names an embedded migration that creates it; a test greps the non-test sources for a literal key prefix that reaches the cache client without being in `RedisKeys()`.
- [ ] **Step 4: `/topology`:** tools from `cluster.LocalTools`, cached 60 s; a tool list that cannot be read gives no capabilities and says why in `tools_error`, and the page still answers.
- [ ] **Step 5: `/clusters` and `/clusters/{name}/inventory`, test first:** the raw inventory is decoded into its own types with every field the contract names (`onboarding.Inventory` drops several); lists are `[]` when absent. A good answer is cached 60 s per cluster, a failure never. No answer in 10 s, or an `Error: …` text, is 503 `cluster_unreachable` with the reason in the message.
- [ ] **Step 6: `/clusters/{name}/model`:** `ClusterModelCache.Peek` on the cache the Slack tour already uses; null while it is being built; never waits.
- [ ] **Step 7:** No operation answers 501. Lint, test, commit `feat(api): topology and clusters`, push, CI green, image for both architectures.

---

### Task 3: The Hosts pages

**Files (`nightjar-dashboard`):**
- Create: `src/pages/{Hosts,HostCluster,Host}.tsx`, `src/pages/hosts/{filters.ts,HostTable.tsx,HostCardView.tsx,Budget.tsx,History.tsx,Actions.tsx,Meter.tsx}`, `src/styles/hosts.css`
- Modify: `api/{openapi.yaml,SOURCE}`, `src/api/{schema.d.ts,queries.ts}`, `src/app/{router,Shell,icons}.tsx`, `src/test/fixtures.ts`
- Test: `src/pages/hosts/*.test.tsx`, `src/pages/{Hosts,HostCluster,Host}.test.tsx`

**Interfaces — consumes:** 4b's atoms, `LineChart`, `QueryView`. **Produces:** `useHosts()`, `useClusterHosts(name)`, `useHost(id)`.

- [ ] **Step 1: Vendor the contract** and extend the fixtures: a cluster with three masters and two workers, an unreachable cluster, two standalone hosts, one host per flag, a week of history with a gap.
- [ ] **Step 2: Failing tests** from the host cases of TS `views.test.ts` and `nodes.test.ts`, plus: the filters live in the URL (`?group=`, `?attention=1`, `?q=`) and combine; a group that is unreachable with no host says so and shows its reason; `unavailable` lines are listed under "Not everything could be read"; the search field keeps focus while the list narrows; an unknown host or cluster says so with a link back; `/nodes/h/x#history` scrolls to the history.
- [ ] **Step 3: Build** `/nodes`, `/nodes/c/:cluster` and `/nodes/h/:host` as TS `hostsPage`, `nodeClusterPage`, `hostPage`. The budget column and every bar state their figures in text; the drawing is `aria-hidden` or carries the TS label. The fleet refetches every 60 s.
- [ ] **Step 4: The rail (E4)** gains Hosts.
- [ ] **Step 5:** Screenshots at 1280, 1024, 768 and 390 in both schemes against the TS references; typecheck, lint, test, build, commit, push, CI green.

---

### Task 4: The map kit and Topology

**Files (`nightjar-dashboard`):**
- Create: `src/maps/{topology-graph.ts,layout.ts,cards.tsx,card-variants.ts,icons.tsx,legend.tsx,Frame.tsx}`, `src/pages/Topology.tsx`, `src/pages/topology/{DependencyList.tsx,ToolDialog.tsx}`, `src/styles/maps.css`
- Modify: `package.json`, `package-lock.json`, `src/app/{router,Shell,icons,theme}.tsx`, `src/api/queries.ts`, `src/test/fixtures.ts`
- Test: `src/maps/*.test.ts`, `src/pages/Topology.test.tsx`

**Interfaces — produces:** `buildGraph(topology, expanded): TopoGraph`, `layoutGraph(graph)`, `<MapFrame nodes edges nodeTypes label legend />` (used by Task 5).

- [ ] **Step 1: Add the two dependencies** at the exact versions, lockfile resolved from releases at least 14 days old; the two map routes are lazy (E7). The entry chunk may not grow by more than 5 KB gzipped: state before and after.
- [ ] **Step 2: Port the pure modules with their tests:** `topology-graph.test.ts`, `layout.test.ts`, `card-variants.test.ts`, `tool-dialogs.test.ts`.
- [ ] **Step 3: Build the map** as TS `client/topology.tsx`: expand and collapse, drag, `Ctrl`/`Cmd` + wheel to zoom with the page's own scroll untouched, re-fit after a toggle and not on first render, the legend made of the same card classes, the colour mode following the theme control, no motion under `prefers-reduced-motion`.
- [ ] **Step 4: Build the tables under it** as TS `topology-list.ts`: every node of the map has a row and every card links to it; the tool families open as native `<dialog>`s; `?tool=` and `?family=` filter.
- [ ] **Step 5: Review Focus 4 as tests:** the page without the map (its chunk failing to load) still shows every table and one sentence about the map; expanders are buttons with `aria-expanded`; focus returns to the opener when a dialog closes.
- [ ] **Step 6:** Browser run under the shipped CSP with an open family, light, dark and 390 px: no refusal, no overflow, no card whose content is taller than its box. Then commit, push, CI green.

---

### Task 5: The Cluster page

**Files (`nightjar-dashboard`):**
- Create: `src/maps/{cluster-graph.ts,cluster-layout.ts,cluster-cards.tsx}`, `src/pages/Cluster.tsx`, `src/pages/cluster/{pick.ts,NamespaceList.tsx,NamespaceDetail.tsx,Workloads.tsx}`
- Modify: `src/app/{router,Shell}.tsx`, `src/api/queries.ts`, `src/styles/maps.css`, `src/test/fixtures.ts`
- Test: `src/maps/cluster-*.test.ts`, `src/pages/Cluster.test.tsx`

**Interfaces — consumes:** Task 4's `<MapFrame>`. **Produces:** `pickNamespace(inventory, wanted)`.

- [ ] **Step 1: Port `cluster-graph.test.ts` and `cluster-layout.test.ts`** with their modules. The page draws one namespace, as TS's page does; the whole-cluster grid path is not ported.
- [ ] **Step 2: Failing page tests** from TS `cluster-views.test.ts`, plus Review Focus 5 and: the cluster switch appears only with more than one cluster; `?cluster=` unknown → "No such cluster" with a link; `?ns=` unknown falls back to TS's pick; 503 `cluster_unreachable` shows the reason and keeps the switch; a model still being built says so and is asked for again after 5 s, at most 12 times; `unknowns` are listed; a workload's Git path and its drift badge appear only when the model has them.
- [ ] **Step 3: Build the page** as TS `clusterPage`.
- [ ] **Step 4:** Browser run as in Task 4, then commit, push, CI green, image for both architectures.

---

### Task 6: Final review, deploy, live checks (the controller's)

- [ ] **Step 1: Real data first**, as in 4b: the local copy of the host tables, and the live MCP server read-only through a port-forward, behind `serve-dist.mjs`.
- [ ] **Step 2: The final whole-branch review** over both repos and its single fix wave.
- [ ] **Step 3: Deploy** both `sha-` tags in one GitOps commit; both rollouts Ready with 0 restarts.
- [ ] **Step 4: Live checks:** seven endpoints 401 without a session; `/topology` in the owner's browser holds no credential; `/hosts` with one cluster answers in under 5 s; the maps draw under the CSP; memory and CPU of both pods before and after; `/vm/heartbeat` still 401.
- [ ] **Step 5:** The 4c section of `docs/MEMORY_BANK.md`, the rulings listed to the owner, the workspace deleted.
