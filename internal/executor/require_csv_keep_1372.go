package executor

// GitHub #1372 (missions design 10.28.1): what a job may not do to a table that
// a person relies on. In a trial a job left rejected.csv with its heading only,
// said that nothing was removed, and the check of the columns passed.

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/safepath"
)

const (
	csvNamesShown   = 3   // lost lines that a refusal names; the retry prompt is short
	csvNameCap      = 60  // characters of each
	toolResultFiles = 500 // tool results of one step that the page checks read
	// toolResultsReadCap is what they may hold together. The agent can write
	// there, and the words of the pages stay in memory during the check.
	toolResultsReadCap = 64 << 20
)

// csvLine is one line of a table, by column name. A line that is too short
// lacks its last columns.
type csvLine map[string]string

// csvAgainstBefore compares the files of the rules with keep_lines_by with what
// they were before the job. after has the lines of every file that can be read,
// sound those files whose form is right.
func (e *Executor) csvAgainstBefore(ctx context.Context, in *StepOutcome, after map[string][]csvLine, sound map[string]bool) (problems []string) {
	rules := slices.DeleteFunc(slices.Clone(in.Step.RequireCSV), func(r registry.WorkflowCSV) bool { return r.KeepLinesBy == "" })
	if len(rules) == 0 {
		return nil
	}
	before, base, problem := e.csvBefore(ctx, in, rules)
	if problem != "" { // never "nothing was lost" when nobody could look
		return []string{problem}
	}
	known := map[string]bool{} // the names in any of the files, before the job
	left := map[string]int{}   // lines of each name in all the files, after the job
	for _, r := range rules {
		for _, l := range after[r.File] {
			left[csvKey(l[r.KeepLinesBy])]++
		}
	}
	for _, r := range rules {
		var lost []string
		for _, l := range before[r.File] {
			key := csvKey(l[r.KeepLinesBy])
			known[key] = true
			if left[key]--; left[key] < 0 && key != "" { // an empty line is no line
				lost = append(lost, l[r.KeepLinesBy])
			}
		}
		if len(lost) > 0 {
			problems = append(problems, fmt.Sprintf("%s: %d line(s) from before the job are gone from every file: %s. Put them back; `git -C project show %.12s:%s` prints the file as it was",
				r.File, len(lost), csvNames(lost), base, strings.TrimPrefix(r.File, "project/")))
		}
	}
	var pages []fetchedPage
	var pagesErr error
	if slices.ContainsFunc(rules, func(r registry.WorkflowCSV) bool { return r.Quote != nil || r.OpenedPage != "" }) {
		if pages, pagesErr = fetchedPages(in.WorkspaceDir); pagesErr != nil {
			e.logger.Warn().Err(pagesErr).Str("step", in.StepID).Msg("require_csv: the pages that the step opened could not be read; new lines are refused")
		}
	}
	var unproved []string
	for _, r := range rules {
		if !sound[r.File] {
			continue // its form comes first
		}
		problems = append(problems, csvOwnProblems(r, before[r.File], after[r.File])...)
		if r.OpenedPage != "" {
			unproved = append(unproved, csvUnopened(r, known, after[r.File], pages)...)
		}
		if r.Quote != nil {
			unproved = append(unproved, csvQuotes(r, before[r.File], after[r.File], pages)...)
		}
	}
	if len(unproved) > 0 && errors.Is(pagesErr, errToolResultsTooLarge) {
		// The truth, not "was not opened".
		return append(problems, fmt.Sprintf("no page could be checked: %v. Open only the pages of the new lines", pagesErr))
	}
	return append(problems, unproved...)
}

