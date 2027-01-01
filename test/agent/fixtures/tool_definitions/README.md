# tool_definitions golden fixtures

Recorded 2026-09-03 against `images/vornik-agent/entrypoint.sh` at commit
`912a175b` — the last revision in which the tool registries and the tool
definitions were hand-written in the entrypoint — by

    test/agent/tool_definitions_golden_test.sh --record

Each file is `tool_definitions()`'s output for one cell of the environment ×
allowlist matrix the test describes, canonicalised with `jq -S`. They are the
behaviour-preservation spec for the refactor in
`https://docs.vornik.io` §6.

Re-record ONLY for a deliberate change to what a model is offered, in the same
commit as that change, and say so in the commit message. A re-record that
accompanies a refactor is the refactor changing behaviour.


2026-09-05 deliberate schema change: the six `*-full.json` cells now declare
grep.head_limit minimum 1 and describe that constraint. This accompanies the
runtime fix for non-positive limits in tool-dispatch design §11. All other
cells and all other schema fields remain unchanged.

2026-09-28 deliberate schema change: `tool_result_read` gains an optional
integer `offset` (minimum 0) and a description that says it pages. This
accompanies the fresh-tool-result context cap and paging in the tool-result
hygiene design (amendment 2026-09-28). 25 of 30 cells change — exactly the
ones that advertise `tool_result_read` — and only in that one definition.

2026-11-30 deliberate schema change (GitHub #965): `forge_add_labels` and
`forge_set_labels` gain an optional `sha` parameter, the commit an evidence
label such as `release:current` needs. Only the three `*-full.json` cells
change (24 lines); the new `forge_add_comment` and `forge_move_label` tools
are not in the fixtures' allowlists, so no cell advertises them.

2026-12-02 deliberate schema change (GitHub #982): `forge_list_issues`'s
`filter` declares `body_chars` (integer, 0 to 16384), so a grooming run can
list 30 issues without their full bodies. The cells that offer
`forge_list_issues` change by that one property; all other fields and cells
are unchanged.

2026-12-24 deliberate schema change (GitHub #1261): `forge_list_issues`'s
`filter` declares `unassigned` (boolean). Only the cells that offer
`forge_list_issues` change, by that one property.
