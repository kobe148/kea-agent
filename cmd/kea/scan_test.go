package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestScanFromFileAndPipe(t *testing.T) {
	name := "../../perp/examples/blocks.jsonl"
	args := []string{"scan", "-file", name, "-from", "101", "-to", "105", "-strict"}
	var out bytes.Buffer
	if err := investigate(t.Context(), args, nil, &out); err != nil || !strings.Contains(out.String(), "空帧 2，事件行 6") {
		t.Fatal(err, out.String())
	}
	lines, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	args[2] = "-"
	out.Reset()
	if err := investigate(t.Context(), append(args, "-json"), bytes.NewReader(lines), &out); err != nil ||
		!strings.Contains(out.String(), "frames_contiguous") || strings.Contains(out.String(), "alias-") {
		t.Fatal(err, out.String())
	}
	partial := bytes.Replace(lines, []byte("102"), []byte("103"), 1)
	out.Reset()
	if err := investigate(t.Context(), args, bytes.NewReader(partial), &out); !errors.Is(err, errReview) ||
		!strings.Contains(out.String(), "预期 H102，读到 H103") {
		t.Fatal(err, out.String())
	}
}
