# Nightjar 4a — API foundation and sign-in Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stand up the dashboard's whole path end to end, with security and no data pages yet:
- the agent's `/api/v1` with users, roles and sessions;
- the new `nightjar-dashboard` SPA (shell, sign-in, Users);
- its nginx image;
- the chart component;
- the GitOps switch of `agent.annasik.cloud/` to the dashboard.

**Architecture:**
- **Contract.** `nightjar/api/openapi.yaml` is the contract. Go generates a strict `net/http` server interface from it (`oapi-codegen`), which `internal/agent/api` implements and mounts at `/api/v1/` on the agent's port 3000. The dashboard generates TS types from the same file.
- **Auth state.** Users, sessions and sign-in throttling live in the agent's Postgres (migration 028).
- **Serving the dashboard.** The SPA is static files behind nginx, which forwards only `/api/v1/` to the agent and overwrites the client address from Cloudflare's header.

**Tech Stack:**
- **Go side:**
  - Go 1.27, standard library `net/http` (1.22+ patterns);
  - `oapi-codegen` v2 (go.mod `tool` directive, strict-server + std-http);
  - `golang.org/x/crypto/argon2`;
  - pgx v5.
- **Dashboard side:**
  - Node 26 (build only), Vite, React, TypeScript (strict), React Router;
  - TanStack Query, Tailwind v4 + vendored shadcn, `openapi-typescript` + `openapi-fetch`;
  - Vitest + Testing Library.
- **Image:** `nginxinc/nginx-unprivileged`.

**Spec:** `docs/superpowers/specs/2026-12-20-nightjar-phase-4-dashboard-design.md` (§5.1–5.5, §6 item 1, §7, §8). Parent: `docs/2026-12-05-go-rewrite-design.md`.

## Global Constraints

**Go side**
- Go rules hold:
  - imports flow `cmd/*` → `internal/*` → `pkg/*` (depguard; `pkg/` never imports `internal/`);
  - files ≤300 lines target, 400 hard; funlen 60/40; gocognit 20; slog JSON;
  - CI must pass `-race`, Postgres 16 and `CI=true` before a task is reported;
  - commit and push to main when a task is green.
- **Generated code is committed and kept fresh.** `internal/agent/api/gen/` comes from `api/openapi.yaml`, and CI fails when regenerating changes it. Lint excludes `gen/`.
- The next migration is `028_users.sql`. Migrations 001–027 are untouched, and the TS agent never reads the new tables.

**Roles**
- `admin` ⊃ `developer` ⊃ `read_only`, stored as those exact strings.
- The API enforces the minimum role of every operation. The SPA's hiding of routes is never the check.

**Sessions and CSRF**
- **Cookie:** `__Host-nj_session`; HttpOnly, Secure, SameSite=Lax, Path=/.
- **Token:** a random 256-bit id; only SHA-256(id) is stored.
- **Lifetime:** idle 12 h, absolute 7 days.
- **CSRF:** every non-GET request needs `X-CSRF-Token` equal to the session's token. Its `Origin` header, if present, must equal the request's own scheme+host.

