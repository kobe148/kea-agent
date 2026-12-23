package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/kobe148/kea-agent/adapters"
	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/gateway"
	"github.com/kobe148/kea-agent/internal/browser"
	"github.com/kobe148/kea-agent/skills"
)

// RuntimeConfig is optional. The absence of this file is a completely
// offline setup. A configured but invalid file fails startup, never quietly
// substituting synthetic evidence or silently sending data to another host.
type RuntimeConfig struct {
	AgentReviews []ReviewBinding         `json:"agent_reviews,omitempty"`
	Perp         []FileBinding           `json:"perp,omitzero"`
	Reports      []FileBinding           `json:"reports,omitempty"`
	Code         []FileBinding           `json:"code,omitempty"`
	WebSocket    *SocketConfig           `json:"websocket,omitzero"`
	Redis        *RedisConfig            `json:"redis,omitzero"`
	Incidents    []skills.IncidentSample `json:"incidents,omitempty"`
	Metrics      []skills.DailyPair      `json:"metrics,omitempty"`
	Models       []ModelRoute            `json:"models,omitempty"`
	RuleFallback bool                    `json:"rule_fallback,omitzero"`
	Amounts      *Endpoint               `json:"amounts_mcp,omitzero"`
	Documents    []skills.Document       `json:"documents,omitempty"`
}

type SocketConfig struct {
	Endpoint
	Tenant string `json:"tenant"`
	Ref    string `json:"ref"`
}

type RedisConfig struct {
	Tenant      string `json:"tenant"`
	Ref         string `json:"ref"`
	Address     string `json:"address"`
	TLS         bool   `json:"tls"`
	Username    string `json:"username,omitempty"`
	PasswordEnv string `json:"password_env,omitempty"`
}

type Endpoint struct {
	URL      string `json:"url"`
	TokenEnv string `json:"token_env,omitempty"`
}

type ModelRoute struct {
	Price *gateway.Price `json:"price,omitzero"`
	Endpoint
	Model     string `json:"model"`
	Parallel  int    `json:"parallel"`
	PerSecond int    `json:"per_second"`
	TimeoutMS int    `json:"timeout_ms"`
}

func (e Endpoint) secret() (string, error) {
	if e.TokenEnv == "" {
		return "", nil
	}
	token := os.Getenv(e.TokenEnv)
	if token == "" {
		return "", agent.ErrPolicy
	}
	return token, nil
}

// sourceID is a change detector for the configured source. Do not persist the
// URL or token. Replacing just the credential does not invalidate old tasks.
func sourceID(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

func buildEngine(dir string) (agent.Engine, error) {
	var cfg RuntimeConfig
	err := readPrivate(filepath.Join(dir, "runtime.local.json"), &cfg)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return agent.Engine{}, err
	}
	return assemble(dir, cfg)
}

