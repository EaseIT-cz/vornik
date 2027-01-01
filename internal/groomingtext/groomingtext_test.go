package groomingtext

import (
	"reflect"
	"strings"
	"testing"
)

// GitHub #1336, found at production (task_20261224224808_dba0fc2ff09452ed):
// the reporter wrote "No work has shipped on this parked enhancement" on every
// issue, against its prompt, and on #275 it was wrong.
func TestDropNothingShipped_1336(t *testing.T) {
	const keep = "It waits on a customer."
	for _, claim := range []string{
		"No work has shipped on this parked enhancement.",
		"Nothing has shipped yet.",
		"Nothing shipped.",
		"No fix has landed on main.",
		"No code has been merged for this.",
		"None of the slices has been implemented.",
		"The fix has not shipped.",
		"The fix hasn't shipped yet!",
		"The fix hasn’t shipped yet.",
		"This is not yet implemented.",
		"The feature was never built.",
		"**No work has shipped** on this issue.",
		"As of 2026-12-24, nothing has been delivered.",
		"No fix yet.",
		"No work has been done.",
		"The bug has not been fixed.",
		"Work has not started.",
		"No shipped fix was found.",
		"The change is yet to ship.",
		"The second half remains unimplemented.",
		"No progress has been made.",
		"There is no fix on main.",
	} {
		if got, n := DropNothingShipped(claim + " " + keep); got != keep || n != 1 {
			t.Errorf("%q: got %q, %d removed", claim, got, n)
		}
		if got, n := DropNothingShipped(keep + "\n- " + claim + "\n- " + keep); got != keep+"\n- "+keep || n != 1 {
			t.Errorf("list %q: got %q, %d removed", claim, got, n)
		}
	}
	for _, fine := range []string{
		"The fix shipped in abc1234.",
		"Shipped in v2.8.0, and no work remains.",
		"No work remains and the fix has shipped.",
		"No open questions; the fix landed in abc1234.",
		`The checklist line "the export has not shipped" is still open.`,
		"The line `not implemented` in the table is out of date.",
		"- [ ] The export has not shipped",
		"> No work has shipped on this.",
		"Nobody has checked whether a fix has shipped.",
		"This run found no evidence that a fix shipped.",
		"It must not ship before the audit.",
		"It will not ship without a decision.",
		"The fix won't ship before the audit.",
		"The fix shouldn't ship until the audit.",
		"The pilot is not completed.",
		"The date is not fixed.",
		"The fix is merged but not released.",
		"It is no longer needed, because #12 shipped.",
		"It not only shipped, it was measured.",
		"No date to ship is set.",
		"Two of five checklist lines are open.",
		"",
	} {
		if got, n := DropNothingShipped(fine); got != fine || n != 0 {
			t.Errorf("%q must stay: got %q, %d removed", fine, got, n)
		}
	}
	if got, n := DropNothingShipped("Nothing has shipped.\n\nNo fix has landed."); got != "" || n != 2 {
		t.Errorf("nothing is left: got %q, %d", got, n)
	}
}

// What the word list misses, written down so that nobody reads "0 removed" as
// "no such claim": design, "What the sentence filter cannot catch".
func TestDropNothingShipped_KnownMisses_1336(t *testing.T) {
	for _, missed := range []string{
		"The work is still entirely ahead.",
		"Zatím nebylo nic dodáno.",
		`No work has "shipped" here.`,
		`"No work has shipped."`,
	} {
		if _, n := DropNothingShipped(missed); n != 0 {
			t.Errorf("%q is caught now: move it to the caught list and correct the design", missed)
		}
	}
}

// GitHub #1336: the log comment showed its first line twice.
func TestDropHeading_1336(t *testing.T) {
	for in, want := range map[string]string{
		"Vornik weekly grooming, 2026-12-24:\n\nListed 289.":     "Listed 289.",
		"Vornik weekly grooming, 2026-12-24: listed 289.":        "listed 289.",
		"**Vornik weekly grooming, 2026-12-24:**\n- Listed 289.": "- Listed 289.",
		"## Vornik weekly grooming, 2026-12-24\nListed 289.":     "Listed 289.",
		"Vornik weekly grooming, 2026-12-24:":                    "",
		"Listed 289.":                                            "Listed 289.",
		"The Vornik weekly grooming ran.":                        "The Vornik weekly grooming ran.",
		"  **Bold** start, no heading":                           "  **Bold** start, no heading",
		"Vornik weekly groomings are useful.":                    "Vornik weekly groomings are useful.",
	} {
		if got := DropHeading(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestFilterWorkingSet_1336(t *testing.T) {
	allowed := map[int]bool{12: true, 15: true}
	for name, tc := range map[string]struct {
		in, want string
		removed  []int
	}{
		"a section with a list": {
			"# Report\n## Close candidates\n- #99 shipped\n## Proposed working set\n1. #1275 (P1) taken\n   more about it\n2. #12 (P2), follows #1275\n## Customer lines\n- #98 jargon",
			"# Report\n## Close candidates\n- #99 shipped\n## Proposed working set\n2. #12 (P2), follows #1275\n## Customer lines\n- #98 jargon", []int{1275}},
		"a table": {
			"## Working set\n\n| issue | why |\n|---|---|\n| #12 | a |\n| #1275 | b |", "## Working set\n\n| issue | why |\n|---|---|\n| #12 | a |", []int{1275}},
		"a table after a line": {
			"Working set:\n\n| issue | why |\n|---|---|\n| #1275 | b |", "Working set:\n\n| issue | why |\n|---|---|", []int{1275}},
		"one line": {
			"Top of the working set: #12, #1291, #15.\nNot checked: #77.", "Not checked: #77.", []int{1291}},
		"a line, then a list": {
			"Top three of the proposed working set:\n\n- #1294 a\n- #15 b\n\nClone: abc", "Top three of the proposed working set:\n\n- #15 b\n\nClone: abc", []int{1294}},
		"numbered sections": {
			"4. **Proposed working set**:\n   - #12 a\n5. **Customer lines**: one\n   - #98 jargon", "4. **Proposed working set**:\n   - #12 a\n5. **Customer lines**: one\n   - #98 jargon", nil},
		"a link":          {"## Working set\n- [the bug](https://github.com/o/r/issues/1275)", "## Working set", []int{1275}},
		"a sub-heading":   {"## Working set\n### Bugs\n- #1275\n## Rest\n- #98", "## Working set\n### Bugs\n## Rest\n- #98", []int{1275}},
		"all on the list": {"## Working set\n- #12\n- #15", "## Working set\n- #12\n- #15", nil},
		"no working set":  {"Stale: #98 and #99.", "Stale: #98 and #99.", nil},
	} {
		got, removed := FilterWorkingSet(tc.in, allowed)
		if got != tc.want || !reflect.DeepEqual(removed, tc.removed) {
			t.Errorf("%s:\ngot  %q %v\nwant %q %v", name, got, removed, tc.want, tc.removed)
		}
	}
	if got, removed := FilterWorkingSet("## Working set\n- #12", nil); strings.Contains(got, "#12") || len(removed) != 1 {
		t.Errorf("with no candidate nothing passes: %q %v", got, removed)
	}
}