// csvBefore reads the files as they were at the commit where the task's
// worktree started. A task with a project folder always has a worktree.
func (e *Executor) csvBefore(ctx context.Context, in *StepOutcome, rules []registry.WorkflowCSV) (before map[string][]csvLine, base, problem string) {
	root := projectRootFromWorktree(in.ProjectDir)
	err := errors.New("the task has no worktree")
	if root != "" && in.Task != nil {
		base, err = taskBaseCommit(ctx, root, in.Task.ID, taskBaseBranch(in.Task))
	}
	if err == nil && base == "" {
		err = errors.New("the task's branch has no starting commit")
	}
	before = map[string][]csvLine{}
	for _, r := range rules {
		var body []byte
		if err == nil {
			body, err = blobAt(ctx, in.ProjectDir, base, strings.TrimPrefix(r.File, "project/"))
		}
		if err != nil {
			e.logger.Warn().Err(err).Str("step", in.StepID).Str("file", r.File).Msg("require_csv: the file before the job could not be read; the step is refused")
			return nil, "", r.File + ": what it held before the job cannot be read"
		}
		lines, ok := csvLines(body, r.KeepLinesBy)
		if !ok {
			return nil, "", fmt.Sprintf("%s: before the job it was no table with a column %q, so nobody can tell what is lost. A person has to put it right", r.File, r.KeepLinesBy)
		}
		// Without its name nobody can follow a line.
		if slices.ContainsFunc(lines, func(l csvLine) bool {
			return l[r.KeepLinesBy] == "" && strings.Join(slices.Collect(maps.Values(l)), "") != ""
		}) {
			return nil, "", fmt.Sprintf("%s: before the job it had a line without a %s. A person has to write one there", r.File, r.KeepLinesBy)
		}
		before[r.File] = lines
	}
	return before, base, ""
}

// csvOwnProblems checks the columns that belong to a person. A line with the
// person's own word in one stays in the file, with that word.
func csvOwnProblems(r registry.WorkflowCSV, before, after []csvLine) (problems []string) {
	for _, column := range slices.Sorted(maps.Keys(r.OwnColumns)) {
		initial := r.OwnColumns[column]
		left := map[string][]string{} // the values of each name before the job
		for _, l := range before {
			key := csvKey(l[r.KeepLinesBy])
			left[key] = append(left[key], l[column])
		}
		var changed, gone []string
		for _, l := range after {
			key := csvKey(l[r.KeepLinesBy])
			was := initial
			if old := left[key]; len(old) > 0 {
				i := max(slices.Index(old, l[column]), 0)
				was, left[key] = old[i], slices.Delete(slices.Clone(old), i, i+1)
			}
			if l[column] != was && (l[column] != initial || was != "") {
				changed = append(changed, l[r.KeepLinesBy])
			}
		}
		for _, l := range before {
			if v := l[column]; v != "" && v != initial && slices.Contains(left[csvKey(l[r.KeepLinesBy])], v) {
				gone = append(gone, l[r.KeepLinesBy])
			}
		}
		if len(changed) > 0 {
			problems = append(problems, fmt.Sprintf("%s: %s belongs to a person, a new line has %q there and an old one keeps its value: %s", r.File, column, initial, csvNames(changed)))
		}
		if len(gone) > 0 {
			problems = append(problems, fmt.Sprintf("%s: a person wrote in %s of these lines, so they stay in this file: %s", r.File, column, csvNames(gone)))
		}
	}
	return problems
}

// csvQuotes checks each line that is new or newly checked: its page was opened
// in this step, and its quote stands on it.
func csvQuotes(r registry.WorkflowCSV, before, after []csvLine, pages []fetchedPage) (problems []string) {
	q := r.Quote
	same := func(a, b csvLine) bool {
		return a[q.Page] == b[q.Page] && a[q.Text] == b[q.Text] && a[q.Checked] == b[q.Checked]
	}
	var unopened, absent []string
	for _, l := range after {
		if slices.ContainsFunc(before, func(b csvLine) bool { return same(l, b) }) {
			continue
		}
		opened, found := false, false
		for _, p := range pages {
			if samePage(p.url, l[q.Page]) {
				opened = true
				found = found || (onlyWords(l[q.Text]) != "" && strings.Contains(p.words, onlyWords(l[q.Text])))
			}
		}
		switch {
		case !opened:
			unopened = append(unopened, l[r.KeepLinesBy])
		case !found:
			absent = append(absent, l[r.KeepLinesBy])
		}
	}
	if len(absent) > 0 {
		problems = append(problems, fmt.Sprintf("%s: the %s is not on the page that the line names: %s", r.File, q.Text, csvNames(absent)))
	}
	if len(unopened) > 0 {
		problems = append(problems, fmt.Sprintf("%s: the page was not opened in this run at the address in the line (after a redirect, write the last address): %s", r.File, csvNames(unopened)))
	}
	return problems
}