// assemble also builds the entirely synthetic CLI catalog. Passing the
// configuration explicitly keeps demo mode independent of the working
// directory and prevents accidental access to an operator's real endpoints.
func assemble(dir string, cfg RuntimeConfig) (agent.Engine, error) {
	var err error
	e := agent.Engine{Fallback: cfg.RuleFallback}
	if len(cfg.Models) > 0 {
		var routes []gateway.Route
		for _, spec := range cfg.Models {
			token, err := spec.secret()
			if err != nil || spec.TimeoutMS < 1 || spec.TimeoutMS > 4000 {
				return e, agent.ErrPolicy
			}
			chat, err := gateway.NewChat(spec.URL, spec.Model, token, time.Duration(spec.TimeoutMS)*time.Millisecond)
			if err != nil {
				return e, err
			}
			routes = append(routes, gateway.Route{Price: spec.Price, Provider: chat, Parallel: spec.Parallel, PerSecond: spec.PerSecond})
		}
		e.Provider, err = gateway.NewRouter(routes...)
		if err != nil {
			return e, err
		}
	} else if cfg.RuleFallback {
		return e, agent.ErrPolicy
	}
	sources := make(map[string]string)
	amounts := skills.SampleAmounts
	if cfg.Amounts != nil {
		token, err := cfg.Amounts.secret()
		if err != nil {
			return e, err
		}
		adapter, err := gateway.NewMCP(cfg.Amounts.URL, token)
		if err != nil {
			return e, err
		}
		amounts = adapter.Read
		sources["reconcile"] = "mcp-" + sourceID(cfg.Amounts.URL)
	}
	docs := cfg.Documents
	if docs == nil {
		docs = skills.SampleDocuments()
	}
	kb, err := skills.Knowledge(docs)
	if err != nil {
		return e, err
	}
	rows := cfg.Metrics
	if rows == nil {
		rows = skills.SamplePairs()
	}
	metrics, err := skills.Analytics(rows)
	if err != nil {
		return e, err
	}
	incidents := cfg.Incidents
	if incidents == nil {
		incidents = skills.SampleIncidents()
	}
	incident, err := skills.Incident(incidents)
	if err != nil {
		return e, err
	}
	redisRead := skills.SampleRedis
	if node := cfg.Redis; node != nil {
		password, err := (Endpoint{TokenEnv: node.PasswordEnv}).secret()
		if err != nil {
			return e, err
		}
		redisRead, err = adapters.RedisNode(node.Tenant, node.Ref, node.Address, node.Username, password, node.TLS)
		if err != nil {
			return e, err
		}
		sources["redis"] = "node-" + sourceID(node.Address)
	}
	socketRead := skills.SampleSocket
	if socket := cfg.WebSocket; socket != nil {
		token, err := socket.secret()
		if err != nil {
			return e, err
		}
		socketRead, err = adapters.EchoEndpoint(socket.Tenant, socket.Ref, socket.URL, token)
		if err != nil {
			return e, err
		}
		sources["websocket"] = "echo-" + sourceID(socket.URL)
	}
	code := skills.SampleCode()
	if cfg.Code != nil {
		code, err = loadArtifacts(dir, ".go", cfg.Code)
		if err != nil {
			return e, err
		}
	}
	review, err := skills.CodeReview(code)
	if err != nil {
		return e, err
	}
	reports := skills.SampleReports()
	if cfg.Reports != nil {
		reports, err = loadArtifacts(dir, ".ndjson", cfg.Reports)
		if err != nil {
			return e, err
		}
	}
	delivery, err := skills.Delivery(reports)
	if err != nil {
		return e, err
	}
	// Labels are assigned here, where we know exactly which inputs were
	// configured. A live model does not turn an example data source into a live one.
	exports := map[string]bool{"knowledge": cfg.Documents != nil, "analytics": cfg.Metrics != nil, "incident": cfg.Incidents != nil, "code_review": cfg.Code != nil, "delivery": cfg.Reports != nil}
	bundles := []skills.Bundle{skills.Reconcile(amounts), kb, metrics, incident, skills.Redis(redisRead), skills.WebSocket(socketRead), review, delivery}
	// An explicit empty list disables the built-in cases. Invalid operator
	// files are startup errors even when an example has the same reference.
	cases, err := loadPerp(dir, cfg.Perp)
	if err != nil {
		return e, err
	}
	checks, err := skills.Perpetuals(cases)
	if err != nil {
		return e, err
	}
	for _, b := range checks {
		exports[b.Skill.Name] = cfg.Perp != nil
	}
	bundles = append(bundles, checks...)
	for i, b := range bundles {
		mode := "example"
		switch {
		case sources[b.Skill.Name] != "":
			mode = "live"
		case exports[b.Skill.Name]:
			mode = "export"
		}
		bundles[i].Skill.DataMode = mode
	}
	external, err := reviewBundle(dir, cfg.AgentReviews)
	if err != nil {
		return e, err
	}
	bundles = append(bundles, external, browser.Bundle())
	e.Registry, err = skills.Catalog(sources, bundles...)
	return e, err
}
