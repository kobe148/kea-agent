package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestOrderedFailover(t *testing.T) {
	for _, tc := range []struct {
		err       error
		wantCalls int
	}{
		{agent.ErrUnavailable, 2}, {agent.ErrProvider, 1}, {agent.ErrDenied, 1}, {context.Canceled, 1},
	} {
		count := 0
		a := agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
			count++
			p.Allowed[0] = "bad"
			return agent.Choice{InputTokens: 10, RequestBytes: 520}, tc.err
		})
		b := agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
			count++
			if !slices.Equal(p.Allowed, []string{"api", "page"}) {
				t.Fatal("mutated options")
			}
			return agent.Choice{Tool: "api", Model: "second", InputTokens: 12, RequestBytes: 600}, nil
		})
		r, err := NewRouter(Route{Provider: a, Parallel: 1, PerSecond: 10}, Route{Provider: b, Parallel: 1, PerSecond: 10})
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.Choose(t.Context(), prompt)
		if count != tc.wantCalls || c.Attempts != count {
			t.Fatal(c, count)
		}
		if count == 2 && (c.Model != "second" || c.InputTokens != 22 || c.RequestBytes != 1120 || c.Calls[1].RequestBytes != 600 || err != nil) {
			t.Fatal(c, err)
		}
		if count == 1 && !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
	}
}

func TestRouterSaturation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	a := agent.ProviderFunc(func(ctx context.Context, p agent.Prompt) (agent.Choice, error) {
		close(entered)
		select {
		case <-release:
			return agent.Choice{Tool: "api"}, nil
		case <-ctx.Done():
			return agent.Choice{}, ctx.Err()
		}
	})
	r, err := NewRouter(Route{Provider: a, Parallel: 1, PerSecond: 1})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := r.Choose(t.Context(), prompt); result <- err }()
	<-entered
	c, err := r.Choose(t.Context(), prompt)
	if !errors.Is(err, agent.ErrUnavailable) || c.Attempts != 0 {
		t.Fatal(c, err)
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
func TestPerAttemptPrice(t *testing.T) {
	first := agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		return agent.Choice{Model: "m1"}, agent.ErrUnavailable
	})
	next := agent.ProviderFunc(func(context.Context, agent.Prompt) (agent.Choice, error) {
		return agent.Choice{Model: "m2", Tool: "api", InputTokens: 13, OutputTokens: 2}, nil
	})
	price := &Price{Input: 1000, Output: 4000}
	r, err := NewRouter(Route{Price: price, Provider: first, Parallel: 1, PerSecond: 10}, Route{Price: price, Provider: next, Parallel: 1, PerSecond: 10})
	if err != nil {
		t.Fatal(err)
	}
	price.Output = 1 // startup config cannot mutate a live rate
	c, err := r.Choose(t.Context(), prompt)
	if err != nil || len(c.Calls) != 2 || c.Calls[0].Estimated != nil || c.Calls[1].Estimated == nil || *c.Calls[1].Estimated != 21000 {
		t.Fatal(c, err)
	}
}

func TestFailoverCannotChangeHistory(t *testing.T) {
	p := agent.Prompt{Allowed: []string{"api", "page"}, History: []string{"prior"},
		Recent:  []agent.Turn{{Outcome: "known", Tools: []string{"review"}}},
		Earlier: map[string]int{"known": 1}}
	first := agent.ProviderFunc(func(_ context.Context, req agent.Prompt) (agent.Choice, error) {
		req.History[0] = "other"
		req.Recent[0].Outcome = "other"
		req.Recent[0].Tools[0] = "other"
		req.Earlier["known"] = 9
		return agent.Choice{}, agent.ErrUnavailable
	})
	second := agent.ProviderFunc(func(_ context.Context, req agent.Prompt) (agent.Choice, error) {
		if req.History[0] != "prior" || req.Recent[0].Outcome != "known" ||
			req.Recent[0].Tools[0] != "review" || req.Earlier["known"] != 1 {
			t.Error("previous route changed the fallback prompt")
		}
		return agent.Choice{Tool: "page"}, nil
	})
	r, err := NewRouter(Route{Provider: first, Parallel: 1, PerSecond: 10}, Route{Provider: second, Parallel: 1, PerSecond: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Choose(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}
