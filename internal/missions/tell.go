package missions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"vornik.io/vornik/internal/persistence"
)

// What a mission's messages look like on a channel (GitHub #1377; design
// 10.29). The page has the whole text of each.

const (
	maxNoticeChars = 400 // of a question
	maxAnswerChars = 100 // of each answer it offers
	maxAnswers     = 4
	maxTitleChars  = 100
	// maxJobLines bounds one message about ended jobs.
	maxJobLines = 10
)

// shortNotice is a stored notice as a channel gets it: the question, its
// answers, and whether the page has more. The warning about outside text stays
// whole, and the links of such a text are not live.
func shortNotice(text string) string {
	text, outside := strings.CutPrefix(text, OutsideWarning)
	q := QuestionOf(text)
	out, cut := cutAtSentence(q.Words, maxNoticeChars)
	more := cut || q.More != "" || len(q.Answers) > maxAnswers
	if len(q.Answers) > 0 {
		out += answersMark
	}
	for _, a := range q.Answers[:min(maxAnswers, len(q.Answers))] {
		a, cut = cutAtWord(a, maxAnswerChars)
		more = more || cut
		out += "\n- " + a
	}
	if outside {
		out = OutsideWarning + "\n\n" + plainText(out)
	}
	if more {
		out += "\n\nThere is more on its page."
	}
	return out
}

// cutAtSentence shortens a text to at most limit characters: after the last
// sentence that ends in the last two thirds of them, else at a word.
func cutAtSentence(text string, limit int) (short string, cut bool) {
	in := []rune(text)
	if len(in) <= limit {
		return text, false
	}
	for i := limit - 1; i >= limit/3; i-- {
		if strings.ContainsRune(".!?\n", in[i]) && unicode.IsSpace(in[i+1]) {
			return strings.TrimSpace(string(in[:i+1])), true
		}
	}
	return cutAtWord(text, limit)
}

// cutAtWord shortens a text to at most limit characters, the mark included.
func cutAtWord(text string, limit int) (short string, cut bool) {
	in := []rune(text)
	if len(in) <= limit {
		return text, false
	}
	end := limit - 1
	for i := end; i > limit/3; i-- {
		if unicode.IsSpace(in[i]) {
			end = i
			break
		}
	}
	return strings.TrimSpace(string(in[:end])) + "…", true
}

// footer says where the mission's page is, when the daemon has a public
// address, and, after the word how, what answers: a reply where the channel
// takes one (GitHub #1378), else the command.
func (s *Service) footer(m *persistence.Mission, how string) string {
	var lines string
	if link := s.link("missions", m.ProjectID, m.ID); link != "" {
		lines = "\nIts page: " + link
	}
	switch {
	case how == "":
	case s.Replies != nil && s.Channel != nil && s.Channel() == "telegram":
		lines += "\n" + how + ": reply to this message."
	default:
		lines += fmt.Sprintf("\n%s: vornikctl mission say -p %s %s \"...\"", how, m.ProjectID, m.ID)
	}
	if lines == "" {
		return ""
	}
	return "\n" + lines
}

func (s *Service) link(path ...string) string {
	if s.Origin == nil || s.Origin() == "" {
		return ""
	}
	link := strings.TrimRight(s.Origin(), "/") + "/ui"
	for _, p := range path {
		link += "/" + url.PathEscape(p)
	}
	return link
}

var jobEnds = map[persistence.TaskStatus]string{
	persistence.TaskStatusCompleted: "Done", persistence.TaskStatusClosed: "Done",
	persistence.TaskStatusFailed: "Failed", persistence.TaskStatusCancelled: "Stopped",
}

