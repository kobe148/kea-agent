package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kobe148/kea-agent/agent"
)

// Artifact is an immutable startup snapshot. No HTTP field, model output or
// uploaded patch is ever interpreted as a path or executed as code.
type Artifact struct {
	Tenant, Ref, Name string
	Data              []byte
	Packages          []string
}

const MaxArtifactBytes = 512 << 10

var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

type artifactKey struct{ tenant, ref string }

func artifacts(files []Artifact, suffix string, analyze func(Artifact) (map[string]string, error)) (Reader, error) {
	index := make(map[artifactKey]Artifact)
	for _, a := range files {
		k := artifactKey{a.Tenant, a.Ref}
		if _, ok := index[k]; ok || a.Ref == "" || a.Tenant == "" || !fileName.MatchString(a.Name) || !strings.HasSuffix(a.Name, suffix) ||
			len(a.Data) == 0 || len(a.Data) > MaxArtifactBytes {
			return nil, agent.ErrInput
		}
		a.Data = slices.Clone(a.Data)
		a.Packages = slices.Clone(a.Packages)
		index[k] = a
	}
	return func(ctx context.Context, q agent.Query) (agent.Fact, error) {
		if err := ctx.Err(); err != nil {
			return agent.Fact{}, err
		}
		a, ok := index[artifactKey{q.Owner.Tenant, q.Input.Ref}]
		if !ok {
			return agent.Fact{}, agent.ErrUnavailable
		}
		values, err := analyze(a)
		if err != nil {
			return agent.Fact{}, err
		}
		sum := sha256.Sum256(a.Data)
		values["sha256"] = hex.EncodeToString(sum[:])
		values["file"] = a.Name
		return agent.Fact{Tenant: a.Tenant, Ref: a.Ref, Tool: q.Tool, Source: q.Tool + "/v1", Values: values}, nil
	}, nil
}

func artifactReceipt(f agent.Fact, suffix string) bool {
	sum, err := hex.DecodeString(f.Values["sha256"])
	name := f.Values["file"]
	return err == nil && len(sum) == sha256.Size && fileName.MatchString(name) && strings.HasSuffix(name, suffix) && f.Source == f.Tool+"/v1"
}

// CodeReview flags defers whose nearest enclosing function spans a loop.
// It is a focused structural rule, not a security scanner or a proof that
// resources actually leak. Parsing never loads packages or runs build hooks.
func CodeReview(files []Artifact) (Bundle, error) {
	read, err := artifacts(files, ".go", reviewGo)
	if err != nil {
		return Bundle{}, err
	}
	tool := agent.Tool{Name: "go_review", Description: "Find loop-scoped defers in a pinned Go file", Read: read,
		Validate: func(_ agent.Query, f agent.Fact) error {
			count, ok := unsigned(f.Values["findings"])
			line, ok2 := unsigned(f.Values["first_line"])
			if !artifactReceipt(f, ".go") || len(f.Values) != 4 || !ok || !ok2 || count > MaxArtifactBytes || line > MaxArtifactBytes ||
				(count == 0) != (line == 0) {
				return agent.ErrEvidence
			}
			return nil
		}}
	sk := agent.Skill{Name: "code_review", Edition: "1", Tools: []string{tool.Name}, Validate: point, Decide: func(_ agent.Input, p []agent.Step) agent.Decision {
		if len(p) == 0 {
			return agent.Decision{Status: agent.Ready, Role: "reviewer", Options: []string{tool.Name}}
		}
		v := p[0].Fact.Values
		if v["findings"] == "0" {
			return agent.Decision{Status: agent.Done, Reason: "rule_clear", Answer: "未命中循环内 defer 规则，其他代码仍需审查。"}
		}
		return agent.Decision{Status: agent.Review, Reason: "defer_in_loop",
			Answer: fmt.Sprintf("%s:%s 起共 %s 处循环内 defer。检查资源是否应在本轮释放，可将单轮操作提取为函数。", v["file"], v["first_line"], v["findings"])}
	}}
	return Bundle{Skill: sk, Tools: []agent.Tool{tool}}, nil
}

func reviewGo(a Artifact) (map[string]string, error) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, a.Name, a.Data, parser.SkipObjectResolution)
	if err != nil {
		return nil, agent.ErrEvidence
	}
	count, first := 0, 0
	ast.PreorderStack(file, nil, func(n ast.Node, parents []ast.Node) bool {
		if _, ok := n.(*ast.DeferStmt); !ok {
			return true
		}
		for _, parent := range slices.Backward(parents) {
			switch parent.(type) {
			case *ast.FuncLit, *ast.FuncDecl:
				return true
			case *ast.ForStmt, *ast.RangeStmt:
				count++
				// Ignore //line directives supplied by the reviewed file.
				if first == 0 {
					first = fs.PositionFor(n.Pos(), false).Line
				}
				return true
			}
		}
		return true
	})
	return map[string]string{"findings": strconv.Itoa(count), "first_line": strconv.Itoa(first)}, nil
}

func SampleCode() []Artifact {
	return []Artifact{
		{Tenant: "demo", Ref: "batch", Name: "batch.go", Data: []byte("package batch\nfunc run(xs []func()) {\n for _, closeFile := range xs {\n  defer closeFile()\n }\n}\n")},
		{Tenant: "demo", Ref: "scoped", Name: "scoped.go", Data: []byte("package batch\nfunc run(xs []func()) {\n for _, closeFile := range xs {\n  func(){ defer closeFile() }()\n }\n}\n")},
	}
}
