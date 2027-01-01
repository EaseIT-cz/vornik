package missions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// GitHub #1331: the page shows a question in its parts, read back from the one
// text that the notice, the CLI and the page share.
func TestQuestionOf_1331_ReadsBackWhatWasAsked(t *testing.T) {
	for arguments, want := range map[string]Question{
		`{"question":"Which bed first?"}`: {Words: "Which bed first?"},
		`{"question":"Which bed first?","answers":["The left","The right"],"details":"Both are dry.\n\nVery dry."}`: {
			Words: "Which bed first?", Answers: []string{"The left", "The right"}, More: "Both are dry.\n\nVery dry."},
		`{"question":"Which bed first?","details":"Both are dry."}`: {Words: "Which bed first?", More: "Both are dry."},
	} {
		assert.Equal(t, want, QuestionOf(askedText(arguments)), arguments)
	}
}
