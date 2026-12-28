package hubsdk

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegisterOpenAPIDescribesRegisteredRoutes(t *testing.T) {
	e := echo.New()
	noop := func(c echo.Context) error { return nil }
	RegisterHealth(e, "svc")
	e.GET("/v1/internal/usage", noop)
	e.POST("/v1/teams/:teamId/things/:id", noop)
	e.GET("/v1/teams/:teamId/things", noop)
	RegisterOpenAPI(e, "Opsway Test", "1.0.0")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var doc struct {
		OpenAPI string                               `json:"openapi"`
		Paths   map[string]map[string]map[string]any `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Equal(t, "3.1.0", doc.OpenAPI)

	op := doc.Paths["/v1/teams/{teamId}/things/{id}"]["post"]
	require.NotNil(t, op)
	assert.Len(t, op["parameters"], 2)
	assert.Contains(t, doc.Paths, "/v1/teams/{teamId}/things")
	assert.Equal(t, []any{map[string]any{"hubInternalKey": []any{}}}, doc.Paths["/v1/internal/usage"]["get"]["security"])
	assert.Equal(t, []any{}, doc.Paths["/health"]["get"]["security"])
	assert.Contains(t, doc.Paths, "/openapi.json")
}