**Passwords and throttling**
- **Passwords:** argon2id in PHC string form (`$argon2id$v=19$m=…,t=…,p=…$salt$hash`). Length 12–128 characters, no composition rules.
- **Throttling, never lockout:**
  - per username and client address together (ruling R20), consecutive failures delay the next attempt by 1 s, 2 s, 4 s … capped at 60 s;
  - per client address, at most 20 attempts per 10 minutes;
  - the address comes from `X-Real-IP` (set by the dashboard's nginx from `CF-Connecting-IP`);
  - with no `X-Real-IP`, only per-username throttling applies, and that is logged once.
  - Responses never reveal whether a username exists.

**Admin access**
- **First admin:** `NIGHTJAR_ADMIN_USERNAME` + `NIGHTJAR_ADMIN_PASSWORD`, used only when `users` is empty at boot and ignored afterwards. No default password, ever.
- **Recovery:** `kubectl exec deploy/<agent> -- /app users reset-password <username>` prints a one-time password and revokes that user's sessions.

**Dashboard rules**
- **No raw HTML:** no `dangerouslySetInnerHTML` anywhere.
- **CSP:** `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'`.
- **Proxying:** nginx forwards only `/api/v1/`. `/alert`, `/health` and `/vm/` are never reachable through it.
- **Docker builds:** builder stages use `npm ci --ignore-scripts` (workspace rule).
- **Images:** linux/amd64 + arm64, tagged `:sha-<short>` and `:latest`. GitOps pins `sha-` tags, never `latest`.

**Live system**
- `DASHBOARD_PASSWORD` stays in `devops-agent-secret`, because the mcp-server's token reads that key.
- The agent's replica count (1) is the owner's call.
- Nothing personal goes into the public GitOps or chart repos.

## Review Focus

1. **The last active admin is demoted, disabled or deleted.** The API refuses with 409 `last_admin`; nobody can remove the only way to manage users. Pinned in Task 4, `TestLastAdminCannotBeRemoved`.
2. **A client forges `X-Real-IP` or `CF-Connecting-IP` to dodge the per-address limit.** nginx overwrites `X-Real-IP` with `CF-Connecting-IP`, so a forged `X-Real-IP` never reaches the agent. Pinned in Task 7 by CI integration test `forwarding.test.sh`.
3. **An admin changes a signed-in user's role, or disables them.** The very next request uses the new role or answers 401; the role is read per request, never cached in the cookie. Pinned in Task 4, `TestRoleChangeAppliesToLiveSession`.
4. **Username enumeration at sign-in.** An unknown username and a wrong password get the same status, body and code path, with a dummy argon2id verify for unknown users. Pinned in Task 3, `TestLoginDoesNotRevealUsernames`.
5. **A signed-out user follows a deep link** (a Slack link to `/incidents/42`). They land on sign-in, return to the same path after signing in, and are never sent off-site by a crafted `next`. Pinned in Task 6, `returns to next after sign-in` and `ignores an off-site next`.

---

### Task 1: Users, sessions and throttle storage; argon2id

**Files:**
- Create:
  - `migrations/028_users.sql`;
  - `pkg/passhash/passhash.go` and `passhash_test.go`;
  - `internal/agent/users/store.go` (users);
  - `internal/agent/users/sessions.go`;
  - `internal/agent/users/throttle.go`;
  - `internal/agent/users/store_test.go` (DB, `dbtest`).
- Modify: `migrations/embed_test.go`, if it pins a file count.

**Interfaces:**
- **Produces (`028_users.sql`):**
  - `users(id bigserial pk, username text not null unique, email text unique, display_name text not null default '', role text not null check (role in ('admin','developer','read_only')), password_hash text not null, disabled_at timestamptz, created_at timestamptz not null default now(), created_by bigint references users(id), updated_at timestamptz not null default now(), last_login_at timestamptz)`.
  - `sessions(id_hash bytea pk, user_id bigint not null references users(id) on delete cascade, csrf_token text not null, created_at, last_seen_at, expires_at timestamptz not null, user_agent text not null default '', ip text not null default '')`, plus `index sessions_user_id`.
  - `login_throttle(key text pk, failures int not null, last_failure_at timestamptz not null)`. Keys are `u:<username>` and `ip:<address>`.
- **Produces (`pkg/passhash`):**
  - `func Hash(password string) (string, error)`, which writes the PHC string;
  - `func Verify(password, encoded string) (bool, error)`, a constant-time compare;
  - `var Params = struct{ Memory uint32; Time uint32; Threads uint8 }{Memory: 64 * 1024, Time: 2, Threads: 2}`, with the comment "sized on worker1-raspi: ~70 ms; re-measure before changing";
  - a 16-byte salt and a 32-byte key.
- **Produces (`internal/agent/users`):**
  - **Types:** `type User struct{ ID int64; Username, Email, DisplayName, Role string; Disabled bool; CreatedAt time.Time; LastLoginAt *time.Time; PasswordHash string }`. The `Email` field is "" for NULL. `type NewUser struct{ Username, Email, DisplayName, Role, PasswordHash string; CreatedBy *int64 }`; `type Patch struct{ DisplayName, Email, Role *string; Disabled *bool }` (nil = unchanged; `Email` pointing at "" clears it); `type Session struct{ UserID int64; CSRF string; CreatedAt, ExpiresAt time.Time }`.
  - **Store:** `func NewStore(pool *pgxpool.Pool) *Store`, with these methods:
    - `Count(ctx) (int, error)`;
    - `Create(ctx, NewUser) (User, error)`, which returns `ErrUsernameTaken` / `ErrEmailTaken` on the unique violations;
    - `ByUsername(ctx, string) (User, bool, error)`;
    - `ByID(ctx, int64) (User, bool, error)`;
    - `List(ctx) ([]User, error)`;
    - `Update(ctx, id int64, Patch) (User, error)`;
    - `SetPassword(ctx, id int64, hash string) error`;
    - `TouchLogin(ctx, id int64) error`;
    - `ActiveAdmins(ctx) (int, error)`.
  - **Sessions:** `func NewSessions(pool *pgxpool.Pool) *Sessions`, with these methods:
    - `Create(ctx, userID int64, ua, ip string, now time.Time) (token, csrf string, err error)`, which generates both with `crypto/rand`, stores `sha256(token)`, and expires at `now+7d`;
    - `Lookup(ctx, token string, now time.Time) (Session, User, bool, error)`, which refuses when expired, idle for more than 12 h, or when the user is disabled, and updates `last_seen_at` at most once a minute;
    - `Delete(ctx, token)`;
    - `DeleteForUser(ctx, userID)`.
  - **Throttle:** `func NewThrottle(pool *pgxpool.Pool) *Throttle`, with these methods:
    - `Wait(ctx, username, ip string, now time.Time) (time.Duration, error)` returns how long the caller must wait before an attempt is allowed: the per-username backoff `min(60s, 1s<<(failures-1))` since `last_failure_at`, or the per-IP window "20 failures in 10 min";
    - `Fail(ctx, username, ip string, now time.Time) error`;
    - `Succeed(ctx, username string) error`, which clears `u:` only.
  - **Package docs:** each user-store method's ctx carries a deadline from the caller; the store adds none (Task 3's middleware gives every API request 10 s).

