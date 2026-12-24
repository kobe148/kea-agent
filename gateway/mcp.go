package gateway

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/outbound"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AmountArgs is the complete MCP input contract. No prompt, session token,
// user-supplied endpoint, amount or model-selected arguments cross this edge.
type AmountArgs struct {
	Tenant string `json:"tenant"`
	Ref    string `json:"ref"`
	Window string `json:"window"`
	Tool   string `json:"tool"`
}

const amountTool = "read_daily_amount"
const maxMCPBytes = 128 << 10

// MCP is intentionally a narrow adapter. The remote server and its read-only
// service account are operator-approved. Discovery cannot grow local grants.
type MCP struct {
	endpoint string
	client   *http.Client
}

func NewMCP(endpoint, token string) (*MCP, error) {
	if outbound.Endpoint(endpoint) != nil || strings.ContainsAny(token, "\r\n") {
		return nil, agent.ErrPolicy
	}
	c := outbound.Client()
	c.Timeout = 3 * time.Second
	c.Transport = mcpTransport{base: c.Transport, endpoint: endpoint, token: token}
	return &MCP{endpoint: endpoint, client: c}, nil
}

type mcpTransport struct {
	base            http.RoundTripper
	endpoint, token string
}

// RoundTrip binds the bearer token to exactly one approved URL and limits
// both JSON and event-stream responses, including decompressed payloads.
func (t mcpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != t.endpoint || (req.Method != "POST" && req.Method != "DELETE") {
		return nil, agent.ErrDenied
	}
	req = req.Clone(req.Context())
	req.Header.Del("Authorization")
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.ContentLength > maxMCPBytes {
		_ = res.Body.Close() // keep the size violation as the primary error
		return nil, agent.ErrLimit
	}
	res.Body = &limitedBody{ReadCloser: res.Body, left: maxMCPBytes}
	return res, nil
}

type limitedBody struct {
	io.ReadCloser
	left int
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p[:min(len(p), b.left+1)])
	if n > b.left {
		return 0, agent.ErrLimit
	}
	b.left -= n
	return n, err
}

// compatible checks the server's advertised schema as a drift detector.
// ReadOnlyHint alone cannot attest to server behavior. Network policy and
// restrictive upstream credentials are required independently.
func compatible(t *mcp.Tool) bool {
	if t.Annotations == nil || !t.Annotations.ReadOnlyHint {
		return false
	}
	b, err := json.Marshal(t.InputSchema)
	if err != nil || strings.Contains(strings.ToLower(string(b)), "x-mcp-header") {
		return false
	}
	var schema struct {
		Type       string `json:"type"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if json.Unmarshal(b, &schema) != nil || schema.Type != "object" || len(schema.Properties) != 4 || len(schema.Required) != 4 {
		return false
	}
	for _, key := range []string{"tenant", "ref", "window", "tool"} {
		if schema.Properties[key].Type != "string" || !slices.Contains(schema.Required, key) {
			return false
		}
	}
	return true
}

// Read creates a session per read to avoid sharing server-side state between
// principals. No roots, sampling, elicitation, standalone SSE or reconnects.
// Refuse partial lists, duplicate matches and unstructured tool responses.
func (m *MCP) Read(ctx context.Context, q agent.Query) (agent.Fact, error) {
	if q.Input.Skill != "reconcile" || !slices.Contains([]string{"page", "api", "ledger"}, q.Tool) {
		return agent.Fact{}, agent.ErrDenied
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "kea", Version: "1"}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: m.endpoint, HTTPClient: m.client, MaxRetries: -1, DisableStandaloneSSE: true, MaxEventSize: maxMCPBytes,
	}, nil)
	if err != nil {
		return agent.Fact{}, agent.ErrUnavailable
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		return agent.Fact{}, agent.ErrUnavailable
	}
	if list.NextCursor != "" || len(list.Tools) > 64 {
		return agent.Fact{}, agent.ErrPolicy
	}
	found := false
	for _, tool := range list.Tools {
		if tool == nil {
			return agent.Fact{}, agent.ErrPolicy
		}
		if tool.Name != amountTool {
			continue
		}
		if found || !compatible(tool) {
			return agent.Fact{}, agent.ErrPolicy
		}
		found = true
	}
	if !found {
		return agent.Fact{}, agent.ErrDenied
	}
	args := AmountArgs{Tenant: q.Owner.Tenant, Ref: q.Input.Ref, Window: q.Input.Window, Tool: q.Tool}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: amountTool, Arguments: args})
	if err != nil || res.IsError {
		return agent.Fact{}, agent.ErrUnavailable
	}
	if res.StructuredContent == nil || len(res.InputRequests) > 0 || res.RequestState != "" {
		return agent.Fact{}, agent.ErrEvidence
	}
	b, err := json.Marshal(res.StructuredContent)
	var f agent.Fact
	if err != nil || len(b) > 16<<10 || json.Unmarshal(b, &f, json.RejectUnknownMembers(true)) != nil ||
		f.Tenant != args.Tenant || f.Ref != args.Ref || f.Window != args.Window || f.Tool != args.Tool {
		return agent.Fact{}, agent.ErrEvidence
	}
	// The registry then checks source version, unit and integer representation
	// with the same validator used on replay and by the local adapter.
	return f, nil
}
