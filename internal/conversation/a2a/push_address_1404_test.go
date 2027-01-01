package a2a

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1404: a webhook's address can hold a token, and a failed push wrote
// it to the log.
func TestPush_1404_AFailedPushDoesNotLogTheAddress(t *testing.T) {
	for _, address := range []string{"http://127.0.0.1:9/hook/SECRET", "http://127.0.0.1:9/hook/SECRET\n"} {
		var log bytes.Buffer
		NewPushNotifier(fakePushRepo{cfg: &persistence.A2APushConfig{TaskID: "t1", URL: address}}, zerolog.New(&log)).NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t1"}, true, "")
		if !strings.Contains(log.String(), "webhook delivery failed") || strings.Contains(log.String(), "SECRET") {
			t.Errorf("%q: log %q, want the failure without the address", address, log.String())
		}
	}
}