- [ ] **Step 1:** Write `TestHashVerify`. It checks a round trip, that a wrong password returns false, a PHC prefix of `$argon2id$v=19$m=65536,t=2,p=2$`, and that two hashes of one password differ (salt). Write `TestVerifyRejectsMalformed`: an empty string, a wrong algorithm and a truncated hash each return false with an error. Write DB tests:
  - `TestCreateAndLookupUser`, including the `ErrUsernameTaken` and `ErrEmailTaken` mappings;
  - `TestSessionLifetime`: a token is valid at `now`; refused after 12 h idle; refused at 7 d even when active; refused for a disabled user; the stored value is the hash and never the token;
  - `TestThrottleBackoffAndWindow`: three failures for one username give `Wait` = 4 s right after; 21 failures from one IP give a positive `Wait` for any username; `Succeed` clears the username but not the IP;
  - `TestDeleteForUserRevokes`.

  RED.
- [ ] **Step 2:** Implement. Time is always passed in (`now`); there is no `time.Now()` inside the stores. GREEN with `go test ./pkg/passhash/... ./internal/agent/users/...` (the DB tests run in CI; locally they skip without Postgres unless `CI=true`).
- [ ] **Step 3:** Commit `feat(agent): users, sessions and sign-in throttle storage`, push, CI green.

### Task 2: The contract and Go codegen, mounted

**Files:**
- Create:
  - `api/openapi.yaml`;
  - `api/oapi-codegen.yaml`;
  - `internal/agent/api/gen/api.gen.go` (generated);
  - `internal/agent/api/server.go` (package `api`: `New`, `Handler`);
  - `internal/agent/api/roles.go`;
  - `internal/agent/api/errors.go`;
  - `internal/agent/api/deps.go` (the store interfaces).
- Modify:
  - `go.mod` (the `tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen` directive plus its runtime requirement);
  - `Makefile` (a target `api` running `go generate ./internal/agent/api/...`);
  - `.github/workflows/ci.yml` (a step running `make api && git diff --exit-code internal/agent/api/gen`);
  - `.golangci.yml` (exclude `internal/agent/api/gen/`);
  - `internal/agent/app/http.go` (mount `/api/v1/`).
- Test:
  - `internal/agent/api/roles_test.go`;
  - `internal/agent/api/server_test.go`.

**Interfaces:**
- **Consumes:** Task 1's `internal/agent/users` types (`User`, `Session`, `NewUser`, `Patch`).
- **Produces (the contract):** `api/openapi.yaml`, OpenAPI 3.0.3, server URL `/api/v1`.
  - **Operations (operationId: method path):**
    - `login`: POST `/auth/login`, body `{username, password}`. 200 returns `Me`; 401 `invalid_credentials`; 429 `throttled` with a `Retry-After` header.
    - `logout`: POST `/auth/logout`, 204.
    - `me`: GET `/auth/me`, 200 `Me`.
    - `changeOwnPassword`: POST `/auth/password`, body `{current_password, new_password}`. 204 on success; 401 for a wrong current password; 422.
    - `listUsers`: GET `/users`, 200 `{items: User[]}`.
    - `createUser`: POST `/users`, body `{username, display_name?, email?, role, password}`. 201 `User`; 409 `username_taken` / `email_taken`; 422.
    - `getUser`: GET `/users/{id}`, 200 `User`.
    - `updateUser`: PATCH `/users/{id}`, body `{display_name?, email?, role?, disabled?}`. 200 `User`; 409 `last_admin`; 422.
    - `setUserPassword`: POST `/users/{id}/password`, body `{password}`, 204.
    - `revokeUserSessions`: DELETE `/users/{id}/sessions`, 204.
  - **Schemas:**
    - `Me` = `{user: User, csrf_token: string}`.
    - `User` = `{id: int64, username, display_name, email|null, role: "admin"|"developer"|"read_only", disabled: bool, created_at, last_login_at|null}`.
    - `Error` = `{error: {code: string, message: string}}`, used by every non-2xx response.
  - **Reserved streaming convention:** a comment block in the file reserves an `…/events` path as `text/event-stream`, one JSON object per `data:` line, under the same session (spec §5.6). No path uses it yet.
