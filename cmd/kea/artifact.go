package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kobe148/kea-agent/agent"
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
	var files []skills.Artifact
	for _, b := range bindings {
		if filepath.Base(b.Name) != b.Name || !strings.HasSuffix(b.Name, suffix) {
			return nil, agent.ErrPolicy
		}
		f, err := os.OpenInRoot(filepath.Join(dir, "artifacts"), b.Name)
		if err != nil {
			return nil, agent.ErrPolicy
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() > skills.MaxArtifactBytes {
			f.Close()
			return nil, agent.ErrPolicy
		}
		raw, err := io.ReadAll(io.LimitReader(f, skills.MaxArtifactBytes+1))
		f.Close()
		if err != nil || len(raw) > skills.MaxArtifactBytes {
			return nil, agent.ErrPolicy
		}
		files = append(files, skills.Artifact{Tenant: b.Tenant, Ref: b.Ref, Name: b.Name, Data: raw, Packages: b.Packages})
	}
	return files, nil
}
