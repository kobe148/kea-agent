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
			return agent.Choice{InputTokens: 10}, tc.err
		})
		b := agent.ProviderFunc(func(_ context.Context, p agent.Prompt) (agent.Choice, error) {
			count++
			if !slices.Equal(p.Allowed, []string{"api", "page"}) {
				t.Fatal("mutated options")
			}
			return agent.Choice{Tool: "api", Model: "second", InputTokens: 12}, nil
		})
		r, err := NewRouter(Route{a, 1, 10}, Route{b, 1, 10})
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.Choose(t.Context(), prompt)
		if count != tc.wantCalls || c.Attempts != count {
			t.Fatal(c, count)
		}
		if count == 2 && (c.Model != "second" || c.InputTokens != 22 || err != nil) {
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
	r, err := NewRouter(Route{a, 1, 1})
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
