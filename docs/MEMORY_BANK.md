# Nightjar — memory bank

Facts and decisions that the code and git history do not say on their own. Newest first.

## 2026-12-25 — phase 4c: Hosts, Topology and Cluster are live

Range: `nightjar-dashboard` 57a2cdd..40bc976; the API has been in the agent since d6b6516 (live: 795ecde); GitOps a3d8cd4. Plan: `docs/superpowers/plans/2026-12-23-nightjar-phase-4c-hosts-and-maps.md`. All three pages are for every role.

**Rules that cost something to find:**
- **"Fine" is a claim about what was read.** The agent leaves a flag out for what it could not read, so "no flag" is not "fine": with the host rows, the Kubernetes API or Prometheus gone, the page called all three hosts fine. A host is fine only when its report, its Kubernetes half and its pods' figures are there (`src/lib/hosts.ts`, `missing`).
- **The inventory lists four kinds.** `postgresql` holds one bare pod of the CloudNativePG operator, so "nothing runs here" stood where the agent's own database runs. The page names the kinds it looked for.
- **"Unmanaged" is only "no Flux or Helm label"**: k3s's coredns, metrics-server and local-path-provisioner and six of Longhorn's. It says so, and does not say "made by hand".
- **React Flow in a narrow frame gives its cards `pointer-events: none`**, and a card with `draggable: true` beats `nodesDraggable={false}`: a finger dragged a card where the page should have scrolled. Both are set once, in `src/maps/Frame.tsx`; the browser run taps and swipes.
- `ScrollRestoration` goes to the top on every new address: a page that writes its own choices into the address needs `preventScrollReset`.
- A browser keeps a failed dynamic import: "Try again" once, then "Reload the page".

**Live checks, 2026-12-25 19:11 WIB:** Ready, no restart; over the LAN every page 200 and every API path 401 without a session. **Not checked live:** the pages signed in.

