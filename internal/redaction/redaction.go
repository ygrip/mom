// Package redaction detects and masks likely secrets (API keys, tokens,
// passwords, cookies, private key material, credential-like environment
// variables) before data is journaled or otherwise persisted.
//
// See MOM_IMPLEMENTATION_PLAN_v2.md §30 (Security and Privacy) and §38.8
// (Core Test Plan → Security) for the required behavior: redaction must run
// before any write, secret classes listed there must be masked, and callers
// must be able to supply additional configurable patterns.
package redaction

import (
	"fmt"
	"regexp"
)

// Marker replaces any text matched by a redaction pattern.
const Marker = "[REDACTED]"

// defaultPatterns is the built-in set of regexes applied by Redact and by a
// freshly constructed Redactor. Order matters: multi-line and more specific
// patterns run first so that broader, generic patterns don't fragment an
// already-matched secret. Applying every pattern in sequence is safe even
// after an earlier pattern has already replaced part of the text with
// Marker, since re-matching Marker text is harmless (it just gets replaced
// again with itself).
var defaultPatterns = []*regexp.Regexp{
	// Private key material (PEM blocks), e.g. -----BEGIN RSA PRIVATE
	// KEY-----...-----END RSA PRIVATE KEY-----. Must run before the
	// line-oriented patterns below since it spans multiple lines.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),

	// Authorization / bearer tokens.
	regexp.MustCompile(`(?i)Authorization:\s*Bearer\s+[\w\-.]+`),
	regexp.MustCompile(`(?i)\bBearer\s+[\w\-.]{10,}`),

	// Cookies: header lines and common session-cookie-shaped assignments.
	// A name=value pair is required, so prose such as "Cookie: must be Lax"
	// survives.
	regexp.MustCompile(`(?i)Set-Cookie:\s*[^\s=;]+=.+`),
	regexp.MustCompile(`(?i)Cookie:\s*[^\s=;]+=.+`),
	regexp.MustCompile(`(?i)\b(?:session[_-]?id|sess[_-]?id)\s*[:=]\s*['"]?[\w\-.]{8,}`),

	// Specific, well-known API key / access token shapes.
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),                                            // OpenAI-style
	regexp.MustCompile(`ghp_[A-Za-z0-9]{36}`),                                            // GitHub personal access token
	regexp.MustCompile(`AKIA[A-Z0-9]{16}`),                                               // AWS access key id
	regexp.MustCompile(`\b[sp]k_(?:live|test)_[A-Za-z0-9]{16,}\b`),                       // Stripe secret/publishable key
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),                               // Slack token (bot/user/app/refresh/legacy)
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),                                      // Google API key
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b`), // JWT-shaped token (bare, unlabeled)

	// Generic api-key / token assignments (e.g. api_key: "...", token=...).
	regexp.MustCompile(`(?i)api[_-]?key\s*[:=]\s*['"]?[\w-]{16,}`),
	regexp.MustCompile(`(?i)\btoken\s*[:=]\s*['"]?[\w\-.]{20,}`),

	// Passwords in commands.
	regexp.MustCompile(`(?i)--password[= ]\S+`),
	regexp.MustCompile(`(?i)\bpassword\s*=\s*\S+`),
	regexp.MustCompile(`(?i)\bpasswd\s*[:=]\s*\S+`),

	// Credential-like environment variables, e.g. DB_PASSWORD=hunter2,
	// AWS_SECRET_ACCESS_KEY=..., SECRET_KEY=.... Deliberately broad and
	// uppercase-env-var-shaped; runs last as a catch-all.
	regexp.MustCompile(`\b[A-Z_]*(?:SECRET|TOKEN|PASSWORD|KEY|CREDENTIAL)[A-Z_]*\s*=\s*\S+`),
}

// Redact scans text for the secret classes described in
// MOM_IMPLEMENTATION_PLAN_v2.md §30.1 / §38.8 (API keys, access/bearer
// tokens, cookies, passwords, private key material, and credential-like
// environment variables) and replaces each match with Marker.
//
// Detection is regex-based and intentionally pragmatic: it covers the
// common, explicitly-listed secret shapes rather than attempting to be a
// perfect secret scanner. Callers with additional, project-specific secret
// shapes should use a Redactor with extra patterns instead.
func Redact(text string) string {
	return applyPatterns(text, defaultPatterns)
}