// csvUnopened finds the new names whose page was not opened in this step. A
// line that comes from another of the files is not new: a person may have
// asked to take off an entry whose page is dead.
func csvUnopened(r registry.WorkflowCSV, known map[string]bool, after []csvLine, pages []fetchedPage) []string {
	var unopened []string
	for _, l := range after {
		opened := slices.ContainsFunc(pages, func(p fetchedPage) bool { return samePage(p.url, l[r.OpenedPage]) })
		if !opened && !known[csvKey(l[r.KeepLinesBy])] {
			unopened = append(unopened, l[r.KeepLinesBy])
		}
	}
	if len(unopened) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s: the page was not opened in this run at the address in the line (after a redirect, write the last address): %s; open the page first, or leave the candidate out of both files", r.File, csvNames(unopened))}
}

// csvLines reads a table by its heading, as leniently as a person's
// spreadsheet needs: commas or semicolons, and lines of any length. ok is false
// when it has text but is no table with the column key.
func csvLines(body []byte, key string) (lines []csvLine, ok bool) {
	body = bytes.TrimPrefix(body, []byte("\ufeff"))
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, true
	}
	for _, comma := range ",;\t" {
		r := csv.NewReader(bytes.NewReader(body))
		r.Comma, r.FieldsPerRecord, r.LazyQuotes = comma, -1, true
		records, err := r.ReadAll()
		if err != nil || len(records) == 0 || !slices.Contains(records[0], key) {
			continue
		}
		for _, fields := range records[1:] {
			l := csvLine{}
			for i, column := range records[0] {
				if i < len(fields) {
					l[column] = strings.TrimSpace(fields[i])
				}
			}
			lines = append(lines, l)
		}
		return lines, true
	}
	return nil, false
}

// blobAt is the file rel of the commit, or nil when the commit has none.
func blobAt(ctx context.Context, dir, commit, rel string) ([]byte, error) {
	id, err := gitExec.output(ctx, "-C", dir, "rev-parse", "--verify", "--quiet", commit+":"+rel)
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) && exit.ExitCode() == 1 { // git's quiet "no such object"
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return gitExec.output(ctx, "-C", dir, "cat-file", "blob", strings.TrimSpace(string(id)))
}

func csvKey(name string) string { return strings.ToLower(strings.Join(strings.Fields(name), " ")) }

// csvNames lists a few names for a refusal. They come from a page once, so
// they are quoted and cut.
func csvNames(names []string) string {
	shown := make([]string, 0, csvNamesShown)
	for _, n := range names[:min(len(names), csvNamesShown)] {
		if r := []rune(n); len(r) > csvNameCap {
			n = string(r[:csvNameCap]) + "…"
		}
		shown = append(shown, fmt.Sprintf("%q", n))
	}
	out := strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// fetchedPage is one page that the step's agent opened, with its words only.
type fetchedPage struct{ url, words string }

var fetchedURL = regexp.MustCompile(`"final_url"\s*:\s*("(?:[^"\\]|\\.)*")`)

var errToolResultsTooLarge = fmt.Errorf("the tool results are larger than %d MB together", toolResultsReadCap>>20)

// fetchedPages reads the pages that the agent opened in this step from the
// results it keeps beside its workspace (.tool_results, tool-result hygiene
// design). A file counts when it has the form of a web_fetch answer, so the
// agent's own table with the quote is no page. The agent can write into that
// folder: this finds mistakes, and an agent that forges an answer passes
// (GitHub #1406). A page that did not open is left out.
func fetchedPages(workspaceDir string) (pages []fetchedPage, err error) {
	root, err := os.OpenRoot(workspaceDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".tool_results")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(toolResultFiles)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	total := 0
	for _, name := range names {
		f, _, err := safepath.OpenRegular(root, ".tool_results/"+name)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(f, csvReadCap))
		_ = f.Close()
		if total += len(body); total > toolResultsReadCap {
			return nil, errToolResultsTooLarge
		}
		if err != nil {
			continue
		}
		if p, ok := fetchedPageOf(body); ok {
			pages = append(pages, p)
		}
	}
	return pages, nil
}

