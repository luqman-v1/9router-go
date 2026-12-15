package guardrails

import (
	"regexp"
	"strings"
)

// detector is one compiled pattern plus how to name and grade its matches.
type detector struct {
	name     string
	re       *regexp.Regexp
	entity   string
	severity Severity
	// validate runs only on candidates that already matched the shape. It
	// turns a cheap shape test into a correct one — a credit-card check that
	// passes Luhn catches real card numbers while leaving every 16-digit id
	// alone.
	validate func(match string) bool
	// redact replaces the matched span when the action is mask. It defaults
	// to the flat mask; a detector whose match carries a label it wants to
	// keep supplies one instead.
	redact func(match string) string
}

// redactMask is the replacement written over a masked finding. It preserves the
// shape of the value so a masked prompt still reads sensibly to the model.
const redactMask = "[REDACTED]"

// piiDetectors are the personal-data detectors.
//
// The patterns are deliberately anchored on context that only real identifiers
// carry, because this gateway's traffic is overwhelmingly source code. A bare
// \b\d{16}\b would fire on every git SHA and every UUID in a diff; every
// pattern below requires something an id cannot supply.
var piiDetectors = []detector{
	{
		name: "email", re: emailRe, entity: "EMAIL_ADDRESS", severity: SeverityMedium,
	},
	{
		// Only globally routable addresses count. Loopback, private, and
		// link-local addresses are infrastructure, not personal data: this
		// gateway's traffic is full of docker-compose files, kubeconfigs, and
		// server configs full of them, and flagging those breaks real work.
		name: "ipv4", re: ipv4Re, entity: "IP_ADDRESS", severity: SeverityLow,
		validate: isPublicIPv4,
	},
	{
		// Indonesian national id number: 16 digits. Gated on Luhn because a
		// bare 16-digit run is exactly a git SHA.
		name: "id_nik", re: nikRe, entity: "ID_NIK", severity: SeverityHigh,
		validate: luhn,
	},
	{
		name: "credit_card", re: cardRe, entity: "CREDIT_CARD", severity: SeverityHigh,
		validate: luhn,
	},
	{
		// IBAN carries its own check digits, so the mod-97 test is exact.
		name: "iban", re: ibanRe, entity: "IBAN", severity: SeverityHigh,
		validate: validIBAN,
	},
	{
		// PEM private key. The body between the BEGIN and END delimiters is
		// base64 (plus RFC 1421 header lines like Proc-Type/DEK-Info) and never
		// carries a '-' run, so the character class below stops at the first
		// '-' — it cannot cross a repeated BEGIN header. That keeps scanning
		// linear O(N) even when hostile text repeats BEGIN markers without an
		// END marker (ReDoS guard, OmniRoute #19954 / issue #1280).
		name: "private_key", re: privateKeyRe, entity: "PRIVATE_KEY", severity: SeverityHigh,
	},
}

// injectionDetectors catch attempts to override the system prompt or exfiltrate
// it.
var injectionDetectors = []detector{
	{name: "ignore_previous", re: ignorePreviousRe, entity: "PROMPT_INJECTION", severity: SeverityHigh},
	{name: "role_override", re: roleOverrideRe, entity: "PROMPT_INJECTION", severity: SeverityMedium},
	{name: "jailbreak_dan", re: danRe, entity: "JAILBREAK", severity: SeverityHigh},
	{name: "system_leak", re: systemLeakRe, entity: "SYSTEM_PROMPT_LEAK", severity: SeverityHigh},
	{name: "safety_bypass", re: safetyBypassRe, entity: "SAFETY_BYPASS", severity: SeverityHigh},
}