// sendJobResults tells the ends of jobs, one message for each mission and scan,
// and one more when a job lacks the project's dependencies: that needs a person
// and goes by the switch for it (GitHub #1421).
// As with a report, a restart in between sends twice and loses nothing.
func (s *Service) sendJobResults(ctx context.Context) {
	now := s.Now().UTC()
	waiting, err := s.Missions.WaitingJobResults(ctx, now.Add(-maxReportAge))
	if err != nil {
		s.Log.Error().Err(err).Msg("missions: could not read the job results to send")
		return
	}
	for len(waiting) > 0 {
		id := waiting[0].MissionID
		n := slices.IndexFunc(waiting, func(e persistence.MissionEvent) bool { return e.MissionID != id })
		if n < 0 {
			n = len(waiting)
		}
		key := "jobs:" + id // apart from the mission's notices and reports
		if now.Before(s.noticeAfter[key]) {
			waiting = waiting[n:]
			continue
		}
		delete(s.noticeAfter, key)
		if err := s.sendJobResultsOf(ctx, id, waiting[:n], now); err != nil {
			s.noticeAfter[key] = now.Add(noticeRetry)
			s.Log.Warn().Err(err).Str("mission_id", id).Dur("retry_in", noticeRetry).Msg("missions: the end of a job could not be told")
		}
		waiting = waiting[n:]
	}
}

func (s *Service) sendJobResultsOf(ctx context.Context, id string, ends []persistence.MissionEvent, now time.Time) error {
	m, err := s.Missions.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.Reaches != nil && !s.Reaches(m.ProjectID) {
		return nil
	}
	var lines []string
	var told, untold []int64
	var lacking []int64 // jobs that wait for a person to install the dependencies
	var needs string
	for _, e := range ends {
		if e.TaskStatus == persistence.TaskStatusFailed {
			if e.CreatedAt.After(now.Add(-persistence.MissionFailedEventDelay)) {
				continue // its continuation may be on its way
			}
			if s.continuation(ctx, m.ProjectID, e.TaskID) != nil {
				untold = append(untold, e.ID) // the same work goes on
				continue
			}
		}
		if len(lines) == maxJobLines {
			break
		}
		task, err := s.Tasks.Get(ctx, e.TaskID)
		if errors.Is(err, persistence.ErrNotFound) {
			untold = append(untold, e.ID) // deleted since
			continue
		}
		if err != nil {
			return err
		}
		if m.NotifyNeeds && e.TaskStatus == persistence.TaskStatusFailed && lacksDependencies(task) {
			lacking, needs = append(lacking, e.ID), failedJobWords(m, task, now)
			continue
		}
		if !m.NotifyJobs {
			untold = append(untold, e.ID) // a person has it run again
			continue
		}
		line := jobEnds[e.TaskStatus] + ": " + s.jobTitle(task)
		if link := s.link("tasks", task.ID); link != "" {
			line += "\n" + link
		}
		lines, told = append(lines, line), append(told, e.ID)
	}
	if err := s.Missions.MarkJobResults(ctx, untold, persistence.MissionReportOff); err != nil {
		return err
	}
	if len(lacking) > 0 {
		body := "A job could not run. " + needs + s.footer(m, "Write to it")
		if err := s.Notify(ctx, m.ProjectID, fmt.Sprintf("Mission %s in project %s", m.ID, m.ProjectID), body); err != nil {
			return err
		}
		if err := s.Missions.MarkJobResults(ctx, lacking, persistence.MissionReportSent); err != nil {
			return err
		}
	}
	if len(lines) == 0 {
		return nil
	}
	outside, err := s.readOutside(ctx, id)
	if err != nil {
		return err
	}
	body := strings.Join(lines, "\n")
	if outside {
		body = "A job's title may repeat text from an outside source.\n\n" + body
	}
	if err := s.Notify(ctx, m.ProjectID, fmt.Sprintf("Jobs of mission %s in project %s", m.ID, m.ProjectID), body); err != nil {
		return err
	}
	return s.Missions.MarkJobResults(ctx, told, persistence.MissionReportSent)
}

// jobTitle is the first line of the job's prompt. A model wrote it, so nothing
// in it is live on a channel.
func (s *Service) jobTitle(task *persistence.Task) string {
	var payload struct {
		Context struct {
			Prompt string `json:"prompt"`
		} `json:"context"`
	}
	_ = json.Unmarshal(task.Payload, &payload) // a job without a readable prompt is named by its id
	line, _, _ := strings.Cut(strings.TrimSpace(payload.Context.Prompt), "\n")
	if line == "" {
		return task.ID
	}
	line, _ = cutAtWord(s.clean(line), maxTitleChars)
	return plainText(line)
}
