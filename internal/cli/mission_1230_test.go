package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1230: each command sends the request the API documents.
func TestMissionCommands1230_Requests(t *testing.T) {
	var method, path, body string
	answer := `{"id":"m1","status":"ACTIVE","changed":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, string(raw)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	file := filepath.Join(t.TempDir(), "charter.md")
	require.NoError(t, os.WriteFile(file, []byte("From a file."), 0o600))

	const base = "/api/v1/projects/p1/missions"
	for _, tc := range []struct {
		args               []string
		method, path, body string
	}{
		{[]string{"start", "Water it.", "--model", "local-model", "--daily-tokens", "9"}, "POST", base, `{"charter":"Water it.","model":"local-model","dailyTokens":9}`},
		{[]string{"start", "--charter-file", file}, "POST", base, `{"charter":"From a file.","model":"","dailyTokens":0}`},
		{[]string{"list"}, "GET", base, ""},
		{[]string{"show", "m1"}, "GET", base + "/m1", ""},
		{[]string{"say", "m1", "yes"}, "POST", base + "/m1/say", `{"text":"yes"}`},
		{[]string{"pause", "m1"}, "POST", base + "/m1/pause", `{}`},
		{[]string{"resume", "m1"}, "POST", base + "/m1/resume", `{}`},
		{[]string{"stop", "m1"}, "POST", base + "/m1/stop", `{}`},
		{[]string{"edit", "m1", "--daily-tokens", "15000000", "--model", ""}, "POST", base + "/m1/edit", `{"dailyTokens":15000000,"model":""}`},
		{[]string{"start", "Water it.", "--reports", "daily"}, "POST", base, `{"charter":"Water it.","model":"","dailyTokens":0,"reports":"daily"}`},
		{[]string{"untaint", "m1"}, "POST", base + "/m1/untaint", `{}`},
	} {
		missionCharterFile, missionModel, missionDailyTokens, missionReports = "", "", 0, ""
		rootCmd.SetArgs(append([]string{"mission", "-p", "p1"}, tc.args...))
		require.NoError(t, rootCmd.Execute(), tc.args)
		require.Equal(t, tc.method, method, tc.args)
		require.Equal(t, tc.path, path, tc.args)
		if tc.body == "" {
			require.Empty(t, body)
		} else {
			require.JSONEq(t, tc.body, body, tc.args)
		}
	}
	rootCmd.SetArgs(nil)
	missionCharterFile, missionReports = "", ""
	_, err := missionCharter(strings.NewReader(""), nil)
	require.ErrorContains(t, err, "--charter-file")
}

func TestPrintMission1230(t *testing.T) {
	var d missionDetail
	require.NoError(t, json.Unmarshal([]byte(`{"id":"m1","projectId":"p1","charter":"Water it.","model":"local-model","status":"WAITING_OPERATOR",
		"turn":3,"dailyTokenLimit":1000,"tokensToday":40,"tasksCreated":2,"summarizedTo":5,"summaryFailures":2,"notice":"Which bed first?","pendingEvents":1,
		"openTasks":[{"id":"t1","status":"RUNNING"}],"outsideSources":[{"tool":"web_fetch","ref":"https://a.example","severity":"high"}],"writeDecisions":[{"taskId":"t1","surface":"mcp","action":"publish\n{}","answer":"deny","reason":"WHY","model":"jm"},{"surface":"forge"}],"messageCount":7,
		"messages":[{"seq":6,"turn":2,"kind":"tool","content":"older"},{"seq":7,"turn":3,"kind":"assistant","content":"newest"}]}`), &d))
	var out strings.Builder
	printMission(&out, d, 1)
	for _, want := range []string{"local-model", "waits for your answer", "40 of 1000", "2 created, 1 open", "t1  RUNNING", "1 sources read", "messages 1 to 5", "last 2 attempts", "high     web_fetch  https://a.example", "Which bed first?",
		"Water it.", "1 of 7", "newest", "action: publish {}", "reason: WHY", "deny  mcp  t1  by jm", "no answer  forge"} {
		require.Contains(t, out.String(), want)
	}
	require.NotContains(t, out.String(), "older")

	soon := time.Now().Add(time.Hour)
	d.Status, d.Model, d.NotBefore = "ACTIVE", "", &soon
	require.Contains(t, missionStatusText(d), "asleep until")
	require.Equal(t, "(chat model)", missionModelName(d.Model))
	d.FailedTurns = 1 // #1421: it does not sleep, it failed
	d.Notice = persistence.MissionModelSilent + "\n\nMore: Last error: x"
	require.Equal(t, "ACTIVE, held up. Its model does not answer. It tries again at "+persistence.MissionClock(soon)+".", missionStatusText(d))
	d.FailedTurns, d.Notice = 0, ""
	d.NotBefore = nil
	require.Contains(t, missionStatusText(d), "when a task ends or you write")
	d.Running = true
	require.Contains(t, missionStatusText(d), "a turn runs now")
}
