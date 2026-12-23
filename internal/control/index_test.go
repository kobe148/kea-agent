package control

import (
	"errors"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestConsoleSeparatesReviewerFromOwner(t *testing.T) {
	l := pending(t)
	ctx := t.Context()
	session, err := l.s.Session(l.reviewer)
	if err != nil || !session.CanApprove || len(session.Read) != 0 || session.Owner != l.approver.Owner {
		t.Fatal(session, err)
	}
	for _, tc := range []struct {
		p             Principal
		tasks, offers int
	}{{l.p, 1, 0}, {l.reviewer, 0, 1}} {
		list, err := l.s.Runs(ctx, tc.p)
		if err != nil || len(list) != tc.tasks {
			t.Fatal(list, err)
		}
		proposals, err := l.s.Offers(ctx, tc.p)
		if err != nil || len(proposals) != tc.offers || len(proposals) > 0 && proposals[0] != l.offer {
			t.Fatal(proposals, err)
		}
	}
	if _, err := l.s.Resolve(ctx, l.reviewer, l.id, l.vote); err != nil {
		t.Fatal(err)
	}
	if list, err := l.s.Offers(ctx, l.reviewer); err != nil || len(list) > 0 {
		t.Fatal(list, err)
	}
	if err := l.a.Replace(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.s.Session(l.reviewer); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := l.s.Runs(ctx, l.p); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := l.s.Workflows(ctx, l.p); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := l.s.Offers(ctx, l.reviewer); !errors.Is(err, agent.ErrDenied) {
		t.Fatal(err)
	}
}
