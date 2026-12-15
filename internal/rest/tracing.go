package rest

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
)

type traceSpanPayload struct {
	TraceID        string            `json:"traceId"`
	SpanID         string            `json:"spanId"`
	ParentSpanID   string            `json:"parentSpanId,omitempty"`
	ServiceName    string            `json:"serviceName"`
	SpanName       string            `json:"spanName"`
	SpanKind       string            `json:"spanKind"`
	StatusCode     string            `json:"statusCode"`
	StatusMessage  string            `json:"statusMessage,omitempty"`
	StartTime      time.Time         `json:"startTime"`
	EndTime        time.Time         `json:"endTime"`
	DurationNs     int64             `json:"durationNs"`
	DurationMs     float64           `json:"durationMs"`
	Attributes     map[string]string `json:"attributes,omitempty"`
	HTTPMethod     string            `json:"httpMethod,omitempty"`
	HTTPStatusCode uint16            `json:"httpStatusCode,omitempty"`
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func parseTraceparent(header string) (traceID, parentSpanID string) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) >= 3 && len(parts[1]) == 32 && len(parts[2]) == 16 {
		return strings.ToLower(parts[1]), strings.ToLower(parts[2])
	}
	return "", ""
}

// TracingMiddleware exports async batched HTTP server spans to Opsway Traces (POST /v1/traces)
// whenever OPSWAY_TRACES_URL (or fallbackURL) is configured.
func TracingMiddleware(serviceName, fallbackURL, fallbackAPIKey string) echo.MiddlewareFunc {
	tracesURL := strings.TrimRight(strings.TrimSpace(os.Getenv("OPSWAY_TRACES_URL")), "/")
	if tracesURL == "" {
		tracesURL = strings.TrimRight(strings.TrimSpace(fallbackURL), "/")
	}
	if tracesURL == "" {
		return func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	}
	apiKey := strings.TrimSpace(os.Getenv("OPSWAY_TRACES_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPSWAY_HUB_INTERNAL_KEY"))
	}
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("AGENT_API_KEY"))
	}
	if apiKey == "" {
		apiKey = strings.TrimSpace(fallbackAPIKey)
	}
	tenantID := strings.TrimSpace(os.Getenv("OPSWAY_TRACES_TENANT_ID"))
	if tenantID == "" {
		tenantID = "team_1"
	}

	ch := make(chan traceSpanPayload, 1024)
	client := &http.Client{Timeout: 4 * time.Second}
	endpoint := tracesURL + "/v1/traces"

	flush := func(batch []traceSpanPayload) {
		if len(batch) == 0 {
			return
		}
		raw, err := json.Marshal(map[string]any{"spans": batch})
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		req.Header.Set("X-Opsway-Tenant-ID", tenantID)
		resp, err := client.Do(req)
		if err == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		batch := make([]traceSpanPayload, 0, 50)
		for {
			select {
			case sp := <-ch:
				batch = append(batch, sp)
				if len(batch) >= 50 {
					flush(batch)
					batch = batch[:0]
				}
			case <-ticker.C:
				if len(batch) > 0 {
					flush(batch)
					batch = batch[:0]
				}
			}
		}
	}()

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			path := c.Request().URL.Path
			if path == "/health" || path == "/readyz" || path == "/metrics" || path == "/favicon.ico" {
				return next(c)
			}
			traceID, parentSpanID := parseTraceparent(c.Request().Header.Get("traceparent"))
			if traceID == "" {
				traceID = randomHex(16)
			}
			spanID := randomHex(8)
			c.Response().Header().Set("X-Trace-Id", traceID)

			start := time.Now().UTC()
			err := next(c)
			end := time.Now().UTC()
			dur := end.Sub(start)

			status := c.Response().Status
			statusCode := "OK"
			statusMsg := ""
			if err != nil {
				statusCode = "ERROR"
				statusMsg = err.Error()
				if he, ok := err.(*echo.HTTPError); ok {
					status = he.Code
				} else if status < 400 {
					status = http.StatusInternalServerError
				}
			} else if status >= 500 {
				statusCode = "ERROR"
			}

			route := c.Path()
			if route == "" {
				route = path
			}
			sp := traceSpanPayload{
				TraceID:        traceID,
				SpanID:         spanID,
				ParentSpanID:   parentSpanID,
				ServiceName:    serviceName,
				SpanName:       c.Request().Method + " " + route,
				SpanKind:       "SERVER",
				StatusCode:     statusCode,
				StatusMessage:  statusMsg,
				StartTime:      start,
				EndTime:        end,
				DurationNs:     dur.Nanoseconds(),
				DurationMs:     float64(dur.Nanoseconds()) / 1e6,
				HTTPMethod:     c.Request().Method,
				HTTPStatusCode: uint16(status),
				Attributes: map[string]string{
					"http.route":  route,
					"http.target": path,
					"http.host":   c.Request().Host,
				},
			}
			select {
			case ch <- sp:
			default:
			}
			return err
		}
	}
}
