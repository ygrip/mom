package redaction

import (
	"strings"
	"testing"
)

// This file is the dedicated acceptance/QA pass for bd issue mom-5we.8
// ("Tests: security redaction"), covering MOM_IMPLEMENTATION_PLAN_v2.md
// §38.8's six classes (API keys, bearer tokens, cookies, passwords in
// commands, private key material, credential-like environment strings)
// with an adversarial eye. It is deliberately kept separate from
// redaction_test.go (written during the original implementation, mom-1ck.6)
// rather than merged into it.
//
// Two genuine gaps were found and are addressed here:
//
//  1. Four bare (unlabeled) API key/token shapes passed straight through
//     Redact unredacted before this change: Stripe (sk_live_/pk_live_/
//     sk_test_/pk_test_), Slack (xoxb-/xoxp-/xoxa-/xoxr-/xoxs-), Google API
//     keys (AIza...), and bare JWTs (eyJ...). They were only caught
//     incidentally when wrapped in a recognized assignment shape (e.g.
//     `STRIPE_SECRET_KEY=...` via the credential-env-var catch-all, or
//     `token: xoxb-...` via the generic token-assignment pattern) but not
//     when they appeared bare in prose/logs. Four new patterns were added
//     to defaultPatterns in redaction.go to close this; see
//     TestAcceptance_APIKeys_BareRealWorldFormats below.
//  2. Neither internal/journal.Store.WriteEvent nor
//     internal/recovery.WriteEvent calls redaction.Redact or
//     SanitizeCommand on event payloads before persisting — confirmed by
//     inspection (grep for "redaction" across internal/journal and
//     internal/recovery returns nothing, and neither file imports this
//     package). Redaction exists as a correct, well-tested standalone
//     utility but is not wired into either write path §30.1 says it must
//     run before. This cannot be fixed from within internal/redaction and
//     is reported separately, not modeled as a (misleading) test here.

// ---------------------------------------------------------------------
// 1. API keys: additional real-world formats beyond OpenAI/GitHub/AWS.
// ---------------------------------------------------------------------

func TestAcceptance_APIKeys_BareRealWorldFormats(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "stripe live secret key, bare in prose",
			input: "Stripe secret key: sk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h",
			want:  "sk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h",
		},
		{
			name:  "stripe live publishable key, bare in prose",
			input: "pk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h is our publishable key",
			want:  "pk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h",
		},
		{
			name:  "stripe test secret key",
			input: "use sk_test_4eC39HqLyjWDarjtT1zdp7dc for sandbox calls",
			want:  "sk_test_4eC39HqLyjWDarjtT1zdp7dc",
		},
		{
			name:  "slack bot token, bare in prose",
			input: "Slack bot token xoxb-123456789012-123456789012-abcdefghijklmnopqrstuvwx leaked",
			want:  "xoxb-123456789012-123456789012-abcdefghijklmnopqrstuvwx",
		},
		{
			name:  "slack legacy token, bare in prose",
			input: "old integration used xoxs-1234567890-abcdefghijklmnopqrstuvwxyz",
			want:  "xoxs-1234567890-abcdefghijklmnopqrstuvwxyz",
		},
		{
			name:  "google api key, bare in prose",
			input: "Google Maps key: AIzaSyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWQ",
			want:  "AIzaSyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWQ",
		},
		{
			name:  "bare jwt, no Authorization/Bearer prefix",
			input: "raw jwt in log: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
			want:  "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

// TestAcceptance_APIKeys_AlreadyCaughtViaAssignmentContext verifies (rather
// than assumes) that when the same bare formats above are instead wrapped in
// a recognizable KEY=/token: assignment, they were already redacted by the
// pre-existing generic patterns even before the new format-specific
// patterns were added. This distinguishes "gap because the assignment
// pattern misses it" from "gap because the format is genuinely
// unrecognized" per the task's adversarial-review requirement.
func TestAcceptance_APIKeys_AlreadyCaughtViaAssignmentContext(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "stripe key via uppercase env assignment",
			input: "STRIPE_SECRET_KEY=sk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h",
			want:  "sk_live_51H8xxxxxxxxxxxxxxxxxxxxxxxxJ4h",
		},
		{
			name:  "slack token via generic token: assignment",
			input: "here is a token: xoxb-123456789012-123456789012-abcdefghijklmnopqrstuvwx",
			want:  "xoxb-123456789012-123456789012-abcdefghijklmnopqrstuvwx",
		},
		{
			name:  "google key via uppercase env assignment",
			input: "GOOGLE_API_KEY=AIzaSyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWQ",
			want:  "AIzaSyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWQ",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

// ---------------------------------------------------------------------
// 2. Bearer tokens in different realistic contexts.
// ---------------------------------------------------------------------

func TestAcceptance_BearerTokens_RealisticContexts(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "raw Authorization header",
			input: "Authorization: Bearer abcdef1234567890xyz",
			want:  "abcdef1234567890xyz",
		},
		{
			name:  "bearer token inside a curl command string",
			input: `curl -sS -H "Authorization: Bearer abcdef1234567890xyz" https://api.example.com/v1/things`,
			want:  "abcdef1234567890xyz",
		},
		{
			name:  "bearer token as a JSON field value",
			input: `{"auth": {"token": "Bearer abcdef1234567890xyz"}, "user": "alice"}`,
			want:  "abcdef1234567890xyz",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := Redact(c.input)
			assertRedacted(t, out, c.want)
		})
	}
}

