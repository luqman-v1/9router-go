package guardrails

// Stored-payload PII redaction — the opt-in log-path sanitizer.
//
// Ported from OmniRoute src/lib/piiSanitizer.ts (operator behavior per
// AGENTS.md §1): the detection classes and their replacement shapes, applied to
// the gateway's own stored payloads rather than to a response on the wire.
//
// It is off by default and switched on with PII_RESPONSE_SANITIZATION=true. The
// guardrails pii group is a different thing — a live-traffic policy the operator
// configures per target — and stays as it is; this pass runs where a payload is
// being written to disk, next to the credential masking that already lives
// there, so one seam does all of the masking.
//
// The classes deliberately anchored on structure only a real identifier
// carries: this gateway's traffic is overwhelmingly source code, and a bare
// digit run is a git SHA. Where the repository already compiled a pattern for a
// class (email, card, IBAN, NIK, IPv4, AWS key id) this file reuses that exact
// regexp rather than growing a second spelling of it.

import (
	"os"
	"regexp"
	"strings"
)

const (
	// EnvPIIRedaction switches stored-payload PII redaction on. Off by default:
	// redacting a stored payload is a diagnostic trade, not a safety default.
	EnvPIIRedaction = "PII_RESPONSE_SANITIZATION"
	// EnvPIIMode picks what a detection does: redact (default) replaces the
	// value, warn leaves the payload untouched and reports the classes found,
	// off disables the pass entirely. block is a response-path action with no
	// meaning for a stored row, so it parses and behaves as redact here.
	EnvPIIMode = "PII_RESPONSE_SANITIZATION_MODE"
)

// piiBoundary decides whether a pattern match sits on a real value boundary
// rather than inside a longer token. The zero value is the token boundary: a
// match whose neighbour is a letter or a digit is a fragment of a longer
// token, not a value.
type piiBoundary int

const (
	// boundaryIPv6 also rejects a colon neighbour, so a separator-containing
	// form (Python slicing, a Rust path) is not read as an address. A "["
	// before the match is admitted only when the bracket is itself preceded by
	// a non-alphanumeric byte, so a URL literal (http://[::1]:8080/) is still
	// masked while a subscript (s[::1]) is not.
	boundaryIPv6 piiBoundary = iota + 1
)

// piiClass is one detection class: the pattern that proposes a value, the rule
// that accepts it, and the marker that replaces it.
type piiClass struct {
	name     string
	re       *regexp.Regexp
	marker   string
	boundary piiBoundary
	// validate runs only on a candidate that already matched the shape, and
	// turns a cheap shape test into a correct one.
	validate func(match string) bool
}

var piiClasses = []piiClass{
	// The regexps this package already owns are reused verbatim: emailRe and
	// cardRe (with its Luhn gate), ibanRe with the mod-97 test, nikRe for the
	// Indonesian id, ipv4Re and awsAccessKeyRe.
	{name: "email", re: emailRe, marker: "[EMAIL_REDACTED]"},
	{name: "ssn", re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), marker: "[SSN_REDACTED]"},
	{name: "credit_card", re: cardRe, marker: "[CC_REDACTED]", validate: luhn},
	{name: "iban", re: ibanRe, marker: "[IBAN_REDACTED]", validate: validIBAN},
	{name: "id_nik", re: nikRe, marker: "[ID_NIK_REDACTED]", validate: luhn},
	{name: "phone_us", re: regexp.MustCompile(`\b(?:\+?1[-. ]?)?\(?\d{3}\)?[-. ]?\d{3}[-. ]?\d{4}\b`), marker: "[PHONE_REDACTED]"},
	{name: "phone_br", re: regexp.MustCompile(`\b(?:\+?55[-. ]?)?\(?\d{2}\)?[-. ]?(?:9\d{4}|[2-5]\d{3})[-. ]?\d{4}\b`), marker: "[PHONE_REDACTED]"},
	{name: "cpf", re: regexp.MustCompile(`\b\d{3}\.?\d{3}\.?\d{3}-?\d{2}\b`), marker: "[CPF_REDACTED]"},
	{name: "cnpj", re: regexp.MustCompile(`\b\d{2}\.?\d{3}\.?\d{3}/?\d{4}-?\d{2}\b`), marker: "[CNPJ_REDACTED]"},
	// Every dotted quad, not only the routable ones: this is a stored copy, and
	// a private address in a log line is still an address.
	{name: "ip_address", re: ipv4Re, marker: "[IP_REDACTED]"},
	{name: "ipv6_address", re: ipv6Re, marker: "[IP_REDACTED]", boundary: boundaryIPv6},
	{name: "aws_key", re: awsAccessKeyRe, marker: "[AWS_KEY_REDACTED]"},
	// A key-shaped token the credential detectors do not name by provider
	// prefix: pk-, api_, key- and token- prefixed secrets.
	{name: "api_key_generic", re: regexp.MustCompile(`\b(?:sk|pk|api|key|token)[_-][a-zA-Z0-9]{20,}\b`), marker: "[API_KEY_REDACTED]"},
}