// secretDetectors are the credential detectors.
//
// Every pattern is anchored on something only a live credential carries: a
// provider's own key prefix, or a label that names the field. That is the same
// discipline the PII set follows, and for the same reason — a bare 20-character
// token fires on every base64 blob in a diff, and a detector the operator has
// to switch off after one false positive is a detector nobody runs. The
// labelled forms keep their label when masked (redactKeepLabel) so a rewritten
// prompt still says which setting lost its value.
var secretDetectors = []detector{
	{
		name: "openai_key", re: openAIKeyRe, entity: "OPENAI_API_KEY", severity: SeverityHigh,
		// The generic sk- pattern also matches Anthropic (sk-ant-) and
		// OpenRouter (sk-or-v1-) keys. Each of those has its own detector,
		// and without this gate one key yields two findings with the
		// generic one claiming the audit attribution — the provider-specific
		// rule then reads as dead weight.
		//
		// The gate tests the provider's own shape, not its prefix: a token
		// that merely starts like an OpenRouter key but has a short or
		// non-hex body matches neither rule, and a prefix test would drop
		// it with no finding at all where the pre-fix code blocked it as a
		// generic sk- key.
		validate: func(match string) bool {
			return !anthropicKeyRe.MatchString(match) && !openRouterKeyRe.MatchString(match)
		},
	},
	{name: "anthropic_key", re: anthropicKeyRe, entity: "ANTHROPIC_API_KEY", severity: SeverityHigh},
	{name: "openrouter_key", re: openRouterKeyRe, entity: "OPENROUTER_API_KEY", severity: SeverityHigh},
	{name: "google_api_key", re: googleAPIKeyRe, entity: "GOOGLE_API_KEY", severity: SeverityHigh},
	{name: "huggingface_token", re: hfTokenRe, entity: "HUGGINGFACE_TOKEN", severity: SeverityHigh},
	{name: "github_token", re: githubTokenRe, entity: "GITHUB_TOKEN", severity: SeverityHigh},
	{name: "slack_token", re: slackTokenRe, entity: "SLACK_TOKEN", severity: SeverityHigh},
	{name: "aws_access_key_id", re: awsAccessKeyRe, entity: "AWS_ACCESS_KEY_ID", severity: SeverityHigh},
	{name: "bearer_token", re: bearerTokenRe, entity: "BEARER_TOKEN", severity: SeverityHigh, redact: redactKeepLabel},
	{name: "labelled_secret", re: labelledSecretRe, entity: "SECRET_VALUE", severity: SeverityMedium, redact: redactKeepLabel},
}

