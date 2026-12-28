# hubsdk

Shared Go SDK for Opsway product services. It implements the product side of the
Hub control-plane contract so a product only writes its own domain code.

This directory is its own Go module inside the public backend repo:

```go
import "github.com/opsway-io/backend/pkg/hubsdk"
```

| Area | API |
| --- | --- |
| Auth | `Client.AuthMiddleware` / `ProductAuth` (Hub RS256 product JWTs via JWKS, `opsway_...` API keys), `RequireTeamMatch`, `RequireProduct`, `RequireScope`, `RequireRole` |
| Internal endpoints | `Client.RequireInternal`, `TenantQueryParam`, `ProductUsageSnapshot` |
| Quotas | `Client.GetQuotaState`, `Client.IngestUsage` |
| Notifications | `Client.DispatchNotification` |
| Lifecycle | `Client.SubscribeLifecycle` (`hub.lifecycle` Redis stream, Hub → products) |
| Product events | `PublishEvent`, `SubscribeEvents` on `opsway.events` (product → product), typed `Event*` constants |
| Catalog | `Products`, `Suites`, `ProductBySlug`, `CanonicalSlug`, `ProductForTool` |
| MCP | `Client.MCPHandler(MCPServer{...})`, `StringArg`, `IntArg` |
| Server | `NewEcho`, `RegisterHealth`, `RegisterOpenAPI` (route-level `/openapi.json`), `RateLimiter`, `TooManyRequests`, `Serve`, `NewClientFromEnv`, `EnvOr` |

## Minimal product server

```go
hub := hubsdk.NewClientFromEnv(logger)
e := hubsdk.NewEcho(hubsdk.ServiceConfig{Name: "opsway-example", Origins: []string{"https://example.opsway.eu"}})
hubsdk.RegisterHealth(e, "opsway-example", pingDB)

internal := e.Group("/v1/internal", hub.RequireInternal())
internal.GET("/usage", handleUsage)
internal.GET("/catalog-resources", handleCatalog)

team := e.Group("/v1/teams/:teamId", hub.ProductAuth(), hubsdk.RequireTeamMatch)
team.GET("/things", listThings)

e.POST("/mcp", hub.MCPHandler(hubsdk.MCPServer{Name: "opsway-example", Tools: tools, Call: callTool}))
hub.SubscribeLifecycle(ctx, rdb, "product-example", hostname, hubsdk.LifecycleHandlers{OnTeamDeleted: purge})
hubsdk.SubscribeEvents(ctx, rdb, "product-example", hostname, onEvent, "monitoring.incident.")

return hubsdk.Serve(ctx, e, 8080, logger)
```

## Releasing

Tag `pkg/hubsdk/vX.Y.Z` on `master`. Services update with
`go get github.com/opsway-io/backend/pkg/hubsdk@vX.Y.Z`.
