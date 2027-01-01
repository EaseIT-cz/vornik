#!/usr/bin/env bash
# Self-test for ce-leak-scan.sh — proves the gate actually catches leaks, so a
# future regression that neuters the scanner (always-pass) is caught. Regression
# guard for the 2026-06-27 CE-export IP leak. Uses a throwaway denylist so it
# depends on no real operator token. Run by CI before the real export verify.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCAN="$HERE/ce-leak-scan.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

deny="$TMP/deny.txt"
printf '%s\n' '# throwaway denylist' 'secret-token-xyz' >"$deny"
export CE_DENYLIST="$deny"

pass=0
fail=0
expect() { # <desc> <want-rc> <got-rc>
  if [ "$2" -eq "$3" ]; then echo "  ok   $1"; pass=$((pass + 1)); else
    echo "  FAIL $1 (want rc=$2 got rc=$3)"; fail=$((fail + 1)); fi
}

# 1. Clean tree => pass.
clean="$TMP/clean"; mkdir -p "$clean/sub"; echo "nothing to see" >"$clean/sub/a.txt"
set +e; "$SCAN" "$clean" >/dev/null 2>&1; expect "clean tree passes" 0 $?; set -e

# 2. Planted token anywhere => fail.
dirty="$TMP/dirty"; mkdir -p "$dirty/sub"; echo "oops secret-token-xyz here" >"$dirty/sub/b.txt"
set +e; "$SCAN" "$dirty" >/dev/null 2>&1; expect "planted token fails" 1 $?; set -e

# 3. Shipped denylist file (even token-free content) => fail (it must be pruned).
shipped="$TMP/shipped"; mkdir -p "$shipped/scripts"; echo "x" >"$shipped/scripts/docs-ip-denylist.txt"
set +e; "$SCAN" "$shipped" >/dev/null 2>&1; expect "shipped denylist file fails" 1 $?; set -e

# 4. The EaseIT-cz org is public, its private repositories are not (EaseIT-cz
#    migration design §11 item 5, review 20261002-8004 F2). Run against the
#    REAL denylist: a public CE link passes; the private repos' paths fail,
#    lowercase included, since the match is case-insensitive and the leaked
#    shape in image or config context is usually lowercase.
real_deny="$(cd "$(dirname "$0")" && pwd)/docs-ip-denylist.txt"
org_case() {
  local name="$1" text="$2" want="$3" d
  d="$(mktemp -d)"; printf '%s\n' "$text" >"$d/README.md"
  set +e; CE_DENYLIST="$real_deny" "$SCAN" "$d" >/dev/null 2>&1; expect "$name" "$want" $?; set -e
  rm -rf "$d"
}
# The private names are assembled from parts: written out whole, this file
# would itself trip the leak scan on the exported tree, and the export's
# rebrand would rewrite the Enterprise one into the public name (the CE
# export verify failed on both, 2026-10-02). The denylist is pruned from the
# public tree, so there the case has nothing to run against and says so.
org="EaseIT-cz"; ent="vornik-""enterprise"; infra="vornik-""infra"
if [ -f "$real_deny" ]; then
  org_case "a public EaseIT-cz/vornik link passes" "see https://github.com/$org/vornik/releases" 0
  org_case "the private Enterprise repo path fails" "see https://github.com/$org/$ent" 1
  org_case "the private Enterprise repo path fails in lowercase" "ghcr.io/easeit-cz/$ent:x" 1
  org_case "the private infrastructure repo path fails" "$org/$infra lambda" 1
else
  echo "skip - the org cases: the denylist is not in this tree (it is pruned from the public export)"
fi

