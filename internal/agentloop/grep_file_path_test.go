package agentloop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1267, production 2026-12-24: 850 of 853 searches whose path was a
// file were answered "(no matches)", because only directories were walked. The
// model took that as a fact about the code.
func TestGrep_PathIsAFile_1267(t *testing.T) {
	ws := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "project", "flows"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "project", "flows", "review.md"),
		[]byte("steps:\n  on_fail: \"done\"\n  on_success: \"done\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "project", "flows", "other.md"), []byte("on_fail: x\n"), 0o644))

	for name, c := range map[string]struct{ args, want string }{
		"content":            {`{"pattern":"on_fail:|on_success:","path":"project/flows/review.md","output_mode":"content"}`, "project/flows/review.md:2:  on_fail: \"done\"\nproject/flows/review.md:3:  on_success: \"done\""},
		"files_with_matches": {`{"pattern":"on_fail","path":"project/flows/review.md"}`, "project/flows/review.md"},
		"count":              {`{"pattern":"on_","path":"project/flows/review.md","output_mode":"count"}`, "project/flows/review.md:2"},
		"head_limit":         {`{"pattern":"on_","path":"project/flows/review.md","output_mode":"content","head_limit":1}`, "project/flows/review.md:2:  on_fail: \"done\""},
		"really no match":    {`{"pattern":"absent","path":"project/flows/review.md"}`, "(no matches)"},
		// The file was named; a glob that excludes it still excludes it.
		"glob excludes": {`{"pattern":"on_","path":"project/flows/review.md","glob":"*.go"}`, "(no matches)"},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.want, Dispatch(Env{Workspace: ws}, "grep", json.RawMessage(c.args)))
		})
	}
}

// A path that does not exist was never searched: saying "(no matches)" reports
// a clean result for something nobody looked at.
func TestSearch_MissingPathIsAnError_1267(t *testing.T) {
	ws := t.TempDir()
	for _, tool := range []string{"grep", "glob"} {
		out := Dispatch(Env{Workspace: ws}, tool, json.RawMessage(`{"pattern":"x","path":"project/gone"}`))
		require.True(t, strings.HasPrefix(out, "ERROR: "), "%s: %s", tool, out)
		require.Contains(t, out, "project/gone")
		require.NotContains(t, out, ws, "the text names the path as given")
	}
}
