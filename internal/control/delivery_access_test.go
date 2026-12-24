package control

import (
	"crypto/rand"
	"errors"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

// The HTTP router is not the only line of defense. Even an adapter
// principal passed directly to the service cannot act as its owner.
func TestTriggerOnlyCredential(t *testing.T) {
	ctx := t.Context()
	l := newLab(t, nil)
	rule := ruleFor(l)
	other := rule
	other.Name = "second"
	s, err := OpenWithLimits(ctx, l.path, l.a, l.s.engine, l.s.limits, rule, other)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token := rand.Text()
	acc := l.account
	grant := DeliveryGrant{Trigger: rule.Name, TokenHash: TokenHash(token)}
	acc.Delivery = []DeliveryGrant{grant}
	if err = l.a.Replace([]Account{acc}); err != nil {
		t.Fatal(err)
	}
	denied := func(err error) {
		t.Helper()
		if !errors.Is(err, agent.ErrDenied) {
			t.Fatalf("expected denial, got %v", err)
		}
	}
	_, err = l.a.Authenticate(token)
	denied(err)
	_, err = l.a.AuthenticateDelivery(token, other.Name)
	denied(err)
	p, err := l.a.AuthenticateDelivery(token, rule.Name)
	if err != nil {
		t.Fatal(err)
	}
	event := Delivery{EventID: "one"}
	_, _, err = s.Deliver(ctx, p, other.Name, event)
	denied(err)
	_, _, err = s.SubmitWorkflow(ctx, p, "direct", rule.Workflow)
	denied(err)
	_, _, err = s.Submit(ctx, p, "direct", full())
	denied(err)
	_, err = s.Session(p)
	denied(err)
	result, fresh, err := s.Deliver(ctx, p, rule.Name, event)
	if err != nil || !fresh || result.Origin == nil || result.ID == "" || len(result.Tasks) != 0 {
		t.Fatal("receipt", err)
	}
	_, err = s.GetWorkflow(ctx, p, result.ID)
	denied(err)
	_, err = s.CommandWorkflow(ctx, p, result.ID, "cancel", 1)
	denied(err)
	l.drain(t)
	again, fresh, err := s.Deliver(ctx, p, rule.Name, event)
	if err != nil || fresh || again.ID != result.ID || len(again.Tasks) != 0 {
		t.Fatal("retry revealed details", err)
	}
	w, err := s.GetWorkflow(ctx, l.p, result.ID)
	if err != nil || len(w.Tasks) != 1 {
		t.Fatal("owner missing full workflow", err)
	}
	_, err = s.Get(ctx, p, w.Tasks[0].RunID)
	denied(err)

	// Keep the same actor but change the account after authentication.
	// Even a cached receipt must check the new resource grants and token.
	for _, change := range []func(*Account){
		func(a *Account) { a.Read = nil },
		func(a *Account) { a.Delivery = nil },
		func(a *Account) { a.Delivery = []DeliveryGrant{{Trigger: other.Name, TokenHash: grant.TokenHash}} },
		func(a *Account) { a.Owner.Tenant = "another" },
	} {
		updated := acc
		change(&updated)
		if err = l.a.Replace([]Account{updated}); err != nil {
			t.Fatal(err)
		}
		_, _, err = s.Deliver(ctx, p, rule.Name, event)
		denied(err)
	}
}

func TestTriggerCredentialCollisionsAreAtomic(t *testing.T) {
	l := newLab(t, nil)
	token := rand.Text()
	grant := DeliveryGrant{Trigger: "report", TokenHash: TokenHash(token)}
	actor := l.account
	actor.Delivery = []DeliveryGrant{grant}
	if err := l.a.Replace([]Account{actor}); err != nil {
		t.Fatal(err)
	}
	other := l.account
	other.Owner.Actor = "another"
	other.TokenHash = grant.TokenHash
	invalid := func(grants ...DeliveryGrant) Account {
		a := l.account
		a.Delivery = grants
		return a
	}
	for _, accounts := range [][]Account{
		{actor, other}, {other, actor}, {invalid(grant, grant)},
		{invalid(DeliveryGrant{"report", l.account.TokenHash})},
		{invalid(DeliveryGrant{"bad/name", grant.TokenHash})},
		{invalid(DeliveryGrant{"report", "short"})},
	} {
		if err := l.a.Replace(accounts); !errors.Is(err, agent.ErrPolicy) {
			t.Fatal("accepted conflicting directory", err)
		}
		if _, err := l.a.AuthenticateDelivery(token, "report"); err != nil {
			t.Fatal("failed reload removed previous grant", err)
		}
	}
}
