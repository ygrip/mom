package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// maxSocketPathLen is a conservative safety margin under the OS's
// sockaddr_un path limit (104 bytes on Darwin, 108 on Linux): if the
// natural CacheDir/mom.sock path would be this long or longer,
// ResolvePaths falls back to a short, deterministic path instead of
// letting the daemon's net.Listen fail unpredictably at startup.
const maxSocketPathLen = 100

// dirPerm is the permission mode used for all directories mom creates
// under the data and cache roots. Restricted to the owner only, since
// these directories may contain journal/recovery data and a Unix socket.
const dirPerm = 0o700

// Paths holds every filesystem location mom uses outside of a project
// repository. All fields are derived purely from the user's home
// directory and the XDG_DATA_HOME / XDG_CACHE_HOME environment
// variables — never from the current working directory or any
// repository state. See MOM_IMPLEMENTATION_PLAN_v2.md §5.
type Paths struct {
	// DataDir is the persistent data root: $XDG_DATA_HOME/mom, or
	// ~/.local/share/mom when XDG_DATA_HOME is unset.
	DataDir string
	// DBPath is the primary SQLite database file, DataDir/mom.db.
	DBPath string
	// JournalDir holds the append-only event journal, DataDir/journal.
	JournalDir string
	// RecoveryDir holds recovery artifacts, DataDir/recovery.
	RecoveryDir string
	// ConfigPath is the global config file, DataDir/config.toml.
	ConfigPath string

	// CacheDir is the runtime state root: $XDG_CACHE_HOME/mom, or
	// ~/.cache/mom when XDG_CACHE_HOME is unset.
	CacheDir string
	// SocketPath is the daemon's Unix domain socket, CacheDir/mom.sock.
	SocketPath string
	// PIDPath is the daemon's PID file, CacheDir/mom.pid.
	PIDPath string
}

// ResolvePaths computes mom's data and cache directory layout following
// the XDG Base Directory conventions, without creating anything on
// disk. It never consults the current working directory.
func ResolvePaths() (Paths, error) {
	dataDir, err := xdgDir("XDG_DATA_HOME", ".local/share")
	if err != nil {
		return Paths{}, fmt.Errorf("resolve data dir: %w", err)
	}
	cacheDir, err := xdgDir("XDG_CACHE_HOME", ".cache")
	if err != nil {
		return Paths{}, fmt.Errorf("resolve cache dir: %w", err)
	}

	return Paths{
		DataDir:     dataDir,
		DBPath:      filepath.Join(dataDir, "mom.db"),
		JournalDir:  filepath.Join(dataDir, "journal"),
		RecoveryDir: filepath.Join(dataDir, "recovery"),
		ConfigPath:  filepath.Join(dataDir, "config.toml"),

		CacheDir:   cacheDir,
		SocketPath: socketPath(cacheDir),
		PIDPath:    filepath.Join(cacheDir, "mom.pid"),
	}, nil
}

// socketPath derives the daemon's Unix domain socket path from cacheDir.
// In the common case this is simply cacheDir/mom.sock, but a Unix domain
// socket path is bound by the kernel's sockaddr_un length limit (104
// bytes on Darwin, 108 on Linux); when XDG_CACHE_HOME resolves to a long
// path, cacheDir/mom.sock can exceed that limit, causing net.Listen to
// fail in a way indistinguishable from "daemon not started yet" to a
// polling client. When the natural path would be too long, fall back to
// a short, deterministic name in the OS temp directory, keyed by a hash
// of cacheDir so it stays stable across runs without depending on
// cacheDir's own length.
func socketPath(cacheDir string) string {
	p := filepath.Join(cacheDir, "mom.sock")
	if len(p) < maxSocketPathLen {
		return p
	}
	sum := sha256.Sum256([]byte(cacheDir))
	return filepath.Join(os.TempDir(), fmt.Sprintf("mom-%x.sock", sum[:8]))
}

// NewPaths resolves mom's filesystem layout (see ResolvePaths) and
// ensures every directory that must exist (DataDir, JournalDir,
// RecoveryDir, CacheDir) is created with 0700 permissions if missing.
func NewPaths() (Paths, error) {
	p, err := ResolvePaths()
	if err != nil {
		return Paths{}, err
	}

	for _, dir := range []string{p.DataDir, p.JournalDir, p.RecoveryDir, p.CacheDir} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return Paths{}, fmt.Errorf("create %s: %w", dir, err)
		}
	}

	return p, nil
}

// xdgDir resolves an XDG base directory: the value of envVar if set and
// non-empty, otherwise $HOME/homeFallback, joined with "mom".
func xdgDir(envVar, homeFallback string) (string, error) {
	if v := os.Getenv(envVar); v != "" {
		return filepath.Join(v, "mom"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, homeFallback, "mom"), nil
}
