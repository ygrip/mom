#!/bin/sh
# install.sh — install the mom single binary and set it up.
#
#   curl -fsSL https://raw.githubusercontent.com/ygrip/mom/main/install.sh | sh
#
# Downloads the released binary for this platform, verifies its SHA-256
# checksum, installs it, and runs "mom install". No Go toolchain is needed.
#
# Environment:
#   MOM_VERSION     release tag to install (default: latest)
#   INSTALL_DIR     install location (default: ~/.local/bin)
#   MOM_SKIP_SETUP  set to 1 to install the binary without running "mom install"

set -eu

REPO="ygrip/mom"
MOM_VERSION="${MOM_VERSION:-latest}"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"
MOM_SKIP_SETUP="${MOM_SKIP_SETUP:-0}"

info() { printf '==> %s\n' "$1"; }
die() {
	printf 'error: %s\n' "$1" >&2
	exit 1
}

detect_os() {
	case "$(uname -s)" in
	Darwin) echo darwin ;;
	Linux) echo linux ;;
	*) die "unsupported operating system $(uname -s); on Windows use install.ps1" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	arm64 | aarch64) echo arm64 ;;
	*) die "unsupported architecture $(uname -m)" ;;
	esac
}

release_url() {
	if [ "$MOM_VERSION" = "latest" ]; then
		echo "https://github.com/$REPO/releases/latest/download"
	else
		echo "https://github.com/$REPO/releases/download/$MOM_VERSION"
	fi
}

download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1" || die "download failed: $1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1" || die "download failed: $1"
	else
		die "curl or wget is required"
	fi
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		die "sha256sum or shasum is required to verify the download"
	fi
}

verify_checksum() {
	binary="$1"
	asset="$2"
	checksums="$3"
	expected="$(awk -v name="$asset" '$2 == name { print $1 }' "$checksums")"
	[ -n "$expected" ] || die "no checksum published for $asset"
	[ "$(sha256_of "$binary")" = "$expected" ] || die "checksum mismatch for $asset"
}

# Other mom binaries on PATH would run an older version from some shells.
# Report them; deleting files this script did not install is the user's call.
report_duplicates() {
	old_ifs="$IFS"
	IFS=':'
	for dir in $PATH; do
		if [ -n "$dir" ] && [ -x "$dir/mom" ] && [ ! "$dir/mom" -ef "$INSTALL_DIR/mom" ]; then
			printf 'warning: another mom is on PATH: %s (remove it to avoid running the wrong one)\n' "$dir/mom"
		fi
	done
	IFS="$old_ifs"
}

report_path() {
	case ":$PATH:" in
	*":$INSTALL_DIR:"*) ;;
	*)
		printf '\nNote: %s is not on your PATH.\n' "$INSTALL_DIR"
		printf 'Add it, e.g.: export PATH="%s:$PATH"\n\n' "$INSTALL_DIR"
		;;
	esac
}

main() {
	# Assigned separately so that an unsupported platform stops the script.
	os="$(detect_os)"
	arch="$(detect_arch)"
	asset="mom_${os}_${arch}"
	base_url="$(release_url)"
	workdir="$(mktemp -d)"
	trap 'rm -rf "$workdir"' EXIT

	info "Downloading $asset ($MOM_VERSION)..."
	download "$base_url/$asset" "$workdir/$asset"
	download "$base_url/checksums.txt" "$workdir/checksums.txt"
	verify_checksum "$workdir/$asset" "$asset" "$workdir/checksums.txt"

	info "Installing to $INSTALL_DIR/mom..."
	mkdir -p "$INSTALL_DIR"
	# Copy next to the target, then rename: replacing a running binary in
	# place fails or crashes it, while a rename is atomic.
	cp "$workdir/$asset" "$INSTALL_DIR/.mom.new"
	chmod 755 "$INSTALL_DIR/.mom.new"
	mv -f "$INSTALL_DIR/.mom.new" "$INSTALL_DIR/mom"

	report_duplicates
	report_path

	if [ "$MOM_SKIP_SETUP" != "1" ]; then
		info "Running mom install (hooks, MCP, daemon)..."
		"$INSTALL_DIR/mom" install
	fi

	info "Done: $("$INSTALL_DIR/mom" version). Try: mom doctor"
}

main