// ipv6Re is the reference's IPv6 alternation. The bare `::` alternative is
// deliberately absent: `::` on its own is the unspecified address — never a
// usable host — while a double colon is load-bearing syntax in Python
// (s[::-1]), Rust (::std), C++ (std::), Haskell, Markdown (:::note) and Go
// path syntax, so matching it would rewrite generated code into a masked but
// still syntactically valid shape. The boundary rule below carries the rest of
// that reasoning.
var ipv6Re = regexp.MustCompile(`(?:[0-9a-fA-F]{1,4}(?::[0-9a-fA-F]{1,4}){7}|(?:[0-9a-fA-F]{1,4}:){1,7}:|::(?:[0-9a-fA-F]{1,4}:){0,6}[0-9a-fA-F]{1,4}|[0-9a-fA-F]{1,4}::(?:[0-9a-fA-F]{1,4}:){0,5}[0-9a-fA-F]{1,4}|(?:[0-9a-fA-F]{1,4}:){2,}:(?:[0-9a-fA-F]{1,4}:){0,4}[0-9a-fA-F]{1,4}|(?:[0-9a-fA-F]{1,4}:){3,}:(?:[0-9a-fA-F]{1,4}:){0,3}[0-9a-fA-F]{1,4}|(?:[0-9a-fA-F]{1,4}:){4,}:(?:[0-9a-fA-F]{1,4}:){0,2}[0-9a-fA-F]{1,4}|(?:[0-9a-fA-F]{1,4}:){5,}:(?:[0-9a-fA-F]{1,4}:){0,1}[0-9a-fA-F]{1,4}|(?:[0-9a-fA-F]{1,4}:){6,}:[0-9a-fA-F]{1,4})`)

// zeroWidthRunes are the invisible formatting characters the reference strips
// before scanning: an address written as "bil\u200bling@acme.com" matches no
// pattern until they are removed.
const zeroWidthRunes = "\u200b\u200c\u200d\u200e\u200f\u2060\ufeff"

// StoredPIIMode reports the configured mode ("redact", "warn" or "off").
func StoredPIIMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvPIIMode))) {
	case "off", "false":
		return "off"
	case "warn":
		return "warn"
	default:
		return "redact"
	}
}

