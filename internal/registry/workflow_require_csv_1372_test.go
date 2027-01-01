package registry

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1372 (missions design 10.28): a require_csv that could never hold, or
// that names a file outside the task, is refused when the workflow loads.
func TestWorkflowRequireCSV1372_RefusedAtLoad(t *testing.T) {
	load := func(stepType string, c WorkflowCSV) error {
		wf := &Workflow{ID: "wf", Entrypoint: "s", Steps: map[string]WorkflowStep{"s": {Type: stepType, Role: "r", Handler: "h", OnSuccess: "done", RequireCSV: []WorkflowCSV{c}}},
			Terminals: map[string]WorkflowTerminal{"done": {Status: "COMPLETED"}}}
		return wf.Validate("wf.md")
	}
	columns := []string{"name", "page"}
	require.NoError(t, load("agent", WorkflowCSV{File: "project/lists/entries.csv", Columns: columns, Filled: []string{"name"}}))
	for name, c := range map[string]WorkflowCSV{
		"no file":                      {Columns: columns},
		"an absolute file":             {File: "/etc/list.csv", Columns: columns},
		"a folder":                     {File: "project/", Columns: columns},
		"a file above":                 {File: "project/../list.csv", Columns: columns},
		"a pattern":                    {File: "project/*.csv", Columns: columns},
		"no columns":                   {File: "a.csv"},
		"an empty column":              {File: "a.csv", Columns: []string{"name", " "}},
		"a column twice":               {File: "a.csv", Columns: []string{"name", "name"}},
		"filled, not a column":         {File: "a.csv", Columns: columns, Filled: []string{"url"}},
		"kept by an optional column":   {File: "project/a.csv", Columns: columns, KeepLinesBy: "name"},
		"kept, not in the project":     {File: "a.csv", Columns: columns, Filled: columns, KeepLinesBy: "name"},
		"own columns, lines not kept":  {File: "project/a.csv", Columns: columns, OwnColumns: map[string]string{"page": ""}},
		"an own column that is none":   {File: "project/a.csv", Columns: columns, Filled: columns, KeepLinesBy: "name", OwnColumns: map[string]string{"status": "new"}},
		"a quote, lines not kept":      {File: "project/a.csv", Columns: columns, Filled: columns, Quote: &WorkflowCSVQuote{Text: "name", Page: "page", Checked: "name"}},
		"pages opened, lines not kept": {File: "project/a.csv", Columns: columns, Filled: columns, OpenedPage: "page"},
		"a page that may be empty":     {File: "project/a.csv", Columns: columns, Filled: []string{"name"}, KeepLinesBy: "name", OpenedPage: "page"},
		"a quote without its date":     {File: "project/a.csv", Columns: columns, Filled: columns, KeepLinesBy: "name", Quote: &WorkflowCSVQuote{Text: "name", Page: "page"}},
	} {
		require.ErrorContains(t, load("agent", c), "steps.s.require_csv", name)
	}
	require.ErrorContains(t, load("system", WorkflowCSV{File: "a.csv", Columns: columns}), "agent step")
}

// A misspelled option would leave the list unprotected without a word.
func TestWorkflowRequireCSV1372_AMisspelledOptionIsRefused(t *testing.T) {
	load := func(rule string) error {
		_, err := ParseWorkflowMarkdown([]byte("---\nworkflowId: wf\nentrypoint: s\nsteps:\n  s:\n    type: agent\n    role: r\n    prompt: p\n    on_success: done\n    require_csv:\n      - {file: project/a.csv, columns: [name, q, p, d], filled: [name, q, p, d], "+rule+"}\nterminals:\n  done: {status: COMPLETED}\n---\n"), "wf.md")
		return err
	}
	require.NoError(t, load("keep_lines_by: name, quote: {text: q, page: p, checked: d}"))
	require.ErrorContains(t, load("keep_line_by: name"), `"keep_line_by"`)
	require.ErrorContains(t, load("keep_lines_by: name, quote: {text: q, page: p, checked: d, check: d}"), `"check"`)
}

// The shipped workflow tells the agent the same columns that the daemon checks.
func TestShippedBuildList1372_ThePromptNamesTheCheckedColumns(t *testing.T) {
	wf := loadShippedWorkflows(t)["build-list"]
	require.NotNil(t, wf)
	check := wf.Steps["check"]
	require.Len(t, check.RequireCSV, 2)
	for _, c := range check.RequireCSV {
		require.Contains(t, check.Prompt, strings.TrimPrefix(c.File, "project/lists/"))
		require.Contains(t, check.Prompt, "\n"+strings.Join(c.Columns, ",")+"\n", c.File)
	}
	entries := check.RequireCSV[0]
	require.Subset(t, entries.Columns, []string{"quote", "conclusion", "of_use_until", "status"})
	require.Subset(t, entries.Filled, []string{"page", "quote", "conclusion"})
	require.Equal(t, []string{"name", "page", "reason", "date"}, check.RequireCSV[1].Filled)
	// 10.28.1: a job can lose no line, no word of the person, and no quote is
	// taken on trust.
	require.Equal(t, "name", entries.KeepLinesBy)
	require.Equal(t, "name", check.RequireCSV[1].KeepLinesBy)
	require.Equal(t, "page", check.RequireCSV[1].OpenedPage, "nothing is rejected without a look")
	require.Equal(t, map[string]string{"status": "new"}, entries.OwnColumns)
	require.Equal(t, &WorkflowCSVQuote{Text: "quote", Page: "page", Checked: "last_checked"}, entries.Quote)
}
