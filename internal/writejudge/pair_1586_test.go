package writejudge

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type pagedUsage struct{ rows []*persistence.TaskLLMUsage }

func (u pagedUsage) List(_ context.Context, f persistence.TaskLLMUsageFilter) ([]*persistence.TaskLLMUsage, error) {
	from := min(f.Offset, len(u.rows))
	return u.rows[from:min(from+f.PageSize, len(u.rows))], nil
}

// GitHub #1586: only the last 1,000 calls of a task were compared, so a judge
// could judge the work of its own model family.
func TestPairProblem_1586_ReadsEveryCall(t *testing.T) {
	rows := make([]*persistence.TaskLLMUsage, 1001)
	for i := range rows {
		rows[i] = &persistence.TaskLLMUsage{Model: "gemma4:31b"}
	}
	j := New(Deps{Usage: pagedUsage{rows}})
	if p := j.pairProblem(context.Background(), "t1", "gpt-oss:120b"); p != "" {
		t.Fatalf("two families: %s", p)
	}
	rows[1000] = &persistence.TaskLLMUsage{Model: "gpt-oss:120b"}
	if j.pairProblem(context.Background(), "t1", "gpt-oss:120b") == "" {
		t.Error("the 1001st call used the judge's own model and was not seen")
	}
}
