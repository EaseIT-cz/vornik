package missions

import (
	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/writejudge"

	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1288, design 18.5: in mode judge a question is answered with the
// operator's own earlier words, at most three times in a row.
func TestSteer1288(t *testing.T) {
	w := newWorld(t)
	var asked []string
	var fail error
	steer := func(_ context.Context, _ *persistence.Mission, msgs []persistence.MissionMessage, q string) (string, error) {
		require.NotEmpty(t, msgs)
		asked = append(asked, q)
		return "Always use the blue one.", fail
	}
	w.svc.Steer = steer
	w.model.then(ask("Which one? 1"), ask("Which one? 2"), ask("Which one? 3"), ask("Which one? 4"))
	m := w.start(StartParams{ProjectID: testProject, Charter: "Paint it. Always use the blue one."})
	w.eventually("the operator is asked", func() bool {
		w.scan()
		return w.get(m.ID).Status == persistence.MissionWaitingOperator
	})
	require.Equal(t, []string{"Which one? 1", "Which one? 2", "Which one? 3"}, asked, "the fourth in a row is the operator's")
	require.Contains(t, w.get(m.ID).Notice, "Which one? 4")

	msgs, err := w.missions.Messages(w.ctx, m.ID)
	require.NoError(t, err)
	judged := 0
	for _, msg := range msgs {
		if strings.Contains(msg.Content, foundPrefix) {
			require.Equal(t, persistence.MissionMessageJudge, msg.Kind)
			judged++
		}
	}
	require.Equal(t, 3, judged)
	require.Contains(t, w.model.seen(), "before your question:\nAlways use the blue one.")

	// The operator's word starts the count again; a judge without an answer
	// leaves the question to the operator.
	fail = errors.New("no answer")
	w.model.then(ask("And now? 5"))
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "go on"))
	w.eventually("the operator is asked again", func() bool {
		w.scan()
		return strings.Contains(w.get(m.ID).Notice, "And now? 5")
	})
	require.Len(t, asked, 4)
}

// quoting is a judge's model that answers with one fixed quote.
type quoting struct {
	chat.Provider
	quote string
}

func (q quoting) Model() string                  { return "chat-model" }
func (q quoting) WithModel(string) chat.Provider { return q }
func (q quoting) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	msg := say(`{"decision":"pass","quote":"` + q.quote + `","summary":"-"}`)
	r := &chat.ChatResponse{}
	r.Choices = append(r.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: msg})
	return r, nil
}

// The real judge reads the operator's message as this package stores it: its
// one line is found, the line with the time is not part of the answer.
func TestSteer1288_TheRealJudgeReadsARealMessage(t *testing.T) {
	w := newWorld(t)
	j := writejudge.New(writejudge.Deps{Model: func(string) string { return "glm-5.3" },
		Provider: func() chat.Provider { return quoting{quote: "Use the small room for guests."} },
		Redact:   func(s string) string { return s }, Spend: llmspend.Disabled(), Log: zerolog.Nop()})
	w.svc.Steer = j.Steer
	w.model.name = "qwen4-35b-a3b"
	m := w.start(StartParams{Model: "local-model"})
	m.Model = ""
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "Use the small room for guests."))
	msgs := []persistence.MissionMessage{}
	w.eventually("the message is in the transcript", func() bool {
		w.scan()
		var err error
		msgs, err = w.missions.Messages(w.ctx, m.ID)
		require.NoError(t, err)
		return strings.Contains(w.transcript(m.ID), "small room")
	})
	_, err := j.Steer(w.ctx, m, msgs, "Which room?")
	require.ErrorContains(t, err, "family", "the worker's family is not known")
	m.Model = "qwen4-35b-a3b"
	got, err := j.Steer(w.ctx, m, msgs, "Which room?")
	require.NoError(t, err)
	require.Equal(t, "Use the small room for guests.", got)
}
