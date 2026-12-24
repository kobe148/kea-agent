package main

import (
	"path/filepath"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/privatefs"
	"github.com/kobe148/kea-agent/skills"
)

// FileBinding is a static allowlist, not an endpoint for browsing the host.
// Names are resolved beneath the private artifacts directory at startup.
type FileBinding struct {
	Tenant   string   `json:"tenant"`
	Ref      string   `json:"ref"`
	Name     string   `json:"name"`
	Packages []string `json:"packages,omitempty"`
}

func loadArtifacts(dir, suffix string, bindings []FileBinding) ([]skills.Artifact, error) {
	if len(bindings) > 32 {
		return nil, agent.ErrLimit
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	root, err := privatefs.OpenDir(filepath.Join(dir, "artifacts"))
	if err != nil {
		return nil, agent.ErrPolicy
	}
	defer root.Close()
	var files []skills.Artifact
	for _, b := range bindings {
		if filepath.Base(b.Name) != b.Name || !strings.HasSuffix(b.Name, suffix) {
			return nil, agent.ErrPolicy
		}
		raw, err := privatefs.ReadFile(root, b.Name, skills.MaxArtifactBytes)
		if err != nil {
			return nil, agent.ErrPolicy
		}
		files = append(files, skills.Artifact{Tenant: b.Tenant, Ref: b.Ref, Name: b.Name, Data: raw, Packages: b.Packages})
	}
	return files, nil
}
