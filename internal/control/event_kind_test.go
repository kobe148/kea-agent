package control

import (
	"errors"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

// Even an interrupted span with a valid journal checksum cannot put an
// unknown event name into the protocol. Test through the internal sink.
func TestInterruptedEventNamesStayClosed(t *testing.T) {
	l := newLab(t, nil)
	ctx := t.Context()
	r := l.submit(t, "event-boundary", full())
	lease, ok, err := l.s.claim(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err = l.s.progress(ctx, lease, &agent.Event{Kind: "unknown.event", Step: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.s.Replay(ctx, l.p, r.Task.ID); !errors.Is(err, ErrCorrupt) {
		t.Fatal("unknown event replayed", err)
	}
	if page, _, err := l.s.Events(ctx, l.p, r.Task.ID, 0); !errors.Is(err, ErrCorrupt) || len(page) != 0 {
		t.Fatal("unknown event streamed", err)
	}
}
