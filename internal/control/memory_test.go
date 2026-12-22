package control

import (
	"crypto/rand"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestMemoryCorrectionAndIdempotentSnapshot(t *testing.T) {
	l := newLab(t, nil)
	in := full()
	in.Thread = "case"
	first := l.submit(t, "one", in)
	l.drain(t)
	in.Window = ""
	in.ReuseWindow = true
	second := l.submit(t, "two", in)
	if second.Task.Input.Window != full().Window || second.Task.WindowSource != first.Task.ID || len(second.Task.Memory) != 1 {
		t.Fatal(second)
	}
	l.drain(t)
	corrected := in
	corrected.Reported = new(int64(100))
	third := l.submit(t, "three", corrected)
	if len(third.Task.Memory) != 0 || third.Task.WindowSource != second.Task.ID {
		t.Fatal(third)
	}
	l.drain(t)
	// The most recent result conflicts. Don't pick an older successful run.
	fourth := l.submit(t, "four", in)
	if fourth.Task.Input.Window != "" || fourth.Next.Status != agent.Waiting {
		t.Fatal(fourth)
	}
	retry, fresh, err := l.s.Submit(t.Context(), l.p, "two", in)
	if err != nil || fresh || retry.Task.WindowSource != first.Task.ID || len(retry.Task.Memory) != 1 {
		t.Fatal(retry, err)
	}
}

func TestNoImplicitAmountOrCrossScopeReuse(t *testing.T) {
	for _, variant := range []string{"amount", "explicit", "thread", "ref", "actor", "tenant"} {
		t.Run(variant, func(t *testing.T) {
			l := newLab(t, nil)
			in := full()
			in.Thread = "t1"
			l.submit(t, "one", in)
			l.drain(t)
			in.Window = ""
			in.ReuseWindow = true
			switch variant {
			case "amount":
				in.Reported = nil
			case "explicit":
				in.Window = "2026-06-02"
			case "thread":
				in.Thread = "t2"
			case "ref":
				in.Ref = "order-43"
			default:
				other := l.account
				if variant == "actor" {
					other.Owner.Actor = "new"
				} else {
					other.Owner.Tenant = "new"
				}
				token := rand.Text()
				other.TokenHash = TokenHash(token)
				if err := l.a.Replace([]Account{l.account, other}); err != nil {
					t.Fatal(err)
				}
				var err error
				l.p, err = l.a.Authenticate(token)
				if err != nil {
					t.Fatal(err)
				}
			}
			got := l.submit(t, "two", in)
			if len(got.Task.Memory) > 0 {
				t.Fatal("stale or cross-scope outcome")
			}
			switch variant {
			case "explicit":
				if got.Task.Input.Window != "2026-06-02" || got.Task.WindowSource != "" {
					t.Fatal("explicit date overwritten")
				}
			case "amount":
				if got.Task.Input.Reported != nil || got.Next.Status != agent.Waiting {
					t.Fatal("amount inherited")
				}
			default:
				if got.Task.Input.Window != "" || got.Task.WindowSource != "" {
					t.Fatal("scope bypass")
				}
			}
		})
	}
}
