package redaction

import (
	"strings"
	"testing"
)

func assertRedacted(t *testing.T, out string, secret string) {
	t.Helper()
	if strings.Contains(out, secret) {
		t.Errorf("output still contains secret %q: %q", secret, out)
	}
	if !strings.Contains(out, Marker) {
		t.Errorf("output missing marker %q: %q", Marker, out)
	}
}

func TestRedact_APIKeys(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string // sensitive substring that must not survive
	}{
		{
			name:  "openai-style key",
			input: "set OPENAI_API_KEY to sk-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 before calling",
			want:  "sk-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
		},
		{
			name:  "github personal access token",
			input: "use ghp_1234567890abcdefghijklmnopqrstuvwxyz01 to clone",
			want:  "ghp_1234567890abcdefghijklmnopqrstuvwxyz01",
		},
		{
			name:  "aws access key id",
			input: "aws_access_key_id = AKIAIOSFODNN7EXAMPLE",
			want:  "AKIAIOSFODNN7EXAMPLE",
		},
		{
			name:  "generic api key assignment",
			input: `api_key: "abcdef0123456789ghijklmn"`,
			want:  "abcdef0123456789ghijklmn",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

func TestRedact_BearerTokens(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "authorization header",
			input: "Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig",
			want:  "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig",
		},
		{
			name:  "bare bearer token",
			input: "curl -H \"Authorization: Bearer abcdef1234567890xyz\" https://api.example.com",
			want:  "abcdef1234567890xyz",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

func TestRedact_Cookies(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "cookie header",
			input: "Cookie: session=abc123def456ghi789; path=/",
			want:  "abc123def456ghi789",
		},
		{
			name:  "set-cookie header",
			input: "Set-Cookie: sessionid=zzz999yyy888xxx777; HttpOnly",
			want:  "zzz999yyy888xxx777",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

func TestRedact_PasswordsInCommands(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "double dash password flag",
			input: "mysqldump --user=admin --password=hunter2 mydb",
			want:  "hunter2",
		},
		{
			name:  "uppercase env-style password",
			input: `PASSWORD=SuperSecret123 ./run.sh`,
			want:  "SuperSecret123",
		},
		{
			name:  "passwd assignment",
			input: "passwd: correcthorsebatterystaple",
			want:  "correcthorsebatterystaple",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

func TestRedact_PrivateKeyMaterial(t *testing.T) {
	pem := `-----BEGIN RSA PRIVATE KEY-----
MIIEowIBAAKCAQEAtest1234567890abcdefghijklmnopqrstuvwxyz
ANOTHERLINEOFBASE64LOOKINGDATA1234567890
-----END RSA PRIVATE KEY-----`

	out := Redact("here is a key:\n" + pem + "\nend of message")
	assertRedacted(t, out, "MIIEowIBAAKCAQEAtest1234567890abcdefghijklmnopqrstuvwxyz")
	if strings.Contains(out, "-----BEGIN RSA PRIVATE KEY-----") {
		t.Errorf("PEM header should be consumed by redaction, got: %q", out)
	}
}

func TestRedact_CredentialLikeEnvVars(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "db password env var",
			input: "DB_PASSWORD=hunter2",
			want:  "hunter2",
		},
		{
			name:  "aws secret access key env var",
			input: "AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
			want:  "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		},
		{
			name:  "generic secret key env var",
			input: "SECRET_KEY=abcdef0123456789",
			want:  "abcdef0123456789",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRedacted(t, Redact(c.input), c.want)
		})
	}
}

func TestRedact_NoFalsePositivesOnPlainText(t *testing.T) {
	input := `func main() {
	// This is a perfectly ordinary comment about tokens of appreciation.
	fmt.Println("hello, world")
	value := 42
	name := "regular string, nothing secret here"
	_ = value
	_ = name
}`

	out := Redact(input)
	if out != input {
		t.Errorf("Redact() mutated plain text with no secrets:\ngot:  %q\nwant: %q", out, input)
	}
}

func TestSanitizeCommand_RedactsBearerToken(t *testing.T) {
	cmd := `curl -H "Authorization: Bearer abcdef1234567890xyz" https://api.example.com/data`
	out := SanitizeCommand(cmd)
	assertRedacted(t, out, "abcdef1234567890xyz")
}

func TestSanitizeCommand_RedactsURLEmbeddedCredentials(t *testing.T) {
	cmd := "git clone https://alice:sup3rSecret@github.com/example/repo.git"
	out := SanitizeCommand(cmd)
	if strings.Contains(out, "sup3rSecret") {
		t.Errorf("output still contains password: %q", out)
	}
	if !strings.Contains(out, Marker) {
		t.Errorf("output missing marker: %q", out)
	}
}

func TestSanitizeCommand_RedactsLongFormSecretFlag(t *testing.T) {
	cmd := "aws configure set --secret-access-key wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	out := SanitizeCommand(cmd)
	assertRedacted(t, out, "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")
}

func TestRedactor_CustomPatternIsApplied(t *testing.T) {
	r := NewRedactor()
	if err := r.AddPattern(`INTERNAL-ID-\d{6}`); err != nil {
		t.Fatalf("AddPattern() error = %v", err)
	}

	input := "ticket reference INTERNAL-ID-482913 was created"
	out := r.Redact(input)
	assertRedacted(t, out, "INTERNAL-ID-482913")

	// The default pattern set must still apply alongside the custom one.
	withSecret := r.Redact("Authorization: Bearer abcdef1234567890xyz")
	assertRedacted(t, withSecret, "abcdef1234567890xyz")
}

func TestRedactor_AddPattern_InvalidRegexReturnsError(t *testing.T) {
	r := NewRedactor()
	if err := r.AddPattern("(["); err == nil {
		t.Error("AddPattern() with invalid regex expected error, got nil")
	}
}

func TestRedactWithPatterns_AppliesExtraPattern(t *testing.T) {
	input := "internal code TICKET-999888 leaked"
	out := RedactWithPatterns(input, []string{`TICKET-\d{6}`})
	assertRedacted(t, out, "TICKET-999888")
}

func TestFilterEnvKeys_OnlyAllowlistedKeysSurvive(t *testing.T) {
	env := map[string]string{
		"PATH":        "/usr/bin:/bin",
		"HOME":        "/home/user",
		"AWS_SECRET":  "super-secret-value",
		"GITHUB_USER": "octocat",
	}

	got := FilterEnvKeys(env, []string{"PATH", "GITHUB_USER"})

	if len(got) != 2 {
		t.Fatalf("FilterEnvKeys() returned %d keys, want 2: %+v", len(got), got)
	}
	if got["PATH"] != "/usr/bin:/bin" {
		t.Errorf("PATH = %q, want preserved", got["PATH"])
	}
	if got["GITHUB_USER"] != "octocat" {
		t.Errorf("GITHUB_USER = %q, want preserved", got["GITHUB_USER"])
	}
	if _, ok := got["AWS_SECRET"]; ok {
		t.Error("FilterEnvKeys() leaked non-allowlisted key AWS_SECRET")
	}
	if _, ok := got["HOME"]; ok {
		t.Error("FilterEnvKeys() leaked non-allowlisted key HOME")
	}
}
