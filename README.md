# Opsway Backend

The Go monolith powering the **Opsway Hub Control Plane** (`api.opsway.eu`) as well as core background workers for monitoring, alerting, scheduling, heartbeats, maintenance windows, and reporting.

## Architecture

The backend follows a clean domain-driven / repository-service layout built on Go (`go 1.26`), Echo v4, GORM, and Watermill over Redis Streams.

- **Opsway Hub Control Plane (`api.opsway.eu`)**: Owns authentication & OAuth, RS256 JWKS (`/.well-known/jwks.json`), teams & RBAC, scoped team API keys (`opsway_...`), Stripe billing & entitlements, cross-product usage metering, service catalog discovery, centralized notification/webhook delivery, durable `hub.lifecycle` events, and the MCP federation router (`/v1/mcp`).
- **Monitoring & Operations Workers**: Distributed Cobra subcommands running as separate containers/deployments sharing the same binary (`/usr/bin/service`).

### CLI Subcommands (`cmd/`)

| Command | Description |
| --- | --- |
| `api` | Starts the Echo v4 HTTP server, Hub Control Plane endpoints, and runs GORM `AutoMigrate` on startup. |
| `scheduler` | Schedules monitor probe jobs via Redis/Watermill streams. |
| `prober` | Executes HTTP, multi-step, assertion, and headless Chromium (`chromedp`) probes across configured regions (`PROBER_LOCATION`). |
| `alerter` | Evaluates alert rules, escalations, and dispatches notifications. |
| `heartbeater` | Evaluates dead-man's-switch heartbeat monitors. |
| `maintainer` | Manages scheduled maintenance window lifecycles. |
| `report` | Generates scheduled SLA and uptime reports. |
| `seed` | Seeds PostgreSQL with default development users and teams (`seeds/`). |

### Repository Layout

```text
.
├── cmd/             # Cobra CLI entrypoints & global Viper Config struct (cmd/root.go)
├── internal/
│   ├── connectors/  # PostgreSQL, ClickHouse, and Redis/Watermill clients
│   ├── entities/    # GORM database models
│   ├── rest/        # Echo HTTP server, routes, middleware, and controllers
│   ├── contracts/   # Pact consumer/provider contract tests
│   └── ...          # Domain packages (authentication, billing, entitlement, hubcontrol,
│                    #   incident, investigation, mcp, monitor, notification, prober,
│                    #   statuspage, team, usage, user, etc.)
├── pkg/             # Shared reusable Go packages
├── seeds/           # Database seeders
├── loadtests/       # Load testing scripts
├── tests/           # Integration and auxiliary tests
└── docs/            # OpenAPI and internal documentation
```

## Configuration

Configuration is loaded via Viper in `cmd/root.go`:
1. Reads `--config` (defaults to `config.yaml`).
2. Optionally merges a local `secrets` file if present.
3. Overrides any setting with environment variables (replacing `.` with `_`).

| File | Purpose |
| --- | --- |
| `config.yaml` | Direct local execution on localhost (`rest.port: 8005`, `redis.port: 6380`, `smtp_port: 1025`). |
| `config.compose.yaml` | Docker Compose development environment (`rest.port: 8001`, `redis.port: 6379`). |
| `config.example.yaml` | Reference configuration template. |

## Local Development

### Docker Compose (Recommended)

Starts all Go services with hot-reloading (`acim/go-reflex` with `RACE_DETECTOR=1`) alongside PostgreSQL, ClickHouse, Redis Stack, RustFS (S3-compatible object storage), MailHog, MLflow, Forecaster, and a mock HTTP target:

```bash
docker-compose up
```

To tear down the stack:

```bash
docker-compose down
```

**Local Ports:**

| Service | Port(s) |
| --- | --- |
| Backend API (`api`) | `127.0.0.1:8001` |
| PostgreSQL | `5432` |
| ClickHouse (HTTP / Native / UI) | `8123` / `9000` / `5521` (`ch-ui`) |
| Redis Stack / RedisInsight | `6380` / `8002` |
| RustFS (S3 API / Console) | `9000` / `5566` |
| MailHog (SMTP / Web UI) | `1025` / `8025` |
| MLflow Server | `5000` |
| Mock Server (`go-httpbin`) | `8080` |

### Running Directly on Host

```bash
# Seed the database
go run main.go seed --config config.yaml

# Run individual services
go run main.go api --config config.yaml
go run main.go prober --config config.yaml
go run main.go scheduler --config config.yaml
```

### Building

```bash
go build -o service main.go
```

## Testing

```bash
# Unit tests
go test -v ./...

# Pact contract tests
go test -v ./internal/contracts/...

# Fuzz tests (example)
go test -fuzz=Fuzz -fuzztime=10s ./internal/prober/...

# Mutation testing (requires gremlins)
gremlins unleash ./internal/prober/...
```

## CI/CD & Deployment

- **CI**: GitHub Actions runs unit tests (`golang.yaml`), Pact contract tests (`contracts.yaml`), fuzzing (`fuzz.yaml`), and mutation testing (`mutation.yaml`).
- **Release**: Pushes to `master` build and publish `naueramant/opsway-backend` via `.github/workflows/release.yaml` (using the self-hosted `arc-runner-set`).
- **Deployment**: Managed via Flux CD GitOps in the [`opsway-io/cluster`](https://github.com/opsway-io/cluster) repository (`apps/backend/`).
