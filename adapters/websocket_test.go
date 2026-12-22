package adapters

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func TestEcho(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"ok", nil}, {"slow", nil}, {"stale", agent.ErrEvidence}, {"binary", agent.ErrEvidence}, {"redirect", agent.ErrUnavailable}, {"large", agent.ErrUnavailable}, {"timeout", context.DeadlineExceeded},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/echo" {
					t.Error("followed redirect")
					return
				}
				if r.Header.Get("Authorization") != "Bearer example" {
					t.Error("missing credential")
				}
				if tc.mode == "redirect" {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				var first []byte
				for i := range skills.EchoCount {
					typ, b, err := conn.Read(r.Context())
					if err != nil {
						return
					}
					if i == 0 {
						first = b
					}
					switch tc.mode {
					case "slow":
						if i == 2 {
							time.Sleep(120 * time.Millisecond)
						}
					case "binary":
						typ = websocket.MessageBinary
					case "stale":
						b = first
					case "large":
						b = make([]byte, 1000)
					case "timeout":
						time.Sleep(150 * time.Millisecond)
					}
					if err = conn.Write(r.Context(), typ, b); err != nil {
						return
					}
				}
			}))
			defer srv.Close()
			reader, err := EchoEndpoint("demo", "echo", "ws"+strings.TrimPrefix(srv.URL, "http")+"/echo", "example")
			if err != nil {
				t.Fatal(err)
			}
			registry, err := skills.Catalog(nil, skills.WebSocket(reader))
			if err != nil {
				t.Fatal(err)
			}
			task, err := registry.Start("id", agent.Owner{Tenant: "demo", Actor: "test"}, agent.Input{Skill: "websocket", Ref: "echo"})
			if err != nil {
				t.Fatal(err)
			}
			e := agent.Engine{Registry: registry}
			if tc.mode == "timeout" {
				e.Timeout = 50 * time.Millisecond
			}
			got, err := e.Run(t.Context(), task, nil)
			if !errors.Is(err, tc.want) {
				t.Fatal(got, err)
			}
			if err == nil {
				t.Log(got.Next.Reason, got.Task.Steps[0].Fact.Values["samples_us"])
				if tc.mode == "slow" && got.Next.Reason != "slow_echo" {
					t.Fatal(got)
				}
			}
		})
	}
}
