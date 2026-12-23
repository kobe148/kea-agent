// Package perp checks a bounded, read-only export for a single perpetual
// market and collateral pool. It has no network client, signing capability or
// write path. The operator is responsible for extraction and provenance.
package perp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"regexp"
	"time"
)

// MaxBytes applies before decoding. Each service binding pins one small case.
// Large accounts need an upstream partitioner with independently checked cuts.
const MaxBytes = 512 << 10
const maxRows = 1024
const maxLots = 1_000_000_000_000

// ErrFormat is intentionally generic. Errors must never echo private input.
var ErrFormat = errors.New("invalid perp export, check kea.perp/v1 fields and bounds")

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// scope identifies the precise accounting slice (From, Height]. Source-side
// scopes must come from the independent exports. Copying the requested values
// into all three envelopes would hide a wrong account or a stale snapshot.
type scope struct {
	Tenant  string `json:"tenant"`
	Ref     string `json:"ref"`
	Account string `json:"account_alias"`
	Pool    string `json:"pool"`
	Network string `json:"network"`
	Mode    string `json:"mode"`
	Market  string `json:"market"`
	Asset   string `json:"asset"`
	From    uint64 `json:"from_height"`
	Height  uint64 `json:"height"`
	Window  string `json:"window"`
	Mark    string `json:"mark_version"`
	Rules   string `json:"rules_version"`
}

// A row is one economic leg. A fill and its fee must have different IDs.
// Index orders normalized legs in a block. Lots is a signed change in the
// integer lot unit defined by Rules, never a floating point token quantity.
type row struct {
	ID     string `json:"id"`
	Height uint64 `json:"height"`
	Index  uint64 `json:"index"`
	Kind   string `json:"kind"`
	Amount string `json:"amount"`
	Lots   int64  `json:"lots,omitzero"`
}

type journal struct {
	Origin string `json:"origin"`
	Scope  scope  `json:"scope"`
	Rows   []row  `json:"rows"`
}

type balance struct {
	Cash       string `json:"cash"`
	Unrealized string `json:"unrealized"`
	Debt       string `json:"debt"`
	Lots       *int64 `json:"lots"`
}

type state struct {
	Origin string  `json:"origin"`
	Scope  scope   `json:"scope"`
	Open   balance `json:"open"`
	Close  balance `json:"close"`
}

// Through means continuously verified since the trusted anchor, not the
// largest height seen. A number alone does not attest to an empty block.
type coverage struct {
	Head       uint64 `json:"head"`
	Fills      uint64 `json:"fills_through"`
	Cash       uint64 `json:"cash_through"`
	Projection uint64 `json:"projection_through"`
	Proof      string `json:"proof"`
	Captured   string `json:"captured_at"`
	MaxAgeMS   int64  `json:"max_age_ms"`
}

type view struct {
	Revision string `json:"revision"`
	Profit   string `json:"profit"`
}

type publication struct {
	Scope   scope `json:"scope"`
	Storage view  `json:"storage"`
	API     view  `json:"api"`
	Client  view  `json:"client"`
}

// Timing offsets refer to ONE trace on an aligned clock, starting at zero
// when the node observed the event. These are not independent percentiles.
type timing struct {
	Trace   string  `json:"trace"`
	Aligned *bool   `json:"aligned,omitzero"`
	Offsets []int64 `json:"offsets_ms"`
	Target  int64   `json:"target_ms"`
}

type limits struct {
	Pending *int64 `json:"pending_orders,omitzero"`
	Limit   int64  `json:"max_abs_lots"`
}

type packet struct {
	Format   string       `json:"format"`
	Scope    scope        `json:"scope"`
	Coverage *coverage    `json:"coverage,omitzero"`
	Source   *journal     `json:"source,omitzero"`
	Book     *journal     `json:"book,omitzero"`
	State    *state       `json:"state,omitzero"`
	Views    *publication `json:"views,omitzero"`
	Timing   *timing      `json:"timing,omitzero"`
	Risk     *limits      `json:"risk,omitzero"`
}

func utc(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil && t.UTC().Format(time.RFC3339Nano) == s && t.Year() >= 2000 && t.Year() < 2200
}

func (s scope) valid() bool {
	for _, value := range []string{s.Tenant, s.Ref, s.Account, s.Pool, s.Network, s.Mode, s.Market, s.Asset, s.Mark, s.Rules} {
		if !identifier.MatchString(value) {
			return false
		}
	}
	_, ok := utc(s.Window)
	return ok && s.From > 0 && s.Height > s.From && s.Height < 1<<53
}

// Parse accepts private, explicitly normalized JSON only. Null must never
// silently turn an unknown field into zero or remove a configured check.
func Parse(b []byte) (Case, error) {
	if len(b) == 0 || len(b) > MaxBytes {
		return Case{}, ErrFormat
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := decoder.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil || tok.Kind() == 'n' || decoder.StackDepth() > 12 {
			return Case{}, ErrFormat
		}
	}
	var p packet
	if json.Unmarshal(b, &p, json.RejectUnknownMembers(true)) != nil || p.Format != "kea.perp/v1" || !p.Scope.valid() {
		return Case{}, ErrFormat
	}
	// Never compare or reveal records from a second tenant or resource, even
	// when both happen to have the same amounts, window and market.
	same := func(s scope) bool {
		return s.valid() && s.Tenant == p.Scope.Tenant && s.Ref == p.Scope.Ref && s.Account == p.Scope.Account
	}
	for _, j := range []*journal{p.Source, p.Book} {
		if j != nil && (!same(j.Scope) || !identifier.MatchString(j.Origin) || j.Rows == nil || len(j.Rows) > maxRows) {
			return Case{}, ErrFormat
		}
	}
	if p.State != nil && (!same(p.State.Scope) || !identifier.MatchString(p.State.Origin)) ||
		p.Views != nil && !same(p.Views.Scope) {
		return Case{}, ErrFormat
	}
	hash := sha256.Sum256(b)
	return analyze(p, hex.EncodeToString(hash[:]))
}
