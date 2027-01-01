package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/taintlineage"
)

// GitHub #1325, observed at production on 2026-12-24: one reviewer made 29
// memory searches, its record kept 16, and the judge was never asked again in
// that mission: "the record of what a step has read is not whole".
func TestWriteJudge1325_DroppedMemorySearches(t *testing.T) {
	record := func(w *judgeWorld, searches, pages int, change func(*taintlineage.SourcesBlob)) {
		var calls []taintlineage.ToolCall
		for i := range searches {
			calls = append(calls, taintlineage.ToolCall{Tool: "memory_search", Input: fmt.Sprintf(`{"query":"question %d"}`, i)})
		}
		for i := range pages {
			calls = append(calls, taintlineage.ToolCall{Tool: "web_fetch", Input: fmt.Sprintf(`{"url":"https://a.example/%d"}`, i)})
		}
		blob := taintlineage.NewSourcesBlob(taintlineage.Classify(calls))
		if change != nil {
			change(&blob)
		}
		raw, err := json.Marshal(blob)
		require.NoError(w.t, err)
		w.sql(`INSERT INTO task_inherited_sources (task_id, source_hash, requires_review, sources) VALUES ('t1', $1, 0, $2)`, blob.FullHash, string(raw))
	}
	t.Run("only memory searches are missing", func(t *testing.T) {
		w := newJudgeWorld(t, sayAllow)
		w.readPage()
		record(w, 29, 0, nil)
		require.Equal(t, http.StatusOK, w.mcp(publish, `{}`).Code)
		require.Contains(t, w.model.asked[0], "question 15")
		require.NotContains(t, w.model.asked[0], "question 16")
		require.Contains(t, w.model.asked[0], "and 13 more memory searches")
	})
	for name, c := range map[string]struct {
		searches, pages int
		change          func(*taintlineage.SourcesBlob)
	}{
		"a page may be missing":            {0, 17, nil},
		"pages fill the list":              {5, 16, nil},
		"a record without its worst grade": {29, 0, func(b *taintlineage.SourcesBlob) { b.MaxSeverity = 0 }},
		"a record out of order":            {29, 0, func(b *taintlineage.SourcesBlob) { b.Sources[3].Severity = taintlineage.SeverityUnknown }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newJudgeWorld(t, sayAllow)
			w.readPage()
			record(w, c.searches, c.pages, c.change)
			require.Equal(t, http.StatusForbidden, w.mcp(publish, `{}`).Code)
			require.Empty(t, w.model.asked)

			// The held write says that the task page tells why; nothing did.
			w.mcp(publish, `{}`)
			rows := w.decisions()
			require.Len(t, rows, 1, "the same again adds no row")
			require.Equal(t, "unsure", rows[0].Answer)
			require.Equal(t, "not asked", rows[0].Model)
			require.Contains(t, rows[0].Reason, "is not whole")
		})
	}
}
