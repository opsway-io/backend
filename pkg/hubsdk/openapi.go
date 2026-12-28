package hubsdk

import (
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/labstack/echo/v4"
)

var echoParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)

// RegisterOpenAPI serves GET /openapi.json, an OpenAPI 3.1 document built
// from the routes registered on e at request time, so it never drifts from
// the router. It lists paths, methods, path parameters and how each route
// authenticates; request and response bodies are not described.
func RegisterOpenAPI(e *echo.Echo, title, version string) {
	e.GET("/openapi.json", func(c echo.Context) error {
		return c.JSON(http.StatusOK, buildOpenAPI(e.Routes(), title, version))
	})
}

func routeSecurity(path string) []map[string][]string {
	switch {
	case path == "/health" || path == "/readyz" || path == "/openapi.json" || strings.Contains(path, "/public/"):
		return []map[string][]string{}
	case strings.HasPrefix(path, "/v1/internal/"):
		return []map[string][]string{{"hubInternalKey": {}}}
	default:
		return []map[string][]string{{"productSession": {}}, {"teamApiKey": {}}}
	}
}

func buildOpenAPI(routes []*echo.Route, title, version string) map[string]any {
	paths := map[string]map[string]any{}
	for _, r := range routes {
		method := strings.ToLower(r.Method)
		if r.Path == "" || strings.HasSuffix(r.Path, "/*") || method == "echo_route_not_found" {
			continue
		}
		switch method {
		case "get", "post", "put", "patch", "delete":
		default:
			continue
		}
		oaPath := echoParam.ReplaceAllString(r.Path, "{$1}")
		var params []map[string]any
		for _, m := range echoParam.FindAllStringSubmatch(r.Path, -1) {
			params = append(params, map[string]any{
				"name": m[1], "in": "path", "required": true, "schema": map[string]string{"type": "string"},
			})
		}
		op := map[string]any{
			"operationId": method + strings.NewReplacer("/", "_", ":", "", "-", "_", ".", "_").Replace(r.Path),
			"security":    routeSecurity(r.Path),
			"responses":   map[string]any{"default": map[string]string{"description": "See the product documentation."}},
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if paths[oaPath] == nil {
			paths[oaPath] = map[string]any{}
		}
		paths[oaPath][method] = op
	}
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make(map[string]any, len(paths))
	for _, k := range keys {
		ordered[k] = paths[k]
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]string{"title": title, "version": version},
		"paths":   ordered,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"productSession": map[string]string{"type": "http", "scheme": "bearer", "bearerFormat": "Hub RS256 product session JWT"},
				"teamApiKey":     map[string]string{"type": "http", "scheme": "bearer", "description": "Scoped team API key (opsway_...)"},
				"hubInternalKey": map[string]string{"type": "http", "scheme": "bearer", "description": "The product's internal key; Hub only"},
			},
		},
	}
}
