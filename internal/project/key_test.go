package project

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFoldSSHAlias(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"github.com-personal/ygrip/punakawan", "github.com/ygrip/punakawan"},
		{"github.com-work-account/acme/api", "github.com/acme/api"},
		{"GitHub.com-Personal/ygrip/punakawan", "github.com/ygrip/punakawan"},
		{"gitlab.com-work/team/repo", "gitlab.com/team/repo"},
		{"bitbucket.org-work/team/repo", "bitbucket.org/team/repo"},
		// Already on the real host, or not an alias at all: untouched.
		{"github.com/ygrip/punakawan", "github.com/ygrip/punakawan"},
		{"git.example.com:2222/team/project", "git.example.com:2222/team/project"},
		{"my-github.com/team/repo", "my-github.com/team/repo"},
		{"github.com-/team/repo", "github.com-/team/repo"},
		// Values that are not host/owner/repo keys pass through.
		{"punakawan", "punakawan"},
		{"sample-org/project-beta", "sample-org/project-beta"},
		{"local:3f9a1c", "local:3f9a1c"},
		{"localpath:abc", "localpath:abc"},
		{"", ""},
	}
	for _, c := range cases {
		if got := FoldSSHAlias(c.in); got != c.want {
			t.Errorf("FoldSSHAlias(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestProjectKey_FoldsSSHHostAlias is the real-world fragmentation: a
// remote of git@github.com-personal:ygrip/punakawan.git and one of
// git@github.com:ygrip/punakawan.git are the same repository and must be
// the same project.
func TestProjectKey_FoldsSSHHostAlias(t *testing.T) {
	const want = "github.com/ygrip/punakawan"
	for _, remote := range []string{
		"git@github.com-personal:ygrip/punakawan.git",
		"git@github.com:ygrip/punakawan.git",
		"ssh://git@github.com-personal/ygrip/punakawan.git",
		"https://github.com/ygrip/punakawan.git",
	} {
		got, err := ProjectKey(remote)
		if err != nil {
			t.Fatalf("ProjectKey(%q): %v", remote, err)
		}
		if got != want {
			t.Errorf("ProjectKey(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestValidateProjectID_FoldsSSHHostAlias(t *testing.T) {
	got, err := ValidateProjectID("github.com-personal/ygrip/pi-companion")
	if err != nil {
		t.Fatalf("ValidateProjectID: %v", err)
	}
	if want := "github.com/ygrip/pi-companion"; got != want {
		t.Errorf("ValidateProjectID = %q, want %q", got, want)
	}
}

func TestIsHostless(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"punakawan", true},
		{"sample-org/project-beta", true},
		{"group/sub/repo", true},
		{"github.com/sample-org/project-beta", false},
		{"git.example.com:8443/team/project", false},
		{"localhost:2222/team/project", false},
		{"local:3f9a", false},
		{"localpath:3f9a", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsHostless(c.key); got != c.want {
			t.Errorf("IsHostless(%q) = %v, want %v", c.key, got, c.want)
		}
	}
}

func TestResolveKnown(t *testing.T) {
	known := []string{
		"github.com/ygrip/punakawan",
		"github.com/example-team/punakawan",
		"github.com/sample-org/project-beta",
		"github.com/sample-org/project-alpha",
		"sample-org/legacy-hostless", // a legacy host-less key can never vouch for a typed value
		"local:3f9a1c",
	}
	cases := []struct {
		name          string
		typed         string
		wantResolved  string
		wantAmbiguous []string
	}{
		{"exact full key", "github.com/sample-org/project-alpha", "github.com/sample-org/project-alpha", nil},
		{"exact is case-insensitive", "GitHub.com/sample-org/project-alpha", "github.com/sample-org/project-alpha", nil},
		{"bare repo name resolves", "project-alpha", "github.com/sample-org/project-alpha", nil},
		{"owner/repo resolves", "sample-org/project-beta", "github.com/sample-org/project-beta", nil},
		{"remote URL resolves", "git@github.com:sample-org/project-alpha.git", "github.com/sample-org/project-alpha", nil},
		{"stale ssh alias key resolves", "github.com-personal/ygrip/punakawan", "github.com/ygrip/punakawan", nil},
		{
			"bare name shared by two owners is ambiguous, not guessed",
			"punakawan", "punakawan",
			[]string{"github.com/ygrip/punakawan", "github.com/example-team/punakawan"},
		},
		{"owner/repo disambiguates", "ygrip/punakawan", "github.com/ygrip/punakawan", nil},
		{"unknown stays typed", "no-such-repo", "no-such-repo", nil},
		{"local key exact", "local:3f9a1c", "local:3f9a1c", nil},
		{"legacy host-less key is not evidence", "legacy-hostless", "legacy-hostless", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resolved, ambiguous := ResolveKnown(c.typed, known)
			if resolved != c.wantResolved {
				t.Errorf("ResolveKnown(%q) resolved = %q, want %q", c.typed, resolved, c.wantResolved)
			}
			if !reflect.DeepEqual(ambiguous, c.wantAmbiguous) {
				t.Errorf("ResolveKnown(%q) ambiguous = %v, want %v", c.typed, ambiguous, c.wantAmbiguous)
			}
		})
	}
}

func TestResolveHostless(t *testing.T) {
	known := []string{
		"github.com/sample-org/project-beta",
		"gitlab.com/team/widgets",
		"github.com/ygrip/punakawan",
		"github.com/example-team/punakawan",
		// A stray host-less key is never evidence and never the answer.
		"sample-org/project-beta",
		"legacy/stray",
	}
	cases := []struct {
		name, key, want string
	}{
		{"owner/repo with unique evidence", "sample-org/project-beta", "github.com/sample-org/project-beta"},
		{"evidence on another host beats the github.com default", "team/widgets", "gitlab.com/team/widgets"},
		{"owner/repo with no evidence defaults to github.com", "acme/brand-new", "github.com/acme/brand-new"},
		{"owner/repo is lower-cased like every other key", "Acme/Brand-New", "github.com/acme/brand-new"},
		{"a stray host-less key does not keep a write host-less", "legacy/stray", "github.com/legacy/stray"},
		{"bare name with unique evidence", "project-beta", "github.com/sample-org/project-beta"},
		{"bare name shared by two owners is left alone", "punakawan", "punakawan"},
		{"bare name with no evidence is not given an owner", "mystery", "mystery"},
		{"three-segment host-less path with no evidence is not guessed", "group/sub/repo", "group/sub/repo"},
		{"key with a host is untouched", "github.com/acme/api", "github.com/acme/api"},
		{"local key is untouched", "local:abc", "local:abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ResolveHostless(c.key, known); got != c.want {
				t.Errorf("ResolveHostless(%q) = %q, want %q", c.key, got, c.want)
			}
		})
	}
}

func TestResolveHostless_AmbiguousAcrossHostsIsLeftAlone(t *testing.T) {
	known := []string{"github.com/ygrip/widgets", "gitlab.com/ygrip/widgets"}
	if got, want := ResolveHostless("ygrip/widgets", known), "ygrip/widgets"; got != want {
		t.Errorf("ResolveHostless(ygrip/widgets) = %q, want %q left as typed: two hosts know it", got, want)
	}
}

func TestAliasPrefix(t *testing.T) {
	cases := []struct {
		host     string
		want     string
		wantOkay bool
	}{
		{"github.com-personal", "github.com", true},
		{"gitlab.example.com-eu", "gitlab.example.com", true},
		{"my-git.example.com-work", "my-git.example.com", true},
		{"github.com-my-work", "github.com", true},
		{"github.com", "", false},
		{"gitserver-2", "", false},          // no dot: an internal hostname, not an alias
		{"example.xn--p1ai", "", false},     // punycode TLD
		{"git.example-corp.com", "", false}, // hyphen not in the final label
		{"example.com-", "", false},         // empty alias
		{".com-work", "", false},            // no host before the dot
		{"example.", "", false},             // nothing after the dot
	}
	for _, c := range cases {
		got, ok := aliasPrefix(c.host)
		if ok != c.wantOkay || got != c.want {
			t.Errorf("aliasPrefix(%q) = (%q, %v), want (%q, %v)", c.host, got, ok, c.want, c.wantOkay)
		}
	}
}

const sampleSSHConfig = `
# personal and work accounts
Host github.com-personal
    HostName github.com
    User git
    IdentityFile ~/.ssh/id_personal

Host gitlab.mycorp.com-work gitlab.mycorp.com-ops
    HostName gitlab.mycorp.com

Host github.com
    HostName ssh.github.com
    Port 443

Host *.internal !secret.internal
    HostName=10.0.0.5

Host tunnel.example.org-vpn
    HostName relay.example.org

Host weird.example.net-x
    HostName %h.corp

Match host oddball.example.com-y
    HostName should-not-be-used

Host *
    ServerAliveInterval 30
`

func TestSSHConfigHostName(t *testing.T) {
	cases := []struct {
		alias    string
		want     string
		wantOkay bool
	}{
		{"github.com-personal", "github.com", true},
		{"gitlab.mycorp.com-work", "gitlab.mycorp.com", true},
		{"gitlab.mycorp.com-ops", "gitlab.mycorp.com", true},
		{"github.com", "ssh.github.com", true},
		{"build.internal", "10.0.0.5", true},
		{"secret.internal", "", false},
		{"weird.example.net-x", "", false},
		{"oddball.example.com-y", "", false},
		{"unknown.example.com-z", "", false},
	}
	for _, c := range cases {
		got, ok := sshConfigHostName(strings.NewReader(sampleSSHConfig), c.alias)
		if ok != c.wantOkay || got != c.want {
			t.Errorf("sshConfigHostName(%q) = (%q, %v), want (%q, %v)", c.alias, got, ok, c.want, c.wantOkay)
		}
	}
}

// withSSHConfig points the current user's home at a temp dir holding config.
func withSSHConfig(t *testing.T, config string) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestResolveSSHAlias(t *testing.T) {
	withSSHConfig(t, sampleSSHConfig)

	cases := []struct {
		in, want string
	}{
		// The alias maps to its own host: folded.
		{"gitlab.mycorp.com-work/team/repo", "gitlab.mycorp.com/team/repo"},
		// An alias that reaches its host through another endpoint is still
		// that host, not the endpoint.
		{"github.com-personal/ygrip/foo", "github.com/ygrip/foo"},
		// An alias mapped to an unrelated HostName takes that name.
		{"tunnel.example.org-vpn/team/repo", "relay.example.org/team/repo"},
		// The real host is never looked up, so its transport endpoint
		// (ssh.github.com above) never becomes the project identity.
		{"github.com/ygrip/foo", "github.com/ygrip/foo"},
		// No entry for the alias: unchanged.
		{"unknown.example.com-z/team/repo", "unknown.example.com-z/team/repo"},
		// Not a host/owner/repo key at all.
		{"punakawan", "punakawan"},
	}
	for _, c := range cases {
		if got := ResolveSSHAlias(c.in); got != c.want {
			t.Errorf("ResolveSSHAlias(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestResolveSSHAlias_NoConfigFileLeavesKeyUnchanged(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	const in = "gitlab.mycorp.com-work/team/repo"
	if got := ResolveSSHAlias(in); got != in {
		t.Errorf("ResolveSSHAlias with no ssh config = %q, want %q", got, in)
	}
}

// TestDetectProjectKey_FoldsSSHAliasRemote proves detection, end to end
// against a real repository, lands on the same key whether the clone was
// made through an ssh alias or not -- both the pure well-known-host rule and
// the ssh-config rule.
func TestDetectProjectKey_FoldsSSHAliasRemote(t *testing.T) {
	requireGit(t)
	withSSHConfig(t, sampleSSHConfig)

	cases := []struct {
		name, remote, want string
	}{
		{"well-known host alias", "git@github.com-personal:ygrip/punakawan.git", "github.com/ygrip/punakawan"},
		{"default account", "git@github.com:ygrip/punakawan.git", "github.com/ygrip/punakawan"},
		{"alias resolved through ssh config", "git@gitlab.mycorp.com-work:team/repo.git", "gitlab.mycorp.com/team/repo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			runGit(t, dir, "init", "-q")
			runGit(t, dir, "remote", "add", "origin", c.remote)

			got, err := DetectProjectKey(dir)
			if err != nil {
				t.Fatalf("DetectProjectKey: %v", err)
			}
			if got != c.want {
				t.Errorf("DetectProjectKey = %q, want %q", got, c.want)
			}
		})
	}
}
