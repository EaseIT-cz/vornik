package persistence

import (
	"encoding/json"
	"strings"
)

// CheckpointQuestion returns what an open checkpoint asks, and the lead's
// message around it when the lead wrote both. The row's content is only the
// message then, and the notices that read it alone dropped the question
// (GitHub #1250). message is empty when it adds nothing to question.
func CheckpointQuestion(cp *TaskMessage) (message, question string) {
	if cp == nil {
		return "", ""
	}
	var meta struct {
		Question string `json:"question"`
	}
	if len(cp.Metadata) > 0 {
		_ = json.Unmarshal(cp.Metadata, &meta)
	}
	message, question = strings.TrimSpace(cp.Content), strings.TrimSpace(meta.Question)
	if question == "" || strings.Contains(message, question) {
		return "", message
	}
	return message, question
}