// fetchedPageOf reads one web_fetch answer, {"status":200,"final_url":…,"body":…}.
// The agent may have put a note before it or cut its end.
func fetchedPageOf(result []byte) (fetchedPage, bool) {
	start := bytes.Index(result, []byte(`{"status":`))
	if start < 0 {
		return fetchedPage{}, false
	}
	result = result[start:]
	var status int
	if _, err := fmt.Sscanf(string(result[:min(len(result), 40)]), `{"status":%d`, &status); err != nil || status < 200 || status > 299 {
		return fetchedPage{}, false
	}
	at := fetchedURL.FindSubmatchIndex(result)
	if at == nil {
		return fetchedPage{}, false
	}
	var url string
	if json.Unmarshal(result[at[2]:at[3]], &url) != nil {
		return fetchedPage{}, false
	}
	_, body, found := bytes.Cut(result[at[1]:], []byte(`"body":"`))
	if !found {
		return fetchedPage{}, false
	}
	return fetchedPage{url: url, words: onlyWords(pageText(jsonText(body)))}, true
}

// jsonText decodes a JSON string up to its closing quote or, when it was cut,
// up to its last whole character.
func jsonText(raw []byte) string {
	end := len(raw)
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' {
			i++
		} else if raw[i] == '"' {
			end = i
			break
		}
	}
	var text string
	for cut := 0; cut <= 12 && cut <= end; cut++ { // an escape is at most 12 bytes long
		if json.Unmarshal(slices.Concat([]byte{'"'}, raw[:end-cut], []byte{'"'}), &text) == nil {
			return text
		}
	}
	return ""
}

// pageText is the text a reader sees: without tags, scripts and styles.
func pageText(page string) string {
	if !strings.Contains(page, "</") {
		return page
	}
	var b strings.Builder
	hidden := ""
	for z := html.NewTokenizer(strings.NewReader(page)); ; {
		switch kind := z.Next(); kind {
		case html.ErrorToken:
			return b.String()
		case html.StartTagToken, html.EndTagToken:
			tag, _ := z.TagName()
			if name := string(tag); kind == html.StartTagToken && (name == "script" || name == "style") {
				hidden = name
			} else if kind == html.EndTagToken && name == hidden {
				hidden = ""
			}
		case html.TextToken:
			if hidden == "" {
				b.Write(z.Text())
			}
		}
	}
}

// onlyWords keeps the letters and digits, so that line breaks, tags inside a
// sentence and curly quotes make no difference.
func onlyWords(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, html.UnescapeString(s))
}

// samePage compares two addresses without what does not name another page.
func samePage(a, b string) bool {
	plain := func(u string) string {
		u, _, _ = strings.Cut(strings.TrimSpace(u), "#")
		if _, rest, ok := strings.Cut(u, "://"); ok {
			u = rest
		}
		host, path, _ := strings.Cut(u, "/")
		return strings.TrimPrefix(strings.ToLower(host), "www.") + "/" + strings.TrimSuffix(path, "/")
	}
	return plain(a) == plain(b)
}