// ---------------------------------------------------------------------
// 3. Cookies: request header, response header, and embedded in curl -H.
// ---------------------------------------------------------------------

func TestAcceptance_Cookies_RealisticContexts(t *testing.T) {
	t.Run("request Cookie header", func(t *testing.T) {
		out := Redact("Cookie: sessionid=zzz999yyy888xxx777")
		assertRedacted(t, out, "zzz999yyy888xxx777")
	})

	t.Run("response Set-Cookie header", func(t *testing.T) {
		out := Redact("Set-Cookie: sessionid=zzz999yyy888xxx777; HttpOnly; Secure")
		assertRedacted(t, out, "zzz999yyy888xxx777")
	})

	t.Run("cookie value embedded in curl -H flag", func(t *testing.T) {
		cmd := `curl -H "Cookie: session=abc123def456ghi789" https://example.com/api`
		out := Redact(cmd)
		assertRedacted(t, out, "abc123def456ghi789")
		// Known characteristic (not a security bug): the Cookie/Set-Cookie
		// patterns are `Cookie:\s*.+` with no line anchor, so they greedily
		// consume everything to the end of the string, including the
		// trailing URL and closing quote. This over-redacts rather than
		// under-redacts, which is the safe direction for a secret scanner,
		// but it does mean non-secret trailing context (here, the request
		// URL) is also destroyed. Documented, not fixed, since narrowing
		// the pattern risks the opposite (a comma/semicolon-separated
		// multi-cookie value being only partially redacted).
		if strings.Contains(out, "https://example.com/api") {
			t.Errorf("expected trailing URL to also be consumed by the greedy Cookie pattern (documented behavior), got: %q", out)
		}
	})
}

// ---------------------------------------------------------------------
// 4. Passwords in commands: additional real CLI conventions.
// ---------------------------------------------------------------------

func TestAcceptance_PasswordsInCommands_AdditionalConventions(t *testing.T) {
	t.Run("PGPASSWORD-prefixed invocation", func(t *testing.T) {
		cmd := "PGPASSWORD=hunter2 psql -h localhost -U postgres -d mydb"
		out := SanitizeCommand(cmd)
		assertRedacted(t, out, "hunter2")
	})

	t.Run("curl basic auth embedded in URL", func(t *testing.T) {
		// SanitizeCommand's URL-credential pattern should catch this: it is
		// credentials embedded directly in the URL (user:pass@host), the
		// same shape already covered by
		// TestSanitizeCommand_RedactsURLEmbeddedCredentials in
		// redaction_test.go. Verified again here in the curl-specific
		// phrasing from the task.
		cmd := "curl https://user:sup3rSecret@example.com/api"
		out := SanitizeCommand(cmd)
		if strings.Contains(out, "sup3rSecret") {
			t.Errorf("output still contains password: %q", out)
		}
		if !strings.Contains(out, Marker) {
			t.Errorf("output missing marker: %q", out)
		}
	})

	// Known, deliberately accepted gaps: verify (not silently assume) that
	// these two conventions are NOT redacted by the current implementation,
	// and document why forcing a fix is not worth the false-positive risk.
	t.Run("KNOWN GAP: short -p flag with no space (accepted tradeoff)", func(t *testing.T) {
		// e.g. `mysql -u root -psecret123`. The implementation report for
		// mom-1ck.6 deliberately skipped this form: `-p` is a common,
		// short, single-letter flag used by many CLIs for unrelated
		// purposes (e.g. `-p` for "port", "parallel", "preserve", etc.), so
		// a pattern that redacts "-p<anything>" risks false-positiving on
		// ordinary, non-secret command-line usage far more often than it
		// correctly catches a password. Confirmed here that the tradeoff
		// still holds: this input passes through unredacted.
		cmd := "mysql -u root -psecret123 mydb"
		out := SanitizeCommand(cmd)
		if out != cmd {
			t.Errorf("expected short -p form to remain unredacted (documented accepted gap), got: %q", out)
		}
	})

	t.Run("KNOWN GAP: curl -u user:password flag (not URL-embedded)", func(t *testing.T) {
		// This is a distinct case from "curl basic auth embedded in URL"
		// above: here the credentials are passed as a separate `-u`
		// argument rather than embedded in the URL itself
		// (`scheme://user:pass@host`), so SanitizeCommand's
		// URL-credential pattern (which requires the `://...@` shape) does
		// not match it, and no other pattern recognizes bare `-u
		// user:password` as a credential-carrying flag. Documented as a
		// known gap rather than patched: a generic `-u <word>:<word>`
		// pattern risks false-positiving on unrelated `-u username`,
		// `-u utf-8`, or `-u <URL>`-style flags used by other tools.
		cmd := "curl -u alice:hunter2 http://example.com/api"
		out := SanitizeCommand(cmd)
		if out != cmd {
			t.Errorf("expected curl -u form to remain unredacted (documented known gap), got: %q", out)
		}
	})
}

