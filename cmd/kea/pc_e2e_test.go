//go:build pc_e2e

package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var isolatedBrowser = flag.Bool("isolated-browser", false, "allow the standalone test browser for this run")

// TestPCReplay is opt-in. Its browser uses a new profile, the server only
// listens on loopback, and both are torn down before the test returns.
func TestPCReplay(t *testing.T) {
	if !*isolatedBrowser {
		t.Skip("standalone browser not requested")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>Replay</title><output id="price">waiting</output>`)
	})
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(16)
		for i := 1; i <= 40; i++ {
			typ, raw, err := c.Read(ctx)
			if err != nil || typ != websocket.MessageText || string(raw) != strconv.Itoa(i) {
				t.Errorf("bad request for message %d: %v", i, err)
				return
			}
			// No external service or user data is involved. Every replay
			// receives identical sequence numbers and integer prices.
			msg := fmt.Appendf(nil, `{"seq":%d,"price":%d}`, i, 1000+i)
			if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
				t.Errorf("send: %v", err)
				return
			}
		}
		c.Close(websocket.StatusNormalClosure, "complete")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	probe := exec.CommandContext(ctx, "node", "../../scripts/pc-replay.cjs", "--isolated-browser", srv.URL)
	out, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("PC replay: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
