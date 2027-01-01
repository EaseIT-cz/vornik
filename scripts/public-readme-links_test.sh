#!/usr/bin/env bash
# public-readme-links_test.sh: the links inside the public README lead somewhere.
# Found at: production, on the repository's main page (2026-12-26): "Quick start"
# and "Benchmarks" in its first line named headings that did not exist.
#
# Checks the README's own headings and the files it names. Not checked: web
# addresses, which need the network.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
readme="${1:-scripts/public-ce-templates/README.md}"
if [ ! -f "$readme" ]; then
  [ -f .goreleaser.enterprise.yaml ] && { echo "FAIL: $readme is missing in the Enterprise tree"; exit 1; }
  echo "public-readme-links_test: SKIP (no template: not the Enterprise tree)"; exit 0
fi
python3 -I - "$readme" <<'PY'
import os, re, sys
text = open(sys.argv[1], encoding="utf-8").read()
prose = re.sub(r"^```.*?^```", "", text, flags=re.S | re.M)
# GitHub's rule: lower case, punctuation gone, each space a hyphen. A dash
# between two spaces therefore leaves two hyphens.
slug = lambda h: re.sub(r"[^\w\- ]", "", h.strip().lower()).replace(" ", "-")
heads = {slug(h) for h in re.findall(r"^#{1,6} +(.+?) *$", prose, re.M)}
links = re.findall(r"\]\(([^)\s]+)", prose) + re.findall(r'(?:src|href)="([^"]+)"', prose)
anchors = [l[1:] for l in links if l.startswith("#")]
files = {l.split("#")[0] for l in links if not re.match(r"#|[a-z]+:", l)}
bad = [f"no heading for #{a}" for a in anchors if a not in heads]
bad += [f"no file {f}" for f in sorted(files) if not (os.path.exists(f) or os.path.exists(os.path.join("scripts/public-ce-templates", f)))]
parts = [l.split("#") for l in links if "#" in l and not re.match(r"#|[a-z]+:", l)]
for name, part in parts:
    if name in files and os.path.exists(name) and part not in {slug(h) for h in re.findall(r"^#{1,6} +(.+?) *$", open(name, encoding="utf-8").read(), re.M)}:
        bad.append(f"no heading for {name}#{part}")
if not anchors or not files:
    bad.append(f"examined {len(anchors)} anchors and {len(files)} files: the check reads nothing")
for b in bad:
    print("FAIL:", b)
if bad:
    sys.exit(1)
print(f"public-readme-links_test: OK ({len(anchors)} anchors, {len(files)} files, {len(parts)} sections of other pages)")
PY
