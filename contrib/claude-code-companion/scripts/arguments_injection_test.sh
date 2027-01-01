#!/usr/bin/env bash
# No text in a command's arguments can run as shell (GitHub #1723; security
# audit #1697).
#
# Claude Code puts $ARGUMENTS into a command's shell block as plain text, and a
# model may write the arguments. The four commands kept them in a here-document
# with a fixed end line, so an argument line equal to that end line closed it
# and bash ran the lines after it. Reproduced 2026-12-31 with Claude Code
# 2.1.358 and a copy of the block.
#
# Now the arguments are the last thing in the block, in a here-document whose
# end marker holds a line break: no single line can equal it, so everything up
# to the end of the block is data.
#
# Arguments that bring a block or an inline command of their own do not run
# either, but that is Claude Code's doing, not this form's: it writes "\!" for a
# "!" next to a backtick in the arguments. Tried by hand 2026-12-31 with Claude
# Code 2.1.358 (design 21, amendment #1723); this test cannot see it.
#
# Runs each command's real block, substituted as Claude Code does, with a
# python3 that prints the arguments file it gets.
#
# Run: bash contrib/claude-code-companion/scripts/arguments_injection_test.sh
# The hostile text and the inner shell's code must reach the shell unexpanded.
# shellcheck disable=SC2016
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0
pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1" >&2; fails=$((fails+1)); }

mkdir -p "$tmp/bin"
# The arguments file is the last argument; what the command would work with.
cat >"$tmp/bin/python3" <<'STUB'
#!/usr/bin/env bash
cat "${@: -1}" >"$SEEN"
STUB
chmod +x "$tmp/bin/python3"

# block <command> <arguments file>: the block as the shell gets it.
block() {
  python3 - "$here/../commands/$1.md" "$2" <<'PYEOF'
import re, sys
text = open(sys.argv[1], encoding="utf-8").read()
text = text.replace("$ARGUMENTS", open(sys.argv[2], encoding="utf-8").read())
# Claude Code's own rule for a shell block: up to the first closing fence.
print(re.search(r"```!\s*\n?([\s\S]*?)\n?```", text).group(1))
PYEOF
}

run() { # <shell>: runs $tmp/block.sh, leaves the arguments seen in $tmp/seen
  rm -f "$tmp/seen" "$tmp/ran"
  (cd "$tmp" && SEEN="$tmp/seen" RAN="$tmp/ran" TMPDIR="$tmp" PATH="$tmp/bin:$PATH" \
    "$1" -c 'eval "$1" </dev/null' _ "$(cat "$tmp/block.sh")") >"$tmp/out" 2>&1
}

shells="bash"
command -v zsh >/dev/null && shells="$shells zsh"
examined=0
for f in "$here"/../commands/*.md; do
  # Only a command that puts its arguments inside a shell block.
  awk '/^```!$/{f=1; next} f&&/^```$/{exit} f' "$f" | grep -F "\$ARGUMENTS" >/dev/null || continue
  name="$(basename "$f" .md)"
  examined=$((examined+1))
  # Every line of the block itself that could be taken for an end line, each
  # followed by a command, then the closing brackets of the block's own code.
  {
    printf 'one `two` "three" $HOME $(touch "$RAN")\n'
    awk '/^```!$/{f=1; next} f&&/^```$/{exit} f' "$f" | grep -oE "[A-Z_]{4,}|^and no line.*|<<'.*" \
      | sed -E "s/^<<'//; s/'$//" | sort -u | while IFS= read -r line; do
        printf '%s\ntouch "$RAN"\n' "$line"
        printf "%s'\ntouch \"\$RAN\"\n" "$line"
      done
    # The end word is two lines; both together are data too (dash would take
    # them for the end, so the block refuses to run there).
    awk '/^} <<'"'"'/{f=1} f{print} f&&/'"'"'$/{exit}' "$f" | sed -E "s/^\} <<'//; s/'\$//"
    printf 'touch "$RAN"\nfi\n}\ntouch "$RAN"\nlast line'
  } >"$tmp/hostile"
  printf 'first `line`\n\n  second "line" with '"'"'quotes'"'"' and $(dollar)' >"$tmp/plain"
  for sh in $shells; do
    for kind in hostile plain; do
      block "$name" "$tmp/$kind" >"$tmp/block.sh"
      run "$sh"
      if [ -e "$tmp/ran" ]; then
        fail "/$name ($sh): a line of the $kind arguments ran as a command"
      elif [ "$(cat "$tmp/seen" 2>/dev/null)" != "$(cat "$tmp/$kind")" ]; then
        fail "/$name ($sh): the $kind arguments did not arrive unchanged: $(head -c 300 "$tmp/out")"
      else
        pass "/$name ($sh): the $kind arguments arrive unchanged and nothing runs"
      fi
    done
    # A line of three backticks still ends the block: the command must then do
    # nothing, not work with half of the arguments.
    printf 'half of it\n```\nthe rest' >"$tmp/cut"
    block "$name" "$tmp/cut" >"$tmp/block.sh"
    run "$sh"
    if [ -e "$tmp/seen" ]; then
      fail "/$name ($sh): worked with cut arguments: $(cat "$tmp/seen")"
    elif ! grep -q '^error: the arguments were cut' "$tmp/out"; then
      fail "/$name ($sh): cut arguments gave no error: $(cat "$tmp/out")"
    else
      pass "/$name ($sh): cut arguments are refused"
    fi
  done
done
[ "$examined" -ge 4 ] || fail "examined $examined command(s) with arguments in a shell block, want at least 4"

[ "$fails" -eq 0 ] || { echo "$fails case(s) failed" >&2; exit 1; }
echo "all cases passed ($examined commands; $shells)"
