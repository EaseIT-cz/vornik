package telegram

import (
	"context"
	"io"
	"net/http"

	"vornik.io/vornik/internal/httpx/urlhost"
)

// The address of every Telegram call holds the bot's token, and net/http puts
// the address into its errors. So every request of this package is made by the
// two functions below, whose errors name only the host (GitHub #1404,
// TestEveryRequestIsMadeInOnePlace). Callers may log, store and show the errors.

// newRequest is http.NewRequestWithContext without the token in the error.
func newRequest(ctx context.Context, method, address string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	return req, urlhost.RedactError(err)
}

// doRequest is client.Do without the token in the error.
func doRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	return resp, urlhost.RedactError(err)
}