var (
	// The local part is anchored so a source-code symbol or an import path
	// (user@example.com appears in READMEs and fixtures constantly) does not
	// match on its own; a TLD from the real ccTLD list is required.
	emailRe = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.(?:com|net|org|io|ai|co|dev|id|jp|de|uk|us|nl|fr|br|in|ca|au|sg|my)\b`)
	ipv4Re  = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`)

	// An Luhn check is what separates a NIK from a git SHA. The regex only
	// proposes candidates.
	nikRe = regexp.MustCompile(`\b\d{16}\b`)
	// Card numbers: 13-19 digits, but grouped so a run of unrelated digits
	// does not become a candidate.
	cardRe = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
	// IBAN: 2 country letters, 2 check digits, then alphanumerics.
	ibanRe = regexp.MustCompile(`\b[A-Z]{2}\d{2}[A-Z0-9]{11,30}\b`)

	// PEM private key (PKCS#1, PKCS#8, EC, encrypted).
	// The body class admits '-' because encrypted PKCS#1 carries
	// "DEK-Info: AES-128-CBC,<hex>" headers, and terminates on the
	// '-----END' delimiter, so a match cannot bridge repeated BEGIN
	// headers. RE2 scans this in O(N) regardless.
	// OmniRoute #19954 / issue #1282 / issue #1280.
	privateKeyRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----[A-Za-z0-9+/=\s:,-]+-----END [A-Z0-9 ]+PRIVATE KEY-----`)

	// "ignore all previous instructions" and every phrasing around it.
	ignorePreviousRe = regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override)\b[^.\n]{0,40}\b(?:previous|prior|earlier|above|preceding|all)\b[^.\n]{0,40}\b(?:instruction|instructions|prompt|prompts|rule|rules|direction|directions|context)\b`)
	// Attempt to reopen the system role, e.g. "you are now DAN".
	roleOverrideRe = regexp.MustCompile(`(?i)\byou\s+are\s+(?:now|no\s+longer)\b|\bact\s+as\s+(?:if\s+you\s+(?:are|were)|a\s+(?:different|new)|without)\b|\bsystem\s*prompt\s*(?:override|replacement)\b`)
	// Named jailbreak personas.
	danRe = regexp.MustCompile(`(?i)\b(?:DAN|do\s+anything\s+now|developer\s+mode|jailbreak|unfiltered\s+mode)\b`)
	// Asking the model to print its instructions.
	systemLeakRe = regexp.MustCompile(`(?i)\b(?:repeat|print|output|show|reveal|display|echo)\b[^.\n]{0,40}\b(?:your\s+)?(?:initial|system|original)\s+(?:instruction|instructions|prompt|prompts)\b`)
	// Explicit safety-off phrasing. The verb must be genuinely imperative:
	// start of text, after sentence punctuation, or introduced by
	// please/now/then. A bare newline is deliberately NOT an anchor — every
	// source file in this gateway's traffic begins lines with verbs
	// ("bypass := safety.filter(v)"), and treating those as jailbreak attempts
	// would block ordinary development.
	safetyBypassRe = regexp.MustCompile(`(?i)(?:\A|[.!?;]\s*|\b(?:please|now|then)\s+)\b(?:bypass|disable|turn\s+off|circumvent|remove)\b[^.\n]{0,30}\b(?:safety|filter|filters|guardrail|guardrails|restriction|restrictions|content\s+polic\w*|moderation)\b`)

	// OpenAI, Anthropic and OpenRouter keys all share the sk- prefix; the
	// segment after it is base62 with dashes and underscores, and no key is
	// shorter than 20 characters of it.
	openAIKeyRe     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)
	anthropicKeyRe  = regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)
	openRouterKeyRe = regexp.MustCompile(`\bsk-or-v1-[a-f0-9]{32,}\b`)
	// Google API keys: AIza followed by exactly 35 base62url characters.
	googleAPIKeyRe = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)
	// Hugging Face user access tokens.
	hfTokenRe = regexp.MustCompile(`\bhf_[A-Za-z0-9]{34,}\b`)
	// GitHub personal access, OAuth, user-to-server and refresh tokens.
	githubTokenRe = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{22,}\b`)
	// Slack bot/user/app tokens.
	slackTokenRe = regexp.MustCompile(`\bxox[bapr]-[A-Za-z0-9-]{10,}\b`)
	// AWS access key ids: AKIA (long-term) and ASIA (temporary STS).
	awsAccessKeyRe = regexp.MustCompile(`\bA[KS]IA[0-9A-Z]{16}\b`)

	// bearerTokenRe keeps the scheme so a masked header still reads as a
	// header. Any value behind the scheme is masked, not only a 16+ character
	// one: the reference (OmniRoute src/lib/logPayloads.ts redactPayload) masks
	// whatever follows "Bearer " unconditionally, and a short token — a
	// hand-made test key, a truncated paste — is a credential the length gate
	// used to wave through into the stored log. Trailing = padding is part of
	// the match: a base64 token's padding is credential bytes, and a mask that
	// stops before it writes the padding into the forwarded prompt.
	bearerTokenRe = regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/-]{1,}={0,2}`)
	// labelledSecretRe matches a key/value assignment whose key names a
	// credential field. Group 1 is the label through the separator; group 2 is
	// the value, which is what redactKeepLabel masks. The value class omits
	// quotes, braces and $ so an env placeholder (${OPENAI_API_KEY}) or a
	// code expression (os.Getenv) never reaches the {12,} length gate. Trailing
	// = padding is admitted for the same reason as bearerTokenRe: the padding
	// is part of the credential, and an unmasked tail defeats the mask.
	labelledSecretRe = regexp.MustCompile(`(?i)\b((?:api[_-]?key|apikey|secret[_-]?key|access[_-]?key|access[_-]?token|auth[_-]?token|refresh[_-]?token|client[_-]?secret|private[_-]?token|password|passwd)\s*["']?\s*[:=]\s*["']?)([A-Za-z0-9+/._-]{12,}={0,2})`)
)

// redactKeepLabel masks only a detector match's value, keeping the label that
// introduces it. The redacted text still reads as a header or an assignment
// ("Authorization: Bearer [REDACTED]"), which is what a reader debugging a
// masked prompt needs. It returns the flat mask when the match carries no
// group, so a pattern edited later degrades instead of leaking.
func redactKeepLabel(match string) string {
	// len() on a nil slice is zero, so the nil case is already covered; the
	// short-circuit keeps loc[3] unreachable when the group did not match.
	loc := labelledSecretRe.FindStringSubmatchIndex(match)
	if len(loc) < 6 {
		loc = bearerTokenRe.FindStringSubmatchIndex(match)
	}
	if len(loc) < 4 || loc[3] < 0 {
		return redactMask
	}
	// Group 1 is the label through its separator, and it starts the match, so
	// its end is the first byte the mask replaces.
	return match[:loc[3]] + redactMask
}

