#!/bin/sh
# Install updatr: https://github.com/refactorsoftware/updatr
#
#   curl -fsSL https://raw.githubusercontent.com/refactorsoftware/updatr/main/install.sh | sh
#
# Options (environment variables):
#   UPDATR_VERSION      version to install, e.g. v0.1.4 (default: latest release)
#   UPDATR_INSTALL_DIR  where to put the binary (default: ~/.local/bin)
#
# The download is checked against the release's checksums.txt before
# anything is installed.

set -eu

REPO="refactorsoftware/updatr"
BASE_URL="${UPDATR_BASE_URL:-https://github.com/$REPO/releases}"

say() { printf '%s\n' "$*"; }
fail() { printf 'updatr install: %s\n' "$*" >&2; exit 1; }

main() {
  command -v curl >/dev/null 2>&1 || fail "curl is required"
  command -v tar >/dev/null 2>&1 || fail "tar is required"

  case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail "unsupported OS: $(uname -s) (builds exist for macOS and Linux)" ;;
  esac
  case "$(uname -m)" in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) fail "unsupported CPU: $(uname -m) (builds exist for arm64 and amd64)" ;;
  esac

  version="${UPDATR_VERSION:-}"
  if [ -z "$version" ]; then
    # /releases/latest redirects to /releases/tag/<version>.
    latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$BASE_URL/latest") ||
      fail "couldn't look up the latest release"
    version=${latest##*/}
    case "$version" in
      v*) ;;
      *) fail "couldn't work out the latest version from $latest" ;;
    esac
  fi

  install_dir="${UPDATR_INSTALL_DIR:-$HOME/.local/bin}"
  name="updatr_${version}_${os}_${arch}"

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT INT TERM

  say "Downloading updatr $version for $os/$arch..."
  curl -fsSL -o "$tmp/$name.tar.gz" "$BASE_URL/download/$version/$name.tar.gz" ||
    fail "download failed: $BASE_URL/download/$version/$name.tar.gz"
  curl -fsSL -o "$tmp/checksums.txt" "$BASE_URL/download/$version/checksums.txt" ||
    fail "couldn't download checksums.txt"

  expected=$(awk -v f="$name.tar.gz" '$2 == f { print $1 }' "$tmp/checksums.txt")
  [ -n "$expected" ] || fail "no checksum listed for $name.tar.gz"
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$tmp/$name.tar.gz" | awk '{ print $1 }')
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$tmp/$name.tar.gz" | awk '{ print $1 }')
  else
    fail "need sha256sum or shasum to check the download"
  fi
  [ "$actual" = "$expected" ] || fail "checksum mismatch for $name.tar.gz; not installing"

  tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
  mkdir -p "$install_dir"
  install -m 0755 "$tmp/$name/updatr" "$install_dir/updatr"

  say "Installed $("$install_dir/updatr" --version) to $install_dir/updatr"

  case ":$PATH:" in
    *":$install_dir:"*) ;;
    *)
      say ""
      say "$install_dir isn't on your PATH. Add this line to your ~/.zshrc or ~/.bashrc:"
      say "  export PATH=\"$install_dir:\$PATH\""
      ;;
  esac

  say ""
  say "Next: run 'updatr' to create ~/.updatr.toml, add your update tasks to it,"
  say "then run 'updatr --dry-run' to check them."
}

# Everything runs from main, so a partly downloaded script does nothing.
main "$@"
