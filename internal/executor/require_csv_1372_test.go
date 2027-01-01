package executor

// GitHub #1372 (missions design 10.28). In a real run of a list-building
// mission a model wrote a table with other columns than the prompt named, and
// left values with commas unquoted, and the task passed.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

var csvRule1372 = registry.WorkflowCSV{File: "project/lists/entries.csv", Columns: []string{"name", "page", "quote"}, Filled: []string{"name", "page"}}

func TestRequireCSV1372_WhatIsRefused(t *testing.T) {
	const head = "name,page,quote\n"
	for name, tc := range map[string]struct{ body, says string }{
		"good":                        {head + "A,https://a.example,\"one, two\"\n", ""},
		"only the column names":       {head, ""},
		"saved by a spreadsheet":      {"\ufeffname,page,quote\r\nA,https://a.example,\"two\r\nlines\"\r\n", ""},
		"a minus inside a value":      {head + "A,https://a.example,open - until May\n", ""},
		"empty":                       {"", "the first line must be exactly name,page,quote"},
		"other columns":               {"company,page,quote\nA,b,c\n", "the first line must be exactly name,page,quote"},
		"another order":               {"page,name,quote\n", "the first line must be exactly"},
		"semicolons":                  {"name;page;quote\n", "the first line must be exactly"},
		"a comma without quotes":      {head + "A,https://a.example,one, two\n", "line 2 has 4 fields, not 3"},
		"a field is missing":          {head + "A,b,c\nB,b\n", "line 3 has 2 fields, not 3"},
		"broken quoting":              {head + "A,b,say \"x\" now\n", "line 2 is not valid CSV"},
		"a field that must be filled": {head + "A, ,c\n", "line 2: page is empty"},
		"a formula":                   {head + "A,b,\"=HYPERLINK(1)\"\n", "line 2: quote begins with ="},
		"a formula with a plus":       {head + "+1,b,c\n", "line 2: name begins with +"},
		"a formula with a minus":      {head + "A,b,-1+2\n", "line 2: quote begins with -"},
		"a formula after a space":     {head + "A,b,\" @SUM(1)\"\n", "line 2: quote begins with @"},
	} {
		got := strings.Join(csvProblems([]byte(tc.body), csvRule1372), "; ")
		if tc.says == "" {
			require.Empty(t, got, name)
			continue
		}
		require.Contains(t, got, tc.says, name)
		require.NotContains(t, got, "HYPERLINK", "a refusal repeats no value of the file")
	}
	require.Len(t, csvProblems([]byte(head+strings.Repeat("A\n", 50)), csvRule1372), csvProblemsNamed)
}

// The file is read beneath the task's folder: a missing one, a link that leads
// out, and a directory are refused, and nothing outside is read.
func TestRequireCSV1372_ReadsOnlyBeneathTheFolder(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.csv")
	require.NoError(t, os.WriteFile(outside, []byte("name,page,quote\n"), 0o600))
	for name, tc := range map[string]struct {
		make func(path string) error
		says string
	}{
		"missing":     {func(string) error { return nil }, "is missing"},
		"a link":      {func(p string) error { return os.Symlink(outside, p) }, "cannot be read"},
		"a directory": {func(p string) error { return os.Mkdir(p, 0o700) }, "cannot be read"},
		"too large":   {func(p string) error { return os.WriteFile(p, make([]byte, csvReadCap+1), 0o600) }, "larger than 4 MB"},
		"a good one":  {func(p string) error { return os.WriteFile(p, []byte("name,page,quote\n"), 0o600) }, ""},
	} {
		project := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(project, "lists"), 0o700))
		require.NoError(t, tc.make(filepath.Join(project, "lists", "entries.csv")), name)
		v := (&Executor{}).csvFilesParticipant(context.Background(), &StepOutcome{StepID: "check", WorkspaceDir: t.TempDir(), ProjectDir: project,
			Step: &registry.WorkflowStep{RequireCSV: []registry.WorkflowCSV{csvRule1372}}})
		require.Equal(t, tc.says != "", v.Refused, name)
		require.Contains(t, v.Reason, tc.says, name)
		if v.Refused {
			require.True(t, strings.HasPrefix(v.Reason, `schema violation: CSV contract for step "check" not met: project/lists/entries.csv: `), v.Reason)
		}
	}
	require.False(t, (&Executor{}).csvFilesParticipant(context.Background(), &StepOutcome{Step: &registry.WorkflowStep{}}).Refused, "a step without the rule is not checked")
}

// The second run is told that a file is wrong, not that its JSON is.
func TestRequireCSV1372_TheSecondRunIsToldWhatToCorrect(t *testing.T) {
	err := errors.New(`schema violation: CSV contract for step "check" not met: project/lists/entries.csv: line 2 has 4 fields, not 3`)
	kind := classifyShapeFailure(err)
	require.Equal(t, shapeFailureCSV, kind)
	hint := buildShapeRetryHint(err, kind, nil, "", nil)
	require.Contains(t, hint, "line 2 has 4 fields, not 3")
	require.Contains(t, hint, "Keep every line")
	require.Contains(t, hint, "choose another sentence", "a copied sentence is not changed")
	require.Contains(t, hint, "a line that this job added", "in a trial \"keep every line\" made the second run keep the rejected line that the check refused")
	require.Contains(t, hint, "what the whole job added and took off", "in a trial the second run reported that nothing was removed")
	require.NotContains(t, hint, "never written")
	require.NotContains(t, hint, "required JSON object")
}
