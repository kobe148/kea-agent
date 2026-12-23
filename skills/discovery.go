package skills

import (
	"encoding/json/v2"
	"strings"
	"unicode/utf8"

	"github.com/kobe148/kea-agent/agent"
)

// Summary is public, compiled metadata, independent of account grants. The
// CLI never loads operator configuration or makes a model call for discovery.
type Summary struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// Find returns a small, deterministic index. A multi-word query must match
// every word in the same entry. Do not give this index to the planner.
func Find(query string, limit int) ([]Summary, error) {
	if limit < 1 || limit > 20 || !utf8.ValidString(query) || len(query) > 256 {
		return nil, agent.ErrInput
	}
	words := strings.Fields(strings.ToLower(query))
	// Exact identifiers do a single embedded file lookup even in a large
	// catalog. Free-text searches scan only the small, local metadata.
	if len(words) == 1 && agent.ValidName(words[0]) {
		if raw, err := policies.ReadFile("policies/" + words[0] + ".json"); err == nil {
			var s Summary
			if json.Unmarshal(raw, &s) != nil || s.Name != words[0] || s.Title == "" {
				return nil, agent.ErrPolicy
			}
			return []Summary{s}, nil
		}
	}
	entries, err := policies.ReadDir("policies")
	if err != nil {
		return nil, agent.ErrPolicy
	}
	var results []Summary
	for _, entry := range entries {
		raw, err := policies.ReadFile("policies/" + entry.Name())
		var s Summary
		if err != nil || json.Unmarshal(raw, &s) != nil || s.Name+".json" != entry.Name() || s.Title == "" {
			return nil, agent.ErrPolicy
		}
		text := strings.ToLower(s.Name + " " + s.Title + " " + s.Description)
		match := true
		for _, word := range words {
			if !strings.Contains(text, word) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		results = append(results, s)
		if len(results) == limit {
			break
		}
	}
	return results, nil
}

// Describe reads one manifest by program name. This cannot execute a skill,
// load a file from the caller, or grant any of the listed tools.
func Describe(name string) (Manifest, error) {
	if !agent.ValidName(name) {
		return Manifest{}, agent.ErrInput
	}
	raw, err := policies.ReadFile("policies/" + name + ".json")
	if err != nil {
		return Manifest{}, agent.ErrInput
	}
	var m Manifest
	if json.Unmarshal(raw, &m, json.RejectUnknownMembers(true)) != nil || m.Name != name || m.Title == "" || len(m.Roles) == 0 {
		return Manifest{}, agent.ErrPolicy
	}
	return m, nil
}
