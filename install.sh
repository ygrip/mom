#!/bin/sh
# install.sh — build mom from source and set it up.
#
# Mom is written in pure Go (modernc.org/sqlite, a cgo-free SQLite driver),
# so the only prerequisite is a Go toolchain — no gcc/cgo required.
#
# Usage (clone the repository first):
#   git clone git@github.com:ygrip/mom.git && cd mom && ./install.sh
#
# Override the install location with INSTALL_DIR (default: ~/.local/bin).

set -eu

REPO_URL="git@github.com:ygrip/mom.git"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"

info() { printf '==> %s\n' "$1"; }
die() { printf 'error: %s\n' "$1" >&2; exit 1; }

info "Checking for a Go toolchain..."
command -v go >/dev/null 2>&1 || die "go is not installed. Install Go (https://go.dev/dl/) and re-run this script."
go version

# If this script is run standalone (e.g. via curl | sh) rather than from a
# clone, fetch the source into a temp directory first.
WORKDIR="$(pwd)"
CLEANUP_WORKDIR=0
if [ ! -f "$WORKDIR/go.mod" ] || [ ! -d "$WORKDIR/cmd/mom" ]; then
	info "Not inside a mom checkout — cloning $REPO_URL..."
	command -v git >/dev/null 2>&1 || die "git is not installed and is required to fetch the source."
	WORKDIR="$(mktemp -d)"
	CLEANUP_WORKDIR=1
	git clone --depth 1 "$REPO_URL" "$WORKDIR/mom"
	WORKDIR="$WORKDIR/mom"
fi

info "Building mom (pure Go, no cgo required)..."
( cd "$WORKDIR" && CGO_ENABLED=0 go build -o mom ./cmd/mom )

info "Installing to $INSTALL_DIR..."
mkdir -p "$INSTALL_DIR"
mv "$WORKDIR/mom" "$INSTALL_DIR/mom"
chmod +x "$INSTALL_DIR/mom"

if [ "$CLEANUP_WORKDIR" -eq 1 ]; then
	rm -rf "$(dirname "$WORKDIR")"
fi

case ":$PATH:" in
*":$INSTALL_DIR:"*) ;;
*)
	printf '\nNote: %s is not on your PATH.\n' "$INSTALL_DIR"
	printf 'Add it, e.g.: export PATH="%s:$PATH"\n\n' "$INSTALL_DIR"
	;;
esac

info "Running mom install (wires Claude Code / Codex hooks, MCP, and starts the daemon)..."
"$INSTALL_DIR/mom" install

info "Done. Try: mom doctor"
