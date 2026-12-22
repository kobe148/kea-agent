package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/eval"
)

// evaluate always builds its catalog in an empty temporary directory. It
// must not accidentally read an operator's live runtime.local.json.
func evaluate(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	reverse := flags.Bool("reverse", false, "choose the last legal option instead of the first")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return agent.ErrInput
	}
	dir, err := os.MkdirTemp("", "kea-eval-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	e, err := buildEngine(dir)
	if err != nil {
		return err
	}
	if *reverse {
		e.Provider = agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
			return agent.Choice{Tool: p.Allowed[len(p.Allowed)-1]}, nil
		})
	}
	report, err := eval.Run(ctx, filepath.Join(dir, "eval.sqlite"), e)
	if err != nil {
		return err
	}
	if err := printJSON(report); err != nil {
		return err
	}
	if report.Passed != report.Total {
		return errors.New("evaluation failed")
	}
	return nil
}
