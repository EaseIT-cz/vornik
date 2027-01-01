package report

import (
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The links of the public repository that the chat hands out (GitHub #1819;
// 2026-07-25-vornik-report-design.md section 14).
const (
	repoURL = "https://github.com/" + IssueRepo
	// ContributingURL is the guide for a person who wants to send a fix.
	ContributingURL = repoURL + "/blob/main/docs/public/contributing.md"
	// PullRequestURL is where a pull request begins.
	PullRequestURL = repoURL + "/compare"
)

// The kinds of a report.
const (
	KindBug     = "bug"
	KindFeature = "feature"
	KindFix     = "fix"
)

// Draft is a report that a person can send: nothing has been sent.
type Draft struct {
	IssueURL  string
	SearchURL string // similar public issues; "" when the text has no word to search
	Body      string // what IssueURL carries, anonymised
}

// The form of a kind, and its fields that the link fills in. A test compares
// them with .github/ISSUE_TEMPLATE.
const (
	bugForm, bugTextField, bugVersionField = "bug_report.yml", "what_happened", "version"
	featureForm, featureTextField          = "feature_request.yml", "problem"
)

// FormURL opens the public form of a kind with title, version and the ALREADY
// anonymised body filled in.
func FormURL(kind, title, version, body string) string {
	return fitURL(body, func(body string) string {
		q := url.Values{"title": {title}}
		if kind == KindFeature {
			q.Set("template", featureForm)
			q.Set(featureTextField, body)
		} else {
			q.Set("template", bugForm)
			q.Set(bugVersionField, version)
			q.Set(bugTextField, body)
		}
		return repoURL + "/issues/new?" + q.Encode()
	})
}

// fitURL cuts the body, at a character, until the link is short enough.
func fitURL(body string, link func(body string) string) string {
	if u := link(body); len(u) <= urlMaxBytes {
		return u
	}
	const note = "\n\n_(diagnostics truncated — attach the redacted bundle for the full context)_"
	for len(body) > 0 {
		body = body[:len(body)*9/10]
		for len(body) > 0 && !utf8.ValidString(body) {
			body = body[:len(body)-1]
		}
		if u := link(body + note); len(u) <= urlMaxBytes {
			return u
		}
	}
	return link(strings.TrimSpace(note))
}

const searchWords = 3

// fillers say nothing about what a report is about.
var fillers = []string{"vornik", "could", "would", "should"}

// SearchURL looks for similar public issues by the longest words of an ALREADY
// anonymised text: three at most, because GitHub finds only what has them all.
func SearchURL(text string) string {
	words := strings.FieldsFunc(rePlaceholder.ReplaceAllString(text, " "), unicode.IsSpace)
	var plain []string
	for _, w := range words {
		w = strings.ToLower(strings.TrimFunc(w, unicode.IsPunct))
		if utf8.RuneCountInString(w) > 4 && !slices.Contains(fillers, w) && strings.IndexFunc(w, func(r rune) bool { return !unicode.IsLetter(r) }) < 0 && !slices.Contains(plain, w) {
			plain = append(plain, w)
		}
	}
	slices.SortStableFunc(plain, func(a, b string) int { return utf8.RuneCountInString(b) - utf8.RuneCountInString(a) })
	if len(plain) == 0 {
		return ""
	}
	q := url.Values{"q": {"is:issue " + strings.Join(plain[:min(searchWords, len(plain))], " ")}}
	return repoURL + "/issues?" + q.Encode()
}
