package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/executor"
	"github.com/kobe148/kea-agent/internal/privatefs"
	"github.com/kobe148/kea-agent/skills"
)

// ReviewBinding is an explicit export decision for one reviewed file. A
// changed file cannot be sent until the operator approves its new digest.
// There is no implicit fallback to a developer's personal login or API key.
type ReviewBinding struct {
	Tenant    string `json:"tenant"`
	Ref       string `json:"ref"`
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	Provider  string `json:"provider"`
	Binary    string `json:"binary"`
	Auth      string `json:"auth"`
	TimeoutMS int    `json:"timeout_ms"`
}

var safeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func reviewBundle(dir string, config []ReviewBinding) (skills.Bundle, error) {
	if len(config) > 16 {
		return skills.Bundle{}, agent.ErrLimit
	}
	if len(config) == 0 {
		return executor.Bundle("", nil)
	}
	base, err := filepath.Abs(dir)
	if dir == "" || err != nil {
		return skills.Bundle{}, agent.ErrPolicy
	}
	var entries []executor.Binding
	for _, spec := range config {
		if !safeName.MatchString(spec.Tenant) || !safeName.MatchString(spec.Ref) ||
			!safeName.MatchString(spec.Name) || !strings.HasSuffix(spec.Name, ".go") ||
			spec.TimeoutMS < 1000 || spec.TimeoutMS > int(executor.MaxDuration.Milliseconds()) {
			return skills.Bundle{}, agent.ErrPolicy
		}
		source, err := reviewSource(base, spec)
		if err != nil {
			return skills.Bundle{}, err
		}
		var token, home string
		switch {
		case spec.Provider == "codex" && spec.Auth == "codex_home":
			home = filepath.Join(base, "identities", spec.Tenant, spec.Ref)
		case spec.Auth == "api_key" && spec.Provider == "codex":
			token = os.Getenv("KEA_CODEX_API_KEY")
		case spec.Auth == "api_key" && spec.Provider == "claude":
			token = os.Getenv("KEA_CLAUDE_API_KEY")
		default:
			return skills.Bundle{}, agent.ErrPolicy
		}
		client, err := executor.NewCLI(spec.Provider, spec.Binary, token, home)
		if err != nil {
			return skills.Bundle{}, err
		}
		entries = append(entries, executor.Binding{Tenant: spec.Tenant, Ref: spec.Ref, Source: source, Provider: client, Timeout: time.Duration(spec.TimeoutMS) * time.Millisecond})
	}
	return executor.Bundle(filepath.Join(base, "workspaces"), entries)
}

// Read only an explicit private regular file. Resolve the filename relative
// to the opened directory and check the inode again after opening it.
func reviewSource(base string, spec ReviewBinding) ([]byte, error) {
	root, err := privatefs.OpenDir(filepath.Join(base, "artifacts"))
	if err != nil {
		return nil, agent.ErrPolicy
	}
	defer root.Close()
	data, err := privatefs.ReadFile(root, spec.Name, executor.MaxSource)
	if err != nil {
		return nil, agent.ErrPolicy
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != spec.SHA256 {
		return nil, agent.ErrPolicy
	}
	return data, nil
}
