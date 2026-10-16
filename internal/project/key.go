// key.go holds the project-key canonicalization rules shared by every
// surface that detects, stores, or matches a project key: SSH host aliases
// folded onto the real host, and keys typed without a host resolved against
// the keys mom already holds.
//
// Why this matters beyond tidiness: retrieval isolates projects by key
// equality (see internal/retrieval.ScopeScore), so one repository known
// under two spellings is two projects. Its memories, workstreams, and
// sessions split between them, and a lookup under one spelling silently
// misses everything stored under the other.
package project

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// AllProjects is the explicit "every project" value of the project argument
// on read-side surfaces that search (mom_search, `mom search --project`,
// `mom context --project`). It is the only way to read across projects
// without naming a particular one; omitting the project never does.
const AllProjects = "*"

// sshAliasHosts are the well-known Git hosts whose SSH host aliases are
// folded back onto the real host without consulting any SSH configuration.
//
// A developer with two accounts on one host gives each its own ssh Host
// entry, conventionally named "<host>-<label>" (Host github.com-personal),
// and the remote then reads git@github.com-personal:owner/repo.git. The
// alias is a transport detail, not part of the repository's identity: the
// same repository cloned through the default account is
// git@github.com:owner/repo.git, and the two must be one project. "github.com-
// personal" is not a resolvable hostname, so a hyphenated suffix on one of
// these hosts can only be an alias.
var sshAliasHosts = []string{"github.com", "gitlab.com", "bitbucket.org"}

// FoldSSHAlias rewrites a project key whose host segment is an SSH host
// alias of a well-known Git host (github.com-personal/owner/repo) onto the
// real host (github.com/owner/repo). Anything else -- a key already on its
// real host, a bare name, a local: key -- is returned unchanged.
//
// Aliases of any other host are resolved from the user's ssh config by
// ResolveSSHAlias, which is deliberately separate: FoldSSHAlias is pure, so
// it can run anywhere a key is parsed, and its rules can be mirrored exactly
// in a SQL migration. ResolveSSHAlias depends on the machine it runs on.
func FoldSSHAlias(key string) string {
	slash := strings.Index(key, "/")
	if slash <= 0 {
		return key
	}
	host := strings.ToLower(key[:slash])
	for _, real := range sshAliasHosts {
		if len(host) > len(real)+1 && strings.HasPrefix(host, real+"-") {
			return real + key[slash:]
		}
	}
	return key
}

// ResolveSSHAlias folds an SSH host alias that FoldSSHAlias does not know
// about -- any "<host>-<label>" first segment whose label the user's
// ~/.ssh/config maps to a HostName -- onto the real host.
//
// The shape test is what keeps this from rewriting hosts it should not: only
// a host with a dot whose final label contains a hyphen is considered, since
// no public top-level domain contains one (xn-- punycode excepted). A plain
// host such as github.com is never looked up, which matters because ssh
// configs commonly map the real host itself to a different transport
// endpoint (Host github.com / HostName ssh.github.com / Port 443) and that
// endpoint must not become the project's identity.
//
// Every failure -- no config file, an unparsable one, no entry for the alias
// -- returns key unchanged: this is a best-effort refinement of detection,
// never a reason for detection to fail.
func ResolveSSHAlias(key string) string {
	slash := strings.Index(key, "/")
	if slash <= 0 {
		return key
	}
	host := strings.ToLower(key[:slash])
	prefix, ok := aliasPrefix(host)
	if !ok {
		return key
	}

	f, err := openUserSSHConfig()
	if err != nil {
		return key
	}
	defer f.Close()

	hostName, ok := sshConfigHostName(f, host)
	if !ok {
		return key
	}
	hostName = strings.ToLower(hostName)
	// An alias of the same host that merely reaches it through another
	// endpoint (ssh.github.com for github.com) is still that host.
	if hostName == prefix || strings.HasSuffix(hostName, "."+prefix) {
		hostName = prefix
	}
	return hostName + key[slash:]
}

// aliasPrefix splits a "<host>-<label>" alias into its host part. It
// reports false for anything that is not shaped like one; see
// ResolveSSHAlias for why the final label is what decides.
func aliasPrefix(host string) (string, bool) {
	dot := strings.LastIndex(host, ".")
	if dot <= 0 || dot == len(host)-1 {
		return "", false
	}
	finalLabel := host[dot+1:]
	hyphen := strings.Index(finalLabel, "-")
	if hyphen <= 0 || hyphen == len(finalLabel)-1 || strings.HasPrefix(finalLabel, "xn--") {
		return "", false
	}
	return host[:dot+1+hyphen], true
}

// openUserSSHConfig opens the current user's ~/.ssh/config.
func openUserSSHConfig() (*os.File, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return os.Open(filepath.Join(home, ".ssh", "config"))
}

// sshConfigHostName returns the HostName that the ssh config read from r
// assigns to alias. It follows ssh_config(5)'s rule that the first value
// obtained for a parameter wins, matching Host patterns (with * and ?
// wildcards and ! negation) in file order.
//
// It is a deliberately small reader, not an ssh_config implementation:
// Match blocks and Include directives are not evaluated (a Match block's
// settings are skipped rather than guessed at), and a HostName containing a
// % token is ignored because it cannot be known without ssh's own context.
func sshConfigHostName(r io.Reader, alias string) (string, bool) {
	scanner := bufio.NewScanner(r)
	inMatchingBlock := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keyword, args := splitSSHConfigLine(line)
		switch strings.ToLower(keyword) {
		case "host":
			inMatchingBlock = sshHostPatternsMatch(strings.Fields(args), alias)
		case "match":
			inMatchingBlock = false
		case "hostname":
			if !inMatchingBlock {
				continue
			}
			value := strings.Trim(strings.TrimSpace(args), `"`)
			if value != "" && !strings.Contains(value, "%") {
				return value, true
			}
		}
	}
	return "", false
}