// StoredPIIRedactionEnabled reports whether the stored-payload pass runs at all.
func StoredPIIRedactionEnabled() bool {
	if StoredPIIMode() == "off" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvPIIRedaction))) {
	case "1", "t", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RedactStoredPII walks a decoded payload and replaces every detected value
// with its class marker. It returns the payload (unchanged when nothing was
// found or the mode is warn), whether anything was replaced, and the class
// names that were found — which is what a warn-mode caller logs.
//
// The walk rebuilds only the strings that carry a detection, so a payload with
// no PII keeps its identity and the default path pays nothing but the scan.
func RedactStoredPII(v any) (any, bool, []string) {
	if !StoredPIIRedactionEnabled() {
		return v, false, nil
	}
	warn := StoredPIIMode() == "warn"
	var classes []string
	seen := map[string]bool{}
	out, changed := redactPIIValue(v, warn, &classes, seen)
	return out, changed, classes
}

func redactPIIValue(v any, warn bool, classes *[]string, seen map[string]bool) (any, bool) {
	switch t := v.(type) {
	case string:
		return redactPIIString(t, warn, classes, seen)
	case map[string]any:
		changed := false
		for k, val := range t {
			next, c := redactPIIValue(val, warn, classes, seen)
			t[k] = next
			changed = changed || c
		}
		return t, changed
	case []any:
		changed := false
		for i, val := range t {
			next, c := redactPIIValue(val, warn, classes, seen)
			t[i] = next
			changed = changed || c
		}
		return t, changed
	default:
		return v, false
	}
}

func redactPIIString(s string, warn bool, classes *[]string, seen map[string]bool) (string, bool) {
	if s == "" {
		return s, false
	}
	cleaned := stripZeroWidth(s)
	spans := detectPIISpans(cleaned)
	if len(spans) == 0 {
		return s, false
	}
	for _, sp := range spans {
		if !seen[sp.class] {
			seen[sp.class] = true
			*classes = append(*classes, sp.class)
		}
	}
	if warn {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	cursor := 0
	for _, sp := range spans {
		b.WriteString(cleaned[cursor:sp.start])
		b.WriteString(sp.marker)
		cursor = sp.end
	}
	b.WriteString(cleaned[cursor:])
	return b.String(), true
}

// piiSpan is one accepted match: its byte range in the scanned text and the
// marker that replaces it.
type piiSpan struct {
	start, end int
	class      string
	marker     string
}

func detectPIISpans(text string) []piiSpan {
	var out []piiSpan
	for _, c := range piiClasses {
		for _, loc := range c.re.FindAllStringIndex(text, -1) {
			if loc[0] == loc[1] {
				continue
			}
			// A pattern whose value class admits a trailing separator (the
			// house card pattern does) can swallow the space that follows the
			// value; the boundary check below would then reject a real card
			// because the next token begins with a letter. A separator at the
			// end of a match is never part of the value.
			match := text[loc[0]:loc[1]]
			trimmed := strings.TrimRight(match, " -")
			if trimmed == "" {
				continue
			}
			loc[1] = loc[0] + len(trimmed)
			if !c.boundary.accepts(text, loc[0], loc[1]) {
				continue
			}
			if c.validate != nil && !c.validate(text[loc[0]:loc[1]]) {
				continue
			}
			out = append(out, piiSpan{loc[0], loc[1], c.name, c.marker})
		}
	}
	if len(out) < 2 {
		return out
	}
	// Longest match at a position wins, and no span is rewritten twice, so a
	// value two classes both propose (a card number the phone pattern can also
	// read) is masked once by the class that matched more of it.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && spanLess(out[j], out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	kept := out[:1]
	for _, sp := range out[1:] {
		if sp.start < kept[len(kept)-1].end {
			continue
		}
		kept = append(kept, sp)
	}
	return kept
}

// spanLess orders spans by start, then by the longer match, so the de-overlap
// pass keeps the widest reading of a position.
func spanLess(a, b piiSpan) bool {
	if a.start != b.start {
		return a.start < b.start
	}
	return a.end > b.end
}

func (b piiBoundary) accepts(text string, start, end int) bool {
	if start > 0 && isTokenByte(text[start-1]) {
		return false
	}
	if end < len(text) && isTokenByte(text[end]) {
		return false
	}
	if b != boundaryIPv6 {
		return true
	}
	// A colon on either side means the match is a fragment of a longer
	// colon-separated form, which the wider alternation already covers.
	if start > 0 && text[start-1] == ':' {
		return false
	}
	if end < len(text) && text[end] == ':' {
		return false
	}
	// A preceding "[" is admitted only when the bracket is not itself attached
	// to an alphanumeric byte: a URL literal ([::1]:8080) is an address, a
	// subscript (s[::1]) is code.
	if start >= 2 && text[start-1] == '[' && isAlnumByte(text[start-2]) {
		return false
	}
	return true
}

func isTokenByte(b byte) bool { return isAlnumByte(b) }

func isAlnumByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// stripZeroWidth removes the invisible formatting characters an obfuscated
// value hides behind. The bytes are dropped from the scanned copy only; a text
// with no detection is returned as it arrived, so the pass never rewrites a
// stored string that carries no PII.
func stripZeroWidth(s string) string {
	if !strings.ContainsAny(s, zeroWidthRunes) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(zeroWidthRunes, r) {
			return -1
		}
		return r
	}, s)
}
