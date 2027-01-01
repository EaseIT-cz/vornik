package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1541: cobra printed "Error: ..." and main printed "error: ..." for the
// same failure. Main prints it, so Execute must print nothing.
func TestExecute1541_LeavesTheErrorToMain(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	t.Setenv("VORNIK_API_URL", srv.URL)
	rootCmd.SetArgs([]string{"operator", "show", "nope"})
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := os.Stderr
	os.Stderr = w
	runErr := Execute()
	os.Stderr = old
	_ = w.Close()
	stderr, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Error(t, runErr)
	assert.Empty(t, string(stderr))
}

// GitHub #1541: "Forgotten nope." for an id that has no profile.
func TestOperatorForget1541_SaysWhenThereWasNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"operator_id":"nope","status":"forgotten","had_profile":false}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VORNIK_API_URL", srv.URL)
	operatorForgetYes = true
	t.Cleanup(func() { operatorForgetYes = false })
	out, err := captureStdoutFn(t, func() error { return runOperatorForget(nil, []string{"nope"}) })
	require.NoError(t, err)
	assert.Contains(t, out, "has no profile")
	assert.NotContains(t, out, "Forgotten")
}
