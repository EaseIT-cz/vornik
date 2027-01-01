package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1345: --from fills a starting point in on the daemon and starts what
// comes back; --print starts nothing.
func TestMissionStartFrom1345(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/projects/p1/missions")+" "+string(raw))
		if strings.Contains(r.URL.Path, "/starters/") {
			_, _ = io.WriteString(w, `{"charter":"Watch it.","dailyTokens":7,"needs":[{"text":"No web tool.","fix":"Add one."}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"m1"}`)
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	run := func(args ...string) error {
		calls = nil
		missionCharterFile, missionModel, missionDailyTokens = "", "", 0
		missionStarterName, missionStarterWorkflow, missionAnswers, missionPrint = "", "", nil, false
		rootCmd.SetArgs(append([]string{"mission", "-p", "p1", "start"}, args...))
		return rootCmd.Execute()
	}
	defer func() {
		missionCharterFile, missionModel, missionDailyTokens = "", "", 0
		missionStarterName, missionStarterWorkflow, missionAnswers, missionPrint = "", "", nil, false
		rootCmd.SetArgs(nil)
	}()

	const fill = `POST /starters/watch-topic {"answers":{"often":"a=b","topic":"The river"},"workflow":""}`
	require.NoError(t, run("--from", "watch-topic", "--set", "topic=The river", "--set", "often=a=b"))
	require.Equal(t, []string{fill, `POST  {"charter":"Watch it.","dailyTokens":7,"model":""}`}, calls)

	require.NoError(t, run("--from", "watch-topic", "--set", "topic=The river", "--set", "often=a=b", "--print"))
	require.Equal(t, []string{fill}, calls, "--print starts nothing")

	require.NoError(t, run("--from", "watch-topic", "--daily-tokens", "9"))
	require.Contains(t, calls[1], `"dailyTokens":9`)

	require.ErrorContains(t, run("--from", "watch-topic", "--set", "topic"), "question=answer")
	require.Empty(t, calls)
	require.ErrorContains(t, run("A charter.", "--from", "watch-topic"), "not both")
	require.Empty(t, calls)
	require.ErrorContains(t, run("A charter.", "--print"), "--from")
	require.Empty(t, calls)
}
