# Backend (Opsway Hub) Guidelines for AI Agents

This repository is **Opsway Hub**, the control plane (`api.opsway.eu`): identity, teams, API keys, entitlements, billing, quotas and usage, the service catalog, data planes (BYOC relay) and the federated MCP gateway. It does **not** contain product domains. Monitoring, incidents, investigations, logs and every other product live in their own repositories and databases.

It also hosts `pkg/hubsdk`, the shared Go module every product imports.

---

## 1. Layout

*   **[cmd/](file:///home/teis/opsway/backend/cmd)**: Cobra entrypoints. `api` (the only deployed command), `seed`, `api_list`.
    *   [root.go](file:///home/teis/opsway/backend/cmd/root.go): `Config` and `Config.productEndpoints()` (one section per product).
*   **[internal/](file:///home/teis/opsway/backend/internal)**: Hub domains (`authentication`, `user`, `team`, `apikey`, `billing`, `entitlement`, `usage`, `catalog`, `dataplane`, `platform`, `hubcontrol`, `mcp`, `auditlog`, ...).
    *   [products/registry.go](file:///home/teis/opsway/backend/internal/products/registry.go): where each product runs and its internal key. The MCP gateway, usage pulls, catalog discovery and agent/incident forwarding all go through it.
    *   [entities](file:///home/teis/opsway/backend/internal/entities): GORM models for Hub-owned tables only.
    *   [rest](file:///home/teis/opsway/backend/internal/rest): Echo routes and controllers.
*   **[pkg/hubsdk](file:///home/teis/opsway/backend/pkg/hubsdk)**: separate Go module `github.com/opsway-io/backend/pkg/hubsdk`.
    *   `products.go`: the canonical product catalog (`Products`, `Suites`, slugs, aliases, hosts, MCP tool prefixes).
    *   `service.go`, `mcp.go`: server plumbing products reuse (Echo setup, internal auth, team match, rate limiting, MCP JSON-RPC).
    *   `lifecycle.go`: `hub.lifecycle` stream (Hub → products).
    *   `events.go`: `opsway.events` stream (product → product).
    *   Release by tagging `pkg/hubsdk/vX.Y.Z`; products then run `go get github.com/opsway-io/backend/pkg/hubsdk@vX.Y.Z`.

---

## 2. Rules

*   **No product logic in Hub.** Product data and behaviour belong in the product. Hub forwards to products (see `suite/triggers.go` for agents and `webhooks/alerts.go` for incidents) instead of re-implementing them.
*   **Add a product through the catalog**, not by adding switch cases:
    1. Add it to `hubsdk.Products` in `pkg/hubsdk/products.go`, then tag a release.
    2. Add a config section in `cmd/root.go` (`Config` plus `productEndpoints()`), and in `config.yaml` / `config.compose.yaml`.
    3. Add its `ProductSlug` constant and quotas in `internal/entities/entitlement.go` and its prices in `internal/billing/catalog.go`.

    The gateway, usage, catalog discovery, CORS and default entitlements pick it up from the registry. `cmd/config_test.go` fails if a catalog product has no config section.
*   **Per-product internal keys.** Each product section accepts `internal_key`. Products without one fall back to `log_search.agent_api_key` (the legacy shared key). Hub accepts any product's key on `/v1/internal/*`.
*   **Never default to a tenant.** Internal endpoints must reject a missing or invalid `tenant` / team header instead of assuming team 1.
*   **Migrations**: register Hub-owned models in `AutoMigrate` in [cmd/api.go](file:///home/teis/opsway/backend/cmd/api.go).
*   **Config**: new settings go in `Config` with `mapstructure` tags, in both `config.yaml` and `config.compose.yaml`.
*   **API docs**: `docs/openapi.json` is generated from the router (also served at `/openapi.json`). After changing routes run `go run . api_list --openapi docs/openapi.json`; `cmd/openapi_test.go` fails otherwise.

---

## 3. Local development

```bash
docker compose up
```

This starts Postgres (with a separate `opsway_monitoring` database), Redis, ClickHouse and RustFS, then hot-reloads Hub `api` (port 8001). Monitoring's API and workers run from the sibling `../monitoring` checkout (port 8081).

Seeding: `go run . seed team_opsway teams_and_users` (Hub). Monitoring demo data: `go run . seed opsway_defaults monitors` in `../monitoring`.

---

## 4. Verification

```bash
go build ./... && go vet ./... && go test ./...
(cd pkg/hubsdk && go test -race ./...)
```
