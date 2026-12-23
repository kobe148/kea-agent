package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/perp"
)

// inspectBlocks is a local preflight, deliberately outside the tool catalog.
// An API client cannot browse the host or provide paths to the scanner.
func inspectBlocks(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("perp scan", flag.ContinueOnError)
	file := flags.String("file", "", "batch-by-block JSONL file or - for stdin")
	first := flags.Uint64("from", 0, "expected first height, inclusive")
	last := flags.Uint64("to", 0, "expected last height, inclusive")
	structured := flags.Bool("json", false, "emit one structured report")
	codes := flags.Bool("codes", false, "JSON containing only source mode and fixed result codes")
	strict := flags.Bool("strict", false, "return a nonzero exit code on review")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *file == "" || *codes && *structured {
		return agent.ErrInput
	}
	if *file != "-" {
		st, err := os.Lstat(*file)
		if err != nil || !st.Mode().IsRegular() {
			return perp.ErrFrames
		}
		f, err := os.Open(*file)
		if err != nil {
			return perp.ErrFrames
		}
		defer f.Close()
		stdin = f
	}
	r, err := perp.ScanFrames(ctx, stdin, *first, *last)
	if err != nil {
		return err
	}
	var data []byte
	if *structured || *codes {
		var output any = r
		if *codes {
			output = codeReport{Mode: "export", Checks: []codeOnly{{"perp_scan", agent.Status(r.Status), r.Reason}}}
		}
		data, err = json.Marshal(output, json.Deterministic(true))
		if err != nil {
			return err
		}
	} else {
		data = fmt.Appendf(nil, "[%s · %s] H%d–H%d | 连续前缀 %d 块，空帧 %d，事件行 %d\n%s", r.Status, r.Reason, r.From, r.To, r.Frames, r.Empty, r.Events, r.Answer)
		if r.Line != 0 {
			data = fmt.Appendf(data, "\n首个异常在第 %d 行", r.Line)
		}
		if r.Expected != 0 {
			data = fmt.Appendf(data, "，预期 H%d", r.Expected)
		}
		if r.Observed != 0 {
			data = fmt.Appendf(data, "，读到 H%d", r.Observed)
		}
	}
	if _, err = out.Write(append(data, '\n')); err != nil {
		return err
	}
	if *strict && r.Status == "review" {
		return errReview
	}
	return nil
}
