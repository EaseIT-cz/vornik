package missions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
	"vornik.io/vornik/internal/untrusted"
)

// Reports: what a mission tells its operator without waiting for an answer
// (GitHub #1348; design 10.23).

const (
	maxReportChars   = 1_500
	maxReportsPerDay = 10
	// reportHour is when the summary of a day is sent, in UTC.
	reportHour = 6 * time.Hour
	// maxReportAge: an older report is not sent any more.
	maxReportAge = 48 * time.Hour
	// maxReportMessage bounds one message; Telegram takes 4,096 characters.
	maxReportMessage = 3_000
	// reportsShown is how many reports Show returns, reportsRecalled how many
	// the state block names.
	reportsShown    = 50
	reportsRecalled = 5
)

// ReportWarning opens a report that may repeat text from outside.
const ReportWarning = "This report may repeat text from an outside source."

// ReportModes are the choices of an operator; none is the default.
var ReportModes = []string{persistence.MissionReportsEach, persistence.MissionReportsDaily, persistence.MissionReportsNone}

func checkReportMode(mode string) error {
	if !slices.Contains(ReportModes, mode) {
		return invalid("reports is one of %s, not %q", strings.Join(ReportModes, ", "), mode)
	}
	return nil
}

// reportHash names a text by its letters and digits.
func reportHash(text string) string {
	sum := sha256.Sum256([]byte(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, text)))
	return hex.EncodeToString(sum[:])
}

// report stores a report; the scan sends it. After a crash the same call runs
// again: the number of its answer tells it from a repetition.
func (t *turn) report(ctx context.Context, text string) string {
	text = strings.TrimSpace(t.s.clean(text))
	switch n := utf8.RuneCountInString(text); {
	case n == 0:
		return "Not done: the report is empty"
	case n > maxReportChars:
		return fmt.Sprintf("Not done: the report has %d characters, the maximum is %d. Say it shorter.", n, maxReportChars)
	}
	outside, err := t.readOutside(ctx)
	if err != nil {
		return "Not done: the report could not be stored"
	}
	before, err := t.s.Missions.AddReport(ctx, t.m.TurnNo, persistence.MissionReport{MissionID: t.m.ID, Hash: reportHash(text), Body: text,
		Outside: outside, MessageSeq: t.answerSeq, CreatedAt: t.s.Now()}, maxReportsPerDay)
	if t.s.afterReport != nil {
		t.s.afterReport()
	}
	switch {
	case errors.Is(err, persistence.ErrMissionReportCap):
		return fmt.Sprintf("Not done: %d reports a day is the limit. Put what is left into one report tomorrow.", maxReportsPerDay)
	case errors.Is(err, persistence.ErrMissionFenced):
		return "Not done: " + err.Error()
	case err != nil:
		t.s.Log.Error().Err(err).Str("mission_id", t.m.ID).Msg("missions: a report could not be stored")
		return "Not done: the report could not be stored"
	case before != nil && before.MessageSeq != t.answerSeq:
		return "Not done: you reported this already, on " + before.CreatedAt.UTC().Format(time.DateOnly) + ". If it happened again, say when."
	}
	return "Reported. The operator reads it when they like; go on with the mission."
}

// reported names the newest reports for the state block: a summary of the
// conversation may have lost them.
func (t *turn) reported(ctx context.Context) (string, error) {
	rows, err := t.s.Missions.Reports(ctx, t.m.ID, reportsRecalled)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	var b strings.Builder
	for _, r := range slices.Backward(rows) {
		fmt.Fprintf(&b, "%s: %s\n", r.CreatedAt.UTC().Format(time.RFC3339), textutil.TruncateRunes(strings.Join(strings.Fields(r.Body), " "), 200))
	}
	return "- the last things you reported, do not report them again:\n" + untrusted.WrapLabeled("mission_reports", strings.TrimSpace(b.String())) + "\n", nil
}

