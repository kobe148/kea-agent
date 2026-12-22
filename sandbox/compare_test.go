package sandbox

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func TestCompare(t *testing.T) {
	for _, a := range []int64{math.MinInt64, -1, 0, 1, math.MaxInt64} {
		for _, b := range []int64{math.MinInt64, -1, 0, 1, math.MaxInt64} {
			got, err := Compare(t.Context(), a, b)
			if err != nil || int(got) != cmp.Compare(a, b) {
				t.Fatal(a, b, got, err)
			}
		}
	}
}

func TestRestrictions(t *testing.T) {
	for name, b := range map[string][]byte{
		"large":     bytes.Repeat([]byte{1}, 33<<10),
		"truncated": compareModule[:20],
		"import":    slices.Insert(slices.Clone(compareModule), 17, 2, 1, 0),
		"start":     slices.Insert(slices.Clone(compareModule), 34, 8, 1, 0),
		"memory":    slices.Insert(slices.Clone(compareModule), 21, 5, 3, 1, 0, 3),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := run(t.Context(), b, 1, 2); !errors.Is(err, ErrModule) {
				t.Fatal("invalid module accepted", err)
			}
		})
	}
}

func TestInfiniteGuestStops(t *testing.T) {
	// Replace the body with (loop (br 0)) (i32.const 0). The deadline must
	// stop guest execution without leaving a runaway background goroutine.
	loop := append(slices.Clone(compareModule[:34]), 10, 11, 1, 9, 0, 3, 0x40, 0x0c, 0, 0x0b, 0x41, 0, 0x0b)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := run(ctx, loop, 1, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if v, err := Compare(t.Context(), 2, 1); err != nil || v != 1 {
		t.Fatal("next invocation contaminated")
	}
}
