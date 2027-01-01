package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/persistence"
)

type links1541 struct {
	persistence.OperatorIdentityLinkRepository
	err error
}

func (l links1541) DeleteAllForOperator(context.Context, string) error { return l.err }

// GitHub #1541 (privacy): a forget whose linked identities could not be deleted
// answered "forgotten". It also says when there was no profile to forget.
func TestForgetOperator1541_SaysWhatHappened(t *testing.T) {
	forget := func(links links1541, id string) *httptest.ResponseRecorder {
		repo := newStubOperatorProfileRepo()
		repo.rows["telegram:42"] = &persistence.OperatorProfile{OperatorID: "telegram:42", Structured: []byte(`{}`)}
		s := newOperatorAPIServer(repo)
		s.operatorIdentityLinkRepo = links
		rec := httptest.NewRecorder()
		s.ForgetOperator(rec, withAdminKey(httptest.NewRequest(http.MethodDelete, "/api/v1/operators/"+id, strings.NewReader(`{}`))), id)
		return rec
	}
	assert.Equal(t, http.StatusInternalServerError, forget(links1541{err: errors.New("down")}, "telegram:42").Code)
	assert.Contains(t, forget(links1541{}, "telegram:42").Body.String(), `"had_profile":true`)
	assert.Contains(t, forget(links1541{}, "nope").Body.String(), `"had_profile":false`)
}
