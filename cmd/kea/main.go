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
	if len(args) > 0 {
		switch args[0] {
		case "check":
			return check(ctx, args[1:], os.Stdin, printJSON)
		case "skills":
			return listSkills(args[1:], printJSON)
		case "demo":
			return demo(ctx, args[1:], printJSON)
		case "snapshot":
			return snapshot(ctx, args[1:], printJSON)
		case "workflow":
			return runWorkflow(ctx, args[1:], os.Stdin, printJSON)
		case "perp":
			return investigate(ctx, args[1:], os.Stdin, os.Stdout)
		case "eval":
			return evaluate(ctx, args[1:])
		case "init", "serve", "step", "confirm-exit":
			return service(ctx, args)
		}
	}
	return fmt.Errorf("usage: kea check ws|go [-h] | demo [-list | skill] | skills [-h] | perp [-h] | workflow [-h] | snapshot [-h] | init | serve | step | confirm-exit | eval")
}

func printJSON(v any) error {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(b))
	return err
}

// demo exercises the same catalog and role manifests as the service, with
// synthetic inputs only. Stop at an approval proposal, never create a ticket.
// Each callback is one NDJSON event followed by the final policy decision.
func demo(ctx context.Context, args []string, write func(any) error) error {
	examples := []agent.Input{
		{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))},
		{Skill: "analytics", Ref: "payments", Window: "2026-06-01"},
		{Skill: "incident", Ref: "checkout", Window: "2026-06-01T12:00:00Z"},
		{Skill: "redis", Ref: "cache-gap"},
		{Skill: "websocket", Ref: "slow-echo"},
		{Skill: "knowledge", Ref: "runbooks", Question: "Redis 复制延迟"},
		{Skill: "code_review", Ref: "batch"},
		{Skill: "delivery", Ref: "build-partial"},
	}
	examples = append(examples, perpDemos...)
	in := examples[0]
	if len(args) > 1 {
		return agent.ErrInput
	}
	if len(args) == 1 {
		if args[0] == "-list" {
			return write(examples)
		}
		for _, item := range examples {
			if item.Skill == args[0] {
				in = item
				break
			}
		}
		if in.Skill != args[0] {
			return fmt.Errorf("unknown skill, see kea demo -list")
		}
	}
	e, err := assemble("", RuntimeConfig{})
	if err != nil {
		return err
	}
	t, err := e.Registry.Start(uuid.NewV4().String(), agent.Owner{Tenant: "demo", Actor: "local"}, in)
	if err != nil {
		return err
	}
	result, err := e.Run(ctx, t, func(_ context.Context, v agent.Event) error { return write(v) })
	if err != nil {
		return err
	}
	return write(result.Next)
}