# 5. "allow:" entries (operator rule 2026-10-16): the published author address
#    may stand, any other host under the same private domain still fails, and
#    the mask does not clear a line that also carries a denied host. Throwaway
#    tokens only: this self-test ships in the public export.
adeny="$TMP/allow-deny.txt"
printf '%s\n' 'corp.example' 'allow:author@corp.example' >"$adeny"
allow_case() {
  local name="$1" text="$2" want="$3" d
  d="$(mktemp -d)"; printf '%s\n' "$text" >"$d/NOTES.md"
  set +e; CE_DENYLIST="$adeny" "$SCAN" "$d" >/dev/null 2>&1; expect "$name" "$want" $?; set -e
  rm -rf "$d"
}
allow_case "the allowed author address passes" "Contact author@corp.example" 0
allow_case "the allowed address passes in any case" "Contact AUTHOR@Corp.Example" 0
allow_case "another host under the domain fails" "url: https://mcp.corp.example/mcp" 1
allow_case "the mask does not clear a line with a denied host" "author@corp.example runs mcp.corp.example" 1

# 6. The clean line publishes its denominator: how many files were examined,
#    not only how many leaks were found (tenets §4).
den="$TMP/den"; mkdir -p "$den/a" "$den/b"; echo x >"$den/a/1.txt"; echo y >"$den/b/2.txt"; echo z >"$den/3.txt"
set +e; out="$("$SCAN" "$den" 2>&1)"; set -e
case "$out" in *"3 files examined"*) rc=0 ;; *) rc=1 ;; esac
expect "clean output names the files examined (got: $out)" 0 "$rc"

# 6b. GitHub #1733 (audit #1697): a token in a binary file or in a file name
#     was not seen, and the binary file was counted as examined.
name_case() { # <desc> <dir> <want-rc>
  set +e; out="$(CE_DENYLIST="$adeny" "$SCAN" "$2" 2>&1)"; expect "$1 (got: $out)" "$3" $?; set -e
}
bin="$TMP/bin"; mkdir -p "$bin"; printf 'PNG\000\001mcp.corp.example\000' >"$bin/logo.png"
name_case "a token inside a binary file fails" "$bin" 1
nam="$TMP/nam"; mkdir -p "$nam/docs"; echo x >"$nam/https://docs.vornik.io"
name_case "a token in a file name fails" "$nam" 1
nam2="$TMP/nam2"; mkdir -p "$nam2/corp.example"; echo x >"$nam2/corp.example/a.md"
name_case "a token in a folder name fails" "$nam2" 1
nam3="$TMP/nam3"; mkdir -p "$nam3"; echo x >"$nam3/author@corp.example.md"; printf 'a\000b' >"$nam3/x.bin"
name_case "an allowed name passes" "$nam3" 0
case "$out" in *"2 files examined"*"1 of them binary"*) rc=0 ;; *) rc=1 ;; esac
expect "the clean line counts the binary files (got: $out)" 0 "$rc"

# 7. A file under configs/ ships only when scripts/ce-config-files.txt names it,
#    whatever it is called. Found at: production (GitHub #1352, 2026-12-25: an
#    operator's trading workflows and strategy were public since 2026-09; a rule
#    on their file names would miss the same text under another name).
cfg="$TMP/cfg"; mkdir -p "$cfg/configs/workflows"; echo x >"$cfg/configs/workflows/known.md"
list="$TMP/config-files.txt"; printf '%s\n' '# throwaway list' 'configs/workflows/known.md' >"$list"
config_case() { # <desc> <want-rc>
  set +e; CE_CONFIG_LIST="$list" "$SCAN" "$cfg" >"$TMP/out" 2>&1; expect "$1" "$2" $?; set -e
}
config_case "a listed config file passes" 0
echo x >"$cfg/configs/workflows/swing-plan.md"
config_case "a config file that is not listed fails" 1
set +e; grep -q "configs/workflows/swing-plan.md" "$TMP/out"; expect "the refused file is named" 0 $?; set -e
rm "$cfg/configs/workflows/swing-plan.md"; printf '%s\n' 'configs/workflows/known' >"$list"
config_case "a part of a name does not count as listed" 1
rm "$list"
config_case "a missing list is an error, not a clean scan" 2

echo "ce-leak-scan self-test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