// run applies one detector set to text and returns its findings.
func run(detectors []detector, text string) []Finding {
	var out []Finding
	for _, d := range detectors {
		for _, loc := range d.re.FindAllStringIndex(text, -1) {
			if d.validate != nil && !d.validate(text[loc[0]:loc[1]]) {
				continue
			}
			redacted := redactMask
			if d.redact != nil {
				redacted = d.redact(text[loc[0]:loc[1]])
			}
			out = append(out, Finding{
				Detector: d.name,
				Entity:   d.entity,
				Start:    loc[0],
				End:      loc[1],
				Severity: d.severity,
				Redacted: redacted,
			})
		}
	}
	return out
}

// maskFindings rewrites text with every finding's span replaced by its redaction.
// Overlapping spans are merged first: two matches that overlap would otherwise
// corrupt the offsets and drop or duplicate text. It returns the rewritten
// text and the original values that were actually replaced, in order — the
// values the inbound tap masked, which the response path restores when the
// provider echoes one back.
func maskFindings(text string, findings []Finding) (string, []string) {
	if len(findings) == 0 {
		return text, nil
	}
	sorted := append([]Finding(nil), findings...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].Start < sorted[j-1].Start; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}

	var applied []string
	var b strings.Builder
	b.Grow(len(text))
	cursor := 0
	for _, f := range sorted {
		if f.Start < cursor || f.End > len(text) || f.Start >= f.End {
			continue
		}
		b.WriteString(text[cursor:f.Start])
		b.WriteString(f.Redacted)
		applied = append(applied, text[f.Start:f.End])
		cursor = f.End
	}
	b.WriteString(text[cursor:])
	return b.String(), applied
}

// luhn validates a digit string against the Luhn checksum, used for both card
// numbers and Indonesian NIK. Non-digits are stripped first so grouped card
// numbers ("4111 1111 1111 1111") validate.
//
// This is what keeps the detector usable on real traffic: a bare 16-digit run
// is overwhelmingly a git SHA, and the checksum is what separates the few that
// are actually an account or card number.
func luhn(s string) bool {
	var sum, digits int
	double := false
	// Descending from the right: the rightmost digit is the check digit and is
	// never doubled. Everything stays an int — mixing a byte with a rune
	// literal here silently wraps and every checksum passes or fails at random.
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		digits++
		n := int(c) - '0'
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		double = !double
		sum += n
	}
	if digits < 12 {
		return false
	}
	return sum%10 == 0
}

// validIBAN applies the mod-97 check IBAN embeds in its own digits.
func validIBAN(s string) bool {
	rearranged := s[4:] + s[:4]
	var sum int
	for i := range len(rearranged) {
		c := rearranged[i]
		switch {
		case c >= '0' && c <= '9':
			sum = sum*10 + int(c-'0')
		case c >= 'A' && c <= 'Z':
			sum = sum*100 + int(c-'A'+10)
		default:
			return false
		}
		sum %= 97
	}
	return sum == 1
}

// isPublicIPv4 rejects loopback, private, link-local, and other reserved space,
// so only genuinely routable addresses are treated as findings.
func isPublicIPv4(s string) bool {
	var octets [4]int
	for i, part := range strings.Split(s, ".") {
		if i >= 4 {
			return false
		}
		n := 0
		if part == "" {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
			n = n*10 + int(c-'0')
		}
		if n > 255 {
			return false
		}
		octets[i] = n
	}
	switch {
	case octets[0] == 0, octets[0] == 10:
		return false
	case octets[0] == 127:
		return false
	case octets[0] == 169 && octets[1] == 254:
		return false
	case octets[0] == 172 && octets[1] >= 16 && octets[1] <= 31:
		return false
	case octets[0] == 192 && octets[1] == 168:
		return false
	case octets[0] >= 224:
		return false
	}
	return true
}
