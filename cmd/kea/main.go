// Command kea runs a local investigation or starts the durable service.
package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"uuid"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "demo" {
		return demo(ctx)
	}
	if len(args) > 0 {
		switch args[0] {
		case "eval":
			return evaluate(ctx, args[1:])
		case "init", "serve", "step":
			return service(ctx, args)
		}
	}
	return fmt.Errorf("usage: kea demo | init | serve | step | eval")
}

func printJSON(v any) error {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(b))
	return err
}

// demo exercises the engine without a database, network access or API keys.
// Each completed callback is one NDJSON event, so a consumer can stream it.
func demo(ctx context.Context) error {
	r, err := skills.Catalog(nil, skills.Reconcile(skills.SampleAmounts))
	if err != nil {
		return err
	}
	t, err := r.Start(uuid.NewV4().String(), agent.Owner{Tenant: "demo", Actor: "local"},
		agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))})
	if err != nil {
		return err
	}
	result, err := (agent.Engine{Registry: r}).Run(ctx, t, func(_ context.Context, v agent.Event) error { return printJSON(v) })
	if err != nil {
		return err
	}
	return printJSON(result.Next)
}
