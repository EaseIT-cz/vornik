package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
)

func authDisabledReq(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), authEnabledKey, false))
}

// newAuthOffRequest is httptest.NewRequest on an installation with
// authentication off, where every caller is an administrator.
func newAuthOffRequest(method, target string, body io.Reader) *http.Request {
	return authDisabledReq(httptest.NewRequest(method, target, body))
}