// splitSSHConfigLine separates "Keyword value" or "Keyword=value".
func splitSSHConfigLine(line string) (keyword, args string) {
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return line, ""
	}
	return line[:i], strings.TrimLeft(line[i:], " \t=")
}

// sshHostPatternsMatch applies a Host line's pattern list to alias: it
// matches when at least one positive pattern matches and no negated ("!")
// pattern does.
func sshHostPatternsMatch(patterns []string, alias string) bool {
	matched := false
	for _, p := range patterns {
		negated := strings.HasPrefix(p, "!")
		p = strings.ToLower(strings.TrimPrefix(p, "!"))
		if !sshGlob(p, alias) {
			continue
		}
		if negated {
			return false
		}
		matched = true
	}
	return matched
}

// sshGlob matches s against an ssh pattern where * is any run of characters
// and ? is exactly one.
func sshGlob(pattern, s string) bool {
	if pattern == "" {
		return s == ""
	}
	switch pattern[0] {
	case '*':
		for i := 0; i <= len(s); i++ {
			if sshGlob(pattern[1:], s[i:]) {
				return true
			}
		}
		return false
	case '?':
		return s != "" && sshGlob(pattern[1:], s[1:])
	default:
		return s != "" && s[0] == pattern[0] && sshGlob(pattern[1:], s[1:])
	}
}

// IsHostless reports whether key is a repository path with no host segment
// ("owner/repo", or a bare "repo"), the shape a caller types when it knows
// the repository but not the remote. local: and localpath: keys are not
// host-less -- they are a different kind of identity -- and neither is a
// key whose first segment carries a dot or a port.
func IsHostless(key string) bool {
	if key == "" || strings.HasPrefix(key, LocalProjectKeyPrefix) || strings.HasPrefix(key, LocalPathProjectKeyPrefix) {
		return false
	}
	first := key
	if i := strings.Index(key, "/"); i >= 0 {
		first = key[:i]
	}
	return !strings.ContainsAny(first, ".:")
}

// canonicalTyped normalizes a caller-typed project value as far as it can be
// without knowing which projects exist: a remote URL in any form becomes its
// key (ProjectKey), and anything else -- a bare repo name, owner/repo, a
// local: key -- is lower-cased with any SSH alias folded.
func canonicalTyped(typed string) string {
	typed = strings.TrimSpace(typed)
	if key, err := ProjectKey(typed); err == nil {
		return key
	}
	return FoldSSHAlias(strings.ToLower(typed))
}

// ResolveKnown maps a caller-typed project value onto one of the project
// keys mom already holds.
//
// The typed value is normalized first (canonicalTyped). An exact match
// against known wins. Otherwise a unique key that ends in "/"+typed is the
// answer -- this is how a bare repo name or owner/repo resolves to its full
// key -- but only a key with a host can vouch for a host-less value, so a
// legacy host-less key in known never counts as evidence. When several keys
// end that way the value is ambiguous: every candidate is returned in
// ambiguous (in the order of known) and resolved is left as the normalized
// typed value, because choosing one would send a caller's reads, or writes,
// to the wrong project. A value matching nothing comes back normalized and
// otherwise unchanged.
func ResolveKnown(typed string, known []string) (resolved string, ambiguous []string) {
	resolved = canonicalTyped(typed)
	if resolved == "" {
		return resolved, nil
	}
	seen := map[string]bool{}
	var matches []string
	for _, k := range known {
		lower := strings.ToLower(k)
		if lower == resolved {
			return k, nil
		}
		if !IsHostless(k) && strings.HasSuffix(lower, "/"+resolved) && !seen[k] {
			seen[k] = true
			matches = append(matches, k)
		}
	}
	switch len(matches) {
	case 0:
		return resolved, nil
	case 1:
		return matches[0], nil
	default:
		return resolved, matches
	}
}

// ResolveHostless completes a host-less key ("owner/repo", or a bare
// "repo") for storage, but only when that is unambiguous.
//
//   - Exactly one known key with a host ends in "/"+key: that key. Its host
//     is the host the project is known by, whatever it is.
//   - Several do (a bare "punakawan" two owners share): key as typed. Picking
//     one would merge two real projects, which is worse than leaving one
//     stray key.
//   - None does, and key is exactly "owner/repo": github.com/owner/repo. The
//     host is the one nothing known contradicts, and it is the one every
//     other key mom writes defaults to; leaving the key host-less instead
//     would only guarantee that the repository, once detected from its
//     remote, is a second project.
//   - None does, and key is anything else (a bare name, a longer path): key
//     as typed. There is no owner or host to complete it with, and inventing
//     them would be a guess.
//
// Only keys with a host count as evidence: a stray host-less key already in
// known can neither vouch for a completion nor be the answer, or a write
// would keep reproducing the very key this function exists to retire. A key
// that already has a host is returned unchanged.
func ResolveHostless(key string, known []string) string {
	if !IsHostless(key) {
		return key
	}
	withHost := make([]string, 0, len(known))
	for _, k := range known {
		if !IsHostless(k) {
			withHost = append(withHost, k)
		}
	}
	resolved, ambiguous := ResolveKnown(key, withHost)
	if len(ambiguous) > 0 {
		return key
	}
	if IsHostless(resolved) && strings.Count(resolved, "/") == 1 {
		return "github.com/" + resolved
	}
	return resolved
}
