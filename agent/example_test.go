package agent_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

// ExampleEngine_Run embeds the loop in a trusted Go host. This small example
// keeps the checkpoint in memory. For crash recovery use one Advance per
// durable lease, as in internal/control/worker.go.
func ExampleEngine_Run() {
	// Fail the second source once. A retry should skip the verified API
	// observation and resume at the page, not restart the entire workflow.
	failOnce := true
	read := func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		fmt.Println("read", q.Tool)
		if failOnce && q.Tool == "page" {
			failOnce = false
			return agent.Fact{}, agent.ErrUnavailable
		}
		return skills.SampleAmounts(ctx, q)
	}
	bundle := skills.Reconcile(read)
	bundle.Skill.DataMode = "example"
	registry, err := skills.Catalog(nil, bundle)
	if err != nil {
		panic(err)
	}

	// Real hosts derive the owner from authentication and enforce resource
	// permissions through Engine.Gate. All identities and values here are fake.
	owner := agent.Owner{Tenant: "demo", Actor: "example"}
	input := agent.Input{Skill: "reconcile", Ref: "order-42", Window: "2026-06-01", Reported: new(int64(400))}
	task, err := registry.Start("example-42", owner, input)
	if err != nil {
		panic(err)
	}
	engine := agent.Engine{Registry: registry}
	ctx := context.Background()
	last, err := engine.Run(ctx, task, nil)
	if !errors.Is(err, agent.ErrUnavailable) {
		panic("expected a transient read failure")
	}
	fmt.Println("verified before interruption", len(last.Task.Steps))

	// Retry only a known transient failure, once, and only for read-only tools.
	// The persistent service sends a completed failure to human review instead.
	final, err := engine.Run(ctx, last.Task, nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(final.Next.Status, final.Next.Reason)

	// Output:
	// read api
	// read page
	// verified before interruption 1
	// read page
	// read ledger
	// done page_api_gap
}
