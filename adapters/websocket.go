package adapters

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/outbound"
	"github.com/kobe148/kea-agent/skills"
)

// EchoEndpoint binds a dedicated operator-controlled echo endpoint. Never
// point it at a business command socket. Each task opens its own connection
// and sends no business payload, tenant name, user prompt or resource ID.
func EchoEndpoint(tenant, ref, endpoint, token string) (skills.Reader, error) {
	if tenant == "" || ref == "" || strings.ContainsAny(token, "\r\n") ||
		!strings.HasPrefix(endpoint, "ws://") && !strings.HasPrefix(endpoint, "wss://") ||
		outbound.Endpoint("http"+endpoint[2:]) != nil {
		return nil, agent.ErrPolicy
	}
	client := outbound.Client()
	return func(parent context.Context, q agent.Query) (agent.Fact, error) {
		if q.Owner.Tenant != tenant || q.Input.Ref != ref || q.Input.Skill != "websocket" || q.Tool != "echo_rtt" {
			return agent.Fact{}, agent.ErrDenied
		}
		ctx, cancel := context.WithTimeout(parent, 4*time.Second)
		defer cancel()
		header := make(http.Header)
		if token != "" {
			header.Set("Authorization", "Bearer "+token)
		}
		conn, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
		if err != nil {
			return agent.Fact{}, agent.ErrUnavailable
		}
		defer conn.CloseNow()
		conn.SetReadLimit(128)
		nonce := rand.Text()
		var samples [skills.EchoCount]int64
		for i := range samples {
			// One outstanding application frame at a time. A transport pong,
			// stale echo or unsolicited broadcast cannot satisfy this measurement.
			probe := []byte(nonce + "-" + strconv.Itoa(i))
			start := time.Now()
			if err = conn.Write(ctx, websocket.MessageText, probe); err != nil {
				return agent.Fact{}, agent.ErrUnavailable
			}
			typ, data, err := conn.Read(ctx)
			elapsed := time.Since(start)
			if err != nil {
				return agent.Fact{}, agent.ErrUnavailable
			}
			if typ != websocket.MessageText || !bytes.Equal(data, probe) {
				return agent.Fact{}, agent.ErrEvidence
			}
			samples[i] = elapsed.Microseconds()
		}
		return agent.Fact{Tenant: tenant, Ref: ref, Tool: "echo_rtt", Source: "websocket/echo-v1",
			Values: map[string]string{"observed": time.Now().UTC().Format(time.RFC3339Nano), "samples_us": skills.FormatEcho(samples)}}, nil
	}, nil
}
