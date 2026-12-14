package persistence

import (
	"regexp"
	"strings"
	"testing"
)

// GitHub #1077, review 8563: NotReplayTaskSQL writes the goal origin into SQL
// text, which is safe only while the constant is a plain word.
func TestNotReplayTaskSQL_ConstantIsAPlainWord_1077(t *testing.T) {
	if !regexp.MustCompile(`^[a-z_]+$`).MatchString(TaskGoalOriginCounterfactual) {
		t.Fatalf("TaskGoalOriginCounterfactual %q must match [a-z_]+: NotReplayTaskSQL embeds it in SQL", TaskGoalOriginCounterfactual)
	}
	got := NotReplayTaskSQL("o.task_id")
	if !strings.HasPrefix(got, "NOT EXISTS (") || !strings.Contains(got, "rt.id = o.task_id") {
		t.Fatalf("NotReplayTaskSQL = %q", got)
	}
}
