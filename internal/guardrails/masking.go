package guardrails

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Placeholder is the shape a masked value takes on the wire.
//
// It is deliberately recognisable to a model as an opaque token rather than a
// value: `{{API_KEY_k3v9x2mq}}`. The kind names what was found, so a prompt about
// a token still reads as a prompt about a token, and the suffix identifies
// WHICH value without revealing it.
const PlaceholderPrefix = "{{"
const PlaceholderSuffix = "}}"

// MaskRecord is what the gateway keeps about a masked value: its kind, how long
// it is, and enough of its head to recognise it again.
//
// It never carries the value. A record can answer "this request masked a
// 51-character API key beginning sk-", which is what an operator auditing the
// masking needs, and nothing more.
type MaskRecord struct {
	Kind      string `json:"kind"`
	Length    int    `json:"length"`
	FirstRune string `json:"firstRune,omitempty"`
}

// Masker replaces values with stable, reversible placeholders and puts them back.
//
// It is the round trip magpie's Privacy Masking does — "swaps those values for
// placeholders on your computer before a request leaves it, and swaps them back
// in the reply" — built on the detectors this package already runs, so a
// gateway's masking policy and its guardrails policy are one policy rather than
// two that can disagree.
//
// The stability is the point. A value's placeholder is derived from the value
// itself, not from a counter, so the same value gets the same placeholder on
// every request: "A value gets the same placeholder every time, so the
// conversation, the prompt cache and thinking signatures stay valid. A value
// masked once is masked wherever it shows up later."
type Masker struct {
	engine *Engine

	// byPlaceholder is the reverse table. It is the only place a value exists
	// outside the request body it was read from, and a Masker lives no longer
	// than the request it masks.
	byPlaceholder map[string]string

	// records is what outlives the request.
	records []MaskRecord
}

// NewMasker returns a Masker that finds values with the given engine.
func NewMasker(engine *Engine) *Masker {
	if engine == nil {
		return nil
	}
	return &Masker{engine: engine, byPlaceholder: map[string]string{}}
}

func (m *Masker) Enabled() bool {
	return m != nil && m.engine != nil && m.engine.Enabled()
}

func (m *Masker) Mask(text string) string {
	if !m.Enabled() || text == "" {
		return text
	}
	spans := m.spans(text)
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	cursor := 0
	for _, s := range spans {
		if s.start < cursor || s.end > len(text) || s.start >= s.end {
			continue
		}
		value := text[s.start:s.end]
		placeholder := m.placeholderFor(s.kind, value)
		b.WriteString(text[cursor:s.start])
		b.WriteString(placeholder)
		cursor = s.end
	}
	b.WriteString(text[cursor:])
	return b.String()
}

func (m *Masker) Unmask(text string) string {
	if m == nil || text == "" || len(m.byPlaceholder) == 0 {
		return text
	}
	out := text
	for placeholder, value := range m.byPlaceholder {
		if !strings.Contains(out, placeholder) {
			continue
		}
		out = strings.ReplaceAll(out, placeholder, value)
	}
	return out
}

type maskSpan struct {
	start, end int
	kind       string
}

func (m *Masker) spans(text string) []maskSpan {
	decision := m.engine.Scan(text)
	if decision == nil || len(decision.Findings) == 0 {
		return nil
	}
	findings := append([]Finding(nil), decision.Findings...)
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Start != findings[j].Start {
			return findings[i].Start < findings[j].Start
		}
		// At the same start, the longer match is the value.
		return findings[i].End > findings[j].End
	})
	out := make([]maskSpan, 0, len(findings))
	cursor := -1
	for _, f := range findings {
		if f.Start < cursor || f.End > len(text) || f.Start >= f.End {
			continue
		}
		out = append(out, maskSpan{start: f.Start, end: f.End, kind: f.Entity})
		cursor = f.End
	}
	return out
}

func (m *Masker) placeholderFor(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	suffix := hex.EncodeToString(sum[:4])
	kind = normaliseKind(kind)
	placeholder := PlaceholderPrefix + kind + "_" + suffix + PlaceholderSuffix
	if _, seen := m.byPlaceholder[placeholder]; !seen {
		m.byPlaceholder[placeholder] = value
		m.records = append(m.records, MaskRecord{
			Kind:      kind,
			Length:    len(value),
			FirstRune: firstRunes(value),
		})
	}
	return placeholder
}

func (m *Masker) Records() []MaskRecord {
	if m == nil {
		return nil
	}
	return m.records
}

func normaliseKind(entity string) string {
	k := strings.ToUpper(strings.NewReplacer(" ", "_", "-", "_").Replace(entity))
	if k == "" {
		return "SECRET"
	}
	return k
}

func firstRunes(value string) string {
	const maxRunes = 4
	runes := []rune(value)
	if len(runes) <= maxRunes {
		// Anything at or under the keep-length would reveal the whole value.
		return ""
	}
	return string(runes[:maxRunes]) + "…"
}

func (r MaskRecord) String() string {
	return fmt.Sprintf("%s (%d chars, starts %s)", r.Kind, r.Length, r.FirstRune)
}
