package service

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"

	"vornik.io/vornik/internal/report"
	"vornik.io/vornik/internal/version"
)

// problemReportBuilder backs the report_problem dispatcher tool, so a customer can file
// an anonymised bug report from Slack, Telegram or email instead of needing shell access
// to the host.
//
// OPERATOR REQUEST 2026-07-30: "customers expect to be able to submit the bug report via
// the chat channels". `vornikctl report` has done this from a terminal since it shipped;
// a customer talking to the bot had no way in.
//
// It reuses internal/report verbatim — the same two-tier anonymisation (secret redaction
// plus hostname / path / IP / email scrubbing) and the same prefilled-issue-URL output
// that the CLI produces. Reusing rather than reimplementing is the point: the scrubber is
// the security control, and a second copy would drift from it.
type problemReportBuilder struct {
	version   string
	edition   string
	buildDate string
	// daemonUp is always true here, unlike the CLI's offline path: this code only runs
	// inside a live daemon answering a chat turn.
	hostname func() (string, error)
}

// SECURITY INVARIANT — this path COLLECTS NOTHING (operator decision 2026-08-03).
//
// A chat-triggered report carries the build identity and the reporter's own words,
// full stop. It deliberately does NOT run the doctor and does NOT tail the journal,
// even though both would make the report more actionable, because both spawn
// processes on the daemon host (the doctor sweep invokes podman; the tail invokes
// journalctl) and this path is reachable by anyone who can send the bot a message.
// Vornik is a security-first product: the operator's ruling is that even a remote
// possibility of RCE or DoS via a chat-reachable collector is unacceptable, and the
// mitigations that were drafted for it — constant argv, no shell, a collection
// cooldown — reduce the risk without eliminating the class.
//
// Diagnostics reach a report the ONLY way they safely can: an operator runs
// `vornikctl report` / `vornikctl support-report` deliberately, in their own shell,
// under their own privileges, and attaches the result after reading it. The chat
// tool tells the reporter exactly how (report.BundleGuidance).
//
// Do not add a collector here. If a future report needs richer chat-side evidence,
// it must come from data the daemon ALREADY holds in memory or in the database —
// never from executing a program.

// Edition implements dispatcher.ProblemReportBuilder. The chat tool needs it so
// the bundle guidance never names `vornikctl support-report` — an Enterprise-only
// command — to a Community reporter.
func (b *problemReportBuilder) Edition() string {
	if b == nil {
		return version.DefaultEdition
	}
	return b.edition
}

// BuildProblemReport is the bug report behind the companion verb: the review URL and
// the anonymised body. Like BuildReport it does NOT submit: the body goes to a PUBLIC
// repository and anonymisation cannot prove the user's own words are free of a customer
// name, so the human presses submit. Same gate as the CLI and the report-problem skill.
func (b *problemReportBuilder) BuildProblemReport(ctx context.Context, symptom string) (string, string, error) {
	body, _, err := b.anonymised(symptom)
	if err != nil {
		return "", "", err
	}
	return report.IssueURL(report.Title(b.edition, "problem report from chat"), body), body, nil
}

// BuildReport implements dispatcher.ProblemReportBuilder (GitHub #1819).
func (b *problemReportBuilder) BuildReport(_ context.Context, kind, text string) (report.Draft, error) {
	body, own, err := b.anonymised(text)
	if err != nil {
		return report.Draft{}, err
	}
	title := "problem report from chat"
	if kind == report.KindFeature {
		title = "feature request from chat"
		body = fmt.Sprintf("%s\n\n_From a chat with Vornik %s (%s)._\n", own, b.version, report.EditionLabel(b.edition))
	}
	return report.Draft{
		IssueURL:  report.FormURL(kind, report.Title(b.edition, title), b.version, body),
		SearchURL: report.SearchURL(own),
		Body:      body,
	}, nil
}

// anonymised is the report body, and the person's words alone, both public-safe.
func (b *problemReportBuilder) anonymised(symptom string) (body, own string, err error) {
	if b == nil {
		return "", "", fmt.Errorf("problem reporting not configured")
	}
	if strings.TrimSpace(symptom) == "" {
		return "", "", fmt.Errorf("empty symptom")
	}
	// The hostname is passed in so AnonymizeBody can redact it LITERALLY wherever it
	// appears, not just where it matches a pattern. A lookup failure is fatal to the
	// report rather than something to paper over: without it the scrubber cannot promise
	// the host is absent, and this body is destined for a public repo.
	host, err := b.hostname()
	if err != nil {
		return "", "", fmt.Errorf("resolve hostname for redaction: %w", err)
	}

	body, err = report.AnonymizeBody(report.BodyInput{
		Version:   b.version,
		Edition:   b.edition,
		BuildDate: b.buildDate,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Hostname:  host,
		DaemonUp:  true,
		// No Checks: see the SECURITY INVARIANT above. Collection on this path would
		// mean a chat message spawning processes on the host.
		Symptom: symptom,
	})
	if err != nil {
		// AnonymizeBody fails CLOSED — it returns an error rather than a
		// partially-scrubbed body. Propagate that; the tool turns it into "I have not
		// created one, nothing was sent anywhere".
		return "", "", err
	}
	own, err = report.AnonymizeText(strings.TrimSpace(symptom), host)
	return body, own, err
}

// problemReportBuilder returns the bug-report seam for the dispatcher.
//
// The version falls back to version.Default rather than disabling the tool: an imprecise
// version is worth more than no report.
//
// CORRECTION 2027-01-01 (GitHub #1819): the one report a person made from chat
// (2026-11-26) said "unstamped" and "unknown" on a stamped build. This runs while the
// container is built, and service.Run called SetVersion only afterwards. WithBuild
// (e982259f0, in 2027.1.0) hands both values over before that.
func (c *Container) problemReportBuilder() *problemReportBuilder {
	if c == nil {
		return nil
	}
	ver := strings.TrimSpace(c.version)
	if ver == "" {
		ver = version.Default
	}
	return &problemReportBuilder{
		version:   ver,
		edition:   c.Edition(),
		buildDate: c.BuildDate(),
		hostname:  osHostname,
	}
}

// osHostname is a seam so tests can drive the redaction input without depending on the
// machine they run on.
var osHostname = os.Hostname
