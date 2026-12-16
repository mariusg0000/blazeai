#!/usr/bin/env bash
# WHAT: Install the adjacent Linux BlazeAI binary for the current user, optionally with a menu entry.
# HOW: Atomically replace only ELF binaries in ~/.local/bin, configure Bash/Zsh
# PATH when needed, and request the desktop's terminal without sudo or moving user data.
set -euo pipefail

desktop=false
if [[ $# -eq 1 && "$1" == --desktop ]]; then
  desktop=true
elif [[ $# -ne 0 ]]; then
  printf 'Usage: bash install.sh [--desktop]\n' >&2
  exit 1
fi
if [[ "$(uname -s)" != Linux ]]; then
  printf 'This installer supports Linux only\n' >&2
  exit 1
fi
if [[ -z "${HOME:-}" || "$HOME" != /* || ! -d "$HOME" ]]; then
  printf 'HOME must be an existing absolute directory\n' >&2
  exit 1
fi
if [[ "$HOME" == *:* || "$HOME" == *$'\n'* || "$HOME" == *$'\r'* ]]; then
  printf 'HOME must not contain a colon, newline, or carriage return\n' >&2
  exit 1
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
source_binary="$script_dir/blazeai"
if [[ ! -f "$source_binary" || ! -x "$source_binary" ]]; then
  printf 'Executable blazeai must exist alongside install.sh: %s\n' "$source_binary" >&2
  exit 1
fi
signature=""
if ! LC_ALL=C IFS= read -r -N 4 signature < "$source_binary" || [[ "$signature" != $'\177ELF' ]]; then
  printf 'The adjacent blazeai executable must be a Linux ELF binary\n' >&2
  exit 1
fi

bin_dir="$HOME/.local/bin"
target_binary="$bin_dir/blazeai"
# The development installation is a shell wrapper, not an ELF binary; never
# replace it or a symlink that could point to it.
if [[ -L "$target_binary" ]]; then
  printf 'Refusing to replace a symbolic link: %s\n' "$target_binary" >&2
  exit 1
fi
if [[ -e "$target_binary" ]]; then
  signature=""
  if [[ ! -f "$target_binary" ]] || ! LC_ALL=C IFS= read -r -N 4 signature < "$target_binary" || [[ "$signature" != $'\177ELF' ]]; then
    printf 'Refusing to replace an existing script or non-ELF file: %s\n' "$target_binary" >&2
    exit 1
  fi
fi
# blz is a short alias: a relative symlink to blazeai. Any other existing blz
# belongs to something else and is never replaced.
alias_link="$bin_dir/blz"
if [[ ( -e "$alias_link" || -L "$alias_link" ) && "$(readlink -- "$alias_link" 2>/dev/null)" != blazeai ]]; then
  printf 'Refusing to replace an existing blz that is not a link to blazeai: %s\n' "$alias_link" >&2
  exit 1
fi

path_block='# BlazeAI PATH
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) export PATH="$HOME/.local/bin:$PATH" ;;
esac'
configure_path=false
rc_file=""
if [[ ":${PATH:-}:" != *":$bin_dir:"* ]]; then
  case "${SHELL:-}" in
    */bash) rc_file="$HOME/.bashrc" ;;
    */zsh)
      rc_dir="${ZDOTDIR:-$HOME}"
      if [[ "$rc_dir" != /* || ! -d "$rc_dir" ]]; then
        printf 'ZDOTDIR must be an existing absolute directory\n' >&2
        exit 1
      fi
      rc_file="$rc_dir/.zshrc"
      ;;
    *)
      printf '~/.local/bin is not in PATH; automatic setup requires SHELL to identify Bash or Zsh\n' >&2
      exit 1
      ;;
  esac
  if [[ ( -e "$rc_file" || -L "$rc_file" ) && ! -f "$rc_file" ]]; then
    printf 'Shell configuration is not a regular file: %s\n' "$rc_file" >&2
    exit 1
  fi
  rc_content=""
  if [[ -f "$rc_file" ]]; then
    rc_content="$(<"$rc_file")"
  fi
  if [[ "$rc_content" != *"$path_block"* ]]; then
    if [[ "$rc_content" == *'# BlazeAI PATH'* ]]; then
      printf 'Existing BlazeAI PATH block is incomplete; repair %s before installing\n' "$rc_file" >&2
      exit 1
    fi
    configure_path=true
  fi
fi

if "$desktop"; then
  # Desktop Exec forbids '='; GIO checks the executable before expanding '%' codes.
  if [[ "$target_binary" == *=* || "$target_binary" == *%* ]]; then
    printf 'Installed executable path cannot be represented by a desktop entry: %s\n' "$target_binary" >&2
    exit 1
  fi
  data_home="${XDG_DATA_HOME:-$HOME/.local/share}"
  if [[ "$data_home" != /* ]]; then
    printf 'XDG application data directory must be absolute: %s\n' "$data_home" >&2
    exit 1
  fi
  desktop_file="$data_home/applications/blazeai.desktop"
fi

temp_binary=""
trap 'if [[ -n "$temp_binary" ]]; then rm -f -- "$temp_binary"; fi' EXIT
mkdir -p -- "$bin_dir"
temp_binary="$(mktemp "$bin_dir/.blazeai.XXXXXX")"
cp -- "$source_binary" "$temp_binary"
chmod 0755 -- "$temp_binary"
# Same-directory rename supports upgrading a binary that is currently running.
mv -fT -- "$temp_binary" "$target_binary"
temp_binary=""
if [[ ! -L "$alias_link" ]]; then
  ln -s -- blazeai "$alias_link"
fi

if "$configure_path"; then
  if [[ -f "$rc_file" ]]; then
    rc_backup="$(mktemp -t blazeai-shell-backup.XXXXXX)"
    cp -p -- "$rc_file" "$rc_backup"
    printf 'Shell configuration backup: %s\n' "$rc_backup"
  fi
  printf '\n%s\n' "$path_block" >> "$rc_file"
  printf 'PATH configured in %s\n' "$rc_file"
fi

if "$desktop"; then
  # Exec quoting is decoded after desktop-string escapes, requiring both layers.
  exec_value="${target_binary//\\/\\\\}"
  exec_value="${exec_value//\"/\\\"}"
  exec_value="${exec_value//\$/\\\$}"
  exec_value="${exec_value//\`/\\\`}"
  exec_value="${exec_value//\\/\\\\}"
  exec_value="${exec_value//$'\t'/\\t}"
  path_value="${HOME//\\/\\\\}"
  path_value="${path_value// /\\s}"
  path_value="${path_value//$'\t'/\\t}"
  mkdir -p -- "$data_home/applications"
  printf '%s\n' \
    '[Desktop Entry]' \
    'Type=Application' \
    'Name=BlazeAI' \
    'Comment=Run BlazeAI in a terminal' \
    "Exec=\"$exec_value\"" \
    "Path=$path_value" \
    'Terminal=true' \
    'Categories=Utility;' > "$desktop_file"
  chmod 0644 -- "$desktop_file"
  printf 'Launcher installed: %s\n' "$desktop_file"
fi

printf 'BlazeAI installed: %s\nOpen a new terminal and run: blazeai (or blz)\n' "$target_binary"
