// Package gateway adapts model and tool protocols to Kea's narrow contracts.
package gateway

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/outbound"
)

// Chat implements a chat-completions-compatible structured planner. It never
// accepts credentials or a URL from the task. Construct once per upstream.
type Chat struct {
	endpoint, model, token string
	client                 *http.Client
	timeout                time.Duration
}

func NewChat(endpoint, model, token string, timeout time.Duration) (*Chat, error) {
	if outbound.Endpoint(endpoint) != nil || strings.TrimSpace(model) == "" || len(model) > 128 || strings.ContainsAny(model+token, "\r\n") || timeout <= 0 {
		return nil, agent.ErrPolicy
	}
	return &Chat{endpoint: endpoint, model: model, token: token, client: outbound.Client(), timeout: timeout}, nil
}

const (
	maxPromptBytes   = 8 << 10
	maxResponseBytes = 32 << 10
	// Output is just one tool name. This is a request cap, not proof of billing.
	MaxCompletionTokens = 256
)

func requestBody(model string, p agent.Prompt) ([]byte, error) {
	prompt, err := json.Marshal(p, json.Deterministic(true))
	if err != nil || len(prompt) > maxPromptBytes || len(p.Allowed) == 0 {
		return nil, agent.ErrProvider
	}
	// The wire schema guides generation. parseChoice enforces the contract
	// locally even if an upstream ignores the format request.
	schema := map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"tool"},
		"properties": map[string]any{"tool": map[string]any{"type": "string", "enum": p.Allowed}},
	}
	return json.Marshal(map[string]any{
		"model": model, "max_completion_tokens": MaxCompletionTokens,
		"messages": []map[string]string{
			{"role": "system", "content": "Choose exactly one action from allowed. Follow the workflow hint. Return only the tool JSON object."},
			{"role": "user", "content": string(prompt)},
		},
		"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "action", "strict": true, "schema": schema}},
	}, json.Deterministic(true))
}

func (c *Chat) Choose(parent context.Context, p agent.Prompt) (agent.Choice, error) {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	choice := agent.Choice{Model: c.model, Attempts: 1}
	body, err := requestBody(c.model, p)
	if err != nil {
		return choice, agent.ErrProvider
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return choice, agent.ErrPolicy
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	choice.RequestBytes = int64(len(body))
	res, err := c.client.Do(req)
	if err != nil {
		if parent.Err() != nil {
			return choice, parent.Err()
		}
		return choice, agent.ErrUnavailable
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		return choice, agent.ErrUnavailable
	case res.StatusCode != http.StatusOK:
		// Never forward raw provider errors, request IDs or endpoint details.
		return choice, agent.ErrProvider
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		if parent.Err() != nil {
			return choice, parent.Err()
		}
		return choice, agent.ErrUnavailable
	}
	if len(b) > maxResponseBytes {
		return choice, agent.ErrProvider
	}
	return parseChoice(b, p.Allowed, choice)
}

// parseChoice tolerates vendor metadata outside the action. It rejects a
// refused, truncated, multi-choice or mixed tool-call response even when a
// plausible action appears in the content field.
func parseChoice(b []byte, allowed []string, c agent.Choice) (agent.Choice, error) {
	var result struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content  string `json:"content"`
				Refusal  string `json:"refusal"`
				Calls    []any  `json:"tool_calls"`
				Function any    `json:"function_call"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			In  int64 `json:"prompt_tokens"`
			Out int64 `json:"completion_tokens"`
		} `json:"usage"`
		Error any `json:"error"`
	}
	if json.Unmarshal(b, &result) != nil || len(result.Choices) != 1 || result.Error != nil ||
		result.Usage.In < 0 || result.Usage.In > 1<<24 || result.Usage.Out < 0 || result.Usage.Out > 1<<24 {
		return c, agent.ErrProvider
	}
	c.InputTokens, c.OutputTokens = result.Usage.In, result.Usage.Out
	a := result.Choices[0]
	m := a.Message
	if a.Finish != "stop" || m.Refusal != "" || len(m.Calls) > 0 || m.Function != nil {
		return c, agent.ErrProvider
	}
	var action struct {
		Tool string `json:"tool"`
	}
	if json.Unmarshal([]byte(m.Content), &action, json.RejectUnknownMembers(true)) != nil || !slices.Contains(allowed, action.Tool) {
		return c, agent.ErrProvider
	}
	c.Tool = action.Tool
	return c, nil
}
