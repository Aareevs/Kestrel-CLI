// Package privacy redacts secrets from text before Kestrel prints, stores,
// exports, or sends it anywhere. Redaction is pattern-based and best-effort.
package privacy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// rule replaces matches of re. If keep > 0, the first keep capture groups are
// preserved and only the rest of the match is replaced (e.g. keep the
// "password=" key, replace its value).
type rule struct {
	kind string
	re   *regexp.Regexp
	keep int
}

func placeholder(kind string) string { return "[REDACTED:" + kind + "]" }

// builtin rules, most specific first.
var builtin = []rule{
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}`), 0},
	// scheme://user:password@host. The user may be empty: redis://:password@host.
	{"url-credentials", regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]*:)[^\s@/]+(@)`), 0},
	{"anthropic-key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`), 0},
	{"openai-key", regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,}`), 0},
	// Stripe API keys, and webhook signing secrets (whsec_…).
	{"stripe-key", regexp.MustCompile(`\b(?:(?:sk|rk|pk)_(?:live|test)_|whsec_)[A-Za-z0-9]{16,}`), 0},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})`), 0},
	{"npm-token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), 0},
	{"huggingface-token", regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`), 0},
	{"gitlab-token", regexp.MustCompile(`\bgl(?:pat|dt|rt|ptt|oas|imt|agent|cbt|soat)-[A-Za-z0-9_-]{20,}`), 0},
	{"sendgrid-key", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`), 0},
	{"supabase-secret-key", regexp.MustCompile(`\bsb_secret_[A-Za-z0-9_-]{16,}`), 0},
	{"digitalocean-token", regexp.MustCompile(`\bdo[pro]_v1_[a-f0-9]{64}\b`), 0},
	{"shopify-token", regexp.MustCompile(`\bshp(?:at|ca|pa|ss)_[a-fA-F0-9]{32}\b`), 0},
	{"telegram-bot-token", regexp.MustCompile(`\b\d{8,10}:AA[A-Za-z0-9_-]{33}\b`), 0},
	{"discord-token", regexp.MustCompile(`\b[MNO][A-Za-z0-9_-]{23,25}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27,38}\b`), 0},
	// Azure connection strings: AccountKey=… and SharedAccessKey=….
	{"azure-key", regexp.MustCompile(`((?:AccountKey|SharedAccessKey)=)[A-Za-z0-9+/]{20,}={0,2}`), 1},
	{"slack-token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), 0},
	{"aws-access-key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), 0},
	// Incoming-webhook URLs: the path is the secret.
	{"webhook-url", regexp.MustCompile(`https://hooks\.slack\.com/(?:services|workflows|triggers)/[A-Za-z0-9/_-]+`), 0},
	{"webhook-url", regexp.MustCompile(`https://(?:discord|discordapp)\.com/api/webhooks/\d+/[A-Za-z0-9._-]+`), 0},
	// An interactive prompt that echoed what was typed: "Password for user x: …".
	{"secret", regexp.MustCompile(`(?i)(\bpassword for [^\s:=]+(?: [^\s:=]+)?\s*:\s*)(\S+)`), 1},
	{"bearer", regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`), 1},
	{"basic-auth", regexp.MustCompile(`(?i)\b(basic\s+)[A-Za-z0-9+/]{8,}={0,2}`), 1},
	// Header lines: "Authorization: …", "Cookie: …", "Set-Cookie: …", "X-Api-Key: …".
	{"header", regexp.MustCompile(`(?i)\b((?:authorization|proxy-authorization|cookie|set-cookie|x-api-key|x-auth-token)\s*[:=]\s*)[^\r\n]+`), 1},
	// An AWS secret access key (40 characters of base64) written after the word
	// "secret" with no "=" or ":" ("AWS key AKIA… and secret wJal…"), which the
	// key=value rule below doesn't see.
	{"aws-secret-key", regexp.MustCompile(`(?i)(\bsecret\b[ \t:='"]+)[A-Za-z0-9/+]{40,}`), 1},
	// Environment-style names ending in _KEY (ADMIN_KEY=…, SERVICE_ROLE_KEY=…).
	// Upper case only, so ordinary words and code identifiers are left alone.
	{"secret", regexp.MustCompile(`(\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_KEY["']?\s*[:=]\s*["']?)([^\s"',;&}]+)`), 1},
	// key=value / key: value / "key": "value" pairs with secret-sounding keys.
	{"secret", regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9])["']?[A-Za-z0-9_.-]*(?:password|passwd|pwd|passphrase|[_.-]pass|secret[_-]?key|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|client[_-]?secret|credentials?)["']?\s*[:=]\s*["']?)([^\s"',;&}]+)`), 1},
	// A key that is just "pass" (pass=…, "pass": …). Not "bypass" or "compass":
	// the character before it must not be a letter or digit.
	{"secret", regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9])["']?pass["']?\s*[:=]\s*["']?)([^\s"',;&}]+)`), 1},
}

// Redactor removes secrets from strings. It is safe for concurrent use.
type Redactor struct {
	rules []rule
}

// New returns a Redactor with the built-in rules plus extra patterns (from
// redaction.extra_patterns), whose whole matches are replaced.
func New(extra []string) (*Redactor, error) {
	r := &Redactor{rules: append([]rule(nil), builtin...)}
	for i, p := range extra {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("redaction.extra_patterns[%d]: %w", i, err)
		}
		r.rules = append(r.rules, rule{kind: "custom", re: re})
	}
	return r, nil
}

// Default is a Redactor with only the built-in rules.
var Default, _ = New(nil)

// Redact returns s with every recognized secret replaced by a placeholder.
func (r *Redactor) Redact(s string) string {
	if s == "" {
		return s
	}
	for _, ru := range r.rules {
		if !ru.re.MatchString(s) {
			continue
		}
		ph := placeholder(ru.kind)
		switch {
		case ru.kind == "url-credentials":
			s = ru.re.ReplaceAllString(s, "${1}"+ph+"${2}")
		case ru.keep > 0:
			s = ru.re.ReplaceAllStringFunc(s, func(m string) string {
				sub := ru.re.FindStringSubmatch(m)
				if sub == nil || len(sub) <= ru.keep {
					return ph
				}
				prefix := strings.Join(sub[1:ru.keep+1], "")
				if strings.HasPrefix(sub[len(sub)-1], "[REDACTED") {
					return m // already redacted by a more specific rule
				}
				return prefix + ph
			})
		default:
			s = ru.re.ReplaceAllString(s, ph)
		}
	}
	return s
}

// Stream redacts one line-oriented stream. It remembers whether it is inside
// a multi-line private key block so the body lines are redacted too. Use one
// Stream per output stream; it is not safe for concurrent use.
type Stream struct {
	r     *Redactor
	inKey bool
	// secretField is true when the previous line was just the name of a
	// secret-looking field. Pydantic prints a validation error as the field
	// name on one line and "[… input_value='x' …]" on the next, so the value
	// on that next line is the secret.
	secretField bool
}

// NewStream returns a line redactor backed by r.
func (r *Redactor) NewStream() *Stream { return &Stream{r: r} }

var (
	keyBeginRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
	keyEndRe   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

var (
	// A line that is only a field name such as "password" or "db.api_key".
	secretFieldRe = regexp.MustCompile(`(?i)^\s*[A-Za-z0-9_.\[\]-]*(?:password|passwd|pwd|passphrase|pass|secret|token|api[_-]?key|apikey|access[_-]?key|private[_-]?key|credentials?|_key)[A-Za-z0-9_.\[\]-]*\s*$`)
	inputValueRe  = regexp.MustCompile(`(\binput_value=)('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|[^,\]\s]+)`)
)

// Line redacts a single line.
func (s *Stream) Line(line string) string {
	prevSecret := s.secretField
	s.secretField = !s.inKey && secretFieldRe.MatchString(line)
	if prevSecret && inputValueRe.MatchString(line) {
		line = inputValueRe.ReplaceAllString(line, "${1}"+placeholder("secret"))
	}
	if s.inKey {
		if loc := keyEndRe.FindStringIndex(line); loc != nil {
			s.inKey = false
			return placeholder("private-key") + s.r.Redact(line[loc[1]:])
		}
		return placeholder("private-key")
	}
	if loc := keyBeginRe.FindStringIndex(line); loc != nil && !keyEndRe.MatchString(line[loc[1]:]) {
		s.inKey = true
		return s.r.Redact(line[:loc[0]]) + placeholder("private-key")
	}
	return s.r.Redact(line)
}

// RedactValue redacts every string inside v (a report to print or serve). It works on the decoded JSON
// tree, so a replacement can never break the JSON itself.
func RedactValue[T any](r *Redactor, v T) (T, error) {
	var zero T
	b, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		return zero, err
	}
	b, err = json.Marshal(redactTree(r, tree))
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		return zero, err
	}
	return out, nil
}

func redactTree(r *Redactor, v any) any {
	switch t := v.(type) {
	case string:
		return r.Redact(t)
	case []any:
		for i := range t {
			t[i] = redactTree(r, t[i])
		}
	case map[string]any:
		for k, x := range t {
			t[k] = redactTree(r, x)
		}
	}
	return v
}
