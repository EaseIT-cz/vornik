package groomingtext

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	// CheckStepID is the workflow step that runs grooming.check_ledger.
	CheckStepID = "check"
	// CandidatesKey is its result's list of the issues the working set may name.
	CandidatesKey = "working_set_candidates"
)

// Candidates reads the list from an execution's step results. ok is false when
// no check step wrote one; an empty list is a list, and allows no issue.
func Candidates(stepResults map[string]json.RawMessage) (allowed map[int]bool, ok bool) {
	var result map[string]json.RawMessage
	var issues []int
	if json.Unmarshal(stepResults[CheckStepID], &result) != nil ||
		json.Unmarshal(result[CandidatesKey], &issues) != nil || issues == nil {
		return nil, false
	}
	allowed = map[int]bool{}
	for _, n := range issues {
		allowed[n] = true
	}
	return allowed, true
}

// IssueList writes issues as "#1, #2", or "none".
func IssueList(issues []int) string {
	if len(issues) == 0 {
		return "none"
	}
	refs := make([]string, len(issues))
	for i, n := range issues {
		refs[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(refs, ", ")
}

var (
	workingSet = regexp.MustCompile(`(?i)\bworking[ -]set\b`)
	heading    = regexp.MustCompile(`^(#{1,6})\s`)
	listItem   = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s`)
	tableRow   = regexp.MustCompile(`^\s*\|`)
	issueRef   = regexp.MustCompile(`(?:#|/issues/)(\d+)\b`)
)

func isEntry(line string) bool { return listItem.MatchString(line) || tableRow.MatchString(line) }

func isIndented(line string) bool {
	return strings.HasPrefix(line, " ") && strings.TrimSpace(line) != ""
}

// inWorkingSet marks the lines that belong to a working set: those under a
// heading that says so, up to the next heading of its level, and a line that
// says so with the list or table right after it. A list that never uses the
// words is not seen.
func inWorkingSet(lines []string) []bool {
	out := make([]bool, len(lines))
	level := 0      // the working set heading's level; 0 outside one
	inList := false // in the list after a line that names the working set
	for i, line := range lines {
		if m := heading.FindStringSubmatch(line); m != nil {
			inList = false
			if level == 0 || len(m[1]) <= level {
				level = 0
				if workingSet.MatchString(line) {
					level = len(m[1])
				}
			}
		}
		switch {
		case workingSet.MatchString(line):
			inList = true
		case listItem.MatchString(line) && !issueRef.MatchString(line):
			inList = false // the next section, such as "5. Customer lines"
		case !isEntry(line) && !isIndented(line) && strings.TrimSpace(line) != "":
			inList = false
		}
		out[i] = level > 0 || inList
	}
	return out
}

// FilterWorkingSet takes out of text the working set lines that name an issue
// allowed does not hold, and returns the rest with those issues. An entry (a
// list item or a table row) is judged by the first issue it names, since its
// reason may cite others, and goes with its indented lines; any other line is
// judged by every issue it names.
func FilterWorkingSet(text string, allowed map[int]bool) (string, []int) {
	lines := strings.Split(text, "\n")
	inSet := inWorkingSet(lines)
	var out []string
	var removed []int
	dropping := false
	for i, line := range lines {
		names := workingSet.MatchString(line)
		if dropping && isIndented(line) && !isEntry(line) && !names {
			continue
		}
		dropping = false
		if inSet[i] {
			wrong := notAllowed(line, isEntry(line) && !names, allowed)
			removed = append(removed, wrong...)
			dropping = len(wrong) > 0
		}
		if !dropping {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n"), removed
}

// notAllowed are the issues a line names outside allowed; firstOnly reads only
// the first one it names.
func notAllowed(line string, firstOnly bool, allowed map[int]bool) []int {
	var out []int
	for _, ref := range issueRef.FindAllStringSubmatch(line, -1) {
		if n, err := strconv.Atoi(ref[1]); err != nil || !allowed[n] {
			out = append(out, n)
		}
		if firstOnly {
			break
		}
	}
	return out
}
