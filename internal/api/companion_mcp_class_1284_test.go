package api

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1284 (found in production, 2026-12-24): recall filters by class after
// the search, so a question for five designs searched five chunks and answered
// with the designs among them: 2.9 of 5 on average over 40 questions.
func TestCompanionRecall_AClassFilterFillsTheLimit_1284(t *testing.T) {
	var found []MemorySearchResult
	for i := range 20 {
		class := "decision"
		if i%4 == 3 {
			class = "spec"
		}
		found = append(found, MemorySearchResult{ChunkID: fmt.Sprintf("c%02d", i), Content: "x", ContentClass: class})
	}
	fake := &fakeMemoryCompanion{recallReturn: found}
	out := callRecall(t, fake, `{"query":"x","limit":3,"class":"spec"}`)
	require.Equal(t, 50, fake.recallCalls[0].Opts.Limit, "the search looks at the widest window")
	var ids []string
	for _, h := range out.Hits {
		ids = append(ids, h.ChunkID)
	}
	assert.Equal(t, []string{"c03", "c07", "c11"}, ids, "the best three of the class, in order")

	callRecall(t, fake, `{"query":"x","limit":3}`)
	assert.Equal(t, 3, fake.recallCalls[1].Opts.Limit, "without a filter the search is as before")
}
