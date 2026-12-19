package github

import (
	"context"
	"encoding/base64"

	"vornik.io/vornik/internal/forge"
)

// gitPushToOrigin pushes sha to refs/heads/branch on the local clone's `origin`
// remote (already pointing at the correct GitHub URL — the daemon cloned it).
//
// The installation token is handed to git via GIT_CONFIG_* environment
// variables that set an `http.extraheader` Authorization header, NOT via the
// command line and NOT embedded in the remote URL — so the token never appears
// in process argv (visible to `ps`) nor in on-disk git config. GitHub accepts
// `Authorization: Basic base64("x-access-token:<token>")` for App tokens.
//
// The push is NON-FORCE: an already-up-to-date ref is a no-op success
// (idempotent re-run), and a divergent ref is rejected by git rather than
// force-overwritten — exactly the ForgeProvider.PushBranch contract.
func gitPushToOrigin(ctx context.Context, gitDir, branch, sha, token string) error {
	authHeader := "Authorization: Basic " +
		base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	return forge.PushToOrigin(ctx, "forge/github", gitDir, branch, sha, authHeader)
}