**Carries, for the agent:** list pods that no workload owns (operators); one target per workload in `locate` (today the first one's line is given to every workload of a release); the actions of one host, not the last 30 of all; parameters of the tools and the queue of each backend in the topology's contract (the drawing had both).

**Rulings of 4c** (each with its cost if wrong):
- **R1**: /hosts answers 503 `unavailable` only when the whole read passes its 26 s budget (TS: "Hosts did not answer"); any partial read is a 200 with `unavailable` lines — cost: none.
- **R2**: a tool list that cannot be read is said, not shown as no tools: Topology gains `tools_error?: string`, shown under the capabilities heading — the contract in T1 carries it — cost: one field TS does not have.
- **R3**: models as in 4b: implementers the middle model; reviewers the middle model for T1, T3 and the strongest model for T2 (secrets in configuration), T4 and T5 (maps, look) ; final review the strongest model — cost: the strongest model seats where a the middle model might do.
- **R4**: tool error text in `unavailable` stays, as TS and as Topology shows the same MCP URL to the same roles; Go's url.Error strips a password, and database errors get a fixed line — cost: a read_only user can see an internal MCP address.
- **R5** (amends R4): text from a failed MCP call leaves the API only through one redacting helper, in the inventory, tools_error and /hosts' unavailable lines; the raw error is logged once — cost: none.
- **R6**: `ns` is removed from /clusters/{name}/model although the spec's table lists it — the page scopes the whole-cluster model in the browser, as TS did, and the parameter was the abuse path — cost: a later caller that wants one namespace adds it back, matched against the live list.
- **R7**: fold nine Minors and name the contract's inline schemas now, before the dashboard vendors it — cost: a larger round.
- **R8**: no dialog for a tool's parameters and no edge from a backend to its queue: the contract carries neither (the drawing had them) — cost: none now; both need a field in the API.
- **R9**: idle workloads (a schedule, no pod wanted) leave the count of what is ready, against the drawing ("five of six" becomes "four of five") — because nobody knows that a CronJob is ready — cost: the number differs from `kubectl get` of all kinds.
- **R10**: I8 (the Git half) is fixed in the same wave although GitOps is off, because the code is open now — cost: some time. For the agent, later (headlines plan's list): one target per workload in `locate`; the inventory should also list pods that no workload owns or that an operator owns (CloudNativePG); `history` of actions per host.
- **R11**: one narrow round for the residuals (final-residuals.md), verified by the reviewer's probes and by me, no further reviewer — cost: about an hour.

## 2026-12-24/25 — the dashboard's look, and fixes approved from the page

Range: nightjar 2f8e903..795ecde; `nightjar-dashboard` bb85d09..57a2cdd; GitOps af20cca (agent), c703ddd (dashboard). Spec: `docs/superpowers/specs/2026-12-24-nightjar-dashboard-look-design.md`; plan beside it.

**What exists now:**
- Every live page in the owner's look (Inter; the night band with one sentence; the picture on the bird's branch). The stylesheets in `nightjar-dashboard/src/styles` are the design's; Tailwind, Radix's slot and the old parts are gone. Its README says how a new part is added.
- API: `progress {stage, until}` on every incident, computed in SQL (`internal/agent/incidents/progress.go`); a series per day with severities, time to resolve, fixes held, tokens and cost; `q` (free text) and `state=needs_you` on the list; `tz` on the Overview (the days are the reader's); a week of each host's lowest free memory.
- `POST /remediations/{id}/decision`, role `admin` only (the owner allowed it on 2026-12-24). It is the click's path with another door: one claim, then the answer, then the write on a context that shutdown waits for. The decider is stored as `dashboard:<username>`, which can never be a Slack id.
- `/app <unknown word>` now exits 2 instead of starting a second agent.

**Rules that cost something to find:**
- **A press answers only a question that was seen.** On a phone the confirm button stood where "Approve" had been, and a double tap approved unseen. Every confirm button takes no press for 600 ms (`src/ui/confirm.ts`).
- **An answer that got lost is a third outcome.** Neither "it ran" nor "it did not": the page says so and reads until it knows.
- **The agent closes a lapsed proposal as `rejected` with no `approved_by`.** Nobody rejected it. One predicate (`lapsed`) decides that for every page.
- **A merged alert has a text of its own** ("Merged into the incident in this thread"), so `parent_id` alone says that it is merged.
- **Drawn data hides what real data does.** Of 50 real analyses 30 had the model's talk before the report, two were the agent's notice that it ran out of time, and the page called both a cause. Open every page over a copy of the real rows before calling it done.
- **A browser check can pass on nothing.** The width check skipped everything under an ancestor that clips, which was the whole page. Prove a check once by breaking what it checks.
- **A finished mutation is kept for 5 minutes,** with the password in its closure. `gcTime: 0` for mutations.
- jsdom on a fast CI machine finishes a test before Base UI has moved the focus: wait for every focus assertion.

**Checks before the deploy:** every page over a private copy of the real rows, as admin, developer and reader, at 390 and 1440 in light and dark (108 pictures, no page error, nothing wider than the window); one approval walked in a browser from the button to the check against a decider that flips rows and touches no cluster (a double tap sends nothing, one POST after the confirmation); an approval window that ends while every read fails (the page claims nothing until a read answers); axe on 15 pages and 7 dialogs.

**Live checks:** 2026-12-25, agent 12:43 and dashboard 12:44 WIB: both Ready without a restart, 67 tools, the Slack socket up, schema unchanged (028). Over the LAN every page answers 200 (a few 502 for some seconds while the old pod left) and every API path 401 without a session, the decision too. **Not checked live:** a signed-in browser on the public address (Cloudflare's challenge; the owner's browser is the check) and a real decision from the dashboard.

**Rolling back:** a dashboard newer than sha-bb85d09 needs the agent sha-795ecde: take the dashboard back first, or both together. The new page against the old agent says "This page could not be drawn".

**Carries:**
- The agent stores a write that timed out as a plain `failed` (`remediation/execute.go`), although the server may have applied it; the page then says "The fix failed".
- What a model writes before its report ("The guard is right: … Complete RCA:", `[SOURCE: …]`) is posted to Slack and stored as it is; the page moves it to "Before the report". The agent should cut it where the analysis is posted and stored, not in `loop.FinalizeAnswer` (the replay gate pins that text).
- A light lane with one backend that answers nothing means that no fix is proposed at all ("all backends failed on the light chain").
- On a phone a real incident is about 20 screens long, and "On this page" stands at its end.

## 2026-12-22/23 — phase 4b (the Monitor pages): Overview, incidents, postmortems and digests are live in dev

Range: nightjar 39c4fac..d6b6516 (which also holds the API of 4c and 4d); `nightjar-dashboard` 02b8dae..bb85d09; GitOps 1e06c46 (MCP server), 0df61ef (agent), a1ccdde (dashboard). Plan: `docs/superpowers/plans/2026-12-22-nightjar-phase-4b-monitor-pages.md`.

**What exists now:**
- API: `/overview`, `/incidents`, `/incidents/open-count`, `/incidents/{id}`, `/incidents/{id}/harness` (developer), `/incidents/{id}/postmortem`, `/postmortems`, `/digests`. One read, one snapshot: statements that must agree run in one `REPEATABLE READ, READ ONLY` batch (`pkg/db.ReadOnly`).
- Dashboard: `/`, `/incidents`, `/incidents/:id`, `/incidents/:id/postmortem`, `/postmortems`, `/digests`. Text a model wrote is parsed into React elements (`src/text`), never into HTML.
- `pkg/redact` is the one place for hiding: `URLs` (what authenticates in a URL), `Secrets` (the host agent's patterns), `Env`/`Args`/`Field` (secret values in a change diff).

**Rules that cost something to find:**
- **A diff carries secrets.** `k8s_recent_changes` returned a changed `DB_PASSWORD` in clear, because its redaction looked at JSON keys and these are `from` and `to`. It now compares raw values and shows hidden ones; the API hides again for rows stored before. A revert's expectation leaves a hidden value out: it could never match the live workload.
- **`remediations.result` starts with a deleted object's manifest** (`k8s_delete_orphan`), and so does the `[system note]` in the thread. A result that names `backupManifest` is withheld whole.
- **A goroutine started for a page must run under `pkg/safe`.** A panic in it kills the agent and every running investigation; the API's own recover cannot reach it.
- **The API's pool connects when it is first used**, and the first-admin check runs on the agent's pool: a slow Postgres must not keep the agent from starting.
- **A clock that moves over data that stands still tells lies.** An open incident page said "still firing" about a resolved one. A page whose words depend on now must refetch.
- **While the next page of a list loads, the old answer's figures are not shown.** `keepPreviousData` mixes the new address with the old total.
- **One function says what a check means** (`checkView`): the lifecycle and the table once told two stories about one remediation.
- **An effect that throws takes the page down.** `decodeURIComponent` on `#%` did. `useHashScroll` is the one hook for in-page addresses.
- **Tables stack at 56rem of page** (TS: 46rem). A stacked row needs `overflow-wrap: anywhere` and its own spine, or an image digest pushes every row out of a phone's frame.
- Regular expressions over model text must be linear: three TS patterns were quadratic on one long line, and one loop never ended.
- `requested_by` NULL is the draft the agent wrote by itself: "automatic".

**Live checks, 2026-12-24:**
- All three rolled out between 00:56 and 00:59 WIB: Ready, no restart, 67 tools, the Slack socket connected, no warning in the first quarter of an hour.
- Through the LAN ingress every page answers 200, every API path 401 without a session, and the CSP is the one of 4a.
- Over a private copy of the real rows, with the same commits: the Overview, the list, the firing filter, two incidents, postmortems and digests, at 1280 in light and at 390 in dark: no console error, nothing wider than its frame. The mean time to resolve reads 5h 48m, because it starts when the alert fired.

**Not checked live:** a signed-in reader on the public address. Cloudflare's challenge stops a script there, so the owner's browser is the check.

**Found on the way, not 4b's:**
- Five alert rules drop the `cluster` label (SampleAppHighLatency, PostgresDown's `absent()`, PostgresConnectionsNearLimit, LogShipperStalled, Loki's UnexpectedErrorLog), so the agent investigates them without Kubernetes and caps the RCA to Low: 5 of 50 incidents.
- The machine the builds run on is `worker2-raspi`, a node of the cluster: heavy local commands are pinned to two cores.

**Carries:**
- `pkg/redact/secrets.go` `plainValue` takes any absolute path for a pointer, so `/hunter2` is shown; ask for two segments.
- `internal/mcpserver/redact.go` `flagTakes` takes a log line that starts with `-` for a flag; ask for the shape of a flag.
- `/app <unknown word>` starts a whole second agent, socket and all. `cmd/agent` must refuse arguments it does not know. Until then never run `kubectl exec … -- /app health`.
- Dashboard: a 401 that arrives after Sign out says "Your session ended"; a numeric error code would read as Forbidden; an incident that resolved before it was recorded shows "—, recorded to resolved".
- The design of 2026-12-24 needs five things the API does not send: a short headline per incident, incidents grouped by cause, the agent's state per open incident, incidents per day by severity, and how an incident ended.

## 2026-12-21/22 — phase 4a (API foundation and sign-in): the dashboard is live in dev

Range: nightjar bca8278..a636b65; new repo `nightjar-dashboard` (e303241..02b8dae); chart `devops-ai-helm-charts` 9adc41b (v0.10.0); GitOps `cc7cbcb` then `d979abe`, 2026-12-22 22:31 WIB. Spec: `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md`.

**What exists now:**
- `api/openapi.yaml` is the contract. Go types and the strict server are generated into `internal/agent/api/gen`; the dashboard vendors the file and pins the commit in `api/SOURCE`. CI fails on stale code on either side.
- `internal/agent/api`: the gate (session, CSRF, in-flight cap) wraps the WHOLE generated handler, so an anonymous request is a 401 before a body or path is parsed. `routes.go` and `roles.go` are closed tables that tests pin to the spec; an operation missing from the role table is refused.
- `internal/agent/users`: accounts, sessions, throttle (migration 028). `/app users create-admin <name>` and `/app users reset-password <name>` work through `kubectl exec`.
- `nightjar-dashboard`: Vite SPA behind nginx-unprivileged. Only `/api/v1/` is proxied.

**Rules that cost something to find:**
- **Never edit migration 028.** It is applied; the migrator compares file names only, so an edit is silently skipped.
- **The backoff key is address + username** (`u:<address>|<username>`), never the username alone: a stranger who knows a username must not be able to keep its owner out. Per address: 20 failures per 10 minutes.
- **The API has its own pgx pool (3), 16 requests in flight, 16 KiB bodies and a 10 s body read.** It shares the process with investigations; internet traffic must not starve them.
- **Non-GET requests run on `WithoutCancel` + 10 s.** An aborted sign-in otherwise skips the failure count.
- **CSRF compares the Origin's HOST with `Host`, scheme ignored.** TLS ends at Cloudflare and the rest of the path is http, so a scheme compare would refuse every write. nginx therefore forwards `$http_host` (port included). Sign-in gets the Origin check too, without the token.
- **nginx refuses an encoded `.`, `/` or `\` in the path, and a proxied URI that does not start with `/api/v1/`.** It matches on the decoded path but forwards the raw one, which reached `/vm/` routes.
- **The CSP has no `unsafe-inline`.** Radix's scroll lock injects a `<style>`, so the dialog is the native `<dialog>`.
- **An Ingress moves between releases in two commits.** ingress-nginx's webhook refuses a second Ingress on one host and path.
- argon2id is m=19456 KiB, t=2, p=1 behind a semaphore of 2: about 177 ms, or 460 ms under the pod's 500m CPU limit.

**Live checks, 2026-12-22 (all passed):**
- 028 applied once; both pods 0 restarts; agent 32 Mi, dashboard 6 Mi.
- http redirects to https; HSTS, CSP and `no-store` present.
- `/alert`, `/health`, `/metrics`: GET answers the SPA, POST 405; encoded traversal 400. `/vm/heartbeat` without a token is 401, publicly and on the LAN.
- Wrong password 401, then 429 with `Retry-After`; another username from the same address still 401. Foreign Origin 403. 1 MiB body 413.
- The throttle rows hold the real public client address.
- The first admin was made with `create-admin`; sign-in and the Users page work through Cloudflare. A session survives an agent restart (19 s, `Unreachable` copy meanwhile).

**Not checked live:** a write through Cloudflare, and a real `read_only` session (403 on `/users`). Both are covered by tests in CI.

**Found on the way, not 4a's:**
- The ClusterIssuer `letsencrypt-cluster-issuer` does not exist in the k3s cluster, so `ai-agent-tls` and eight other public certificates never issued since 2026-12-05. Cloudflare's TLS hides it; HTTPS straight to the LAN address warns.
- Cloudflare injects its Web Analytics beacon into the page and the CSP blocks it. One console error; keep the CSP.

**Carries:**
- Make `SetPassword` conditional on the old hash BEFORE changing the argon2 parameters: the sign-in rehash could otherwise restore an old password. The same change closes a ~0.5 s race where a sign-in with the old password during a change still gets a session.
- A wrong current password on an own-password change is not audited; no-op user updates write an audit line.
- `CF-Connecting-IP` can be forged on the LAN path (accepted). Stronger: cloudflared pointing at the dashboard, plus `set_real_ip_from`.
- The in-flight guard and the argon2 semaphore are per process: right for one replica.
- SSE needs heartbeats (ingress 60 s, Cloudflare 100 s idle) when the chat arrives.
- Chart: `Chart.lock` is stale (needs `helm dependency update`); the dashboard's default tag is `latest`; `expect_fail` cases do not check the message.
- Owner's call: a confirmation before one-click role change, disable and sign-out-everywhere; GitHub Actions pinned by SHA.

## 2026-12-19/20 — agent sub-plan 3f (wiring and cutover): the Go agent runs in dev

Range: nightjar 3899a7d..a2c89c5, chart `devops-ai-helm-charts` 4412ea2..ca9639e (release v0.9.0), GitOps branch `nightjar-agent-cutover` (local, not pushed at the time of writing).

**What exists now:**
- `cmd/agent`: config, logger, telemetry, `app.Build`, `Run` on a background ctx, then SIGTERM → `Shutdown`.
  - Exit codes: 1 on a boot refusal (`Failed to start: …`), 0 on a clean shutdown, 1 on an abandoned step or a `Run` failure.
- `internal/agent/app`: the composition root.
  - It honours every 3a–3e "3f must" carry. A second reviewer checked each one at its call site.
  - One `trace.InstrumentMCP` wraps `vm.WithTools(router)` at the root, as TS `instrumentMCP(withVm(createMcp))` does. Every consumer, the remediator included, holds that one chain.
- `internal/agent/vm/http`: the `/vm/*` API, mounted only when `VM_AGENT_TOKENS` is set (otherwise 404, as TS).
- `internal/agent/vm/watch`: host-watch, whose texts are golden-pinned from TS `silence.ts`.
- Image `nvlannasik/nightjar-agent`, built on distroless/base with `aws_signing_helper`. Every runtime file is `go:embed`.

**Shutdown (`app/shutdown.go`).** It runs under ONE deadline: `ShutdownDeadline` = 110 s = the chart's `terminationGracePeriodSeconds` (120) − 10 s. Change the two together.
- Order: cancel, then HTTP (5 s), `WaitRouting` (15 s), `Drain` (40 s) and `Notify`, the waits, `recorder.Drain`, then the closes.
- **On an abandoned step, nothing is closed.** A closed dispatcher would fail an `open_pr` the worker may still open. Rows stay `executing` for the sweeper, checks keep their lease, and process exit closes the sockets.
- `afterStore` is cut by `intake.WorkerDeps.Cutoff` at the deadline − `CleanupTimeout` (10 s).
- Host-watch and digest ticks run on `WithTimeout(WithoutCancel)`: 1 min and 90 s. An in-flight tick therefore finishes its claim rather than stranding it.

**Readiness.** `/health` returns 503 with `checks.slack: "down"` until the Slack socket's first `EventTypeConnected`, and logs `[slack] socket mode connected`. The flag is sticky, so a later disconnect never flaps liveness. After the first connection the body is byte-identical to TS. A pod that can never reach Slack fails liveness and restarts; that is TS parity, since TS never listened at all.

**Stuck writes.** `Store.SweepExecuting` resolves a row that has been `executing` for more than 15 min. It posts one note, "outcome unknown — the agent restarted while this ran; check the target before retrying", and replaces the card. TS never swept, so the first Go poll pass also sweeps any historic stuck rows.

**Deliberate differences from TS:**
- Socket Mode only: `SLACK_APP_TOKEN` unset → Build refuses. TS ran HTTP Mode. The chart keeps the key `optional: true` so that TS still renders.
- The Go image serves no dashboard (phase 4), so `dashboard.enabled: false`. `agent.annasik.cloud/` (Ingress → 3001) answers 503 until then. It is deliberately NOT repointed to 3000: `/alert` and `/health` stay in-cluster, and only `/vm/` is public.
- `/vm` and `express.json` edge cases:
  - a wrong method gets 405, not 404;
  - `*/*+json` bodies are parsed;
  - no gzip, and no 415 for a non-utf charset;
  - a whitespace-only body passes;
  - |id| ≥ 2^53 gets 400;
  - error bodies are empty, where TS sent express's HTML page.

  The Python vm-agent sends none of these.

**Process notes:**
- **The chart.** There is no local `helm` (the download is denied). Chart verification lives in the chart's `lint.yml`: a Go-image render scoped to the agent Deployment via `yq`, an in-process render, and `expect_fail` cases for the `gitops.mode` rules. The grace-period assertion must be scoped, because the worker also renders 120.
- **Commit identity.** The chart and GitOps repos have no local git identity. Commits pass the repos' existing author identity per commit, copied from nightjar's local config, and never write it to config.

**Cutover (2026-12-20):**
- **Attempt 1 failed and was rolled back.**
  - At 20:56 WIB the agent pinned to `sha-a2c89c5` booted clean, but `/health` answered 503 with `"mcp":"down"`. Liveness kept restarting the pod.
  - The TS pod kept serving (`maxUnavailable: 0`).
  - At 21:01 the revert went in (gitops 7a959b4). The release went back to 0.8.3, with no interruption.
- **The cause.** go-sdk v1.9.0 and the stateless Go mcp-server negotiate MCP **2026-07-28**, a version that **removed `ping`**.
  - `ClientSession.Ping` refuses locally with `CodeMethodNotFound`.
  - The TS client negotiates an older version, so its ping kept working.
  - The tests missed it because the app rig's server used stateful, old-protocol defaults.
- **The fix, d820e97.** `pkg/mcpclient` falls back to `server/discover` (`ClientSession.Discover`). The rig now uses the production server options (`Stateless: true`).
- **Attempt 2 is live.** At 21:27:51 WIB gitops 82837a1 went in: `nightjar-agent:sha-d820e97`, chart 0.9.0, `dashboard.enabled: false`.
  - The Go pod was Ready at 21:28:32 with 0 restarts, and the HelmRelease was 0.9.0 True at 21:28:48.
  - Checks that passed:
    - the boot log (migrations up to date, PG, Valkey, MCP 67 tools, the loops, `[slack] socket mode connected` 1 s after start);
    - `/health` 200 with mcp, postgres and redis up;
    - heartbeats from all 3 Pi hosts (v5, with snapshots);
    - `/vm/` without a token answers 401 on the LAN and publicly;
    - `agent.annasik.cloud/` answers 503, as expected;
    - no WARN or ERROR lines.
  - Footprint: 5m CPU and **12 MiB** RSS.
  - Still unchecked when this was written, because nothing triggered them (no alert was firing at 21:30):
    - alert → investigation → RCA;
    - the light-lane LLM call over SQS through Roles Anywhere (first live run of `pkg/aws`);
    - a mention answer;
    - the 08:00 digest;
    - remediation card, `learn`, ✅, two-table card.
- **Live checks after attempt 2 (2026-12-20):**
  - **Mention:** a thread with no cluster asks which one, then investigates and answers.
  - **Synthetic alert (owner's OK):** investigation, then an RCA card with two tables posted in the thread, then the resolve updated the thread and cleared dedup. The first synthetic alert could not post, because of worker2's link flaps; the retry posted.
  - **Roles Anywhere:** SQS requests are signed live.
- **worker2's eth0 flaps.** It went down 10 times between 12-19 and 12-20 and renegotiates at 100 Mbps, which points to the cable or switch port. Each flap kills open connections. Go's default HTTP/2 transport has no health ping, so it kept reusing a dead connection to Slack for about 7 min. Fixed in 3f9698d: `telemetry.PingedTransport()` (HTTP/2 `SendPingTimeout` 10 s, `PingTimeout` 5 s) on the Slack client and `External.HTTP`. It is live as gitops ffbfdbe. The worker's clients do not have it yet.
- **`private-llm-agus` (light lane, external SQS worker) never answers.** Every call since at least 12-16 has failed, under TS too: a 240 s timeout, then failover. That adds about 8 min to every mention. It also used up the 600 s post-RCA budget, so the synthetic alert's proposal flow failed with "all backends failed on the light chain". Whether to keep it in `routes.light` is the owner's call.
- **The first Go digest (2026-12-21) posted at 08:51 WIB, not 08:00.** The cluster API was down from ~04:02 to ~08:50 WIB. During that time liveness killed and restarted the agent 6 times. The digest's 3 h window let the restarted agent post it right away (`[digest] posted day 2026-12-21`), and the message was checked in `#alerting_dev`. The same digest showed `master1-raspi` at its lowest at 154Mi of 1839Mi available, with `k3s-server` at ~1037Mi. Memory pressure on master1 is the likely cause of the repeated API hangs.
- **Pre-flight facts:**
  - The Slack Secret holds `SLACK_APP_TOKEN`.
  - No `remediations` row was `executing`.
  - Rollback target: TS `devops-ai-agent:latest` @sha256:e8d60558…
- **Rollback:** revert gitops ffbfdbe and 82837a1 (newest first), with no DB change.
- **The cluster API outage before the cutover:** on 2026-12-19 ~22:33 → 2026-12-20 ~20:30 WIB, master1's 6443 stopped accepting TCP while ping, SSH and the kubelet answered. The owner restarted master1. The Flux controllers piled up 569–3041 restarts during the outage.

**Carried after 3f (reviewed, judged able to wait):**
- **Remediation store and VM API:**
  - `Finish` has no `AND status='executing'`.
  - `executing` rows with NULL `executed_at` are never swept.
  - The vmhttp `onResult` goroutine is untracked at shutdown, so one thread note can be lost at the pool close. The production hook is guarded.
  - A third copy of the sha256 + `subtle` bearer compare (intake, `pkg/middleware`, vmhttp).
- **Host-watch:**
  - It continues past a `Hosts()` error, where TS aborted the tick.
  - `label`/`labelOf` are duplicates.
  - Its give-back runs on the tick's bounded ctx. A tick that hits its bound after `ClaimSilent` strands the claim; a 5 s `WithoutCancel` give-back would fix it.
  - The tick bound also applies outside shutdown: ~4 slow recovery posts cut the rest.
- **HTTP server:** only `ReadHeaderTimeout` is set. If you add more, use `ReadTimeout` 300 s and an `IdleTimeout` above nginx's 60 s keepalive, not Node's 5 s.
- **Build:** refusal-test gaps, and the cheap config refusals run after the MCP connect and the migrations.
- **Run:** a fatal loop halt waits on Slack's handler wait group until liveness fails, instead of starting Shutdown at once.
- **Tracing:** clicks and poll ticks carry no trace (TS parity).
- **Chart CI:** a broad `! grep "name: dashboard"` with no positive control; order-dependent `grep -A`; the in-process skip of the worker checks is untested; the README still says `--version 0.8.1`.
- **Phase 4 (owner, 2026-12-17):**
  - the dashboard data API, with a ctx deadline on each DB acquire;
  - the Go bench runner;
  - replay `tools` mode, export and candidates;
  - a recorded replay case that ends in a card;
  - the 3a live `scopeQuery` sample replay.

## 2026-12-17 — agent sub-plan 3e (remediation) done, not wired

Range: nightjar d67e917..3427cea.

**New packages:**
- `internal/agent/vm`: host history and balance (moved from `digest`), `Store`, the virtual host tools.
- `internal/agent/gitops`: one `Client` over the worker or in-process.
- `internal/agent/remediation/{gates,proposal,approval}`.
- `internal/agent/remediation`: stores, verification, `Remediator`.
- `intake.Reformatter`.
- `pkg/quantity`: TS `parseQuantity`. Its semantics differ from mcp-server capacity and from apimachinery.

**Phase gate met:** replay is 6/6 with the proposal phase on. It is strict:
- answer sha, ordered gates and refusal sha all match;
- the ordered proposal-phase tool calls (name + args) are pinned per case from TS cb8ec30;
- a refusal may leave only recorded `dry_run` calls unserved.

**Rulings:**
- **The gate chain.** `RefusalFor` is the ONE gate chain for production and replay, and it records nothing. The refuse callback calls `RecordRefusal`, as TS `remediator.ts:155-161` does.
- **Re-asks.** `proposal.WithRetry` makes up to THREE asks, as TS does: one re-ask for an unparsed answer and one for a refused answer.
- **`gates.Proposal`** has no Kind; the kind is `ToolParams["kind"]`. `ToolParams` numbers are float64 only.
- **Card contents.** A GitOps PR card stores `changes` (+ `container`), and its expectation is derived at execute time with `ExpectFromChanges`. Only revert cards store `applyExpect`.
- **Store interfaces.** The Remediator's `Deps` take small store interfaces, so replay's accept-all store and fakes run without Postgres.
- **VM restart.** It executes through the `vm_restart_service` virtual tool with `remediation_id` in its args. There is no separate enqueue path. The investigation loop and `remediation.Deps.Tools` must therefore be the SAME `vm.WithTools`-wrapped client.
- **GitOps mode.** One new env var, `GITOPS_MODE`:
  - `worker` is the default: SQS to the llm-worker.
  - `in-process`: the agent runs `internal/gitops` itself and reads the worker's `GITOPS_REPO`/`GITHUB_*` env through the shared `internal/gitops.HandlerFromEnv`. Every request is capped at `SQS_GITOPS_TIMEOUT_SECONDS`.
- **Off the local cluster,** an unresolved Flux overlay refuses. No GitOps request ever leaves with an empty `pathPrefix`.

**Concurrency and time bounds:**
- **`afterStore`** (grounding warning, low-confidence ping, `Proposer`) runs on its own ctx bounded by the investigation timeout, never on the store's 10 s.
- **An approved write survives a drain.** Once the claim is won:
  - the write runs on `WithoutCancel`, bounded by `Deps.ToolTimeout` (feed it `cfg.MCP.ToolTimeout`; 0 = 45 s) or by the GitOps timeout;
  - `Finish`, the backup and the schedule run on a 15 s cleanup ctx created after the call, then a 30 s finish ctx;
  - the claim itself runs on the cleanup ctx;
  - `App.Wait()` covers clicks.
- **The poller.** Each `Poll` pass is guarded and bounded at 2 min. The cluster always comes from the row, and NULL is local.

**Deliberate differences from TS (all safer):**
- A rollback whose card can't be built is refused BEFORE `Store.Propose`. TS stored it, then threw, leaving an orphan `proposed` row that blocked the target for 15 min.
- A fractional `fromRevision` is refused.
- An unlisted approver whose ephemeral fails gets only a log line. TS overwrote the card for everyone.
- A failed result `chat.update` after a write still posts the note, the backup and the schedule. TS dropped them and overwrote the card.
- `SplitForSlack` terminates on a fenced line longer than the limit. TS loops forever and OOMs.
- A card section over Slack's 3000-char limit cuts its diff to fit. TS failed with `invalid_blocks`. Cards under the limit are byte-identical.
- The registry check follows only an `https` token realm, and its errors show the cause, not the URL.
- A journal read whose result poll errors is expired, not left pending.

**3f must:**
- **Wire everything:**
  - `gitops.New` with the ONE shared dispatcher. Worker mode fails boot without it.
  - `HistorySource`/`LocateSource` only when the client is non-nil.
  - `OverlayResolverFor(tools)`.
  - `vm.WithTools` outermost when `VM_AGENT_TOKENS` is set.
  - `remediation.New(Deps{…, ToolTimeout, VerifyDelay})`.
  - `approval.Flow` as `intake.WorkerDeps.Proposer`, `slackapp.Deps.Proposer` and `OnAction`.
  - `approval.Recaller` as `WorkerDeps.Remediations`.
  - `NewReformatter(...).Reformat` as `WorkerDeps.Reformat`.
  - `WorkerDeps.InvestigationTimeout` from config.
  - `go flow.Poll` under a WaitGroup.
  - Timers for incident reconcile + dedup clear and for trace pruning: the other half of TS's poller tick.
- **Shutdown order:**
  1. Set `stopping`.
  2. Cancel `runCtx`, `resumeCtx` and `pollCtx`.
  3. Stop HTTP.
  4. `WaitRouting`.
  5. `Drain(40s)` → `Notify`.
  6. `r.Wait()` + `app.Wait()` + the poll WaitGroup.
  7. `rec.Drain()`.
  8. `dispatcher.Shutdown()`, only after the waits, because an approved `open_pr` waits for its reply.
  9. Close MCP.
  10. Close the pool.
- **I2, the grace period (resolved in 3f: grace 120 s, deadline 110 s, `afterStore` cutoff, 15-min sweeper):** the chart's `terminationGracePeriodSeconds` is 60. The worst case is drain 40 s + routing + max(`afterStore` 300 s, approved PR 120+45 s, poll pass 120 s). Choose the grace period, cap `afterStore` once draining, and add a sweeper or alert for rows stuck in `executing`.
- **Live smoke test:** a card that needs approval, `learn` and ✅, and a two-table card.

Carried after 3f:
- **One shared JS-value helper.** `remediation/jsval.go` duplicates `gates/proposal.go`, plus three `jsString` variants.
- **Layering:** `gates`→`vm` for one constant, and `changes.RenderForSlack` (gates→changes→blocks).
- **Notes from a click or a poll tick** are not serialised with the thread's turns (TS same).
- **A production replay case that ends in a card.** None of the 6 cases does. Task 12's 48-case golden covers that path.

## 2026-12-11 — agent sub-plan 3d (incidents, alerts, Slack) done, not wired

Range nightjar 4b8ae3f..6fbfe56. New packages:
- `internal/agent/`: `rcatext`, `slack/blocks`, `incidents`, `correlation`, `changes`, `onboarding`, `postmortem`, `feedback`, `digest`, `slack` (queue, drain, Shared, Guard, TurnCut/TurnCtx), `intake`, `replytext`, `slackapp`.
- `pkg/`: `slackx` (Poster/Reader/Fake, real client), `safe` (`Within` with recover), `jsstr.ISOString`.

Every TS-visible text and Block Kit payload is pinned by TS-generated goldens. Each golden asserts its exact case count and compares raw output.

- **Package placement (deviations from the plan's file lists, forced by import cycles):**
  - The alert router and background investigation live in `intake`, not `alerts`, because `incidents`/`slack` import `alerts`.
  - The Slack app lives in `slackapp`, not `slack`, because `intake` imports `slack`, and `slack` stays the leaf concurrency package.
- **Concurrency rules, all pinned by tests:**
  - **The shared instances.** One `slack.Shared{Queue, Sem, Work}` is used by both the router and the app. `Sem == nil` means unbounded.
  - **Semaphore ownership.** The `ThreadQueue` takes no semaphore. Alert and mention turns take it inside fn (TS `alerts.ts:688`, `mention.ts:209`). Postmortem turns take none.
  - **Contexts.**
    - Routing runs on `WithoutCancel` and is never cut.
    - Turns and Slack handlers run on `slack.TurnCtx`, which ends with the drain.
    - `TurnCut(ctx, err)` is `err != nil && ctx.Err() != nil`, and a cut turn posts no error.
    - `Investigate` receives a values-only ctx; the queued goroutine builds its own turn ctx.
  - **Cleanup.**
    - The turn defers `func() { r.Finish(ctx, threadTs, labels, stored) }()` on every exit. The closure form matters: plain `defer r.Finish(…, stored)` captures `stored` too early.
    - After an alert answer is posted, the store runs on `CleanupTimeout` (10 s) and the run untracks itself.
  - **Panic recovery.** `slack.Guard` and `safe.Within` recover every turn runner and every goroutine a turn spawns. A panic becomes an error or "unread" line. In TS a try/catch did this; in Go a panic would kill the pod and leave a 12 h dedup claim.
- **Slack client (`pkg/slackx`):**
  - slack-go v0.36.0 is used for socket mode only. The Web API client is hand-rolled because slack-go's typed blocks cannot carry tables and HTML-escape on marshal.
  - `conversations.replies`, `users.info`, `chat.delete`, `reactions.add` and the upload methods are form-encoded. Slack ignores JSON arguments on form-only methods, and a JSON-only fake hid this once. `chat.postMessage`/`update`/`postEphemeral` are sent as JSON.
  - Every call has a 15 s deadline, an 8 MiB body cap, and a bounded 429 retry. The token travels only in the header, and the pre-signed upload URL never appears in errors.
  - Nothing has run against live Slack yet.
- **Deliberate differences from TS:**
  - A dedup Valkey error falls back to a per-pod map; TS threw.
  - `RunReconcile` returns already-closed incidents together with the error, and `PostReconciled` continues after a refused post. TS aborted the loop, which left later threads without ✅ and with their claims held.
  - A `MarkRcaSent` failure and a failed low-confidence post are only logged. TS unwound into an error line after the RCA had already been posted.
  - `Finish` runs after the thread lane and semaphore are released (it must, so that a cut-while-waiting run reaches it).
  - `Reader.Replies` reads up to 500 messages, where TS read one page of 100. On long threads, learn now sees the conclusion rather than the head. The ✅ root lookup reads one message, as TS does.
  - `askForCluster` asks even when the memory write fails; TS answered about the wrong cluster.
  - `/alert` caps the body at 100 kB and returns a 413 with a JSON body (Express sends HTML).
  - **Postmortem facts:** read sequentially, so `Unavailable` comes out in a fixed order. An unreadable incident row returns an error rather than null.
  - **Digest:** `Unread` lines come out in fixed source order. Host-name collation approximates ICU. `FluxFrom` parses only RFC3339 and date-only `since` values.
  - `feedback.KeyTerms` counts runes, so it differs only for astral characters in a 41–80-character backticked name.
- **Owner decision (2026-12-10):** TS bugs found while porting are fixed in Go only. The TS repos are frozen and will be deprecated. Example: the TS `markResolved` double-claim, `index.ts:274`.

**3f wiring and shutdown order.** The full version, with code, was in the final fix report.
- **Build:**
  1. Build `sh := slack.Shared{…}`.
  2. `w := intake.NewWorker(…)`.
  3. `r := intake.New(intake.Deps{Shared: sh, …})`, then `w.Attach(r)`.
  4. `app := slackapp.New(slackapp.Deps{Shared: sh, Replies: w, Postmortems, Drafter, …})`. `New` panics on a missing required dependency.
  5. `r.Postmortem = app.AutoPostmortem`.
  6. Build `slack.CutNotifier{…, Forget: r.Forget}`.
  7. `loop.Deps.ThreadClusterFallback = intake.ThreadClusterFallback(store)`.
  8. Start `go client.Run(runCtx, app)` and `go (&intake.Resumer{…}).Run(resumeCtx)`.
- **SIGTERM:**
  1. Set `stopping`, cancel `runCtx` and `resumeCtx`, and do not wait for `Run`.
  2. Stop the HTTP server.
  3. `r.WaitRouting(bounded ~10–15 s)`.
  4. `cut := sh.Work.Drain(40s)`.
  5. `notifier.Notify(liveCtx, cut)`.
  6. `r.Wait()` and `app.Wait()`.

Carried forward:
- **3e, first step:** run `intake`'s `afterStore` (the grounding warning, the low-confidence ping, `Proposer`) on `WithTimeout(WithoutCancel(ctx), …)` like the store, and add a ctx-checking `Proposer`/poster to the M6 test. Since the run untracks itself once its answer is posted, a drain with nothing else tracked now ends at once and cuts these steps; before the 3d fix wave they had up to 40 s.
- **3e, then:**
  - Plug `Proposer`, and `changes`' `GitHistory`/`Locator`/`Overlay` (`resolveOverlayPath`).
  - Remediation cards and `recallRemediations` (2 wiring cases).
  - Plug the `Worker.Reformat` seam. Until then, a follow-up that leaks RCA structure skips the card-promise scrub.
  - `Proposal.Memory` needs `Cut16(…, 1600)`.
  - Cover the alert golden's gate extras.
  - Cosmetic: a doubled `git history X:` prefix on an outer panic (`changes.go:236-241`).
- **3f:**
  - The wiring and shutdown order above.
  - Validate `intake.New`'s documented required dependencies, as `slackapp.New` does; a nil `Investigator` gives an orphan thread per repeat.
  - Log a `followUp`/`postResolved` that starts after `Draining()`. Past `WaitRouting`, a late merge's follow-up and a late resolve's auto-postmortem are dropped.
  - The digest's `HostSource` (`vm_hosts`/`vm_host_history`), and nil-checks for `Incidents`/`Tools`.
  - Live smoke test:
    - a two-table card (Slack caps table cells at 10k characters per message; "one table per message" is unconfirmed);
    - `learn`;
    - a ✅.
  - `rate_limited` (an `ok:false` code, distinct from HTTP 429) is not retried; TS behaves the same.
  - Optional cleanup:
    - two progress-notice implementations and three split-and-post loops;
    - `PostRca`/`PostBlocksOrText` live in `intake`, though they belong next to `slack`.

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
  - DONE (Task 13): replay runs the proposal phase; goldens carry the proposal-phase gates, the refusal's sha256 and the
    ordered proposal-phase tool calls (from TS cb8ec30). Only the cert and crashloop recordings predate the refusal
    gates: crashloop's recorded `dry_run` call goes unserved (the one tolerated skip: a refusal may leave only
    `dry_run` calls unserved); cert (allowDiverge) first diverges on the kind gate's unrecorded
    `k8s_list_deployments` read, then the re-ask turn has no recording (TS reports the LLM point). The other three
    cases are fully consumed.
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
