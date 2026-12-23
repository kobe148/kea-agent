package perp

import (
	_ "embed"
	"encoding/json/v2"
	"slices"
)

// These examples are isolated from operator-supplied data. Even the repaired
// variant is labeled simulation. It never modifies the original file.
//
//go:embed examples/missing-funding.json
var sample []byte

// Template returns a fresh, synthetic input for operators preparing an export.
func Template() []byte { return slices.Clone(sample) }

// Examples makes the same small set of teaching cases available to the CLI,
// service, and labeled replay suite. Each case must pass the normal decoder.
func Examples() ([]Case, error) {
	var result []Case
	for _, ref := range []string{"case-42", "settled", "gap", "pending", "omitted", "mixed", "stale", "delayed-view"} {
		var p packet
		if err := json.Unmarshal(sample, &p, json.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		for _, s := range []*scope{&p.Scope, &p.Source.Scope, &p.Book.Scope, &p.State.Scope, &p.Views.Scope} {
			s.Ref = ref
		}
		if ref != "case-42" {
			p.Book.Rows = slices.Clone(p.Source.Rows)
			current := view{Revision: "r18", Profit: "296.54"}
			p.Views.Storage, p.Views.API, p.Views.Client = current, current, current
			p.Timing.Offsets = []int64{0, 120, 160, 250, 340, 500}
		}
		switch ref {
		case "gap":
			p.Coverage.Cash = 100
		case "pending":
			p.Risk.Pending = new(int64(1))
		case "omitted":
			p.Source.Rows = slices.Delete(p.Source.Rows, 4, 5)
			p.Book.Rows = slices.Delete(p.Book.Rows, 4, 5)
		case "mixed":
			p.Book.Scope.Mark = "another-mark"
		case "stale":
			p.Coverage.Captured = "2026-06-01T12:00:04Z"
		case "delayed-view":
			p.Views.Client = view{Revision: "r17", Profit: "296.95"}
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		if ref == "case-42" {
			raw = sample
		} // CLI and file examples share a digest.
		example, err := Parse(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, example)
	}
	return result, nil
}