- **Produces (Go):**
  - **Generation:** `api/oapi-codegen.yaml` generates the `models`, `std-http-server` and `strict-server` outputs into package `gen`. `internal/agent/api/gen/generate.go` holds the `//go:generate go tool oapi-codegen -config ../../../../api/oapi-codegen.yaml ../../../../api/openapi.yaml` line.
  - **`roles.go`:** `type Role string` with constants `RoleAdmin`, `RoleDeveloper` and `RoleReadOnly`; `func (r Role) AtLeast(min Role) bool`; `var minRole = map[string]Role{ … }` keyed by operationId. The value `"public"` (constant `public`) marks `login`; the self-service operations `logout`, `me` and `changeOwnPassword` require any signed-in user (`RoleReadOnly`); the users operations require `RoleAdmin`.
  - **`server.go`:** `func New(d Deps) *Server` and `func (s *Server) Handler() http.Handler`. The handler serves the generated routes under `/api/v1` and wraps them, in order, with recover, session, CSRF and role middleware (session/CSRF/role come in Task 3; here they are pass-through hooks). `type Deps struct{ Users UserStore; Sessions SessionStore; Throttle Throttle; Now func() time.Time; Log *slog.Logger }`.
  - **`deps.go`:** `UserStore`, `SessionStore` and `Throttle`, each with exactly the method set of Task 1's `users.Store`, `users.Sessions` and `users.Throttle`, so the real stores satisfy them and tests pass fakes.
  - **`errors.go`:** `func writeError(w http.ResponseWriter, status int, code, msg string)` writes the `Error` shape through `pkg/response`.
  - **`app.newHandler`:** mounts `mux.Handle("/api/v1/", a.api.Handler())`. Build creates `a.api` only when Postgres is configured (`a.pool != nil`). Without Postgres, `/api/v1/` answers 503 `{error:{code:"no_database"}}`.

- [ ] **Step 1:** Write `TestEveryOperationDeclaresARole`. It parses `api/openapi.yaml` with `go.yaml.in/yaml/v3` (already a dependency), collects every `operationId`, and asserts each has an entry in `minRole` and that `minRole` has no extra entry. Write `TestAPIMountedAndUnauthenticatedIs401`: an `httptest` request to `GET /api/v1/auth/me` through `app`'s handler (rig with a fake Deps) answers 401 with an `Error` body (status from the session middleware hook stubbed to "no session"). Run both: they FAIL, because there is no package yet.
- [ ] **Step 2:** Write the spec, the codegen config and `generate.go`, run `make api`, and implement `roles.go`, `server.go`, `errors.go` and the mount. The handlers for the operations return 501 `not_implemented` until Tasks 3–4. Run `go test ./internal/agent/api/... ./internal/agent/app/...`: PASS. Then `golangci-lint run ./...`: 0 issues.
- [ ] **Step 3:** Commit `feat(api): openapi contract, codegen, /api/v1 mount`, push, and watch CI green (including the freshness check).

### Task 3: Sign-in, sessions, CSRF and role middleware

