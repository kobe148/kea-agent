package gateway

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kobe148/kea-agent/agent"
)

const goodBody = `{"choices":[{"finish_reason":"stop","message":{"content":"{\"tool\":\"api\"}"}}],"usage":{"prompt_tokens":13,"completion_tokens":5}}`

var prompt = agent.Prompt{Skill: "reconcile", Allowed: []string{"api", "page"}}

func TestChatWire(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer synthetic" || !strings.Contains(string(body), `"enum":["api","page"]`) {
			t.Error("invalid request")
		}
		fmt.Fprint(w, goodBody)
	}))
	defer srv.Close()
	client, err := NewChat(srv.URL, "planner", "synthetic", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.Choose(t.Context(), prompt)
	if err != nil || got.Tool != "api" || got.InputTokens != 13 || got.OutputTokens != 5 || got.Attempts != 1 {
		t.Fatal(got, err)
	}
}

func TestResponseContract(t *testing.T) {
	for n, b := range map[string]string{
		"truncated": strings.Replace(goodBody, "stop", "length", 1),
		"refusal":   strings.Replace(goodBody, `"content"`, `"refusal":"no","content"`, 1),
		"mixed":     strings.Replace(goodBody, `"content"`, `"tool_calls":[{}],"content"`, 1),
		"unknown":   strings.Replace(goodBody, "api", "transfer", 1),
		"extra":     strings.Replace(goodBody, `\"api\"`, `\"api\",\"args\":{}`, 1),
		"duplicate": strings.Replace(goodBody, `\"api\"`, `\"api\",\"tool\":\"page\"`, 1),
		"negative":  strings.Replace(goodBody, ":13", ":-1", 1),
		"trailing":  goodBody + "{}", "empty": `{"choices":[]}`,
	} {
		t.Run(n, func(t *testing.T) {
			if _, err := parseChoice([]byte(b), prompt.Allowed, agent.Choice{}); !errors.Is(err, agent.ErrProvider) {
				t.Fatal(err)
			}
		})
	}
}

func TestHTTPBoundaries(t *testing.T) {
	for _, url := range []string{"http://example.org", "http://localhost", "https://name:pass@example.org", "https://example.org?token=no", "file:///tmp/x"} {
		if _, err := NewChat(url, "m", "", time.Second); err == nil {
			t.Errorf("accepted unsafe URL %s", url)
		}
	}
	for status, want := range map[int]error{200: agent.ErrProvider, 307: agent.ErrProvider, 401: agent.ErrProvider, 429: agent.ErrUnavailable, 503: agent.ErrUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/sink" {
					t.Error("redirect followed")
					return
				}
				w.Header().Set("Location", "/sink")
				w.WriteHeader(status)
				fmt.Fprint(w, goodBody+strings.Repeat(" ", maxResponseBytes))
			}))
			defer srv.Close()
			c, err := NewChat(srv.URL, "m", "", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Choose(t.Context(), prompt); !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}
