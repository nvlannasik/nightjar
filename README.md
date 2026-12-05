<p align="center"><img src="docs/brand/nightjar/nightjar-logo-on-light.svg" alt="Nightjar" width="320"></p>

# Nightjar

Go rewrite of the DevOps AI stack (agent + MCP server + LLM worker) as one monorepo.
Design: [docs/2026-12-05-go-rewrite-design.md](docs/2026-12-05-go-rewrite-design.md).
Plan: [docs/2026-12-05-nightjar-phase-0-1.md](docs/2026-12-05-nightjar-phase-0-1.md).

## Layout

- `cmd/*` — one binary per service (`mcp-server` first)
- `internal/{agent,mcpserver,worker,contracts}` — service code; `mcpserver` never imports `agent` or `worker`
- `pkg/*` — reusable packages; never import `internal/`
- `build/Dockerfile` — `--build-arg TARGET=<cmd name>`
- `docs/` — spec, plan, brand assets

Import direction and file/function limits are enforced by `make lint`.

## Make targets

- `make lint` — golangci-lint (revive file length, funlen, gocognit, depguard)
- `make test` — `go test ./...`
- `make build` — build every `cmd/*` into `bin/`
