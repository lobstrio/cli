#!/bin/sh
# Installs lobstr, lobstr.io's command line: one binary, in your home folder, no sudo.
#
#   curl -fsSL https://lobstr.io/install | sh
#   curl -fsSL https://lobstr.io/install | sh -s -- 0.1.0     a given version
#
# What it does: finds your system, downloads the binary and the list of checksums, checks the binary against
# it, tries it, puts it in $HOME/.lobstr/bin and adds that folder to your PATH. Run it again to update.
#
#   LOBSTR_INSTALL_DIR   where the binary goes (default: $HOME/.lobstr/bin)
#   LOBSTR_NO_PATH=1     leave the shell's files alone
set -eu

VERSION="${1:-latest}"
BASE="${LOBSTR_INSTALL_BASE:-https://github.com/lobstrio/cli/releases}"
BIN_DIR="${LOBSTR_INSTALL_DIR:-$HOME/.lobstr/bin}"

say() { printf '%s\n' "$*"; }
die() { printf 'lobstr install: %s\n' "$*" >&2; exit 1; }

if [ "$(id -u)" -eq 0 ] && [ -n "${SUDO_USER:-}" ] && [ "${SUDO_USER}" != "root" ]; then
  die "do not run this with sudo: lobstr installs into your own home folder. Run the same line without sudo."
fi
case "$VERSION" in
  latest) ;;
  *[!0-9A-Za-z.+-]* | "") die "a version is written as 0.1.0: got '$VERSION'." ;;
esac

case "$(uname -s)" in
  Darwin) os="darwin" ;;
  Linux) os="linux" ;;
  *) die "lobstr is built for macOS and Linux. On Windows: https://docs.lobstr.io/cli" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch="amd64" ;;
  arm64 | aarch64) arch="arm64" ;;
  *) die "no build for this processor ($(uname -m))." ;;
esac
# A shell running under Rosetta says x86_64 on an Apple Silicon Mac: install the native build.
if [ "$os" = "darwin" ] && [ "$arch" = "amd64" ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = "1" ]; then
  arch="arm64"
fi
asset="lobstr-$os-$arch"

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q "$1" -O "$2"; }
else
  die "curl or wget is needed to download lobstr."
fi
if command -v sha256sum >/dev/null 2>&1; then
  sum() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  sum() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  die "sha256sum or shasum is needed to check the download."
fi

if [ "$VERSION" = "latest" ]; then
  from="$BASE/latest/download"
else
  from="$BASE/download/v${VERSION#v}"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

fetch "$from/SHA256SUMS" "$tmp/SHA256SUMS" || die "could not download the checksums from $from."
fetch "$from/$asset" "$tmp/$asset" || die "could not download $asset from $from."

expected="$(awk -v asset="$asset" '($2 == asset || $2 == "*" asset) && length($1) == 64 { print tolower($1) }' "$tmp/SHA256SUMS")"
[ "$(printf '%s\n' "$expected" | awk 'NF' | wc -l | tr -d ' ')" = "1" ] || die "the checksums list does not name $asset once: nothing was installed."
actual="$(sum "$tmp/$asset" | tr 'A-F' 'a-f')"
[ "$actual" = "$expected" ] || die "the download does not match its checksum: nothing was installed."

chmod +x "$tmp/$asset"
installed="$("$tmp/$asset" --version 2>/dev/null </dev/null)" || die "the downloaded lobstr does not run on this system: nothing was installed."
[ -n "$installed" ] || die "the downloaded lobstr does not run on this system: nothing was installed."

mkdir -p "$BIN_DIR"
mv -f "$tmp/$asset" "$BIN_DIR/lobstr"

# PATH, for the next shells: one marked block in the shell's own file, written once.
added=""
if [ -z "${LOBSTR_NO_PATH:-}" ]; then
  case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *)
      shell_name="$(basename "${SHELL:-sh}")"
      case "$shell_name" in
        zsh) rc="${ZDOTDIR:-$HOME}/.zshrc" ;;
        bash) if [ "$os" = "darwin" ]; then rc="$HOME/.bash_profile"; else rc="$HOME/.bashrc"; fi ;;
        fish) rc="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish" ;;
        *) rc="$HOME/.profile" ;;
      esac
      if ! grep -qs '# lobstr' "$rc" 2>/dev/null; then
        mkdir -p "$(dirname "$rc")"
        # Written with $HOME when it is the default folder, so a shell file shared between machines stays right.
        shown="$BIN_DIR"
        [ "$BIN_DIR" = "$HOME/.lobstr/bin" ] && shown='$HOME/.lobstr/bin'
        if [ "$shell_name" = "fish" ]; then
          printf '\n# lobstr\nfish_add_path "%s"\n' "$shown" >> "$rc"
        else
          printf '\n# lobstr\nexport PATH="%s:$PATH"\n' "$shown" >> "$rc"
        fi
      fi
      added="$rc"
      ;;
  esac
fi

# This very terminal: `lobstr` answers here at once, without a new shell, through a link in a folder already on the
# PATH (Grok's installer does the same). The lobstr that answers today, if it is lobstr.io's own (the former Python
# CLI, the SDK's command, or a link an earlier install made), becomes the link. Someone else's lobstr stays as it is.
is_ours() { # <path>
  if [ -L "$1" ]; then
    case "$(readlink "$1")" in */.lobstr/bin/lobstr) return 0 ;; esac
  fi
  [ -f "$1" ] && head -c 4096 "$1" 2>/dev/null | grep -qE 'lobstr_cli|lobstrio'
}
ready="" replaced=""
if [ -z "${LOBSTR_NO_PATH:-}" ]; then
  answers="$(command -v lobstr 2>/dev/null || true)"
  case "$answers" in
    /*)
      if [ "$answers" = "$BIN_DIR/lobstr" ]; then
        ready="$answers"
      elif is_ours "$answers" && [ -w "$(dirname "$answers")" ]; then
        [ -L "$answers" ] || replaced="$answers"
        ln -sf "$BIN_DIR/lobstr" "$answers" && ready="$answers"
      fi
      ;;
    *)
      for dir in "$HOME/.local/bin" "/usr/local/bin" "/opt/homebrew/bin"; do
        case ":$PATH:" in *":$dir:"*) ;; *) continue ;; esac
        if [ -d "$dir" ] && [ -w "$dir" ] && { [ ! -e "$dir/lobstr" ] || is_ours "$dir/lobstr"; }; then
          ln -sf "$BIN_DIR/lobstr" "$dir/lobstr" && ready="$dir/lobstr"
          break
        fi
      done
      ;;
  esac
fi

say "lobstr $installed is installed: $BIN_DIR/lobstr"
if [ -n "$replaced" ]; then
  say "lobstr.io's former lobstr at $replaced now runs this one."
fi
say ""
if [ -n "$ready" ] || [ -z "$added" ]; then
  say "Next:"
else
  other="$(command -v lobstr 2>/dev/null || true)"
  if [ -n "$other" ]; then
    say "In this terminal, lobstr is still $other (not lobstr.io's). Open a new terminal, or run:"
  else
    say "Open a new terminal, or run:"
  fi
  say "  export PATH=\"$BIN_DIR:\$PATH\""
  say "then:"
fi
say "  lobstr login                          sign in, no key to copy"
say "  lobstr connect                        add lobstr.io to your AI apps"
say "  lobstr accounts connect <site>        connect the account you are signed in to in Chrome"
