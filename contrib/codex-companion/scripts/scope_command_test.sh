#!/usr/bin/env bash
# GitHub #1294 (found at: review). A client without a session hook derives the
# repo scope by a command its skills and prompt give the model. The old text
# had the model read the clone address and strip "user@" by hand, so a
# credential in the address (https://user:token@host/...) entered the model's
# context and could become part of the scope. The command now prints the scope
# only. This test takes the command out of every text that carries it, for each
# client, and runs it on made-up addresses.
set -uo pipefail
contrib="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() { echo "FAIL - $1" >&2; fails=$((fails+1)); }

git -C "$tmp" init -q repo
jq -r .interface.defaultPrompt "$contrib/codex-companion/.codex-plugin/plugin.json" > "$tmp/prompt.txt"

texts=("$tmp/prompt.txt" "$contrib/claude-code-companion/skills/delegate/SKILL.md")
for dir in codex-companion/skills/ cursor-companion/skills/ opencode-companion/skills/vornik-; do
  texts+=("$contrib/${dir}delegate/SKILL.md" "$contrib/${dir}knowledge/SKILL.md")
done

checked=0
for text in "${texts[@]}"; do
  name="${text#"$contrib/"}"
  # From "git" to the quote that closes the sed script.
  grep -oE "git (-C <file's dir> )?config --get remote\.origin\.url \| sed -E '[^']*'" "$text" > "$tmp/commands"
  [ -s "$tmp/commands" ] || { fail "$name carries no scope command"; continue; }
  # Only the Claude Code skill may name the setting without the command: it
  # says there what the hook reads.
  if [[ "$name" != claude-code-companion/* ]] \
    && [ "$(grep -o 'remote\.origin\.url' "$text" | wc -l)" -ne "$(wc -l < "$tmp/commands")" ]; then
    fail "$name has the model read the clone address outside the scope command"
  fi
  while IFS= read -r command; do
    command="${command/<file\'s dir>/.}"
    while read -r url want; do
      git -C "$tmp/repo" config remote.origin.url "$url"
      got="$(cd "$tmp/repo" && bash -c "$command")"
      checked=$((checked+1))
      [ "$got" = "$want" ] || fail "$name: $url gave $got, want $want"
    done <<'CASES'
https://user:tok@git.example/o/r.git git.example/o/r
https://tok@git.example/o/r git.example/o/r
https://u:p@ss@git.example/o/r git.example/o/r
ssh://git@git.example/o/r.git git.example/o/r
git@git.example:o/r.git git.example/o/r
https://git.example/o/r@v2 git.example/o/r@v2
https://git.example/o/r.git git.example/o/r
CASES
  done < "$tmp/commands"
done
[ "$fails" -eq 0 ] || exit 1
echo "PASS: the scope command in ${#texts[@]} texts gives the scope without a credential ($checked runs)"
