#!/bin/sh
# Installs Wastegate on macOS or Linux: the build for this machine from the
# latest release, checked against the release's SHA256SUMS, as
# ~/.local/bin/wastegate. Run it again to update.
#
#   curl -fsSL https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.sh | sh
#
# Options, as environment variables:
#   WASTEGATE_SOURCE       where the builds and SHA256SUMS are: a URL or a folder
#                          (default: the latest release)
#   WASTEGATE_INSTALL_DIR  where to put wastegate (default: ~/.local/bin)
#   WASTEGATE_UNINSTALL=1  remove it instead
#
# Files fetched with curl aren't quarantined, so macOS doesn't ask whether to
# trust them the way it does for a browser download.
set -eu

src=${WASTEGATE_SOURCE:-https://github.com/DaanvS151/wastegate/releases/latest/download}
dir=${WASTEGATE_INSTALL_DIR:-$HOME/.local/bin}

fail() {
	echo "wastegate: $*" >&2
	exit 1
}

if [ "${WASTEGATE_UNINSTALL:-}" = 1 ]; then
	rm -f "$dir/wastegate"
	echo "Removed $dir/wastegate. Settings and saved scans stay in your user folders."
	exit 0
fi

case "$(uname -s)/$(uname -m)" in
Darwin/arm64) file=wastegate-macos-arm64 ;;
Darwin/x86_64) file=wastegate-macos-x64 ;;
Linux/x86_64 | Linux/amd64) file=wastegate-linux-x64 ;;
*) fail "there's no build for $(uname -s) on $(uname -m). With Go, build it: go install github.com/DaanvS151/wastegate@latest" ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fetch() {
	case "$src" in
	http://* | https://*) curl -fsSL --retry 3 "$src/$1" -o "$tmp/$1" || fail "couldn't download $src/$1" ;;
	*) cp "$src/$1" "$tmp/$1" || fail "no $1 in $src" ;;
	esac
}
fetch SHA256SUMS
fetch "$file"

want=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
[ -n "$want" ] || fail "SHA256SUMS has no entry for $file: nothing was changed."
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$file" | cut -d ' ' -f 1)
else
	got=$(shasum -a 256 "$tmp/$file" | cut -d ' ' -f 1)
fi
[ "$got" = "$want" ] || fail "$file doesn't match its SHA-256 in SHA256SUMS: nothing was changed."

mkdir -p "$dir"
chmod +x "$tmp/$file"
mv -f "$tmp/$file" "$dir/wastegate"
echo "Installed $("$dir/wastegate" --version) as $dir/wastegate"
case ":$PATH:" in
*":$dir:"*) echo "Run it: wastegate" ;;
*) echo "Run it: $dir/wastegate (or add $dir to your PATH)" ;;
esac
