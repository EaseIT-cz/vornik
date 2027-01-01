package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

type brokenLine1404 struct{}

func (brokenLine1404) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset")
}

// GitHub #1404: whoever holds a response_url can post to the chat with it, and
// a failed post wrote it to the log.
func TestSlackInteraction_1404_TheResponseURLIsNotLogged(t *testing.T) {
	old := slackReplyClient
	slackReplyClient = &http.Client{Transport: brokenLine1404{}}
	t.Cleanup(func() { slackReplyClient = old })
	for _, address := range []string{"https://hooks.slack.com/actions/T1/SECRET", "https://elsewhere.example/actions/T1/SECRET"} {
		var log bytes.Buffer
		s := NewServer(WithLogger(zerolog.New(&log)))
		log.Reset()
		s.postInteractionReply(context.Background(), address, "hi", false)
		if log.Len() == 0 || strings.Contains(log.String(), "SECRET") {
			t.Errorf("%s: log %q, want the failure without the address", address, log.String())
		}
	}
}
