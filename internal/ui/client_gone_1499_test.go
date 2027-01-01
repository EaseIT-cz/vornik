package ui

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

type brokenPipe1499 struct{ *httptest.ResponseRecorder }

func (brokenPipe1499) Write([]byte) (int, error) {
	return 0, fmt.Errorf("write tcp: %w", syscall.EPIPE)
}

// GitHub #1499 (found in production's log): a browser that left the page was
// logged as an error of the missions page and of the template. A real failure
// is still one.
func TestClientGone1499_IsNoError(t *testing.T) {
	var log bytes.Buffer
	s := NewServer(WithLogger(zerolog.New(&log)))

	s.missionFailed(httptest.NewRecorder(), fmt.Errorf("list missions: %w", context.Canceled))
	require.NotContains(t, log.String(), `"level":"error"`)
	s.render(brokenPipe1499{httptest.NewRecorder()}, "reminders.html", RemindersListData{Title: "Reminders"})
	require.NotContains(t, log.String(), `"level":"error"`)

	rec := httptest.NewRecorder()
	s.missionFailed(rec, fmt.Errorf("list missions: %w", context.DeadlineExceeded))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, log.String(), "the missions page failed")
	log.Reset()
	s.render(httptest.NewRecorder(), "no-such-page.html", nil)
	require.Contains(t, log.String(), "failed to render template")
	require.Contains(t, log.String(), `"level":"error"`)
}