**Files:**
- Create:
  - `internal/agent/api/auth.go` (`login`, `logout`, `me`, `changeOwnPassword`);
  - `internal/agent/api/middleware.go` (session, CSRF, role, client IP);
  - `internal/agent/api/auth_test.go`;
  - `internal/agent/api/middleware_test.go`;
  - `internal/agent/api/fakes_test.go` (in-memory fakes of the three interfaces, with the stores' rules).
- Modify: `internal/agent/api/server.go` (replace the pass-through hooks).

**Interfaces:**
- **Consumes:** Task 1's stores and `pkg/passhash`, Task 2's `Deps` interfaces and `minRole`.
- **Produces:**
  - `func clientIP(r *http.Request) string` returns `X-Real-IP` when it parses as an IP, else "". The first "" per process is logged at warn: `[api] no X-Real-IP; per-address sign-in limit is off`.
  - **Budget:** every `/api/v1` request runs under a 10 s `context.WithTimeout`, so each store call has a deadline (spec §5.2).
  - **Session middleware:** it reads `__Host-nj_session`, calls `Lookup`, and puts `(User, Session)` in the request context through `func userFrom(ctx) (users.User, bool)`.
  - **Role middleware:** a strict middleware keyed by operationId through `minRole`. No user on a non-public operation gives 401 `unauthenticated`; a lower role gives 403 `forbidden`.
  - **CSRF middleware:** it applies to non-GET requests except `login`. A missing or wrong `X-CSRF-Token` gives 403 `csrf`, and so does an `Origin` that differs from `scheme://Host` (scheme from `X-Forwarded-Proto` when present, else `http`).
  - **`login`:**
    1. `Throttle.Wait`; if it is >0, answer 429 `throttled` with `Retry-After` in seconds.
    2. Look up the user. An unknown or disabled user runs `passhash.Verify` against a fixed dummy hash, then `Fail`, then 401 `invalid_credentials`. A wrong password does `Fail` and 401 the same way.
    3. On success: `Succeed`, `TouchLogin`, `Sessions.Create`, `Set-Cookie`, and 200 `Me`.
  - **`logout`:** deletes the session, clears the cookie (Max-Age=0) and answers 204.
  - **`me`:** answers 200 `Me` with the session's CSRF token.
  - **`changeOwnPassword`:** verifies the current password (401 `invalid_credentials` when wrong), validates the length 12–128 (422 `weak_password`), and hashes. It keeps the current session and deletes the user's other sessions.

- [ ] **Step 1:** Write the tests (fakes, `httptest`, a fixed clock):
  - `TestLoginSetsSecureCookie`: the `Set-Cookie` header carries `__Host-nj_session`, HttpOnly, Secure, SameSite=Lax and Path=/.
  - `TestLoginDoesNotRevealUsernames` (Review Focus 4): an unknown user and a wrong password give identical status and body bytes, and the dummy verify ran (count calls on a wrapped verifier).
  - `TestLoginThrottled`: after 3 failures for the username, the next attempt answers 429 with `Retry-After: 4`; after 20 failures from `X-Real-IP 203.0.113.7`, another username from that IP answers 429.
  - `TestLoginWithoutRealIPStillThrottlesUsername`.
  - `TestDisabledUserCannotSignIn`.
  - `TestUnauthenticatedIs401AndLowRoleIs403`, table-driven over every operation in `minRole`, with roles none, read_only, developer and admin, checking the expected status for each.
  - `TestCSRFRequiredOnWrites`: no token, a wrong token and a foreign Origin each give 403 `csrf`; a GET needs no token; `login` needs no token.
  - `TestChangeOwnPasswordKeepsThisSessionOnly`.

  RED.
- [ ] **Step 2:** Implement. GREEN with `go test ./internal/agent/api/...`, lint at 0.
- [ ] **Step 3:** Commit `feat(api): sign-in, sessions, CSRF and roles`, push, CI green.

### Task 4: Users admin endpoints

**Files:**
- Create: `internal/agent/api/users.go`, `internal/agent/api/users_test.go`.

**Interfaces:**
- **Consumes:** Task 2's `UserStore` and `SessionStore` interfaces, Task 3's middleware and `userFrom`.
- **Produces:**
  - **Validation:**
    - usernames match `^[a-z0-9][a-z0-9._-]{2,31}$` (422 `invalid_username`);
    - email, when given, is `net/mail.ParseAddress` with no display name (422 `invalid_email`);
    - role is one of the three (422 `invalid_role`);
    - password is 12–128 characters (422 `weak_password`).
  - **`createUser`:** records `created_by` as the caller.
  - **`updateUser`:** sets `disabled: true` → `disabled_at = now` and calls `DeleteForUser`. Demoting or disabling the last active admin returns 409 `last_admin`; that includes the caller doing it to themselves.
  - **`setUserPassword`:** hashes the new password and calls `DeleteForUser`.
  - **`revokeUserSessions`:** calls `DeleteForUser`.
  - **Mapping:** `User` responses never include the password hash, and the response mapping has a test.

- [ ] **Step 1:** Write the tests:
  - `TestLastAdminCannotBeRemoved` (Review Focus 1): with one admin, demoting to developer or disabling answers 409 `last_admin`; with two admins, the same call succeeds and the count drops to one.
  - `TestRoleChangeAppliesToLiveSession` (Review Focus 3): user U signs in as developer; an admin sets U to read_only; U's next `GET /users` answers 403 (it was already 403 as developer, so assert on `me`'s role); after the admin disables U, U's next `me` answers 401.
  - `TestCreateUserValidation`: the table of the four 422 cases plus 409 `username_taken`.
  - `TestUserResponseHasNoHash`.
  - `TestSetPasswordRevokesSessions`.

  RED.
- [ ] **Step 2:** Implement. GREEN, lint at 0.
- [ ] **Step 3:** Commit `feat(api): users admin endpoints`, push, CI green.

### Task 5: First admin, the reset command, wiring

**Files:**
- Create:
  - `internal/agent/users/bootstrap.go` and `bootstrap_test.go` (DB);
  - `cmd/agent/users.go` (the subcommand);
  - `cmd/agent/users_test.go`.
- Modify:
  - `internal/agent/config/config.go` and `load_groups.go` (`Auth{AdminUsername, AdminPassword string}` from `NIGHTJAR_ADMIN_USERNAME` / `NIGHTJAR_ADMIN_PASSWORD`);
  - `internal/agent/app/build.go` (call the bootstrap after migrations; build `a.api` with `Now: time.Now`);
  - `cmd/agent/main.go` (`os.Args[1] == "users"` dispatches the subcommand before the normal boot).

