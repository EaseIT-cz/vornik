package slack

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type brokenLine1404 struct{}

func (brokenLine1404) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset")
}

// GitHub #1404: Slack's upload address is itself the permission to upload. The
// error of send_artifact goes to the model.
func TestUpload_1404_AFailedUploadDoesNotNameTheAddress(t *testing.T) {
	c := &Channel{httpClient: &http.Client{Transport: brokenLine1404{}}}
	err := c.postExternalUpload(context.Background(), "https://files.slack.com/upload/v1/SECRET", "a.txt", []byte("x"))
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("error %v, want the cause without the address", err)
	}
	if err := c.postExternalUpload(context.Background(), "https://files.slack.com/upload/v1/SECRET\n", "a.txt", nil); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("an address that does not parse: %v", err)
	}
}