// sendReports sends the reports that wait, one message for each mission and
// scan. As with a notice, a restart in between sends twice and loses nothing.
func (s *Service) sendReports(ctx context.Context) {
	now := s.Now().UTC()
	waiting, err := s.Missions.WaitingReports(ctx, now.Add(-maxReportAge))
	if err != nil {
		s.Log.Error().Err(err).Msg("missions: could not read the reports to send")
		return
	}
	for len(waiting) > 0 {
		id := waiting[0].MissionID
		n := slices.IndexFunc(waiting, func(r persistence.MissionReport) bool { return r.MissionID != id })
		if n < 0 {
			n = len(waiting)
		}
		s.sendReportsOf(ctx, id, waiting[:n], now)
		waiting = waiting[n:]
	}
}

func (s *Service) sendReportsOf(ctx context.Context, id string, reports []persistence.MissionReport, now time.Time) {
	key := "reports:" + id // apart from the mission's notices
	if now.Before(s.noticeAfter[key]) {
		return
	}
	m, err := s.Missions.Get(ctx, id)
	if err != nil {
		s.Log.Error().Err(err).Str("mission_id", id).Msg("missions: a mission with reports to send could not be read")
		return
	}
	if m.ReportMode == persistence.MissionReportsDaily {
		morning := now.Add(-reportHour).Truncate(24 * time.Hour).Add(reportHour)
		n := slices.IndexFunc(reports, func(r persistence.MissionReport) bool { return !r.CreatedAt.Before(morning) })
		if n >= 0 {
			reports = reports[:n]
		}
	}
	if len(reports) == 0 || (s.Reaches != nil && !s.Reaches(m.ProjectID)) {
		return
	}
	text, ids := reportMessage(reports)
	body := text + s.footer(m, "To answer")
	if err := s.Notify(ctx, m.ProjectID, fmt.Sprintf("Report of mission %s in project %s", m.ID, m.ProjectID), body); err != nil {
		s.noticeAfter[key] = now.Add(noticeRetry)
		s.Log.Warn().Err(err).Str("mission_id", m.ID).Dur("retry_in", noticeRetry).Msg("missions: a report could not be sent")
		return
	}
	delete(s.noticeAfter, key)
	if err := s.Missions.MarkReportsSent(ctx, ids); err != nil {
		s.Log.Error().Err(err).Str("mission_id", m.ID).Msg("missions: a sent report could not be marked; it may be sent again")
	}
}

// reportMessage joins the reports that fit into one message, at least the
// first, and returns their ids.
func reportMessage(reports []persistence.MissionReport) (text string, ids []int64) {
	outside := false
	for _, r := range reports {
		part := r.Body
		if r.Outside {
			part = plainText(part)
		}
		if len(reports) > 1 {
			part = r.CreatedAt.UTC().Format("2 Jan 15:04") + " UTC: " + part
		}
		if len(ids) > 0 {
			if utf8.RuneCountInString(text)+utf8.RuneCountInString(part) > maxReportMessage {
				break
			}
			text += "\n\n"
		}
		text += part
		ids = append(ids, r.ID)
		outside = outside || r.Outside
	}
	if outside {
		text = ReportWarning + "\n\n" + text
	}
	return text, ids
}

// plainText rewrites what a chat makes live by itself: addresses, mentions,
// bot commands and Slack's <…> markup. A person can still read it.
func plainText(s string) string {
	in := []rune(s)
	word := func(i int) bool {
		return i >= 0 && i < len(in) && (unicode.IsLetter(in[i]) || unicode.IsDigit(in[i]) || in[i] == '-' || in[i] == '_')
	}
	letter := func(i int) bool { return i < len(in) && unicode.IsLetter(in[i]) }
	var b strings.Builder
	for i, r := range in {
		switch {
		case r == '<':
			b.WriteRune('‹')
		case r == '>':
			b.WriteRune('›')
		case r == '@',
			r == ':' && i+2 < len(in) && in[i+1] == '/' && in[i+2] == '/',
			r == '.' && word(i-1) && letter(i+1) && letter(i+2),
			r == '/' && letter(i+1) && !word(i-1) && (i == 0 || in[i-1] != '/' && in[i-1] != ':'):
			b.WriteString("[" + string(r) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