**Interfaces:**
- **Produces:**
  - **`func Bootstrap(ctx, s *Store, username, password string) (created bool, err error)`:**
    - with users present it does nothing, and when env is set it logs info `[users] admin bootstrap skipped: users exist`;
    - with no users and env set, it validates the username and password with the Task 4 rules, creates the admin, and logs `[users] first admin created: <username>`;
    - with no users and env unset, it logs warn `[users] no users yet — set NIGHTJAR_ADMIN_USERNAME and NIGHTJAR_ADMIN_PASSWORD, or run: /app users reset-password` and continues booting;
    - invalid env with no users makes `Build` fail with a message naming the variable.
  - **`/app users reset-password <username>`:**
    - loads config and opens the pool alone (no MCP, no Slack, no migrations);
    - sets a random 20-character password from `crypto/rand` over `[A-Za-z0-9]`, revokes that user's sessions, and prints exactly `one-time password for <username>: <password>` to stdout;
    - exits 0, or exits 1 for an unknown user, 2 for a usage error, and 1 for no database.
  - **`/app users create-admin <username>`:** creates an admin with a printed one-time password, only when no admin exists (the recovery for "the env was never set"). It exits 1 if an admin exists.

- [ ] **Step 1:** Write the tests:
  - `TestBootstrapOnlyOnEmptyTable`, covering the three cases plus invalid env;
  - `TestResetPasswordCommand`, run against `dbtest`: the output matches `^one-time password for alice: [A-Za-z0-9]{20}\n$`, the old sessions are gone, and the new password verifies;
  - `TestCreateAdminRefusesWhenAdminExists`;
  - `TestBuildFailsOnInvalidBootstrapEnv`.

  RED.
- [ ] **Step 2:** Implement. GREEN with `go test ./...`, lint at 0. Then `go build ./cmd/agent`.
- [ ] **Step 3:** Commit `feat(agent): first admin bootstrap and the users command`, push, and watch CI green, including the image job (the agent image now carries `/api/v1`).

### Task 6: The `nightjar-dashboard` repo — shell, sign-in, Users

**Files (new repo `github.com/nvlannasik/nightjar-dashboard`, public like `nightjar`):**
- **Project config:** `package.json`, `tsconfig.json`, `vite.config.ts`, `index.html`, `.nvmrc` (`26`), `eslint.config.js`.
- **API types:** `api/openapi.yaml` (vendored copy) and `api/SOURCE` (the nightjar commit it came from).
- **Generated client:** `src/api/schema.d.ts` (from `openapi-typescript`), `src/api/client.ts` (openapi-fetch + CSRF).
- **Styling:** `src/styles/atlas.css` (tokens), `src/styles/tailwind.css` (theme aliases).
- **Shell and pages:**
  - `src/app/router.tsx`, `src/app/Shell.tsx` (rail + topbar), `src/app/theme.ts`;
  - `src/auth/useMe.ts`, `src/auth/SignIn.tsx`, `src/auth/RequireRole.tsx`;
  - `src/pages/Forbidden.tsx`, `src/pages/NotFound.tsx`, `src/pages/Home.tsx` (a placeholder until 4b), `src/pages/Users.tsx`, `src/pages/Account.tsx` (change own password);
  - `src/ui/*` (vendored shadcn: Button, Input, Label, Badge, Table, Dialog, Select).
- **Tests:** `*.test.tsx` beside each page.

