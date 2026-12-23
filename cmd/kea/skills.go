package main

import (
	"flag"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/skills"
)

// Discovery does not create an engine. Inspecting instructions should work
// offline even when no business adapters or external CLIs are configured.
func listSkills(args []string, write func(any) error) error {
	flags := flag.NewFlagSet("skills", flag.ContinueOnError)
	query := flags.String("query", "", "all search words in the local name, title or description")
	limit := flags.Int("limit", 5, "maximum number of summaries (1 to 20)")
	show := flags.String("show", "", "exact skill name for a single role and tool manifest")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return agent.ErrInput
	}
	if *show != "" {
		if flags.NFlag() != 1 {
			return agent.ErrInput
		}
		m, err := skills.Describe(*show)
		if err != nil {
			return err
		}
		return write(m)
	}
	summaries, err := skills.Find(*query, *limit)
	if err != nil {
		return err
	}
	return write(summaries)
}