func applyPatterns(text string, patterns []*regexp.Regexp) string {
	out := text
	for _, p := range patterns {
		out = p.ReplaceAllString(out, Marker)
	}
	return out
}

// Redactor applies the default redaction patterns plus any additional,
// caller-supplied patterns. This is the extension point for §30.1's "allow
// configurable redaction patterns" — e.g. patterns sourced from
// config.toml.
type Redactor struct {
	patterns []*regexp.Regexp
}

// NewRedactor returns a Redactor seeded with the default pattern set.
func NewRedactor() *Redactor {
	patterns := make([]*regexp.Regexp, len(defaultPatterns))
	copy(patterns, defaultPatterns)
	return &Redactor{patterns: patterns}
}

// AddPattern compiles pattern as a regexp and appends it to the Redactor's
// pattern set. It returns an error if pattern does not compile.
func (r *Redactor) AddPattern(pattern string) error {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("redaction: invalid pattern %q: %w", pattern, err)
	}
	r.patterns = append(r.patterns, re)
	return nil
}

// Redact applies the Redactor's full pattern set (defaults plus any added
// via AddPattern) to text.
func (r *Redactor) Redact(text string) string {
	return applyPatterns(text, r.patterns)
}

// RedactWithPatterns redacts text using the default pattern set plus the
// given extra regexes. It is a convenience wrapper around Redactor for
// one-off use; invalid patterns in extra are silently skipped. Callers that
// need to surface a compile error should use Redactor.AddPattern directly.
func RedactWithPatterns(text string, extra []string) string {
	r := NewRedactor()
	for _, p := range extra {
		_ = r.AddPattern(p)
	}
	return r.Redact(text)
}

// commandExtraPatterns are applied by SanitizeCommand in addition to the
// default Redact pattern set, to catch a couple of common command-line
// credential-passing conventions that don't fit the `KEY=value` or
// `--password=value` shapes above. Each pattern is paired with its own
// replacement template since the two have a different number of capture
// groups.
var commandExtraPatterns = []struct {
	re          *regexp.Regexp
	replacement string
}{
	// Credentials embedded in a URL, e.g. https://user:pass@host/repo.git
	// (used by git, curl, docker registries, database CLIs, etc).
	{
		re:          regexp.MustCompile(`(://)[^/\s:@]+:[^/\s:@]+(@)`),
		replacement: "$1" + Marker + "$2",
	},
	// Long-form flags that take the secret as a following space-separated
	// argument rather than `--flag=value`, e.g.
	// `aws ... --secret-access-key AKIA...`, `curl --api-key xyz`.
	{
		re:          regexp.MustCompile(`(?i)(--(?:secret|token|api[_-]?key|access[-_]?key)[\w-]*)[= ]\S+`),
		replacement: "$1=" + Marker,
	},
}

// SanitizeCommand redacts likely secrets from a captured shell command
// (MOM_IMPLEMENTATION_PLAN_v2.md §30.3). Commands may carry secrets as
// inline arguments (e.g. `curl -H "Authorization: Bearer xyz"`, a
// `--password=...` flag, or credentials embedded in a URL) that Redact's
// generic patterns don't fully cover, so SanitizeCommand layers a couple of
// command-specific patterns on top of Redact rather than attempting a full
// command parser.
func SanitizeCommand(cmd string) string {
	out := Redact(cmd)
	for _, p := range commandExtraPatterns {
		out = p.re.ReplaceAllString(out, p.replacement)
	}
	return out
}

// FilterEnvKeys returns a copy of env containing only the keys present in
// allowlist. It is a small primitive for MOM_IMPLEMENTATION_PLAN_v2.md
// §30.2 ("Do not persist complete environment dumps. Only record
// specifically needed metadata."): callers that are tempted to capture
// os.Environ() wholesale should filter it through this first.
func FilterEnvKeys(env map[string]string, allowlist []string) map[string]string {
	allowed := make(map[string]struct{}, len(allowlist))
	for _, k := range allowlist {
		allowed[k] = struct{}{}
	}

	out := make(map[string]string, len(allowed))
	for k, v := range env {
		if _, ok := allowed[k]; ok {
			out[k] = v
		}
	}
	return out
}