**Interfaces:**
- **Consumes:** the contract from Task 2, vendored by copying `nightjar/api/openapi.yaml` at a commit and recording that sha in `api/SOURCE`. `npm run api` regenerates `schema.d.ts`, and CI fails when the result differs.
- **Produces:**
  - **`client.ts`:**
    - every non-GET call adds `X-CSRF-Token` from the cached `me`;
    - a 401 anywhere clears the `me` cache and navigates to `/sign-in?next=<current path>`;
    - a 403 renders `Forbidden`.
  - **`useMe()`** is TanStack Query on `GET /auth/me`; 401 means signed out.
  - **`<RequireRole min="admin|developer|read_only">`** guards routes.
  - **Rail groups:**
    - Monitor (Overview) for everyone;
    - Agent (an empty group, hidden until 4d) for developer and up;
    - Admin (Users) for admin.
  - **Theme:** Auto, Light and Dark in the rail foot, stored in `localStorage["nj-theme"]` inside try/catch, applied as `data-theme` on `<html>`.
  - **Tokens:** copied from the TS Atlas stylesheet sources (`devops-ai-agent/src/dashboard/styles/*.ts` and `styles/dark.ts`), the rail's ink scope included. Tailwind's theme names alias them the way `devops-ai-agent/src/dashboard/client/tailwind.css` does (no preflight, unlayered utilities: read that file's comments first). Space Grotesk ships for display only.
  - **Sign-in page:** username, password, a submit button, and one error line. "Too many attempts, try again in N s" uses `Retry-After`.
  - **`next` handling:** after sign-in the app navigates to `next` only when it is a same-origin path (starts with `/` and not `//`); otherwise it goes to `/`.
  - **Users page:**
    - a table of username, display name, role, status and last sign-in;
    - a create dialog;
    - per row: change role, disable/enable, set password, sign out everywhere;
    - a 409 `last_admin` shows the API's message.
  - The UI rules carried from `devops-ai-agent/src/dashboard/CLAUDE.md` apply wherever they cover these components: sentence-case labels; state shown by a dot and a word; no colour-only signal; tables declaring their phone form.

- [ ] **Step 1:** Create the repo (`gh repo create nvlannasik/nightjar-dashboard --public`), scaffold it, and write the Vitest + Testing Library tests with a mocked fetch:
  - `returns to next after sign-in` and `ignores an off-site next` (Review Focus 5; the latter uses `next=//evil.example` and `next=https://evil.example`);
  - `adds the CSRF header on writes`;
  - `a 401 sends you to sign-in with next`;
  - `read_only does not see Admin in the rail and gets Forbidden on /users`;
  - `shows Retry-After when throttled`;
  - `Users shows the last-admin refusal`;
  - `theme survives localStorage throwing`.

  RED.
- [ ] **Step 2:** Implement. GREEN with `npm test`. Then `npm run typecheck`, `npm run lint` and `npm run build`; add a grep in CI that `dangerouslySetInnerHTML` is absent.
- [ ] **Step 3:** Commit `feat: dashboard shell, sign-in and users` and push.

### Task 7: The dashboard image, nginx and CI

**Files (dashboard repo):**
- Create:
  - `Dockerfile` (builder: `node:26` with `npm ci --ignore-scripts && npm run build`; runtime: `nginxinc/nginx-unprivileged:<pinned>` with `dist/` and `nginx/templates/default.conf.template`);
  - `nginx/templates/default.conf.template`;
  - `test/forwarding.test.sh`;
  - `.github/workflows/ci.yml`.

**Interfaces:**
- **Produces (nginx):**
  - `listen 8080`;
  - `root /usr/share/nginx/html`.
  - **`location /api/v1/`:**
    - `proxy_pass ${API_UPSTREAM}` (env, for example `http://devops-ai-agent.devops-tools:3000`);
    - `proxy_set_header X-Real-IP $http_cf_connecting_ip` (overwrite, never append);
    - `proxy_set_header X-Forwarded-Proto $http_x_forwarded_proto`;
    - `proxy_set_header Host $host`.
  - **`location ~ ^/api/v1/.*/events$`:** the same headers, plus `proxy_buffering off`, `proxy_read_timeout 1h`, and `proxy_http_version 1.1`.
  - **`location /`:** `try_files $uri /index.html`. `index.html` is served with `Cache-Control: no-store`; `/assets/*` with `Cache-Control: public, max-age=31536000, immutable`.
  - **Every location:**
    - the global CSP;
    - `X-Content-Type-Options: nosniff`;
    - `Referrer-Policy: same-origin`;
    - `Permissions-Policy: camera=(), microphone=(), geolocation=()`.
  - Any other path under `/api/` that is not `/api/v1/` answers 404 from nginx.
- **Produces (CI):**
  - **Checks:** typecheck, lint, test, the `dangerouslySetInnerHTML` grep, and the `schema.d.ts` freshness check.
  - **Image:** `docker buildx` for linux/amd64 + arm64, pushing `nvlannasik/nightjar-dashboard:sha-<short>` and `:latest` on main.
  - **Forwarding test:** `test/forwarding.test.sh` runs in CI.
    1. It starts the built image with `API_UPSTREAM` pointing at a tiny echo upstream (`python3 -m http.server`-style echo of request headers, run in the job).
    2. It sends `curl -H 'X-Real-IP: 6.6.6.6' -H 'CF-Connecting-IP: 203.0.113.7' /api/v1/x`.
    3. It asserts the upstream saw `X-Real-IP: 203.0.113.7` (Review Focus 2), that `/alert`, `/health` and `/vm/heartbeat` return the SPA or 404 rather than reaching the upstream, and that `/api/v2/x` returns 404.
- **Owner step:** add the `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` secrets to the new repo, the same values `nightjar` uses. They cannot be read or copied from here. The task reports BLOCKED on the push step until they exist; everything before the push still runs.

- [ ] **Step 1:** Write `test/forwarding.test.sh` (it fails because there is no image yet) and the CI workflow.
- [ ] **Step 2:** Write the Dockerfile and the template. Run `docker` in CI only (there is none locally). Push, and watch CI: green, with both architectures published (check the Docker Hub tags API).
- [ ] **Step 3:** Commit `build: nginx image, forwarding test, CI` (part of the push above). Record the image tag.

### Task 8: The chart component

**Files (`devops-ai-helm-charts`):**
- Create `charts/devops-ai-stack/charts/nightjar-dashboard/`, containing `Chart.yaml`, `values.yaml`, `templates/{deployment,service,ingress}.yaml` and `templates/_helpers.tpl`.
- Modify:
  - `charts/devops-ai-stack/Chart.yaml` (the dependency, plus version `0.10.0`);
  - `values.yaml` (`nightjar-dashboard.enabled: false` by default);
  - `templates/_helpers.tpl` (`devops-ai.agentUrl`, derived the way `devops-ai.mcpUrl` is);
  - `templates/_validate.tpl`;
  - the agent subchart `values.yaml` and `_env.tpl` (`adminSecret: {name, usernameKey, passwordKey}`, which renders `NIGHTJAR_ADMIN_USERNAME`/`_PASSWORD` with `optional: true`);
  - `.github/workflows/lint.yml`;
  - `README.md`.

**Interfaces:**
- **Produces:**
  - **Deployment:**
    - 1 replica; non-root; `readOnlyRootFilesystem: true` with `emptyDir`s for `/tmp` and nginx's cache/run dirs;
    - env `API_UPSTREAM` from `devops-ai.agentUrl`, never a value someone writes;
    - liveness/readiness `GET /` on 8080;
    - resources requests `10m`/`16Mi`, limit `64Mi`.
  - **Service:** port 8080.
  - **Ingress:** `ingress.hosts[]` like the agent's.
  - **`_validate.tpl`:**
    - fails when `nightjar-dashboard.enabled` is true and the agent is disabled ("the dashboard proxies to the agent; enable devops-ai-agent");
    - fails when the dashboard's Ingress and the agent's Ingress both claim the same host + path `/`.

- [ ] **Step 1:** Add the `lint.yml` checks first, so they fail on the current chart:
  1. render with the dashboard enabled and assert, via `yq` on the dashboard Deployment, that `API_UPSTREAM` equals the agent Service URL `http://<release>-devops-ai-agent.<ns>:3000`, or whatever `devops-ai.agentUrl` derives;
  2. `expect_fail "dashboard without the agent"`;
  3. `expect_fail "two Ingresses on one host and /"`;
  4. render the agent with `adminSecret` set and assert the two env vars carry `secretKeyRef` with `optional: true`.
- [ ] **Step 2:** Implement. Push to main (the chart repo's practice), and watch lint green. Tag `v0.10.0` once lint is green on that commit, then watch the release green. Commit with the same per-commit identity rule as phase 3f (the repo's existing author identity, never written to config).

### Task 9: GitOps, deploy and live checks

**Files (`gitops-devops-ai-manifest`):** `apps/base/applications/devops-ai-stack/release.yaml` and `apps/dev/applications/devops-ai-stack/release.yaml`.

**Interfaces:**
- **Produces:**
  - **Chart:** version `0.10.0`.
  - **Agent:** image pinned to Task 5's `sha-` tag; `adminSecret: {name: nightjar-admin, usernameKey: username, passwordKey: password}`.
  - **Agent Ingress:** host `agent.annasik.cloud` with path `/` removed, its `ingress.enabled` false. `ingress-vm.yaml` is untouched.
  - **Dashboard:** `nightjar-dashboard.enabled: true`, image pinned to Task 7's `sha-` tag, ingress `agent.annasik.cloud` `/`, with the annotations the agent's Ingress carried (cert-manager issuer, `ssl-redirect: "false"`).
- **Owner step:** create the Secret by hand, so the password never enters Git or this session:

  ```bash
  kubectl -n devops-tools create secret generic nightjar-admin \
    --from-literal=username=<name> --from-literal=password='<12+ chars>'
  ```

  If it is skipped, the agent boots with no users. Then run `kubectl exec deploy/<agent> -- /app users create-admin <name>`, which prints a one-time password to that terminal only.

- [ ] **Step 0 (ruling R24):** Hand the Ingress over in two commits. First set the agent's `ingress.enabled: false`, push, and wait until that Ingress is gone; ingress-nginx's admission webhook refuses a second Ingress on the same host and path. Then continue with the dashboard.
- [ ] **Step 1:** Commit the change, push, reconcile Flux (annotate the GitRepository and Kustomizations as in 3f), and watch both rollouts. The agent pod must be Ready with 0 restarts.
- [ ] **Step 2:** Run the live checks and record each result in the ledger:
  1. `https://agent.annasik.cloud/` serves the sign-in page.
  2. Signing in as the admin works.
  3. Creating a `read_only` user works, and it sees no Admin group; `GET /api/v1/users` with its session answers 403.
  4. Three wrong passwords give 429 with `Retry-After`.
  5. `curl https://agent.annasik.cloud/alert` and `/health` do not reach the agent (SPA or 404).
  6. `/vm/heartbeat` without a token still answers 401.
  7. The agent log shows `[users] first admin created` once, and no `no X-Real-IP` warning while traffic comes through Cloudflare.
  8. Resource report: the dashboard pod's memory from `kubectl top`.
- [ ] **Step 3:** Write the 4a section in `nightjar/docs/MEMORY_BANK.md`: what exists, the owner steps taken, each live check's result, and anything the live run showed that the tests did not. Commit it.
