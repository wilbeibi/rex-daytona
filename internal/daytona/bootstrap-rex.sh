#!/bin/sh
# Idempotent bootstrap for Rex Server and cloud prompt inside a Daytona v2 Linux sandbox.
set -eu

CHANNEL="${REX_CHANNEL:-stable}"
SANDBOX_NAME="${REX_SANDBOX_NAME:-}"
export PATH="$HOME/.local/bin:/usr/local/bin:$PATH"

if ! command -v rex >/dev/null 2>&1; then
  if [ "$(id -u)" -eq 0 ]; then
    curl -fsSL https://pkgs.superlogical.com/rex/install.sh | sh -s -- --tarball --channel "$CHANNEL"
  else
    curl -fsSL https://pkgs.superlogical.com/rex/install.sh | sh -s -- --user --channel "$CHANNEL"
  fi
fi

# Ensure non-login SSH shells can always find rex.
if [ -x "$HOME/.local/bin/rex" ] && [ ! -e /usr/local/bin/rex ] && [ -w /usr/local/bin ]; then
  ln -sf "$HOME/.local/bin/rex" /usr/local/bin/rex
fi

# Set a subtle cloud prompt identity only if not already configured or customized.
if [ -n "$SANDBOX_NAME" ]; then
  BASHRC="$HOME/.bashrc"
  PROFILE="$HOME/.profile"
  if [ ! -f "$BASHRC" ] || ! grep -q '# rex-daytona prompt' "$BASHRC" 2>/dev/null; then
    if [ ! -f "$BASHRC" ] || ! grep -q '^[[:space:]]*PS1=' "$BASHRC" 2>/dev/null; then
      printf '\n# rex-daytona prompt\nPS1="daytona:%s \\w \\$ "\n' "$SANDBOX_NAME" >> "$BASHRC"
    fi
  fi
  if [ ! -f "$PROFILE" ]; then
    printf 'if [ -f "$HOME/.bashrc" ]; then . "$HOME/.bashrc"; fi\n' > "$PROFILE"
  fi
fi

rex server start --json
