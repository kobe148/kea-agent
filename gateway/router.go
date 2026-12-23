package gateway

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"golang.org/x/time/rate"
)

// Route gives each operator-configured upstream a bounded concurrency and
// request rate. A full upstream rejects immediately rather than adding a
// second, unbounded queue underneath the task scheduler.
type Route struct {
	Price     *Price
	Provider  agent.Provider
	Parallel  int
	PerSecond int
}

// Price specifies operator-supplied nano-USD per token. A nil rate makes
// the estimate unknown, while explicit zeroes denote an unmetered route.
type Price struct {
	Input  int64 `json:"input_nano_usd"`
	Output int64 `json:"output_nano_usd"`
}

type upstream struct {
	price    *Price
	provider agent.Provider
	slots    chan struct{}
	rate     *rate.Limiter
}

// Router tries at most two configured routes, in order. Authentication,
// schema errors, unexpected tool names and cancellation never fail over.
type Router struct{ routes []upstream }

func NewRouter(routes ...Route) (*Router, error) {
	if len(routes) == 0 || len(routes) > 2 {
		return nil, agent.ErrPolicy
	}
	r := new(Router)
	for _, c := range routes {
		if c.Provider == nil || c.Parallel < 1 || c.Parallel > 128 || c.PerSecond < 1 || c.PerSecond > 10000 {
			return nil, agent.ErrPolicy
		}
		if v := c.Price; v != nil {
			if v.Input < 0 || v.Output < 0 || v.Input > 1e9 || v.Output > 1e9 {
				return nil, agent.ErrPolicy
			}
			c.Price = new(*v)
		}
		r.routes = append(r.routes, upstream{price: c.Price, provider: c.Provider, slots: make(chan struct{}, c.Parallel),
			rate: rate.NewLimiter(rate.Limit(c.PerSecond), min(c.Parallel, c.PerSecond))})
	}
	return r, nil
}

func (u upstream) call(ctx context.Context, p agent.Prompt) (agent.Choice, error) {
	select {
	case u.slots <- struct{}{}:
		defer func() { <-u.slots }()
	default:
		return agent.Choice{}, agent.ErrUnavailable
	}
	if !u.rate.Allow() {
		return agent.Choice{}, agent.ErrUnavailable
	}
	c, err := u.provider.Choose(ctx, p)
	c.Attempts = 1
	return c, err
}

func (r *Router) Choose(ctx context.Context, p agent.Prompt) (agent.Choice, error) {
	var total agent.Choice
	for i, route := range r.routes {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if i != 0 {
			// A short, cancellable delay avoids immediately amplifying a 429/5xx.
			select {
			case <-ctx.Done():
				return total, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		// Each route gets a private copy, including the nested per-turn
		// tool lists. A failing SDK must not affect a later decision.
		request := p
		request.Allowed = slices.Clone(p.Allowed)
		request.History = slices.Clone(p.History)
		request.Recent = slices.Clone(p.Recent)
		for j := range request.Recent {
			request.Recent[j].Tools = slices.Clone(p.Recent[j].Tools)
		}
		request.Earlier = maps.Clone(p.Earlier)
		started := time.Now()
		c, err := route.call(ctx, request)
		total.Attempts += c.Attempts
		if c.Attempts > 0 {
			total.Model = c.Model
		}
		if c.RequestBytes < 0 || c.RequestBytes > 1<<20 || len(c.Model) > 128 || c.InputTokens < 0 || c.OutputTokens < 0 || c.InputTokens > 1<<24 || c.OutputTokens > 1<<24 {
			return total, agent.ErrProvider
		}
		if c.Attempts > 0 {
			total.RequestBytes += c.RequestBytes
			call := agent.ModelCall{RequestBytes: c.RequestBytes, Model: c.Model, Code: agent.Code(err), Millis: time.Since(started).Milliseconds(), InputTokens: c.InputTokens, OutputTokens: c.OutputTokens}
			// Do not infer a zero bill from a timeout or an absent usage envelope.
			if price := route.price; price != nil && c.InputTokens > 0 && c.OutputTokens > 0 {
				call.Estimated = new(price.Input*c.InputTokens + price.Output*c.OutputTokens)
			}
			total.Calls = append(total.Calls, call)
		}
		total.InputTokens += c.InputTokens
		total.OutputTokens += c.OutputTokens
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if err == nil {
			if !slices.Contains(p.Allowed, c.Tool) {
				return total, agent.ErrProvider
			}
			total.Tool = c.Tool
			return total, nil
		}
		if !errors.Is(err, agent.ErrUnavailable) {
			return total, err
		}
	}
	return total, agent.ErrUnavailable
}
