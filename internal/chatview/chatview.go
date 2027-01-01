// Package chatview is the one view of a task's stored error and status text
// that a chat reader gives a conversation (process-spawn-law design,
// "Amendment 2026-10-21 (#480)" J1 and "Amendment 2026-10-24 (#497)" L1):
// the text unchanged only when the conversation's audience is one
// admin-linked principal alone, otherwise report.ScrubLines of it. The
// dispatcher's status tools and the non-tool readers (Telegram's notices and
// /status, the chat completion notice, reminder delivery) all decide through it, so the rule exists once.
package chatview

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"vornik.io/vornik/internal/report"
)

// AudienceViewer is implemented by a channel that can establish that a
// session's audience is one admin-linked principal alone (a Telegram private
// chat whose owner is admin-linked, a Slack DM whose one participant is). A
// channel with no identity authority (e-mail, GitHub) does not implement it.
type AudienceViewer interface {
	OperatorAudience(ctx context.Context, sessionID string) bool
}

// View returns the view of a stored text: unchanged when operator, otherwise
// report.ScrubLines with scrub. A nil scrub withholds every line, so a reader
// whose scrubber was never wired serves nothing raw.
func View(operator bool, scrub report.LineScrubber) func(string) string {
	if operator {
		return func(s string) string { return s }
	}
	return func(s string) string {
		out, _ := report.ScrubLines(s, scrub)
		return out
	}
}

// ForSession is View for a session of ch: the operator view only when ch
// implements AudienceViewer and says so for sessionID. Anything else (a nil
// channel, a channel with no identity authority, a wrapper that hides the
// viewer) reads the scrubbed view.
func ForSession(ctx context.Context, ch any, sessionID string, scrub report.LineScrubber) func(string) string {
	v, ok := ch.(AudienceViewer)
	return View(ok && v != nil && v.OperatorAudience(ctx, sessionID), scrub)
}

// Cut shortens s to at most n bytes, on a rune boundary, and marks the cut
// with "…". It is applied after View, never before (redact before truncate),
// so a secret straddling the cut was seen whole by the scrubber.
func Cut(s string, n int) string {
	if n < 0 || len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// CutClosed is Cut for text that more text follows in a channel that renders
// Markdown: a code fence left open, by the writer or by the cut, is closed, so
// it does not swallow what follows (GitHub #1250). The bound is Cut's.
func CutClosed(s string, n int) string {
	limit := n + len("…")
	for {
		out := Cut(s, n)
		if fence := openFence(out); fence != "" {
			out += "\n" + fence
		}
		over := len(out) - limit
		if over <= 0 || n <= 0 {
			return out
		}
		n = max(n-over, 0)
	}
}

// openFence returns the marker of the code fence that is still open at the end
// of s, or "". The rules are CommonMark's: a line of three or more backticks
// or tildes opens it, and a bare line of at least as many closes it.
func openFence(s string) string {
	open := ""
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimLeft(line, " ")
		if len(line)-len(t) > 3 || t == "" || (t[0] != '`' && t[0] != '~') {
			continue
		}
		rest := strings.TrimLeft(t, t[:1])
		mark := t[:len(t)-len(rest)]
		switch {
		case len(mark) < 3:
		case open == "":
			if mark[0] == '~' || !strings.Contains(rest, "`") {
				open = mark
			}
		case mark[0] == open[0] && len(mark) >= len(open) && strings.TrimSpace(rest) == "":
			open = ""
		}
	}
	return open
}

// optionListMaxBytes bounds a question's option list. With the caps on the
// texts around it a notice stays under Telegram's 4096 characters; above that
// Telegram refuses the message and nobody sees the question.
const optionListMaxBytes = 1400

// OptionList joins a question's option lines, and says how many it left out
// when they do not fit.
func OptionList(lines []string) string {
	room := optionListMaxBytes
	for i, l := range lines {
		if room -= len(l) + 1; room < 0 {
			return strings.Join(append(lines[:i:i], fmt.Sprintf("  … and %d more, on the task page", len(lines)-i)), "\n")
		}
	}
	return strings.Join(lines, "\n")
}
