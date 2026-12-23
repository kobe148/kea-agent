package perp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFramePrefixAndStop(t *testing.T) {
	first := "{" + `"local_time":"t1","block_number":101,"events":[["alias",{}],{}],"block_time":"t2"}` + "\n"
	second := strings.NewReplacer("101", "102", `[["alias",{}],{}]`, "[]").Replace(first)
	third := strings.Replace(second, "102", "103", 1)
	all := first + second + third
	for _, tc := range []struct {
		name, raw, reason string
		line, next, seen  uint64
	}{
		{"missing first", second + third, "frame_gap", 1, 101, 102},
		{"missing middle", first + third, "frame_gap", 2, 102, 103},
		{"duplicate", first + first, "repeated_height", 2, 102, 101},
		{"unordered", first + second + first, "height_regressed", 3, 103, 101},
		{"outside", strings.Replace(first, "101", "99", 1), "outside_window", 1, 101, 99},
		{"next window", all + strings.Replace(first, "101", "104", 1), "outside_window", 4, 0, 104},
		{"empty", "", "short_window", 1, 101, 0},
		{"missing end", first + second, "short_window", 3, 103, 0},
		{"not sealed", strings.TrimSuffix(all, "\n"), "unterminated_frame", 3, 103, 0},
		{"half written", first + "{\"block", "unterminated_frame", 2, 102, 0},
		{"blank", first + "\n", "invalid_frame", 2, 102, 0},
		{"huge", strings.Repeat(" ", maxLine) + "\n", "scan_limit", 1, 101, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ScanFrames(t.Context(), strings.NewReader(tc.raw), 101, 103)
			if err != nil || r.Reason != tc.reason || r.Status != "review" || r.Line != tc.line ||
				r.Frames != tc.line-1 || r.Expected != tc.next || r.Observed != tc.seen || r.Digest != "" {
				t.Fatal(r, err)
			}
		})
	}
	r, err := ScanFrames(t.Context(), iotest.OneByteReader(strings.NewReader(all)), 101, 103)
	if err != nil || r.Frames != 3 || r.Empty != 2 || r.Events != 2 || r.PrefixEnd != 103 || r.Status != "done" ||
		r.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(all))) || r.Scope != "frame_shape_only" {
		t.Fatal(r, err)
	}
}

func TestFrameShape(t *testing.T) {
	valid := `{"block_number":1,"events":[],"local_time":"t","block_time":"b"}`
	for _, bad := range []string{valid + "{}", valid + "x", "[]", "{", "null", valid[:len(valid)-1],
		strings.Replace(valid, "1", "1.2", 1), strings.Replace(valid, "1", "0", 1),
		strings.Replace(valid, "1", "9007199254740992", 1), strings.Replace(valid, "1", `"1"`, 1),
		strings.Replace(valid, "[]", "null", 1), strings.Replace(valid, "[]", "[null]", 1),
		strings.Replace(valid, "[]", "[[}]", 1), strings.Replace(valid, "[]", "[1]", 1),
		strings.Replace(valid, "events", "block_number", 1), strings.Replace(valid, "block_time", "local_time", 1),
		strings.Replace(valid, "block_time", "unknown", 1), strings.Replace(valid, `"b"`, `""`, 1),
		strings.Replace(valid, `"b"`, "null", 1), strings.Replace(valid, "{", `{"extra":1,`, 1),
	} {
		if _, _, ok := frame([]byte(bad)); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, r := range [][2]uint64{{0, 1}, {1, 100001}, {2, 1}, {1 << 53, 1 << 53}} {
		if _, err := ScanFrames(t.Context(), strings.NewReader(""), r[0], r[1]); !errors.Is(err, ErrFrames) {
			t.Error(r)
		}
	}
	if _, err := ScanFrames(t.Context(), iotest.ErrReader(io.ErrUnexpectedEOF), 1, 1); !errors.Is(err, ErrFrames) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ScanFrames(ctx, strings.NewReader(""), 1, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