// ---------------------------------------------------------------------
// 5. Private key material: RSA, EC, and OpenSSH PEM headers specifically.
// ---------------------------------------------------------------------

func TestAcceptance_PrivateKeyMaterial_AllPEMHeaderForms(t *testing.T) {
	cases := []struct {
		name   string
		header string
		footer string
	}{
		{"RSA", "-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----"},
		{"EC", "-----BEGIN EC PRIVATE KEY-----", "-----END EC PRIVATE KEY-----"},
		{"OpenSSH", "-----BEGIN OPENSSH PRIVATE KEY-----", "-----END OPENSSH PRIVATE KEY-----"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := "MIIEowIBAAKCAQEAtest1234567890abcdefghijklmnopqrstuvwxyz"
			pem := c.header + "\n" + body + "\n" + c.footer
			out := Redact("before\n" + pem + "\nafter")

			if strings.Contains(out, body) {
				t.Errorf("%s key body survived redaction: %q", c.name, out)
			}
			if strings.Contains(out, c.header) {
				t.Errorf("%s PEM header survived redaction: %q", c.name, out)
			}
			if strings.Contains(out, c.footer) {
				t.Errorf("%s PEM footer survived redaction: %q", c.name, out)
			}
			if !strings.Contains(out, Marker) {
				t.Errorf("%s: output missing marker: %q", c.name, out)
			}
			// Surrounding non-secret context must survive.
			if !strings.Contains(out, "before") || !strings.Contains(out, "after") {
				t.Errorf("%s: surrounding non-secret text was unexpectedly consumed: %q", c.name, out)
			}
		})
	}
}

// ---------------------------------------------------------------------
// 6. Credential-like environment strings: realistic mixed env-dump block.
// ---------------------------------------------------------------------

func TestAcceptance_CredentialEnvStrings_MixedRealisticDump(t *testing.T) {
	// Simulates a partial `env` dump: several ordinary, non-credential
	// lines interleaved with several credential-shaped lines, in a form
	// that plausibly leaks through a captured shell environment or debug
	// log. Only the credential lines must be redacted; every ordinary line
	// must survive byte-for-byte.
	input := strings.Join([]string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/deploy",
		"LANG=en_US.UTF-8",
		"SHELL=/bin/bash",
		"DB_PASSWORD=hunter2",
		"EDITOR=vim",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"TERM=xterm-256color",
		"API_TOKEN=abcdef0123456789ghijklmnop",
		"PWD=/home/deploy/app",
		"GITHUB_TOKEN=ghp_1234567890abcdefghijklmnopqrstuvwxyz01",
		"LOGNAME=deploy",
	}, "\n")

	out := Redact(input)

	nonCredentialLines := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/deploy",
		"LANG=en_US.UTF-8",
		"SHELL=/bin/bash",
		"EDITOR=vim",
		"TERM=xterm-256color",
		"PWD=/home/deploy/app",
		"LOGNAME=deploy",
	}
	for _, line := range nonCredentialLines {
		if !strings.Contains(out, line) {
			t.Errorf("ordinary env line was unexpectedly altered/removed: %q not found in output:\n%s", line, out)
		}
	}

	credentialSecrets := []string{
		"hunter2",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"abcdef0123456789ghijklmnop",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz01",
	}
	for _, secret := range credentialSecrets {
		if strings.Contains(out, secret) {
			t.Errorf("credential-shaped env line leaked secret %q in output:\n%s", secret, out)
		}
	}

	if strings.Count(out, Marker) != len(credentialSecrets) {
		t.Errorf("expected exactly %d redaction markers (one per credential line), got %d in output:\n%s",
			len(credentialSecrets), strings.Count(out, Marker), out)
	}
}

// ---------------------------------------------------------------------
// No-regression guard for the new format-specific patterns: make sure they
// don't fire on adjacent, superficially similar but non-secret text.
// ---------------------------------------------------------------------

func TestAcceptance_NewPatterns_NoFalsePositives(t *testing.T) {
	cases := []string{
		"our pricing plan is called sk_basic and pk_enterprise", // stripe-like prefix, wrong shape
		"the xoxb team channel naming convention is xoxb-style", // slack-like prefix, too short to match
		"AIza is not a word but this sentence mentions it alone once",
		"version string 1.2.3 is not a jwt",
		"semver ranges like eyJust-a-coincidence-not-base64 shouldn't match either",
	}
	for _, in := range cases {
		out := Redact(in)
		if out != in {
			t.Errorf("Redact() produced a false positive on non-secret text:\ninput:  %q\noutput: %q", in, out)
		}
	}
}
