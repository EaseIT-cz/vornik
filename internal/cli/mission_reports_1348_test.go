package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// GitHub #1348: the choice alone is sent alone, and show prints the reports.
func TestMissionReports1348(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		_, _ = io.WriteString(w, `{"id":"m1","status":"ACTIVE","changed":true}`)
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	reset := func() { // cobra remembers the flags of other tests
		missionEditCmd.Flags().VisitAll(func(f *pflag.Flag) { f.Changed = false })
		missionReports = ""
		rootCmd.SetArgs(nil)
	}
	reset()
	t.Cleanup(reset)
	rootCmd.SetArgs([]string{"mission", "-p", "p1", "edit", "m1", "--reports", "none"})
	require.NoError(t, rootCmd.Execute())
	require.JSONEq(t, `{"reports":"none"}`, body)

	var d missionDetail
	require.NoError(t, json.Unmarshal([]byte(`{"id":"m1","projectId":"p1","reports":"daily","reportList":[
		{"text":"The roses\nneed water.","outside":true,"delivery":"waiting","createdAt":"2027-01-15T08:00:00Z"}]}`), &d))
	var out strings.Builder
	printMission(&out, d, 0)
	require.Contains(t, out.String(), "sent to your channel once a day; the newest 1:")
	require.Contains(t, out.String(), "The roses\n    need water.")
	require.Contains(t, out.String(), "may repeat text from an outside source")
}

// GitHub #1361: a trial daemon had no channel, and show said of a report
// nobody got "each sent to your channel at once".
func TestMissionReports1361_NoChannelIsSaid(t *testing.T) {
	for _, mode := range []string{"each", "daily", "none"} {
		var d missionDetail
		require.NoError(t, json.Unmarshal([]byte(`{"id":"m1","projectId":"p1","reports":"`+mode+`","unreached":true}`), &d))
		var out strings.Builder
		printMission(&out, d, 0)
		require.NotContains(t, out.String(), "your channel")
		require.Contains(t, out.String(), "no channel brings them to you")
	}
}
