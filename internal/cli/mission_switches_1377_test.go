package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// GitHub #1377: only the switches that were given are sent, and show names all.
func TestMissionSwitches1377(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		if !strings.HasSuffix(r.URL.Path, "/edit") {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = io.WriteString(w, `{"id":"m1","status":"ACTIVE","changed":true}`)
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	reset := func() { // cobra remembers the flags of other tests
		for _, c := range []*cobra.Command{missionStartCmd, missionEditCmd} {
			c.Flags().VisitAll(func(f *pflag.Flag) { f.Changed = false })
		}
		missionReports, missionNeedsYou, missionJobResults, missionStatusTold = "", "", "", ""
		rootCmd.SetArgs(nil)
	}
	t.Cleanup(reset)
	run := func(args ...string) error {
		reset()
		body = ""
		rootCmd.SetArgs(append([]string{"mission", "-p", "p1"}, args...))
		return rootCmd.Execute()
	}
	require.NoError(t, run("edit", "m1", "--needs-you", "off", "--job-results", "on"))
	require.JSONEq(t, `{"notify":{"needsYou":false,"jobResults":true}}`, body)
	require.ErrorContains(t, run("edit", "m1", "--status-notices", "yes"), `--status-notices is on or off, not "yes"`)
	require.Empty(t, body)
	require.ErrorContains(t, run("edit", "m1"), "--needs-you")
	require.NoError(t, run("start", "Water the garden.", "--status-notices", "on"))
	require.Contains(t, body, `"notify":{"status":true}`)

	var d missionDetail
	require.NoError(t, json.Unmarshal([]byte(`{"id":"m1","projectId":"p1","reports":"none","channel":"telegram","notify":{"needsYou":false,"jobResults":true,"status":false}}`), &d))
	var out strings.Builder
	printMission(&out, d, 0)
	require.Contains(t, out.String(), "needs you off, reports off, job results on, status off; by telegram; its questions stand only here and in the console")
}
