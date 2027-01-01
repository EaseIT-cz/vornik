package autonomy

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/registry"
)

type answering1542 struct {
	fakeChatProvider
	answer string // a chat response as the provider sends it
}

func (a *answering1542) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	var out chat.ChatResponse
	return &out, json.Unmarshal([]byte(a.answer), &out)
}

// GitHub #1542: the evaluation wrote the task text it was about to start, and
// the lead's own words, into the daemon's log. The text can quote a person's
// message, and no erasure or retention period reaches the log. Found at:
// review; an operator sees it in the journal.
func TestEvaluate_LogsNoTaskText(t *testing.T) {
	const private = "Remind Marketa of her clinic appointment"
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	args := `{"prompt":` + quote(private) + `}`
	for name, answer := range map[string]string{
		"tool call":        `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"create_task","arguments":` + quote(args) + `}}]}}]}`,
		"task in the text": `{"choices":[{"message":{"role":"assistant","content":` + quote(args) + `}}]}`,
		"plain words":      `{"choices":[{"message":{"role":"assistant","content":` + quote(private) + `}}]}`,
	} {
		for _, observe := range []bool{false, true} {
			var logged bytes.Buffer
			p := llmEvalProject()
			if observe {
				p = observeProject(true)
				p.Autonomy.Goal, p.Autonomy.MaxTasksPerHour = "test goal", 10
			}
			m := New(&answering1542{answer: answer}, &registry.Registry{}, &mockTaskRepo{}, nil, WithLogger(zerolog.New(&logged)))
			require.NoError(t, m.evaluate(context.Background(), p), name)
			require.Contains(t, logged.String(), "autonom", "%s: the evaluation reached no log line", name)
			require.NotContains(t, logged.String(), "Marketa", name)
		}
	}
}
