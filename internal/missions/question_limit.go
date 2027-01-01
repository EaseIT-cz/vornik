package missions

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/textutil"
	"vornik.io/vornik/internal/untrusted"
)

// A charter may limit how often its mission asks (GitHub #720; design 10.32).
// The line is the operator's, and Vornik keeps it, not the model.

const (
	maxQuestionsADay = 3
	maxLimitedAnswer = 3
	// questionsRecalled is how many questions the state block lists.
	questionsRecalled = 30
	// askPassedOn is the stored result of a question that was not refused.
	askPassedOn = "The question is passed on. The mission waits for the answer."
)

var questionsLine = regexp.MustCompile(`(?mi)^[ \t]*questions a day:(.*)$`)

// questionLimit is the number in the charter's line "Questions a day: N", 0
// when it has none.
func questionLimit(charter string) (int, error) {
	lines := questionsLine.FindAllStringSubmatch(charter, -1)
	switch len(lines) {
	case 0:
		return 0, nil
	case 1:
	default:
		return 0, invalid("the line \"Questions a day:\" stands there twice")
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(lines[0][1]), "."))
	if err != nil || n < 1 || n > maxQuestionsADay {
		return 0, invalid("the line \"Questions a day:\" needs a number from 1 to %d, and nothing else", maxQuestionsADay)
	}
	return n, nil
}

// questionLimit is that of the stored charter. A line that cannot be read is
// older than the check at the start and at an edit.
func (t *turn) questionLimit() int {
	limit, err := questionLimit(t.m.Charter)
	if err != nil {
		t.s.Log.Warn().Err(err).Str("mission_id", t.m.ID).Msg("missions: the charter's limit of questions a day cannot be read; none is kept")
	}
	return limit
}

// askedQuestion is a question the operator got, with what they wrote back.
type askedQuestion struct {
	at           time.Time
	words, reply string
}

// askedQuestions reads them from the transcript, the oldest first, without
// those that the project's judge answered.
func askedQuestions(history []persistence.MissionMessage) (out []askedQuestion) {
	asked, open := "", false // open: what the operator writes now is the answer
	for _, m := range history {
		switch m.Kind {
		case persistence.MissionMessageAssistant:
			asked, _ = SplitCalls(m.ToolCalls)
			open = false
		case persistence.MissionMessageTool:
			if asked != "" && m.Content == askPassedOn {
				out = append(out, askedQuestion{at: m.CreatedAt, words: QuestionOf(asked).Words})
				asked, open = "", true
			}
		case persistence.MissionMessageJudge:
			if open {
				out, open = out[:len(out)-1], false
			}
		case persistence.MissionMessageOperator:
			if open {
				_, text, _ := strings.Cut(m.Content, "\n") // after "The operator wrote at …"
				last := &out[len(out)-1]
				last.reply = strings.TrimSpace(last.reply + " " + text)
			}
		}
	}
	return out
}

func askedOn(asked []askedQuestion, now time.Time) (n int) {
	for _, q := range asked {
		if q.at.UTC().Format(time.DateOnly) == now.UTC().Format(time.DateOnly) {
			n++
		}
	}
	return n
}

// refuseQuestion says why a question may not go to the operator, "" when it
// may. Only a charter with the line has these limits.
func (t *turn) refuseQuestion(ctx context.Context, question string) string {
	limit := t.questionLimit()
	if limit == 0 {
		return ""
	}
	history, err := t.s.Missions.Messages(ctx, t.m.ID)
	if err != nil {
		return "the earlier questions could not be read"
	}
	asked, q := askedQuestions(history), QuestionOf(question)
	if i := slices.IndexFunc(asked, func(a askedQuestion) bool { return reportHash(a.words) == reportHash(q.Words) }); i >= 0 {
		return "you asked this already, on " + asked[i].at.UTC().Format(time.DateOnly) + ". Do not ask it again, also not in other words."
	}
	if askedOn(asked, t.s.Now()) >= limit {
		t.overLimit = true
		return fmt.Sprintf("this mission may ask %d question(s) a day, and it has. Tell nobody, also not with %s. What still matters tomorrow can be asked then.", limit, ToolReport)
	}
	if len(q.Answers) > maxLimitedAnswer {
		return fmt.Sprintf("offer at most %d answers.", maxLimitedAnswer)
	}
	return ""
}

// askedBefore is what the state block says about questions, "" for a charter
// without a limit.
func (t *turn) askedBefore(ctx context.Context) (string, error) {
	limit := t.questionLimit()
	if limit == 0 {
		return "", nil
	}
	history, err := t.s.Missions.Messages(ctx, t.m.ID)
	if err != nil {
		return "", err
	}
	asked := askedQuestions(history)
	out := fmt.Sprintf("- questions left today: %d of %d\n", max(0, limit-askedOn(asked, t.s.Now())), limit)
	if len(asked) == 0 {
		return out, nil
	}
	var b strings.Builder
	for _, q := range asked[max(0, len(asked)-questionsRecalled):] {
		reply := "none yet"
		if q.reply != "" {
			reply = oneLine(q.reply)
		}
		fmt.Fprintf(&b, "%s asked: %s | answer: %s\n", q.at.UTC().Format(time.DateOnly), oneLine(q.words), reply)
	}
	return out + "- what you asked before, with the operator's answers. Do not ask any of it again, also not in other words; a no holds, with its reason:\n" +
		untrusted.WrapLabeled("mission_questions", strings.TrimSpace(b.String())) + "\n", nil
}

func oneLine(s string) string {
	return textutil.TruncateRunes(strings.Join(strings.Fields(s), " "), 300)
}
