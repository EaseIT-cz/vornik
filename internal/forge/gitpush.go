package forge

import (
	"context"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/spawn"
)

// PushToOrigin pushes sha to refs/heads/branch on the local clone's origin,
// authenticating with authHeader (an HTTP Authorization header line). Every
// provider pushes this way; only the header differs (GitHub #1133,
// forge-provider-design.md §10.2). The header travels as git config in the
// environment, never in argv or on disk, with the credential prompt off.
// A non-fast-forward push is rejected, never forced. who prefixes errors.
func PushToOrigin(ctx context.Context, who, gitDir, branch, sha, authHeader string) error {
	if strings.TrimSpace(gitDir) == "" {
		return fmt.Errorf("%s: push: empty gitDir", who)
	}
	if strings.TrimSpace(sha) == "" || strings.TrimSpace(branch) == "" {
		return fmt.Errorf("%s: push: empty branch or sha", who)
	}
	refspec := fmt.Sprintf("%s:refs/heads/%s", sha, branch)
	// The process-spawn law's GitWorkspace kind (internal/spawn): gitDir must
	// lie under the registered workspace root.
	cmd, err := spawn.GitWorkspace(ctx, gitDir, "push", "origin", refspec)
	if err != nil {
		return fmt.Errorf("%s: git push %s: %w", who, branch, err)
	}
	if err := cmd.WithGitHTTPAuthHeader(authHeader); err != nil {
		return fmt.Errorf("%s: git push %s: %w", who, branch, err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// git's stderr names the failure; the token is only in the env.
		output := strings.TrimSpace(string(out))
		// A remote rejection (permission, protected branch) is not fixed by
		// a retry: typed, so the publish step parks the task with a patch.
		if kind := ClassifyPushOutput(output); kind != PushRejectionNone {
			return &PushRejectedError{Branch: branch, Kind: kind, Output: output, Err: err}
		}
		return fmt.Errorf("%s: git push %s: %w: %s", who, branch, err, output)
	}
	return nil
}
