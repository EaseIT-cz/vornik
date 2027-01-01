package executor

// GitHub #1372 (missions design 10.28): the columns of a CSV file that an agent
// step keeps are checked by the daemon, not by a model.

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"vornik.io/vornik/internal/pipeline"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/safepath"
)

const (
	csvReadCap       = 4 << 20
	csvProblemsNamed = 5 // a refusal names so many for each file; the retry prompt is short
)

// csvFilesParticipant refuses a step whose require_csv files are not as declared.
func (e *Executor) csvFilesParticipant(ctx context.Context, in *StepOutcome) pipeline.Verdict {
	if in == nil || in.Step == nil {
		return pipeline.Verdict{}
	}
	var problems []string
	files, sound := map[string][]csvLine{}, map[string]bool{}
	for _, rule := range in.Step.RequireCSV {
		body, problem, err := readContractCSV(in.WorkspaceDir, in.ProjectDir, rule.File)
		if err != nil { // the agent gets the short reason, the operator the cause
			e.logger.Warn().Err(err).Str("step", in.StepID).Str("file", rule.File).Msg("require_csv: the file could not be read; the step is refused")
		}
		found := []string{problem}
		if problem == "" {
			found = csvProblems(body, rule)
			files[rule.File], _ = csvLines(body, rule.Columns[0])
		}
		sound[rule.File] = len(found) == 0
		if len(found) > 0 {
			problems = append(problems, rule.File+": "+strings.Join(found, "; "))
		}
	}
	// Lost lines first: the second run gets the beginning of the text.
	problems = append(e.csvAgainstBefore(ctx, in, files, sound), problems...)
	if len(problems) == 0 {
		return pipeline.Verdict{}
	}
	return pipeline.Verdict{Refused: true, Reason: fmt.Sprintf(
		"schema violation: CSV contract for step %q not met: %s", in.StepID, strings.Join(problems, ". "))}
}

// readContractCSV reads the file beneath the task's folders, or says why not.
func readContractCSV(workspaceDir, projectDir, file string) (body []byte, problem string, cause error) {
	dir, rel := contractRoot(workspaceDir, projectDir, file)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "cannot be read", err
	}
	defer func() { _ = root.Close() }()
	f, _, err := safepath.OpenRegular(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "is missing", nil
	}
	if err != nil {
		return nil, "cannot be read", err
	}
	defer func() { _ = f.Close() }()
	body, err = io.ReadAll(io.LimitReader(f, csvReadCap+1))
	if err != nil {
		return nil, "cannot be read", err
	}
	if len(body) > csvReadCap {
		return nil, "is larger than 4 MB", nil
	}
	return body, "", nil
}

// csvProblems lists what the rule finds wrong, by line and column and never
// with the value: it may be text of a foreign page.
func csvProblems(body []byte, rule registry.WorkflowCSV) (problems []string) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte("\ufeff"))))
	r.FieldsPerRecord = -1 // counted below, to name every such line
	head, err := r.Read()
	if err != nil || !slices.Equal(head, rule.Columns) {
		return []string{"the first line must be exactly " + strings.Join(rule.Columns, ",")}
	}
	for len(problems) < csvProblemsNamed {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		var broken *csv.ParseError
		if errors.As(err, &broken) { // what follows cannot be read reliably
			return append(problems, fmt.Sprintf("line %d is not valid CSV", broken.StartLine))
		}
		line, _ := r.FieldPos(0)
		if len(fields) != len(rule.Columns) {
			problems = append(problems, fmt.Sprintf("line %d has %d fields, not %d", line, len(fields), len(rule.Columns)))
			continue
		}
		if p := csvFieldProblem(fields, rule); p != "" {
			problems = append(problems, fmt.Sprintf("line %d: %s", line, p))
		}
	}
	return problems
}

// csvFieldProblem is the first thing wrong with a line's values. A spreadsheet
// runs a value that begins with one of four signs as a formula, and these
// values come from foreign pages.
func csvFieldProblem(fields []string, rule registry.WorkflowCSV) string {
	for i, value := range fields {
		value = strings.TrimSpace(value)
		if value == "" {
			if slices.Contains(rule.Filled, rule.Columns[i]) {
				return rule.Columns[i] + " is empty"
			}
			continue
		}
		if strings.ContainsRune("=+-@", rune(value[0])) {
			return fmt.Sprintf("%s begins with %c", rule.Columns[i], value[0])
		}
	}
	return ""
}
