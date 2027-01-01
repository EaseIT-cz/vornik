package forge

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	forgeapi "vornik.io/vornik/internal/forge"
)

// The draft of a mission's task (GitHub #1260; missions design 10.15).

const maxQuotedIssue = 600 // characters

// missionBranch is the task's own branch: two tasks for one issue never meet. A
// round has the branch of the draft it works on.
func missionBranch(j forgeapi.ForgeJob, taskID string) string {
	if j.IsRound() {
		return j.Branch
	}
	return fmt.Sprintf("mission/issue-%d-%s", j.Number, taskID[max(0, len(taskID)-8):])
}

// missionBody refers to the issue and never closes it. A stranger wrote the
// issue's text, so it stands in a code block it cannot end: no reference, no
// mention and no picture in it works.
func missionBody(j forgeapi.ForgeJob) string {
	if j.IsRound() {
		return forgeapi.RoundMarker + "\n_A Vornik mission worked on the open comments and failed checks here and pushed the result. Read the change before you merge it._"
	}
	b := fmt.Sprintf("Refs #%d.\n\n", j.Number)
	if text := []rune(strings.TrimSpace(j.Body)); len(text) > 0 {
		if len(text) > maxQuotedIssue {
			text = append(text[:maxQuotedIssue:maxQuotedIssue], '…')
		}
		fence := "```"
		for strings.Contains(string(text), fence) {
			fence += "`"
		}
		b += "The issue says:\n\n" + fence + "text\n" + string(text) + "\n" + fence + "\n\n"
	}
	return b + "_Opened by a Vornik mission. Read the change before you merge it._"
}

// automationPaths are the files and folders that decide what the repository's
// automation runs.
func automationPaths(ctx context.Context, provider forgeapi.ForgeProvider, repo string) ([]string, error) {
	if r, ok := provider.(forgeapi.AutomationReader); ok {
		return r.AutomationPaths(ctx, repo)
	}
	return []string{".github"}, nil
}

// workflowPaths are the changed files that are one of guarded or under it, also
// when a folder became a file or a link, that sha changes since the commit from.
// A moved file counts at both places.
func workflowPaths(ctx context.Context, gitDir, from, sha string, guarded []string) ([]string, error) {
	out, err := gitOutput(ctx, gitDir, "diff", "--name-only", "--no-renames", "-z", from+"..."+sha)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, p := range strings.Split(string(out), "\x00") {
		low := strings.ToLower(p)
		if slices.ContainsFunc(guarded, func(g string) bool {
			g = strings.ToLower(path.Clean(g))
			return low == g || strings.HasPrefix(low, g+"/") || (low != "" && strings.HasPrefix(g, low+"/"))
		}) {
			found = append(found, p)
		}
	}
	return found, nil
}
