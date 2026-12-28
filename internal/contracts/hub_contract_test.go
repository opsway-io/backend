package contracts

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/rest/controllers/healthz"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/sirupsen/logrus"
)

type pactFile struct {
	Consumer struct {
		Name string `json:"name"`
	} `json:"consumer"`
	Provider struct {
		Name string `json:"name"`
	} `json:"provider"`
	Interactions []struct {
		Description string `json:"description"`
		Request     struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"request"`
		Response struct {
			Status       int               `json:"status"`
			Headers      map[string]string `json:"headers"`
			RequiredKeys []string          `json:"requiredKeys"`
		} `json:"response"`
	} `json:"interactions"`
}

func TestVerifyHubPactContracts(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "pacts", "opsway-frontend-opsway-hub-api.json"))
	if err != nil {
		t.Fatalf("failed to load pact contract: %v", err)
	}

	var pact pactFile
	if err := json.Unmarshal(raw, &pact); err != nil {
		t.Fatalf("failed to parse pact contract: %v", err)
	}

	e := echo.New()
	e.Validator = helpers.NewValidator()
	v1 := e.Group("/v1")
	logger := logrus.New().WithField("test", "pact")
	healthz.Register(v1, logger, nil, nil)

	for _, inter := range pact.Interactions {
		t.Run(inter.Description, func(t *testing.T) {
			req := httptest.NewRequest(inter.Request.Method, inter.Request.Path, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			if rec.Code != inter.Response.Status {
				t.Fatalf("expected status %d, got %d (body=%s)", inter.Response.Status, rec.Code, rec.Body.String())
			}

			for k, v := range inter.Response.Headers {
				got := rec.Header().Get(k)
				if !strings.Contains(got, v) {
					t.Fatalf("expected header %s to contain %q, got %q", k, v, got)
				}
			}

			if len(inter.Response.RequiredKeys) > 0 {
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("expected valid JSON body, got err: %v", err)
				}
				for _, key := range inter.Response.RequiredKeys {
					if _, ok := body[key]; !ok {
						t.Fatalf("contract violation: missing required key %q in response %v", key, body)
					}
				}
			}
		})
	}
}
