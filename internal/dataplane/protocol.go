package dataplane

// Wire protocol shared between Opsway Hub's reverse-tunnel broker (/v1/relay/connect)
// and the outbound `opsway-relay` agent deployed inside customer BYOC clusters.

const (
	FrameTypeHello        = "hello"
	FrameTypeHTTPRequest  = "http_request"
	FrameTypeHTTPResponse = "http_response"
	FrameTypePing         = "ping"
	FrameTypePong         = "pong"
)

// Envelope is the top-level JSON frame exchanged over the WebSocket reverse tunnel.
type Envelope struct {
	Type         string             `json:"type"`
	Hello        *HelloFrame        `json:"hello,omitempty"`
	HTTPRequest  *HTTPRequestFrame  `json:"http_request,omitempty"`
	HTTPResponse *HTTPResponseFrame `json:"http_response,omitempty"`
}

// HelloFrame is sent by the customer relay agent immediately upon WebSocket connect.
type HelloFrame struct {
	AgentVersion string `json:"agent_version,omitempty"`
	UpstreamURL  string `json:"upstream_url,omitempty"`
	Region       string `json:"region,omitempty"`
}

// HTTPRequestFrame represents an HTTP request multiplexed from Hub to the customer's data plane.
type HTTPRequestFrame struct {
	ID         string              `json:"id"`
	Method     string              `json:"method"`
	Path       string              `json:"path"`
	Query      string              `json:"query,omitempty"`
	Headers    map[string][]string `json:"headers,omitempty"`
	BodyBase64 string              `json:"body_base64,omitempty"`
	TimeoutMs  int64               `json:"timeout_ms,omitempty"`
}

// HTTPResponseFrame carries the customer data plane's HTTP response back to Hub.
type HTTPResponseFrame struct {
	ID         string              `json:"id"`
	Status     int                 `json:"status"`
	Headers    map[string][]string `json:"headers,omitempty"`
	BodyBase64 string              `json:"body_base64,omitempty"`
	Error      string              `json:"error,omitempty"`
}
