package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

// GitHub #1499 (found at review): in dry-run mode every made-up path of a
// caller without a sign-in was remembered for good and wrote a log line.
func TestDryRun1499_MadeUpPathsStopFillingTheLog(t *testing.T) {
	var out bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = old })
	h := AuthMiddleware(AuthConfig{DryRun: true})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for i := 0; i < 3000; i++ {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, fmt.Sprintf("/made-up-%d", i), nil))
	}
	require.Equal(t, 1001, strings.Count(out.String(), "would-be auth denial"))
}
