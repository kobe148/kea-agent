package skills

import (
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kobe148/kea-agent/agent"
)

// Document is one short, versioned passage. A collection is the smallest
// authorization unit. Split documents with different grants into separate
// collections before indexing, never filter private passages after ranking.
type Document struct {
	Tenant     string `json:"tenant"`
	Collection string `json:"collection"`
	ID         string `json:"id"`
	Edition    string `json:"edition"`
	Title      string `json:"title"`
	Text       string `json:"text"`
}

type collection struct{ tenant, name string }
type passage struct {
	doc    Document
	vector map[string]float64
}
type index struct {
	passages  []passage
	frequency map[string]int
}

// terms emits normalized words and adjacent Han character pairs. Reset the
// pair at word boundaries so punctuation cannot create an artificial match.
func terms(text string) map[string]float64 {
	tokens := make(map[string]float64)
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			tokens[word.String()]++
			word.Reset()
		}
	}
	var last rune
	for _, r := range strings.ToLower(text) {
		if unicode.Is(unicode.Han, r) {
			flush()
			if last != 0 {
				tokens[string([]rune{last, r})]++
			}
			last = r
		} else {
			last = 0
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				word.WriteRune(r)
			} else {
				flush()
			}
		}
	}
	flush()
	return tokens
}

// normalize converts counts to a sparse TF-IDF unit vector. Stable addition
// order keeps the score reproducible across processes and offline replay.
func (ix *index) normalize(v map[string]float64) {
	var squared float64
	for _, k := range slices.Sorted(maps.Keys(v)) {
		idf := 1 + math.Log(float64(len(ix.passages)+1)/float64(ix.frequency[k]+1))
		v[k] = (1 + math.Log(v[k])) * idf
		squared += v[k] * v[k]
	}
	for k := range v {
		v[k] /= math.Sqrt(squared)
	}
}

func buildIndex(docs []Document) (map[collection]*index, error) {
	result := make(map[collection]*index)
	for _, d := range docs {
		k := collection{d.Tenant, d.Collection}
		if d.Tenant == "" || d.Collection == "" || !agent.ValidName(d.ID) || !agent.ValidName(d.Edition) ||
			len(d.Title) > 200 || len(d.Text) > 3072 || strings.TrimSpace(d.Text) == "" || strings.TrimSpace(d.Title) == "" || !utf8.ValidString(d.Title+d.Text) {
			return nil, agent.ErrInput
		}
		ix := result[k]
		if ix == nil {
			ix = &index{frequency: make(map[string]int)}
			result[k] = ix
		}
		if len(ix.passages) >= 256 {
			return nil, agent.ErrLimit
		}
		for _, p := range ix.passages {
			if p.doc.ID == d.ID {
				return nil, agent.ErrInput
			}
		}
		vec := terms(d.Title + " " + d.Title + " " + d.Text)
		for token := range vec {
			ix.frequency[token]++
		}
		ix.passages = append(ix.passages, passage{doc: d, vector: vec})
	}
	for _, ix := range result {
		for _, p := range ix.passages {
			ix.normalize(p.vector)
		}
	}
	return result, nil
}

// lookup refuses low similarity and near ties. The illustrative cutoffs must
// be retuned on a labeled corpus before connecting an enterprise collection.
func (ix *index) lookup(q agent.Query) agent.Fact {
	f := agent.Fact{Tenant: q.Owner.Tenant, Ref: q.Input.Ref, Tool: q.Tool, Source: "knowledge/tfidf-v1", Values: map[string]string{"match": "no_match"}}
	if ix == nil {
		return f
	}
	vec := terms(q.Input.Question)
	ix.normalize(vec)
	keys := slices.Sorted(maps.Keys(vec))
	var best Document
	var first, second float64
	for _, p := range ix.passages {
		var score float64
		for _, term := range keys {
			score += vec[term] * p.vector[term]
		}
		if score > first {
			best = p.doc
			second, first = first, score
		} else if score > second {
			second = score
		}
	}
	if first < 0.15 {
		return f
	}
	if first-second < 0.025 {
		f.Values["match"] = "ambiguous"
		return f
	}
	f.Source = "knowledge/" + best.ID + "@" + best.Edition
	f.Values = map[string]string{"match": "cited_passage", "title": best.Title, "excerpt": best.Text}
	return f
}

// Knowledge creates an extractive skill. A passage is returned as quoted
// evidence, never reinterpreted as a tool, prompt, or access grant.
func Knowledge(docs []Document) (Bundle, error) {
	indexes, err := buildIndex(docs)
	if err != nil {
		return Bundle{}, err
	}
	lookup := func(q agent.Query) agent.Fact { return indexes[collection{q.Owner.Tenant, q.Input.Ref}].lookup(q) }
	tool := agent.Tool{Name: "lookup", Description: "Find a cited passage in the authorized collection",
		Read: func(ctx context.Context, q agent.Query) (agent.Fact, error) {
			if err := ctx.Err(); err != nil {
				return agent.Fact{}, err
			}
			return lookup(q), nil
		},
		Validate: func(q agent.Query, f agent.Fact) error {
			// The index is immutable and local. A withdrawn or replaced document
			// invalidates a stored excerpt rather than returning the old content.
			want := lookup(q)
			if f.Source != want.Source || !maps.Equal(f.Values, want.Values) {
				return agent.ErrEvidence
			}
			return nil
		},
	}
	sk := agent.Skill{Name: "knowledge", Edition: "1", Tools: []string{"lookup"},
		Validate: func(in agent.Input) error {
			if strings.TrimSpace(in.Question) == "" || in.Window != "" || in.Reported != nil {
				return agent.ErrInput
			}
			return nil
		},
		Decide: func(_ agent.Input, steps []agent.Step) agent.Decision {
			if len(steps) == 0 {
				return agent.Decision{Status: agent.Ready, Role: "librarian", Options: []string{"lookup"}}
			}
			f := steps[0].Fact
			if f.Values["match"] != "cited_passage" {
				return agent.Decision{Status: agent.Review, Reason: f.Values["match"], Answer: "缺少唯一可靠的匹配，请补充关键词或核对文档。"}
			}
			return agent.Decision{Status: agent.Done, Reason: "cited_passage", Answer: "[" + f.Source + "] " + f.Values["title"] + "「" + f.Values["excerpt"] + "」"}
		},
	}
	return Bundle{Skill: sk, Tools: []agent.Tool{tool}}, nil
}

func SampleDocuments() []Document {
	return []Document{
		{Tenant: "demo", Collection: "runbooks", ID: "replica", Edition: "v1", Title: "Redis 复制延迟", Text: "核对主从复制偏移量和连接状态。偏移差的单位是字节，不能直接换算为秒。"},
		{Tenant: "demo", Collection: "runbooks", ID: "release", Edition: "v1", Title: "发布回滚", Text: "记录当前版本、上一稳定版本和失败步骤，确认数据库兼容性后由负责人决定是否回滚。"},
	}
}
