package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1400, found by the journey TestTwoPeople: an execution of another
// project answered 403 and a missing one 404, so a refusal told that the id
// exists. Both get one answer now; an error of the store is not taken for
// either.
func TestExecutionForCaller_1400_ForeignAndMissingAreOne(t *testing.T) {
	foreign := &persistence.Execution{ID: "exec_1", ProjectID: "theirs"}
	answer := func(repo *stubExecRepoForFork, scope string) (int, string, bool) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/executions/exec_1", nil)
		rec := httptest.NewRecorder()
		_, ok := NewServer(WithExecutionRepository(repo)).executionForCaller(rec, r.WithContext(ContextWithProjectScope(r.Context(), scope)), "exec_1")
		return rec.Code, rec.Body.String(), ok
	}
	code, missing, ok := answer(&stubExecRepoForFork{}, "mine")
	require.False(t, ok)
	require.Equal(t, http.StatusNotFound, code, missing)
	for name, repo := range map[string]*stubExecRepoForFork{
		"another project": {exec: foreign}, "no row": {err: sql.ErrNoRows}, "no error and no row": {nilNoError: true},
	} {
		code, body, ok := answer(repo, "mine")
		require.False(t, ok, name)
		require.Equal(t, http.StatusNotFound, code, name)
		require.Equal(t, missing, body, name)
	}
	code, _, ok = answer(&stubExecRepoForFork{err: errors.New("disk")}, "mine")
	require.False(t, ok)
	require.Equal(t, http.StatusInternalServerError, code)
	_, _, ok = answer(&stubExecRepoForFork{exec: foreign}, "theirs")
	require.True(t, ok, "its own execution is served")
}

// The same fault in the assistant's skill tools.
func TestSkillTools_1400_ForeignAndMissingAreOne(t *testing.T) {
	s, ctx := newSkillTestServer(t), context.Background()
	require.NoError(t, s.skillStore.Create(ctx, &persistence.Skill{ID: "sk-1", ProjectID: "theirs", Name: "n", Description: "d",
		Body: "b", Maturity: persistence.SkillMaturityActive, Version: 1}))
	key := skillKey("mine", true, true)
	for name, call := range map[string]func(id string) error{
		"get": func(id string) error {
			_, err := s.companionToolSkillGet(ctx, key, rawArgs(t, map[string]any{"id": id}))
			return err
		},
		"approve": func(id string) error {
			_, err := s.companionToolSkillApprove(ctx, key, rawArgs(t, map[string]any{"id": id}))
			return err
		},
		"reject": func(id string) error {
			_, err := s.companionToolSkillReject(ctx, key, rawArgs(t, map[string]any{"id": id}))
			return err
		},
		"set global": func(id string) error {
			_, err := s.companionToolSkillSetGlobal(ctx, key, rawArgs(t, map[string]any{"id": id, "global": true}))
			return err
		},
	} {
		foreign, missing := call("sk-1"), call("sk-2")
		require.Error(t, foreign, name)
		require.EqualError(t, missing, foreign.Error(), name)
	}
}
