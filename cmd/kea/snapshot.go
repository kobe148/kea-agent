package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/kobe148/kea-agent/agent"
	"github.com/kobe148/kea-agent/internal/executor"
	"github.com/kobe148/kea-agent/internal/workspace"
)

// snapshot stages a local file for inspection. It deliberately does not
// modify grants, enable any CLI, or send the file to an external service.
func snapshot(ctx context.Context, args []string, write func(any) error) error {
	f := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	dir := f.String("dir", "var", "existing private Kea directory")
	repo := f.String("repo", ".", "local repository")
	commit := f.String("commit", "", "full commit object ID")
	path := f.String("path", "", "one committed .go file relative to the repository root")
	name := f.String("name", "", "new artifact basename ending in .go")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || !safeName.MatchString(*name) || !strings.HasSuffix(*name, ".go") {
		return agent.ErrInput
	}
	base, err := filepath.Abs(*repo)
	if err != nil {
		return agent.ErrInput
	}
	data, blob, err := workspace.Snapshot(ctx, base, *commit, *path, executor.MaxSource)
	if err != nil {
		return err
	}
	if _, err = parser.ParseFile(token.NewFileSet(), *name, data, parser.SkipObjectResolution); err != nil {
		return agent.ErrInput
	}
	st, err := os.Lstat(*dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return agent.ErrPolicy
	}
	folder := filepath.Join(*dir, "artifacts")
	if err := os.Mkdir(folder, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return agent.ErrPolicy
	}
	st, err = os.Lstat(folder)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return agent.ErrPolicy
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return agent.ErrPolicy
	}
	defer root.Close()
	out, err := root.OpenFile(*name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot create artifact, select a new name in a private directory")
	}
	_, err = out.Write(data)
	if closeErr := out.Close(); err != nil || closeErr != nil {
		return agent.ErrUnavailable
	}
	sum := sha256.Sum256(data)
	return write(map[string]any{"commit": *commit, "blob": blob, "name": *name, "bytes": len(data), "sha256": hex.EncodeToString(sum[:])})
}
