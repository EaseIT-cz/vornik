package api

import (
	"context"
	"net/http"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
)

// asModelCaller stamps what AuthMiddleware would: a DB key in the request's
// identity gets its project scope, and a request with no identity becomes a
// static key for every project. Tests that call a model handler
// without AuthMiddleware use it, because the handler refuses a request that
// nothing authenticated (GitHub #1700).
func asModelCaller(r *http.Request) *http.Request {
	ctx := r.Context()
	switch id := IdentityFromContext(ctx); {
	case id == nil:
		ctx = context.WithValue(ctx, identityKey, &auth.Identity{Backend: "static-keys"})
	case id.Extra[auth.ExtraDBKeyRow] != nil && ctx.Value(projectIDKey) == nil:
		ctx = context.WithValue(ctx, projectIDKey, []string{"p1"})
	}
	return r.WithContext(ctx)
}

// asAgent is asModelCaller for the key the executor minted for task_1.
func asAgent(r *http.Request) *http.Request {
	key := &persistence.APIKey{Name: persistence.TaskKeyNamePrefix + "task_1", CreatedBy: executorKeyCreator, ProjectID: "p1"}
	return asModelCaller(r.WithContext(context.WithValue(r.Context(), identityKey,
		&auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: key}})))
}
