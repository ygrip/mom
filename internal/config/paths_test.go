package config

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePaths_XDGOverride(t *testing.T) {
	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	p, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}

	wantData := filepath.Join(dataHome, "mom")
	wantCache := filepath.Join(cacheHome, "mom")

	if p.DataDir != wantData {
		t.Errorf("DataDir = %q, want %q", p.DataDir, wantData)
	}
	if p.DBPath != filepath.Join(wantData, "mom.db") {
		t.Errorf("DBPath = %q, want under %q", p.DBPath, wantData)
	}
	if p.JournalDir != filepath.Join(wantData, "journal") {
		t.Errorf("JournalDir = %q, want under %q", p.JournalDir, wantData)
	}
	if p.RecoveryDir != filepath.Join(wantData, "recovery") {
		t.Errorf("RecoveryDir = %q, want under %q", p.RecoveryDir, wantData)
	}
	if p.ConfigPath != filepath.Join(wantData, "config.toml") {
		t.Errorf("ConfigPath = %q, want under %q", p.ConfigPath, wantData)
	}
	if p.CacheDir != wantCache {
		t.Errorf("CacheDir = %q, want %q", p.CacheDir, wantCache)
	}
	// SocketPath is normally CacheDir/mom.sock, but falls back to a short
	// deterministic path under the OS temp dir when that would exceed the
	// sockaddr_un length limit (see TestResolvePaths_LongCacheDirShortensSocketPath) —
	// t.TempDir()'s naming (which embeds the test's own name) can push a
	// perfectly ordinary XDG_CACHE_HOME over that limit, so assert the
	// invariant rather than an exact path.
	natural := filepath.Join(wantCache, "mom.sock")
	if len(natural) < maxSocketPathLen {
		if p.SocketPath != natural {
			t.Errorf("SocketPath = %q, want %q", p.SocketPath, natural)
		}
	} else if len(p.SocketPath) >= maxSocketPathLen {
		t.Errorf("SocketPath = %q (%d bytes) should have been shortened below %d", p.SocketPath, len(p.SocketPath), maxSocketPathLen)
	}
	if p.PIDPath != filepath.Join(wantCache, "mom.pid") {
		t.Errorf("PIDPath = %q, want under %q", p.PIDPath, wantCache)
	}
}

func TestResolvePaths_DefaultsWithoutXDG(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error = %v", err)
	}

	p, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}

	wantData := filepath.Join(home, ".local/share", "mom")
	wantCache := filepath.Join(home, ".cache", "mom")

	if p.DataDir != wantData {
		t.Errorf("DataDir = %q, want %q", p.DataDir, wantData)
	}
	if p.CacheDir != wantCache {
		t.Errorf("CacheDir = %q, want %q", p.CacheDir, wantCache)
	}
}

func TestNewPaths_CreatesDirsWithSafePermissions(t *testing.T) {
	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	p, err := NewPaths()
	if err != nil {
		t.Fatalf("NewPaths() error = %v", err)
	}

	dirs := []string{p.DataDir, p.JournalDir, p.RecoveryDir, p.CacheDir}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s permissions = %o, want %o", dir, perm, 0o700)
		}
	}

	// DBPath, ConfigPath, SocketPath, PIDPath are files owned by other
	// components and must NOT be created by NewPaths.
	files := []string{p.DBPath, p.ConfigPath, p.SocketPath, p.PIDPath}
	for _, f := range files {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s should not exist yet, stat err = %v", f, err)
		}
	}
}

// TestResolvePaths_LongCacheDirShortensSocketPath ensures that when
// XDG_CACHE_HOME resolves to a path long enough that CacheDir/mom.sock
// would exceed the sockaddr_un length limit, SocketPath falls back to a
// short path instead, and that a real listener can actually bind and
// accept a connection on it (not just a length assertion).
func TestResolvePaths_LongCacheDirShortensSocketPath(t *testing.T) {
	base := t.TempDir()
	// Nest enough long path segments that base/mom/mom.sock alone would
	// exceed the sockaddr_un limit on both Darwin (104) and Linux (108).
	longSegment := strings.Repeat("x", 40)
	cacheHome := filepath.Join(base, longSegment, longSegment, longSegment)
	if err := os.MkdirAll(cacheHome, 0o700); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", cacheHome, err)
	}
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	p, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}

	naturalPath := filepath.Join(p.CacheDir, "mom.sock")
	if len(naturalPath) < maxSocketPathLen {
		t.Fatalf("test setup did not produce a long enough path: naturalPath = %d bytes", len(naturalPath))
	}
	if len(p.SocketPath) >= maxSocketPathLen {
		t.Fatalf("SocketPath = %q (%d bytes), want under %d", p.SocketPath, len(p.SocketPath), maxSocketPathLen)
	}
	if p.SocketPath == naturalPath {
		t.Fatalf("SocketPath did not fall back: still equals natural (too-long) path %q", naturalPath)
	}

	// Deterministic: resolving again with the same CacheDir yields the
	// same fallback path.
	p2, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() (second call) error = %v", err)
	}
	if p2.SocketPath != p.SocketPath {
		t.Errorf("SocketPath not deterministic: %q vs %q", p.SocketPath, p2.SocketPath)
	}

	// End-to-end: a real listener can actually bind and accept a
	// connection on the fallback path.
	ln, err := net.Listen("unix", p.SocketPath)
	if err != nil {
		t.Fatalf("net.Listen(%q) error = %v", p.SocketPath, err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(p.SocketPath)
	}()

	accepted := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
		accepted <- err
	}()

	conn, err := net.Dial("unix", p.SocketPath)
	if err != nil {
		t.Fatalf("net.Dial(%q) error = %v", p.SocketPath, err)
	}
	_ = conn.Close()

	if err := <-accepted; err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
}

// TestPaths_NeverDependOnWorkingDirectory ensures path resolution is
// pure home/XDG-based and completely independent of os.Getwd(), even
// when invoked from inside what looks like a git repository.
func TestPaths_NeverDependOnWorkingDirectory(t *testing.T) {
	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	before, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}

	// Simulate running from inside an arbitrary (fake) repo directory.
	fakeRepo := t.TempDir()
	if err := os.Mkdir(filepath.Join(fakeRepo, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd() error = %v", err)
	}
	if err := os.Chdir(fakeRepo); err != nil {
		t.Fatalf("os.Chdir(%s) error = %v", fakeRepo, err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origWD); err != nil {
			t.Fatalf("restore os.Chdir(%s) error = %v", origWD, err)
		}
	})

	after, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths() error = %v", err)
	}

	if before != after {
		t.Errorf("paths changed after chdir into a repo:\nbefore = %+v\nafter  = %+v", before, after)
	}

	// None of the resolved paths should be rooted under the fake repo.
	for name, path := range map[string]string{
		"DataDir":     after.DataDir,
		"DBPath":      after.DBPath,
		"JournalDir":  after.JournalDir,
		"RecoveryDir": after.RecoveryDir,
		"ConfigPath":  after.ConfigPath,
		"CacheDir":    after.CacheDir,
		"SocketPath":  after.SocketPath,
		"PIDPath":     after.PIDPath,
	} {
		if strings.HasPrefix(path, fakeRepo) {
			t.Errorf("%s = %q resolves inside repo dir %q", name, path, fakeRepo)
		}
	}
}
